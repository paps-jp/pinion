// SPDX-License-Identifier: MIT OR Apache-2.0

// Package redis is a minimal Redis client written from the public Redis
// protocol documentation (RESP2, standard library only): one command at a
// time over a lazily opened connection, AUTH with a password or an ACL user,
// SELECT, TLS, and reconnection on the next call after a failure.
package redis

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultPort = "6379"
	// ioTimeout bounds every call whose context has no earlier deadline.
	ioTimeout = 10 * time.Second
	maxLine   = 64 << 10  // longest status, error or length line
	maxBulk   = 512 << 20 // Redis' default proto-max-bulk-len
	maxDepth  = 32        // nesting of arrays
)

// Config configures a Client.
type Config struct {
	// Address is host:port (default port 6379) or a URL
	// redis://user:pass@host:port/db; rediss:// turns TLS on. The URL fills
	// in the fields below that are left empty.
	Address  string
	Username string // ACL user (Redis 6+); empty means AUTH with the password only
	Password string
	DB       int         // SELECT after connecting when non-zero
	TLS      *tls.Config // for rediss:// or when set (nil with rediss means a default config with the host as ServerName)
}

// Value is one RESP2 reply.
type Value struct {
	Kind  byte   // '+' simple string, '-' error, ':' integer, '$' bulk string, '*' array
	Str   string // '+', '-' and '$'
	Int   int64  // ':'
	Null  bool   // null bulk string ($-1) or null array (*-1)
	Array []Value
}

// Error is an error reply from the server; the connection stays usable.
type Error struct{ Msg string }

func (e *Error) Error() string { return "redis: " + e.Msg }

// Client sends commands to one server. It is safe for concurrent use:
// commands are serialized over a single connection, opened on first use and
// reopened on the next call after a failure.
type Client struct {
	cfg    Config
	tls    *tls.Config // nil: plain TCP
	mu     sync.Mutex
	c      net.Conn
	r      *bufio.Reader
	closed bool
}

// New validates the configuration; it does not connect.
func New(cfg Config) (*Client, error) {
	addr := strings.TrimSpace(cfg.Address)
	if addr == "" {
		return nil, errors.New("redis: no server address")
	}
	useTLS := cfg.TLS != nil
	if strings.Contains(addr, "://") {
		u, err := url.Parse(addr)
		if err != nil {
			// url.Error repeats the URL, password included.
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err
			}
			return nil, fmt.Errorf("redis: invalid address URL: %v", err)
		}
		switch u.Scheme {
		case "redis":
		case "rediss":
			useTLS = true
		default:
			return nil, fmt.Errorf("redis: unsupported URL scheme %q (want redis or rediss)", u.Scheme)
		}
		if u.RawQuery != "" || u.Fragment != "" {
			return nil, errors.New("redis: URL query parameters and fragments are not supported")
		}
		if u.User != nil {
			if cfg.Username == "" {
				cfg.Username = u.User.Username()
			}
			if p, ok := u.User.Password(); ok && cfg.Password == "" {
				cfg.Password = p
			}
		}
		if db := strings.TrimPrefix(u.Path, "/"); db != "" {
			n, err := strconv.Atoi(db)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("redis: invalid database %q in the URL", db)
			}
			if cfg.DB == 0 {
				cfg.DB = n
			}
		}
		port := u.Port()
		if port == "" {
			port = defaultPort
		}
		addr = net.JoinHostPort(u.Hostname(), port)
	} else if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, defaultPort)
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return nil, fmt.Errorf("redis: invalid address %q", addr)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return nil, fmt.Errorf("redis: invalid port in %q", addr)
	}
	if cfg.DB < 0 {
		return nil, fmt.Errorf("redis: invalid database %d", cfg.DB)
	}
	cfg.Address = addr
	cl := &Client{cfg: cfg}
	if useTLS {
		t := cfg.TLS
		if t == nil {
			t = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		t = t.Clone()
		if t.ServerName == "" {
			t.ServerName = host
		}
		cl.tls = t
	}
	return cl, nil
}

// Do sends one command and returns the reply. An error reply is returned as
// an *Error (along with the Value) and keeps the connection; any other
// failure closes it, and the next call reconnects. The command is resent on
// a new connection only when not a byte of it reached the old one.
func (c *Client) Do(ctx context.Context, args ...string) (Value, error) {
	if len(args) == 0 {
		return Value{}, errors.New("redis: empty command")
	}
	cmd := appendCommand(nil, args)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return Value{}, errors.New("redis: client is closed")
	}
	if err := ctx.Err(); err != nil {
		return Value{}, fmt.Errorf("redis: %w", err)
	}
	deadline := time.Now().Add(ioTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	for retried := false; ; retried = true {
		fresh := c.c == nil
		if fresh {
			if err := c.connect(ctx, deadline); err != nil {
				return Value{}, err
			}
		}
		disarm := c.arm(ctx, deadline)
		v, sent, err := c.roundTrip(cmd)
		disarm()
		var re *Error
		if err == nil || errors.As(err, &re) {
			return v, err
		}
		c.close()
		if sent || fresh || retried || ctx.Err() != nil {
			return Value{}, ioError(ctx, "", err)
		}
	}
}

// Close closes the connection; later calls fail.
func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.close()
}

func (c *Client) close() {
	if c.c != nil {
		c.c.Close()
		c.c, c.r = nil, nil
	}
}

// arm applies the deadline to the connection and interrupts it when ctx is
// cancelled; the returned func stops watching ctx.
func (c *Client) arm(ctx context.Context, deadline time.Time) func() {
	conn := c.c
	conn.SetDeadline(deadline)
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		conn.SetDeadline(time.Unix(1, 0))
		close(done)
	})
	return func() {
		if !stop() {
			<-done // the next arm must not be overtaken by this one
		}
	}
}

// connect dials, starts TLS, authenticates and selects the database (caller
// holds mu).
func (c *Client) connect(ctx context.Context, deadline time.Time) error {
	d := net.Dialer{Deadline: deadline}
	conn, err := d.DialContext(ctx, "tcp", c.cfg.Address)
	if err != nil {
		return ioError(ctx, "", err)
	}
	c.c = conn
	disarm := c.arm(ctx, deadline)
	defer disarm()
	if c.tls != nil {
		tc := tls.Client(conn, c.tls)
		if err := tc.Handshake(); err != nil {
			c.close()
			return ioError(ctx, "TLS", err)
		}
		c.c = tc
	}
	c.r = bufio.NewReaderSize(c.c, maxLine)
	if c.cfg.Username != "" {
		err = c.setup(ctx, "AUTH", c.cfg.Username, c.cfg.Password)
	} else if c.cfg.Password != "" {
		err = c.setup(ctx, "AUTH", c.cfg.Password)
	}
	if err == nil && c.cfg.DB != 0 {
		err = c.setup(ctx, "SELECT", strconv.Itoa(c.cfg.DB))
	}
	return err
}

// setup runs one connection setup command and closes the connection when it
// fails.
func (c *Client) setup(ctx context.Context, args ...string) error {
	_, _, err := c.roundTrip(appendCommand(nil, args))
	if err == nil {
		return nil
	}
	c.close()
	var re *Error
	if errors.As(err, &re) {
		return fmt.Errorf("redis: %s refused: %s", args[0], re.Msg)
	}
	return ioError(ctx, args[0], err)
}

// roundTrip writes a command and reads its reply; sent reports whether any
// of it was written.
func (c *Client) roundTrip(cmd []byte) (v Value, sent bool, err error) {
	if n, err := c.c.Write(cmd); err != nil {
		return Value{}, n > 0, err
	}
	if v, err = c.read(0); err != nil {
		return Value{}, true, err
	}
	if v.Kind == '-' {
		return v, true, &Error{Msg: v.Str}
	}
	return v, true, nil
}

// ioError describes a failed exchange, naming the context when it was the
// cause.
func ioError(ctx context.Context, step string, err error) error {
	if step != "" {
		step += ": "
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		err = fmt.Errorf("connection closed by the server (%w)", err)
	}
	cerr := ctx.Err()
	if d, ok := ctx.Deadline(); ok && cerr == nil && errors.Is(err, os.ErrDeadlineExceeded) && !time.Now().Before(d) {
		cerr = context.DeadlineExceeded // the socket deadline fired before ctx's timer
	}
	if cerr != nil {
		return fmt.Errorf("redis: %s%w (%v)", step, cerr, err)
	}
	return fmt.Errorf("redis: %s%w", step, err)
}

// appendCommand encodes a command as a RESP array of bulk strings.
func appendCommand(b []byte, args []string) []byte {
	b = append(b, '*')
	b = strconv.AppendInt(b, int64(len(args)), 10)
	b = append(b, "\r\n"...)
	for _, a := range args {
		b = append(b, '$')
		b = strconv.AppendInt(b, int64(len(a)), 10)
		b = append(b, "\r\n"...)
		b = append(b, a...)
		b = append(b, "\r\n"...)
	}
	return b
}

func protocolError(format string, a ...any) error {
	return fmt.Errorf("protocol error: "+format, a...)
}

// readLine returns one CRLF-terminated line without the CRLF.
func (c *Client) readLine() ([]byte, error) {
	line, err := c.r.ReadSlice('\n')
	if err == bufio.ErrBufferFull {
		return nil, protocolError("reply line longer than %d bytes", maxLine)
	}
	if err != nil {
		return nil, err
	}
	if len(line) < 3 || line[len(line)-2] != '\r' {
		return nil, protocolError("malformed line %.40q", line)
	}
	return line[:len(line)-2], nil
}

// parseLen parses a bulk or array length; -1 means null.
func parseLen(b []byte, max int64) (int64, error) {
	n, err := strconv.ParseInt(string(b), 10, 64)
	if err != nil || n < -1 || n > max {
		return 0, protocolError("invalid length %.40q", b)
	}
	return n, nil
}

// read reads one reply.
func (c *Client) read(depth int) (Value, error) {
	line, err := c.readLine()
	if err != nil {
		return Value{}, err
	}
	v, body := Value{Kind: line[0]}, line[1:]
	switch v.Kind {
	case '+', '-':
		v.Str = string(body)
	case ':':
		if v.Int, err = strconv.ParseInt(string(body), 10, 64); err != nil {
			return Value{}, protocolError("invalid integer %.40q", body)
		}
	case '$':
		n, err := parseLen(body, maxBulk)
		if err != nil {
			return Value{}, err
		}
		if n < 0 {
			v.Null = true
			break
		}
		buf := make([]byte, n+2)
		if _, err := io.ReadFull(c.r, buf); err != nil {
			return Value{}, err
		}
		if buf[n] != '\r' || buf[n+1] != '\n' {
			return Value{}, protocolError("bulk string of %d bytes not followed by CRLF", n)
		}
		v.Str = string(buf[:n])
	case '*':
		if depth >= maxDepth {
			return Value{}, protocolError("arrays nested deeper than %d", maxDepth)
		}
		n, err := parseLen(body, 1<<31-1)
		if err != nil {
			return Value{}, err
		}
		if n < 0 {
			v.Null = true
			break
		}
		v.Array = make([]Value, 0, min(n, 1024))
		for range n {
			e, err := c.read(depth + 1)
			if err != nil {
				return Value{}, err
			}
			v.Array = append(v.Array, e)
		}
	default:
		return Value{}, protocolError("unexpected reply type %q", v.Kind)
	}
	return v, nil
}
