// SPDX-License-Identifier: MIT OR Apache-2.0

// Package pgwire is a minimal PostgreSQL client written from the public
// frontend/backend protocol documentation (protocol version 3, standard
// library only). It authenticates with trust, cleartext, MD5 or
// SCRAM-SHA-256, negotiates TLS with an SSLRequest, and runs statements with
// the extended query protocol (Parse/Bind/Execute/Sync) and text parameters,
// so values are never spliced into SQL. It does not return rows: it exists
// so that bucket notifications can write events into a table.
package pgwire

import (
	"bufio"
	"bytes"
	"context"
	"crypto/md5"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	protocolVersion = 3 << 16
	sslRequestCode  = 80877103
	maxMessage      = 16 << 20 // largest backend message we buffer
	oidBytea        = 17
)

// ErrBroken reports that the connection is unusable (I/O error, timeout,
// protocol error or a FATAL server error); close it and connect again.
var ErrBroken = errors.New("postgres: connection is broken, reconnect")

// Error is an ErrorResponse from the server.
type Error struct {
	Severity string // ERROR, FATAL, PANIC
	Code     string // SQLSTATE, e.g. 42P01
	Message  string
	Detail   string
	Hint     string
}

func (e *Error) Error() string {
	return fmt.Sprintf("postgres: %s %s: %s", e.Severity, e.Code, e.Message)
}

func (e *Error) fatal() bool { return e.Severity == "FATAL" || e.Severity == "PANIC" }

// Conn is one server connection. It is safe for concurrent use; statements
// run one at a time.
type Conn struct {
	nc     net.Conn
	r      *bufio.Reader
	rbuf   []byte
	mu     sync.Mutex
	broken error
}

// Connect opens a connection, negotiates TLS according to c.SSLMode and
// authenticates. The context bounds the whole handshake.
func Connect(ctx context.Context, c Config) (*Conn, error) {
	c.defaults()
	if err := c.check(); err != nil {
		return nil, err
	}
	addr := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	var d net.Dialer
	nc, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("postgres: connect to %s: %w", addr, err)
	}
	cn := &Conn{nc: nc}
	stop := cn.watch(ctx)
	err = cn.handshake(ctx, c)
	stop()
	if err != nil {
		nc.Close()
		if cn.nc != nc {
			cn.nc.Close()
		}
		err = ctxErr(ctx, err)
		var pe *Error
		if errors.As(err, &pe) {
			return nil, err
		}
		return nil, fmt.Errorf("postgres: connect to %s: %w", addr, err)
	}
	return cn, nil
}

// watch applies the context deadline to the socket and interrupts blocked
// I/O when the context is cancelled. The returned function undoes it.
func (c *Conn) watch(ctx context.Context) func() {
	dl, _ := ctx.Deadline()
	c.nc.SetDeadline(dl)
	nc := c.nc
	fired := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		nc.SetDeadline(time.Unix(1, 0))
		close(fired)
	})
	return func() {
		if !stop() {
			<-fired
		}
	}
}

func (c *Conn) handshake(ctx context.Context, cfg Config) error {
	if cfg.SSLMode != "disable" {
		if err := c.startTLS(ctx, cfg); err != nil {
			return err
		}
	}
	c.r = bufio.NewReader(c.nc)
	var w wbuf
	w.begin(0)
	w.i32(protocolVersion)
	for _, kv := range [][2]string{{"user", cfg.User}, {"database", cfg.Database},
		{"client_encoding", "UTF8"}, {"application_name", "pinion"}} {
		w.str(kv[0])
		w.str(kv[1])
	}
	w.b = append(w.b, 0)
	w.end()
	if _, err := c.nc.Write(w.b); err != nil {
		return err
	}
	return c.authenticate(cfg)
}

// startTLS sends an SSLRequest and upgrades the socket when the server
// answers 'S'. Only prefer accepts a plain-text answer ('N').
func (c *Conn) startTLS(ctx context.Context, cfg Config) error {
	var w wbuf
	w.begin(0)
	w.i32(sslRequestCode)
	w.end()
	if _, err := c.nc.Write(w.b); err != nil {
		return err
	}
	// Read exactly one byte, unbuffered: anything after it must come
	// through TLS.
	var ans [1]byte
	if _, err := io.ReadFull(c.nc, ans[:]); err != nil {
		return err
	}
	switch ans[0] {
	case 'S':
	case 'N':
		if cfg.SSLMode == "prefer" {
			return nil
		}
		return fmt.Errorf("server does not support TLS (sslmode=%s)", cfg.SSLMode)
	default:
		return fmt.Errorf("unexpected answer %q to SSLRequest", ans[0])
	}
	tc := tlsConfig(cfg)
	conn := tls.Client(c.nc, tc)
	if err := conn.HandshakeContext(ctx); err != nil {
		return fmt.Errorf("TLS handshake (sslmode=%s): %w", cfg.SSLMode, err)
	}
	c.nc = conn
	return nil
}

func tlsConfig(cfg Config) *tls.Config {
	var tc *tls.Config
	if cfg.TLS != nil {
		tc = cfg.TLS.Clone()
	} else {
		tc = &tls.Config{}
	}
	if tc.ServerName == "" {
		tc.ServerName = cfg.Host
	}
	switch cfg.SSLMode {
	case "prefer", "require":
		// Encryption only, as in libpq.
		tc.InsecureSkipVerify = true
	case "verify-ca":
		// Verify the chain but not the host name.
		tc.InsecureSkipVerify = true
		roots, next := tc.RootCAs, tc.VerifyConnection
		tc.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("server sent no certificate")
			}
			inter := x509.NewCertPool()
			for _, c := range cs.PeerCertificates[1:] {
				inter.AddCert(c)
			}
			if _, err := cs.PeerCertificates[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter}); err != nil {
				return err
			}
			if next != nil {
				return next(cs)
			}
			return nil
		}
	}
	return tc
}

// authenticate answers the server's authentication requests and reads up
// to the first ReadyForQuery.
func (c *Conn) authenticate(cfg Config) error {
	var sc *scramClient
	needPassword := func(method string) error {
		if cfg.Password == "" {
			return fmt.Errorf("server requested %s authentication but no password is configured", method)
		}
		return nil
	}
	for {
		t, body, err := c.read()
		if err != nil {
			return err
		}
		d := rbuf{b: body}
		switch t {
		case 'R':
			code := d.i32()
			var w wbuf
			switch code {
			case 0: // AuthenticationOk
				if sc != nil && !sc.verified {
					return errors.New("server skipped the SCRAM verification step")
				}
				continue
			case 3: // cleartext
				if err := needPassword("password"); err != nil {
					return err
				}
				w.begin('p')
				w.str(cfg.Password)
			case 5: // MD5
				if err := needPassword("md5"); err != nil {
					return err
				}
				salt := d.take(4)
				if d.err != nil {
					return errors.New("malformed MD5 authentication request")
				}
				w.begin('p')
				w.str(md5Password(cfg.User, cfg.Password, salt))
			case 10: // SASL
				var mechs []string
				for m := d.cstr(); m != ""; m = d.cstr() {
					mechs = append(mechs, m)
				}
				ok := false
				for _, m := range mechs {
					ok = ok || m == "SCRAM-SHA-256"
				}
				if !ok {
					return fmt.Errorf("server offers SASL mechanisms %v; only SCRAM-SHA-256 without channel binding is supported", mechs)
				}
				if err := needPassword("SCRAM-SHA-256"); err != nil {
					return err
				}
				sc = newSCRAM("", cfg.Password)
				first := sc.clientFirst()
				w.begin('p')
				w.str("SCRAM-SHA-256")
				w.i32(int32(len(first)))
				w.b = append(w.b, first...)
			case 11: // SASLContinue
				if sc == nil {
					return errors.New("unexpected SASLContinue")
				}
				final, err := sc.clientFinal(d.b)
				if err != nil {
					return err
				}
				w.begin('p')
				w.b = append(w.b, final...)
			case 12: // SASLFinal
				if sc == nil {
					return errors.New("unexpected SASLFinal")
				}
				if err := sc.verify(d.b); err != nil {
					return err
				}
				continue
			default:
				return fmt.Errorf("unsupported authentication method (request code %d); use trust, password, md5 or scram-sha-256", code)
			}
			w.end()
			if _, err := c.nc.Write(w.b); err != nil {
				return err
			}
		case 'E':
			return parseError(body)
		case 'Z':
			return nil
		case 'S', 'K', 'N', 'v':
			// ParameterStatus, BackendKeyData, NoticeResponse,
			// NegotiateProtocolVersion: nothing to do.
		default:
			return fmt.Errorf("unexpected message %q during startup", t)
		}
	}
}

func md5Password(user, pass string, salt []byte) string {
	h := md5.Sum([]byte(pass + user))
	inner := hex.EncodeToString(h[:])
	h = md5.Sum(append([]byte(inner), salt...))
	return "md5" + hex.EncodeToString(h[:])
}

// Exec runs one SQL statement with $1, $2, ... parameters and returns the
// number of rows the command tag reports. Supported argument types: string,
// []byte (sent as bytea), nil, int, int32, int64, bool and time.Time (sent
// in UTC). Rows a statement returns are discarded.
//
// An *Error from the server leaves the connection usable. Errors that wrap
// ErrBroken mean the connection must be replaced.
func (c *Conn) Exec(ctx context.Context, sql string, args ...any) (rowsAffected int64, err error) {
	if len(args) > 65535 {
		return 0, fmt.Errorf("postgres: %d parameters exceed the protocol limit of 65535", len(args))
	}
	var w wbuf
	w.begin('P')
	w.str("")
	w.str(sql)
	w.u16(len(args))
	for _, a := range args {
		if _, ok := a.([]byte); ok {
			w.i32(oidBytea)
		} else {
			w.i32(0) // let the server infer the type
		}
	}
	w.end()
	w.begin('B')
	w.str("")
	w.str("")
	w.i16(0) // all parameters in text format
	w.u16(len(args))
	for i, a := range args {
		v, null, err := encodeArg(a)
		if err != nil {
			return 0, fmt.Errorf("postgres: parameter $%d: %w", i+1, err)
		}
		if null {
			w.i32(-1)
			continue
		}
		w.i32(int32(len(v)))
		w.b = append(w.b, v...)
	}
	w.i16(0) // results in text format
	w.end()
	w.begin('E')
	w.str("")
	w.i32(0)
	w.end()
	w.begin('S')
	w.end()

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.broken != nil {
		return 0, c.broken
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	stop := c.watch(ctx)
	defer stop()
	if _, err := c.nc.Write(w.b); err != nil {
		return 0, c.fail(ctx, err)
	}
	var pgErr *Error
	for {
		t, body, err := c.read()
		if err != nil {
			return 0, c.fail(ctx, err)
		}
		switch t {
		case 'C':
			rowsAffected = commandRows(body)
		case 'E':
			pgErr = parseError(body)
			if pgErr.fatal() {
				return 0, c.fail(ctx, pgErr)
			}
		case 'Z':
			if pgErr != nil {
				return 0, pgErr
			}
			return rowsAffected, nil
		case '1', '2', 'n', 't', 'T', 'D', 'I', 's', 'N', 'S', 'A', 'H', 'd', 'c':
			// ParseComplete, BindComplete, NoData, descriptions, rows,
			// EmptyQuery, PortalSuspended, notices, parameter changes,
			// notifications and COPY TO STDOUT data are ignored.
		case 'G', 'W':
			return 0, c.fail(ctx, errors.New("COPY FROM STDIN is not supported"))
		default:
			return 0, c.fail(ctx, fmt.Errorf("unexpected message %q", t))
		}
	}
}

// fail marks the connection broken and closes it.
func (c *Conn) fail(ctx context.Context, err error) error {
	err = ctxErr(ctx, err)
	c.broken = fmt.Errorf("%w: %w", ErrBroken, err)
	c.nc.Close()
	return c.broken
}

// ctxErr reports a socket timeout caused by the context deadline as the
// context's error, so callers can use errors.Is(err, context.DeadlineExceeded).
func ctxErr(ctx context.Context, err error) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		if dl, ok := ctx.Deadline(); ok && !time.Now().Before(dl) {
			return context.DeadlineExceeded
		}
	}
	return err
}

// Close sends Terminate (unless a statement is running) and closes the
// socket.
func (c *Conn) Close() error {
	if c.mu.TryLock() {
		if c.broken == nil {
			c.nc.SetDeadline(time.Now().Add(time.Second))
			c.nc.Write([]byte{'X', 0, 0, 0, 4})
			c.broken = fmt.Errorf("%w: %w", ErrBroken, net.ErrClosed)
		}
		c.mu.Unlock()
	}
	err := c.nc.Close()
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

func encodeArg(a any) (v []byte, null bool, err error) {
	switch x := a.(type) {
	case nil:
		return nil, true, nil
	case string:
		return []byte(x), false, nil
	case []byte:
		if x == nil {
			return nil, true, nil
		}
		v = append([]byte(`\x`), make([]byte, hex.EncodedLen(len(x)))...)
		hex.Encode(v[2:], x)
		return v, false, nil
	case int:
		return strconv.AppendInt(nil, int64(x), 10), false, nil
	case int32:
		return strconv.AppendInt(nil, int64(x), 10), false, nil
	case int64:
		return strconv.AppendInt(nil, x, 10), false, nil
	case bool:
		if x {
			return []byte("true"), false, nil
		}
		return []byte("false"), false, nil
	case time.Time:
		return x.UTC().AppendFormat(nil, "2006-01-02 15:04:05.999999-07:00"), false, nil
	}
	return nil, false, fmt.Errorf("unsupported type %T (use string, []byte, nil, int64, bool or time.Time)", a)
}

// commandRows extracts the row count from a CommandComplete tag such as
// "INSERT 0 3", "UPDATE 2" or "DELETE 0".
func commandRows(body []byte) int64 {
	d := rbuf{b: body}
	tag := d.cstr()
	i := strings.LastIndexByte(tag, ' ')
	if i < 0 {
		return 0
	}
	n, err := strconv.ParseInt(tag[i+1:], 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func parseError(body []byte) *Error {
	e := &Error{}
	d := rbuf{b: body}
	var sev string
	for {
		f := d.byte()
		if f == 0 || d.err != nil {
			break
		}
		v := d.cstr()
		switch f {
		case 'S':
			sev = v
		case 'V': // non-localized severity (9.6+)
			e.Severity = v
		case 'C':
			e.Code = v
		case 'M':
			e.Message = v
		case 'D':
			e.Detail = v
		case 'H':
			e.Hint = v
		}
	}
	if e.Severity == "" {
		e.Severity = sev
	}
	return e
}

// ---------------------------------------------------------------- messages

// read returns the next backend message. DataRow bodies are skipped.
func (c *Conn) read() (byte, []byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(c.r, h[:]); err != nil {
		return 0, nil, err
	}
	n := int(binary.BigEndian.Uint32(h[1:])) - 4
	if n < 0 {
		return 0, nil, fmt.Errorf("invalid message length for %q", h[0])
	}
	if h[0] == 'D' || h[0] == 'd' {
		_, err := c.r.Discard(n)
		return h[0], nil, err
	}
	if n > maxMessage {
		return 0, nil, fmt.Errorf("message %q of %d bytes is too large", h[0], n)
	}
	if cap(c.rbuf) < n {
		c.rbuf = make([]byte, n)
	}
	b := c.rbuf[:n]
	if _, err := io.ReadFull(c.r, b); err != nil {
		return 0, nil, err
	}
	return h[0], b, nil
}

// wbuf builds frontend messages: a type byte (none for startup messages)
// and a length that includes itself.
type wbuf struct {
	b   []byte
	pos int
}

func (w *wbuf) begin(t byte) {
	if t != 0 {
		w.b = append(w.b, t)
	}
	w.pos = len(w.b)
	w.b = append(w.b, 0, 0, 0, 0)
}
func (w *wbuf) end()        { binary.BigEndian.PutUint32(w.b[w.pos:], uint32(len(w.b)-w.pos)) }
func (w *wbuf) i16(v int16) { w.b = binary.BigEndian.AppendUint16(w.b, uint16(v)) }
func (w *wbuf) u16(v int)   { w.b = binary.BigEndian.AppendUint16(w.b, uint16(v)) }
func (w *wbuf) i32(v int32) { w.b = binary.BigEndian.AppendUint32(w.b, uint32(v)) }
func (w *wbuf) str(s string) {
	w.b = append(w.b, s...)
	w.b = append(w.b, 0)
}

type rbuf struct {
	b   []byte
	err error
}

func (d *rbuf) take(n int) []byte {
	if d.err != nil || len(d.b) < n {
		d.err = io.ErrUnexpectedEOF
		return nil
	}
	v := d.b[:n]
	d.b = d.b[n:]
	return v
}
func (d *rbuf) byte() byte {
	if b := d.take(1); b != nil {
		return b[0]
	}
	return 0
}
func (d *rbuf) i32() int32 {
	if b := d.take(4); b != nil {
		return int32(binary.BigEndian.Uint32(b))
	}
	return 0
}
func (d *rbuf) cstr() string {
	i := bytes.IndexByte(d.b, 0)
	if d.err != nil || i < 0 {
		d.err = io.ErrUnexpectedEOF
		return ""
	}
	s := string(d.b[:i])
	d.b = d.b[i+1:]
	return s
}
