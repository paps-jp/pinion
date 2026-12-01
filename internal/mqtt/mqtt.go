// SPDX-License-Identifier: MIT OR Apache-2.0

// Package mqtt is a minimal MQTT 3.1.1 publisher written from the OASIS MQTT
// Version 3.1.1 specification (standard library only): CONNECT with a clean
// session, user name and password, TLS, PUBLISH at QoS 0 and 1 with PUBACKs
// matched by packet identifier, and PINGREQ keep-alive.
package mqtt

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// Control packet types (section 2.2.1), shifted into the high nibble.
const (
	pktConnect    = 1 << 4
	pktConnack    = 2 << 4
	pktPublish    = 3 << 4
	pktPuback     = 4 << 4
	pktPingreq    = 12 << 4
	pktPingresp   = 13 << 4
	pktDisconnect = 14 << 4
)

const (
	maxRemaining   = 268435455        // largest remaining length (section 2.2.3)
	connectTimeout = 10 * time.Second // CONNECT/CONNACK when ctx has no earlier deadline
)

// Config configures a Publisher.
type Config struct {
	// Broker is "tcp://host:1883", "ssl://host:8883" or "tls://host:8883"
	// (also mqtt:// and mqtts://); a bare "host:port" means tcp.
	Broker    string
	ClientID  string // default "pinion-<random hex>"
	Username  string
	Password  string
	QoS       byte          // 0 or 1
	KeepAlive time.Duration // default 60s; negative disables PINGREQ
	// TLS is used for ssl:// and tls://; nil means a default config with
	// the broker host as ServerName.
	TLS *tls.Config
}

// Publisher publishes messages to one broker. It connects on the first
// Publish and reconnects on the next one after the connection broke. It is
// safe for concurrent use; QoS 1 messages are in flight together.
type Publisher struct {
	cfg       Config
	addr      string
	tls       *tls.Config // nil for plain TCP
	keepAlive uint16      // seconds, as sent in CONNECT

	lock chan struct{} // guards cur; a channel so that waiting honours ctx
	cur  *conn
}

var errClosed = errors.New("mqtt: publisher closed")

// New validates the configuration; it does not connect.
func New(c Config) (*Publisher, error) {
	addr, useTLS, err := parseBroker(c.Broker)
	if err != nil {
		return nil, err
	}
	if c.QoS > 1 {
		return nil, fmt.Errorf("mqtt: QoS %d is not supported; use 0 (at most once) or 1 (at least once)", c.QoS)
	}
	if c.Password != "" && c.Username == "" {
		return nil, errors.New("mqtt: a Password needs a Username (MQTT 3.1.1 sends no password without a user name)")
	}
	if c.ClientID == "" {
		var b [8]byte
		rand.Read(b[:])
		c.ClientID = "pinion-" + hex.EncodeToString(b[:])
	}
	if err := checkString("ClientID", c.ClientID); err != nil {
		return nil, err
	}
	if err := checkString("Username", c.Username); err != nil {
		return nil, err
	}
	if len(c.Password) > 65535 {
		return nil, errors.New("mqtt: Password is longer than 65535 bytes")
	}
	if c.KeepAlive == 0 {
		c.KeepAlive = 60 * time.Second
	}
	p := &Publisher{cfg: c, addr: addr, lock: make(chan struct{}, 1)}
	if c.KeepAlive > 0 {
		secs := (c.KeepAlive + time.Second - 1) / time.Second
		if secs > 65535 {
			return nil, fmt.Errorf("mqtt: KeepAlive %v is longer than the protocol's 65535 seconds", c.KeepAlive)
		}
		p.keepAlive = uint16(secs)
	}
	switch {
	case useTLS:
		tc := &tls.Config{MinVersion: tls.VersionTLS12}
		if c.TLS != nil {
			tc = c.TLS.Clone()
		}
		if tc.ServerName == "" {
			tc.ServerName, _, _ = net.SplitHostPort(addr)
		}
		p.tls = tc
	case c.TLS != nil:
		return nil, fmt.Errorf("mqtt: TLS is configured but broker %q is plain TCP; use ssl://host:8883 or tls://host:8883", c.Broker)
	}
	return p, nil
}

// parseBroker returns host:port and whether to use TLS.
func parseBroker(s string) (string, bool, error) {
	scheme, rest := "tcp", strings.TrimSpace(s)
	if i := strings.Index(rest, "://"); i >= 0 {
		scheme, rest = strings.ToLower(rest[:i]), rest[i+3:]
	}
	useTLS, port := false, "1883"
	switch scheme {
	case "tcp", "mqtt":
	case "ssl", "tls", "mqtts":
		useTLS, port = true, "8883"
	case "ws", "wss":
		return "", false, fmt.Errorf("mqtt: WebSocket brokers (%s://) are not supported; use the broker's TCP listener with tcp:// or ssl://", scheme)
	default:
		return "", false, fmt.Errorf("mqtt: unknown broker scheme %q in %q; use tcp://, ssl:// or tls://", scheme, s)
	}
	rest = strings.TrimSuffix(rest, "/")
	if rest == "" || strings.ContainsAny(rest, "/?#@ ") {
		return "", false, fmt.Errorf("mqtt: broker %q is not host:port; use for example tcp://broker:1883", s)
	}
	host, p, err := net.SplitHostPort(rest)
	if err != nil {
		host, p = strings.TrimSuffix(strings.TrimPrefix(rest, "["), "]"), port
	}
	if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 || host == "" {
		return "", false, fmt.Errorf("mqtt: broker %q is not host:port; use for example tcp://broker:1883", s)
	}
	return net.JoinHostPort(host, p), useTLS, nil
}

// checkString enforces the rules for UTF-8 encoded strings (section 1.5.3).
func checkString(field, s string) error {
	if len(s) > 65535 || !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return fmt.Errorf("mqtt: %s must be valid UTF-8 without NUL and at most 65535 bytes", field)
	}
	return nil
}

// checkTopic enforces the rules for topic names in PUBLISH (section 4.7).
func checkTopic(t string) error {
	if t == "" {
		return errors.New("mqtt: empty topic")
	}
	if err := checkString("the topic", t); err != nil {
		return err
	}
	if strings.ContainsAny(t, "+#") {
		return fmt.Errorf("mqtt: topic %q contains a wildcard (+ or #); PUBLISH needs a literal topic name", t)
	}
	return nil
}

// ---------------------------------------------------------------- encoding

// appendLength appends the variable length "remaining length" (section 2.2.3).
func appendLength(b []byte, n int) []byte {
	for {
		d := byte(n % 128)
		n /= 128
		if n > 0 {
			d |= 0x80
		}
		b = append(b, d)
		if n == 0 {
			return b
		}
	}
}

func appendString(b []byte, s string) []byte {
	b = binary.BigEndian.AppendUint16(b, uint16(len(s)))
	return append(b, s...)
}

func (p *Publisher) connectPacket() []byte {
	v := appendString(nil, "MQTT")
	flags := byte(0x02) // clean session
	if p.cfg.Username != "" {
		flags |= 0x80
	}
	if p.cfg.Password != "" {
		flags |= 0x40
	}
	v = append(v, 4, flags) // protocol level 4 is 3.1.1
	v = binary.BigEndian.AppendUint16(v, p.keepAlive)
	v = appendString(v, p.cfg.ClientID)
	if p.cfg.Username != "" {
		v = appendString(v, p.cfg.Username)
	}
	if p.cfg.Password != "" {
		v = appendString(v, p.cfg.Password)
	}
	return append(appendLength([]byte{pktConnect}, len(v)), v...)
}

// readPacket reads one control packet whose body is at most max bytes.
func readPacket(r *bufio.Reader, max int) (byte, []byte, error) {
	hdr, err := r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	n := 0
	for i, mul := 0, 1; ; i, mul = i+1, mul*128 {
		b, err := r.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		n += int(b&0x7f) * mul
		if b&0x80 == 0 {
			break
		}
		if i == 3 {
			return 0, nil, errors.New("malformed remaining length")
		}
	}
	if n > max {
		return 0, nil, fmt.Errorf("unexpected %d byte packet (type %d)", n, hdr>>4)
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return 0, nil, err
	}
	return hdr, body, nil
}

// ---------------------------------------------------------------- connection

type conn struct {
	nc        net.Conn
	addr      string
	wmu       sync.Mutex   // serializes writes
	lastWrite atomic.Int64 // unix nanoseconds
	pingAt    atomic.Int64 // unix nanoseconds of the unanswered PINGREQ, 0 if none

	mu      sync.Mutex
	pending map[uint16]chan struct{} // QoS 1 packet IDs waiting for PUBACK
	nextID  uint16
	err     error // why the connection ended
	done    chan struct{}
}

// connError reports a connection that broke; Publish retries once on a new one.
type connError struct {
	addr string
	err  error
}

func (e *connError) Error() string {
	return fmt.Sprintf("mqtt: connection to %s lost: %v; the broker closed it or the network failed (check the broker log, e.g. for message size limits or a duplicate ClientID)", e.addr, e.err)
}

func (e *connError) Unwrap() error { return e.err }

// interrupt makes blocked I/O fail when ctx ends, through set (a deadline
// setter). The returned function undoes it and waits for a running callback.
func interrupt(ctx context.Context, set func(time.Time) error) func() {
	fired := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { set(time.Unix(1, 0)); close(fired) })
	return func() {
		if !stop() {
			<-fired
		}
	}
}

// cause prefers the context's error when the context ended the I/O.
func cause(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if d, ok := ctx.Deadline(); ok && errors.Is(err, os.ErrDeadlineExceeded) && !time.Now().Before(d) {
		return context.DeadlineExceeded
	}
	return err
}

// dial connects, sends CONNECT and checks the CONNACK.
func (p *Publisher) dial(ctx context.Context) (*conn, error) {
	deadline := time.Now().Add(connectTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	d := net.Dialer{Deadline: deadline}
	nc, err := d.DialContext(ctx, "tcp", p.addr)
	if err != nil {
		return nil, fmt.Errorf("mqtt: cannot reach broker %s: %w; check Broker and that the broker is running", p.addr, cause(ctx, err))
	}
	nc.SetDeadline(deadline)
	release := interrupt(ctx, nc.SetDeadline)
	fail := func(format string, err error) (*conn, error) {
		release()
		nc.Close()
		return nil, fmt.Errorf(format, p.addr, cause(ctx, err))
	}
	if p.tls != nil {
		tc := tls.Client(nc, p.tls)
		if err := tc.HandshakeContext(ctx); err != nil {
			return fail("mqtt: TLS handshake with %s failed: %w; check the certificate (TLS.RootCAs), the server name and that the port speaks TLS", err)
		}
		nc = tc
	}
	if _, err := nc.Write(p.connectPacket()); err != nil {
		return fail("mqtt: sending CONNECT to %s: %w", err)
	}
	r := bufio.NewReader(nc)
	hdr, body, err := readPacket(r, 16)
	if err != nil {
		return fail("mqtt: no CONNACK from %s: %w; check that the port is an MQTT listener (TLS listeners need ssl://) and the broker log", err)
	}
	if hdr != pktConnack || len(body) != 2 {
		return fail("mqtt: %s did not answer CONNECT with a CONNACK (%w); check that the port is an MQTT 3.1.1 listener", fmt.Errorf("packet type %d", hdr>>4))
	}
	if body[1] != 0 {
		release()
		nc.Close()
		return nil, connackError(p.addr, body[1], p.cfg)
	}
	release()
	nc.SetDeadline(time.Time{})
	c := &conn{nc: nc, addr: p.addr, pending: map[uint16]chan struct{}{}, done: make(chan struct{})}
	c.lastWrite.Store(time.Now().UnixNano())
	go c.readLoop(r)
	if p.cfg.KeepAlive > 0 {
		go c.keepAlive(p.cfg.KeepAlive)
	}
	return c, nil
}

// connackError explains a CONNACK return code (section 3.2.2.3).
func connackError(addr string, code byte, c Config) error {
	var why string
	switch code {
	case 1:
		why = "unacceptable protocol version: the broker does not accept MQTT 3.1.1"
	case 2:
		why = fmt.Sprintf("identifier rejected: the broker refused client ID %q; set ClientID to 1-23 letters and digits", c.ClientID)
	case 3:
		why = "server unavailable: the MQTT service is down; retry later and check the broker log"
	case 4:
		why = "bad user name or password: check Username and Password"
	case 5:
		why = "not authorized: check the broker's access control for this client (allow_anonymous when no Username is set)"
	default:
		why = fmt.Sprintf("return code %d", code)
	}
	return fmt.Errorf("mqtt: broker %s refused the connection: %s", addr, why)
}

func (c *conn) fail(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err == nil {
		c.err = err
		close(c.done)
		c.nc.Close()
	}
}

func (c *conn) dead() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (c *conn) lostError() error {
	c.mu.Lock()
	err := c.err
	c.mu.Unlock()
	if err == errClosed {
		return err
	}
	return &connError{c.addr, err}
}

func (c *conn) readLoop(r *bufio.Reader) {
	for {
		hdr, body, err := readPacket(r, 64<<10)
		if err != nil {
			c.fail(fmt.Errorf("read: %w", err))
			return
		}
		switch hdr & 0xf0 {
		case pktPuback:
			if len(body) != 2 {
				c.fail(errors.New("malformed PUBACK"))
				return
			}
			c.ack(binary.BigEndian.Uint16(body))
		case pktPingresp:
			c.pingAt.Store(0)
		}
		// Nothing else is expected: a publisher subscribes to nothing.
	}
}

// keepAlive sends PINGREQ when nothing was written for half the interval,
// so the broker never waits longer than the interval, and drops the
// connection when a PINGRESP does not come back within it (section 3.1.2.10).
func (c *conn) keepAlive(every time.Duration) {
	t := time.NewTicker(every / 2)
	defer t.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-t.C:
		}
		if at := c.pingAt.Load(); at != 0 {
			if time.Since(time.Unix(0, at)) > every {
				c.fail(fmt.Errorf("no PINGRESP within %v", every))
				return
			}
			continue
		}
		if time.Since(time.Unix(0, c.lastWrite.Load())) >= every/2 {
			c.pingAt.Store(time.Now().UnixNano())
			ctx, cancel := context.WithTimeout(context.Background(), every)
			c.write(ctx, []byte{pktPingreq, 0})
			cancel()
		}
	}
}

// write sends one packet. A failed write leaves a partial packet on the
// stream, so it ends the connection.
func (c *conn) write(ctx context.Context, bufs ...[]byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.dead() {
		return c.lostError()
	}
	dl, _ := ctx.Deadline()
	c.nc.SetWriteDeadline(dl)
	release := interrupt(ctx, c.nc.SetWriteDeadline)
	b := net.Buffers(bufs)
	_, err := b.WriteTo(c.nc)
	release()
	if err != nil {
		c.fail(fmt.Errorf("write: %w", err))
		if ce := cause(ctx, err); ce != err {
			return fmt.Errorf("mqtt: sending to %s: %w", c.addr, ce)
		}
		return c.lostError()
	}
	c.lastWrite.Store(time.Now().UnixNano())
	return nil
}

func (c *conn) register() (uint16, chan struct{}, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		if c.err == errClosed {
			return 0, nil, errClosed
		}
		return 0, nil, &connError{c.addr, c.err}
	}
	if len(c.pending) >= 65535 {
		return 0, nil, errors.New("mqtt: 65535 messages are waiting for PUBACK; the broker is not acknowledging")
	}
	for {
		c.nextID++
		if c.nextID != 0 && c.pending[c.nextID] == nil {
			break
		}
	}
	ch := make(chan struct{}, 1)
	c.pending[c.nextID] = ch
	return c.nextID, ch, nil
}

func (c *conn) forget(id uint16) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *conn) ack(id uint16) {
	c.mu.Lock()
	ch := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if ch != nil {
		ch <- struct{}{}
	}
}

// publish sends a PUBLISH whose header has room for the packet ID at idOff
// and, for QoS 1, waits for its PUBACK.
func (c *conn) publish(ctx context.Context, hdr, payload []byte, idOff int, qos byte) error {
	if qos == 0 {
		return c.write(ctx, hdr, payload)
	}
	id, ch, err := c.register()
	if err != nil {
		return err
	}
	binary.BigEndian.PutUint16(hdr[idOff:], id)
	if err := c.write(ctx, hdr, payload); err != nil {
		c.forget(id)
		return err
	}
	select {
	case <-ch:
		return nil
	case <-c.done:
		select {
		case <-ch:
			return nil
		default:
		}
		return c.lostError()
	case <-ctx.Done():
		c.forget(id)
		return fmt.Errorf("mqtt: no PUBACK from %s for packet %d: %w; check that the broker is healthy and not overloaded", c.addr, id, ctx.Err())
	}
}

// ---------------------------------------------------------------- publisher

// connection returns the current connection, dialling a new one if needed.
func (p *Publisher) connection(ctx context.Context) (*conn, error) {
	select {
	case p.lock <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("mqtt: waiting to connect to %s: %w", p.addr, ctx.Err())
	}
	defer func() { <-p.lock }()
	if p.cur != nil && !p.cur.dead() {
		return p.cur, nil
	}
	c, err := p.dial(ctx)
	if err != nil {
		return nil, err
	}
	p.cur = c
	return c, nil
}

// Publish sends payload to topic. With QoS 1 it returns once the broker
// acknowledged the message; when the connection breaks first, it publishes
// once more on a fresh connection (so a message may arrive twice).
func (p *Publisher) Publish(ctx context.Context, topic string, payload []byte) error {
	if err := checkTopic(topic); err != nil {
		return err
	}
	qos := p.cfg.QoS
	n := 2 + len(topic) + len(payload)
	if qos == 1 {
		n += 2
	}
	if n > maxRemaining {
		return fmt.Errorf("mqtt: %d byte payload is too large; MQTT packets are limited to 256 MiB and brokers often allow less", len(payload))
	}
	hdr := make([]byte, 0, 9+len(topic))
	hdr = append(hdr, pktPublish|qos<<1)
	hdr = appendLength(hdr, n)
	hdr = appendString(hdr, topic)
	idOff := len(hdr)
	if qos == 1 {
		hdr = append(hdr, 0, 0)
	}
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("mqtt: publish to %s: %w", p.addr, err)
		}
		c, err := p.connection(ctx)
		if err != nil {
			return err
		}
		err = c.publish(ctx, hdr, payload, idOff, qos)
		var lost *connError
		if err == nil || attempt > 0 || !errors.As(err, &lost) {
			return err
		}
	}
}

// Close sends DISCONNECT and closes the connection. A later Publish
// connects again.
func (p *Publisher) Close() {
	p.lock <- struct{}{}
	defer func() { <-p.lock }()
	if c := p.cur; c != nil {
		p.cur = nil
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		c.write(ctx, []byte{pktDisconnect, 0})
		cancel()
		c.fail(errClosed)
	}
}
