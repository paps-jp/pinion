// SPDX-License-Identifier: MIT OR Apache-2.0

// Package amqp is a minimal AMQP 0-9-1 publisher (RabbitMQ) written from the
// AMQP 0-9-1 specification and RabbitMQ's protocol documentation (standard
// library only): PLAIN authentication, TLS (amqps), heartbeats,
// exchange.declare, basic.publish split to frame_max, mandatory returns and
// publisher confirms. One channel per connection; Publish sends one message
// at a time and waits until the broker has handled it.
package amqp

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Config configures a Publisher.
type Config struct {
	// URL is amqp://user:pass@host:5672/vhost or amqps://... The port
	// defaults to 5672 (5671 for amqps), the user and password to
	// guest/guest, and the vhost to "/" when the path is empty. User,
	// password and vhost are percent-decoded, so the vhost "/" can also be
	// written %2f.
	URL string
	// TLS configures amqps (nil: a default config with the URL host as
	// ServerName).
	TLS *tls.Config
	// Exchange receives the messages ("" is the default exchange, which
	// routes to the queue named by the routing key).
	Exchange string
	// ExchangeType (direct, fanout, topic, headers or an x- plugin type)
	// declares the exchange on connect with the flags below; empty means
	// the exchange must already exist.
	ExchangeType string
	Durable      bool
	AutoDeleted  bool
	Internal     bool
	NoWait       bool
	// Mandatory asks the broker to return unroutable messages; Publish then
	// fails with a basic.return *Error (312 NO_ROUTE).
	Mandatory bool
	// DeliveryMode is 1 (transient) or 2 (persistent, the default).
	DeliveryMode uint8
	// PublisherConfirms puts the channel in confirm mode: Publish waits for
	// basic.ack and fails with ErrNacked on basic.nack.
	PublisherConfirms bool
}

// Error is a connection.close or channel.close from the broker, or a
// message the broker returned (basic.return).
type Error struct {
	Op   string // "connection.close", "channel.close" or "basic.return"
	Code uint16 // reply code: 403 ACCESS_REFUSED, 404 NOT_FOUND, 312 NO_ROUTE, ...
	Text string // reply text, e.g. "NOT_FOUND - no exchange 'x' in vhost '/'"
	// ClassID and MethodID name the method that caused a close (0 if none).
	ClassID, MethodID uint16
	// Exchange and RoutingKey of a returned message.
	Exchange, RoutingKey string
}

func (e *Error) Error() string {
	if e.Op == "basic.return" {
		return fmt.Sprintf("amqp: the broker returned the message (exchange %q, routing key %q): %d %s",
			e.Exchange, e.RoutingKey, e.Code, e.Text)
	}
	what := "connection"
	if e.Op == "channel.close" {
		what = "channel"
	}
	s := fmt.Sprintf("amqp: the broker closed the %s: %d %s", what, e.Code, e.Text)
	if e.ClassID != 0 {
		s += " (in reply to " + methodName(uint32(e.ClassID)<<16|uint32(e.MethodID)) + ")"
	}
	return s
}

// ErrNacked is returned when the broker refuses a message in confirm mode.
var ErrNacked = errors.New("amqp: the broker refused the message (basic.nack)")

var errClosed = errors.New("amqp: connection closed")

// Frame types and limits.
const (
	frameMethod    = 1
	frameHeader    = 2
	frameBody      = 3
	frameHeartbeat = 8
	frameEnd       = 0xCE

	minFrameMax     = 4096   // frame-min-size in the specification
	defaultFrameMax = 131072 // what we ask for when the broker allows more
	defaultTimeout  = 30 * time.Second
	closeWait       = time.Second
)

// Methods as class<<16 | method.
const (
	connStart       = 10<<16 | 10
	connStartOK     = 10<<16 | 11
	connSecure      = 10<<16 | 20
	connTune        = 10<<16 | 30
	connTuneOK      = 10<<16 | 31
	connOpen        = 10<<16 | 40
	connOpenOK      = 10<<16 | 41
	connClose       = 10<<16 | 50
	connCloseOK     = 10<<16 | 51
	connBlocked     = 10<<16 | 60
	connUnblocked   = 10<<16 | 61
	chanOpen        = 20<<16 | 10
	chanOpenOK      = 20<<16 | 11
	chanFlow        = 20<<16 | 20
	chanFlowOK      = 20<<16 | 21
	chanClose       = 20<<16 | 40
	chanCloseOK     = 20<<16 | 41
	exDeclare       = 40<<16 | 10
	exDeclareOK     = 40<<16 | 11
	basicQos        = 60<<16 | 10
	basicQosOK      = 60<<16 | 11
	basicPublish    = 60<<16 | 40
	basicReturn     = 60<<16 | 50
	basicAck        = 60<<16 | 80
	basicNack       = 60<<16 | 120
	confirmSelect   = 85<<16 | 10
	confirmSelectOK = 85<<16 | 11
)

var methodNames = map[uint32]string{
	connStart: "connection.start", connStartOK: "connection.start-ok", connSecure: "connection.secure",
	connTune: "connection.tune", connTuneOK: "connection.tune-ok", connOpen: "connection.open",
	connOpenOK: "connection.open-ok", connClose: "connection.close", connCloseOK: "connection.close-ok",
	chanOpen: "channel.open", chanOpenOK: "channel.open-ok", chanClose: "channel.close",
	exDeclare: "exchange.declare", exDeclareOK: "exchange.declare-ok", basicQos: "basic.qos",
	basicPublish: "basic.publish", confirmSelect: "confirm.select", confirmSelectOK: "confirm.select-ok",
}

func methodName(id uint32) string {
	if n, ok := methodNames[id]; ok {
		return n
	}
	return fmt.Sprintf("method %d.%d", id>>16, id&0xffff)
}

// ---------------------------------------------------------------- encoding

type enc []byte

func (e *enc) u8(v uint8)   { *e = append(*e, v) }
func (e *enc) u16(v uint16) { *e = binary.BigEndian.AppendUint16(*e, v) }
func (e *enc) u32(v uint32) { *e = binary.BigEndian.AppendUint32(*e, v) }
func (e *enc) u64(v uint64) { *e = binary.BigEndian.AppendUint64(*e, v) }

// shortstr writes a short string; callers keep it within 255 bytes.
func (e *enc) shortstr(s string) {
	e.u8(uint8(len(s)))
	*e = append(*e, s...)
}

// longstr writes a long string (also the encoding of a field table).
func (e *enc) longstr(b []byte) {
	e.u32(uint32(len(b)))
	*e = append(*e, b...)
}

type dec struct {
	b   []byte
	err error
}

func (d *dec) take(n int) []byte {
	if d.err != nil {
		return nil
	}
	if n < 0 || len(d.b) < n {
		d.err = io.ErrUnexpectedEOF
		return nil
	}
	v := d.b[:n]
	d.b = d.b[n:]
	return v
}

func (d *dec) u8() uint8 {
	if b := d.take(1); b != nil {
		return b[0]
	}
	return 0
}

func (d *dec) u16() uint16 {
	if b := d.take(2); b != nil {
		return binary.BigEndian.Uint16(b)
	}
	return 0
}

func (d *dec) u32() uint32 {
	if b := d.take(4); b != nil {
		return binary.BigEndian.Uint32(b)
	}
	return 0
}

func (d *dec) u64() uint64 {
	if b := d.take(8); b != nil {
		return binary.BigEndian.Uint64(b)
	}
	return 0
}

func (d *dec) shortstr() string { return string(d.take(int(d.u8()))) }

// longstr reads a long string or a field table (left undecoded).
func (d *dec) longstr() []byte { return d.take(int(d.u32())) }

type frame struct {
	typ     uint8
	ch      uint16
	payload []byte
}

func appendFrame(b []byte, typ uint8, ch uint16, payload []byte) []byte {
	b = append(b, typ)
	b = binary.BigEndian.AppendUint16(b, ch)
	b = binary.BigEndian.AppendUint32(b, uint32(len(payload)))
	b = append(b, payload...)
	return append(b, frameEnd)
}

func methodFrame(ch uint16, id uint32, args []byte) []byte {
	m := make(enc, 0, 4+len(args))
	m.u32(id)
	m = append(m, args...)
	return appendFrame(nil, frameMethod, ch, m)
}

func readFrame(r *bufio.Reader, max uint32) (frame, error) {
	var h [7]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return frame{}, err
	}
	f := frame{typ: h[0], ch: binary.BigEndian.Uint16(h[1:3])}
	n := binary.BigEndian.Uint32(h[3:7])
	if n > max {
		return frame{}, fmt.Errorf("frame of %d bytes exceeds frame_max %d", n, max)
	}
	buf := make([]byte, n+1)
	if _, err := io.ReadFull(r, buf); err != nil {
		return frame{}, err
	}
	if buf[n] != frameEnd {
		return frame{}, errors.New("malformed frame (missing frame-end)")
	}
	f.payload = buf[:n]
	return f, nil
}

func clientProperties() []byte {
	var caps enc
	for _, c := range []string{"authentication_failure_close", "basic.nack", "connection.blocked", "publisher_confirms"} {
		caps.shortstr(c)
		caps.u8('t')
		caps.u8(1)
	}
	var t enc
	for _, kv := range [][2]string{{"product", "Pinion"}, {"platform", "Go"}, {"connection_name", "pinion"}} {
		t.shortstr(kv[0])
		t.u8('S')
		t.longstr([]byte(kv[1]))
	}
	t.shortstr("capabilities")
	t.u8('F')
	t.longstr(caps)
	return t
}

// ---------------------------------------------------------------- URL

type endpoint struct {
	addr, host, vhost, user, pass string
	tls                           bool
}

func parseURL(raw string) (endpoint, error) {
	u, err := url.Parse(raw)
	if err != nil {
		// url.Error repeats the URL, password included; keep only the cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return endpoint{}, fmt.Errorf("amqp: invalid URL: %v", err)
	}
	ep := endpoint{user: "guest", pass: "guest"}
	port := "5672"
	switch u.Scheme {
	case "amqp":
	case "amqps":
		ep.tls, port = true, "5671"
	default:
		return endpoint{}, fmt.Errorf("amqp: URL scheme must be amqp or amqps, not %q", u.Scheme)
	}
	if u.Opaque != "" {
		return endpoint{}, errors.New("amqp: invalid URL: use amqp://host/vhost")
	}
	ep.host = u.Hostname()
	if ep.host == "" {
		ep.host = "localhost"
	}
	if u.Port() != "" {
		port = u.Port()
	}
	ep.addr = net.JoinHostPort(ep.host, port)
	if u.User != nil {
		ep.user = u.User.Username()
		ep.pass, _ = u.User.Password()
	}
	path := strings.TrimPrefix(u.EscapedPath(), "/")
	if strings.Contains(path, "/") {
		return endpoint{}, errors.New("amqp: the URL path is the vhost and must be one segment; write / inside it as %2f")
	}
	if ep.vhost, err = url.PathUnescape(path); err != nil {
		return endpoint{}, fmt.Errorf("amqp: invalid vhost in URL: %v", err)
	}
	if ep.vhost == "" {
		ep.vhost = "/"
	}
	if len(ep.vhost) > 255 {
		return endpoint{}, errors.New("amqp: vhost longer than 255 bytes")
	}
	return ep, nil
}

// ---------------------------------------------------------------- publisher

// Publisher publishes messages to one exchange. It connects on the first
// Publish and reconnects on the next Publish after a connection or channel
// error. It is safe for concurrent use.
type Publisher struct {
	cfg Config
	ep  endpoint
	tls *tls.Config
	sem chan struct{} // one Publish at a time
	mu  sync.Mutex    // guards c
	c   *conn
}

// New validates the configuration; it does not connect.
func New(c Config) (*Publisher, error) {
	if c.URL == "" {
		return nil, errors.New("amqp: no URL")
	}
	ep, err := parseURL(c.URL)
	if err != nil {
		return nil, err
	}
	p := &Publisher{cfg: c, ep: ep, sem: make(chan struct{}, 1)}
	if ep.tls {
		tc := c.TLS
		if tc == nil {
			tc = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		tc = tc.Clone()
		if tc.ServerName == "" {
			tc.ServerName = ep.host
		}
		p.tls = tc
	} else if c.TLS != nil {
		return nil, errors.New("amqp: a TLS config needs an amqps:// URL")
	}
	if len(c.Exchange) > 255 {
		return nil, errors.New("amqp: exchange name longer than 255 bytes")
	}
	switch t := c.ExchangeType; {
	case t == "":
	case t == "direct", t == "fanout", t == "topic", t == "headers", strings.HasPrefix(t, "x-") && len(t) <= 255:
		if c.Exchange == "" {
			return nil, errors.New("amqp: the default exchange cannot be declared; set Exchange or leave ExchangeType empty")
		}
	default:
		return nil, fmt.Errorf("amqp: unknown exchange type %q (direct, fanout, topic, headers)", t)
	}
	switch c.DeliveryMode {
	case 0:
		p.cfg.DeliveryMode = 2
	case 1, 2:
	default:
		return nil, fmt.Errorf("amqp: delivery mode must be 1 (transient) or 2 (persistent), not %d", c.DeliveryMode)
	}
	return p, nil
}

// Publish sends one message and waits until the broker has handled it: for
// basic.ack in confirm mode, otherwise for a basic.qos round trip, so that a
// channel error the message caused (a missing exchange, access refused) is
// returned by this call. Without a context deadline it waits 30 seconds.
func (p *Publisher) Publish(ctx context.Context, routingKey, contentType string, body []byte) error {
	if len(routingKey) > 255 {
		return errors.New("amqp: routing key longer than 255 bytes")
	}
	if len(contentType) > 255 {
		return errors.New("amqp: content type longer than 255 bytes")
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultTimeout)
		defer cancel()
	}
	select {
	case p.sem <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("amqp: %w", ctx.Err())
	}
	defer func() { <-p.sem }()

	p.mu.Lock()
	c := p.c
	p.mu.Unlock()
	if c == nil || c.dead() {
		var err error
		if c, err = p.dial(ctx); err != nil {
			return err
		}
		c.start()
		p.mu.Lock()
		p.c = c
		p.mu.Unlock()
	}
	err := c.publish(ctx, &p.cfg, routingKey, contentType, body)
	var ae *Error
	if err != nil && !errors.Is(err, ErrNacked) && !(errors.As(err, &ae) && ae.Op == "basic.return") {
		c.shutdown(err, 0)
		p.mu.Lock()
		if p.c == c {
			p.c = nil
		}
		p.mu.Unlock()
	}
	return err
}

// Close closes the connection (a later Publish reconnects).
func (p *Publisher) Close() {
	p.mu.Lock()
	c := p.c
	p.c = nil
	p.mu.Unlock()
	if c != nil {
		c.shutdown(errClosed, closeWait)
	}
}

// ---------------------------------------------------------------- connection

type conn struct {
	nc        net.Conn
	r         *bufio.Reader
	frameMax  uint32
	heartbeat time.Duration
	tag       uint64 // last delivery tag in confirm mode (under Publisher.sem)
	opened    bool   // connection.open-ok received (handshake only)

	wmu    sync.Mutex // serializes writes
	events chan event
	done   chan struct{} // closed when the connection is unusable
	once   sync.Once

	mu      sync.Mutex
	err     error
	blocked string // connection.blocked reason
}

// event is a frame the reader hands to the waiting Publish.
type event struct {
	id       uint32 // basicAck, basicNack, basicQosOK or basicReturn
	tag      uint64
	multiple bool
	ret      *Error
}

func (c *conn) send(b []byte, deadline time.Time) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.nc.SetWriteDeadline(deadline)
	_, err := c.nc.Write(b)
	return err
}

func (c *conn) dead() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (c *conn) setErr(err error) {
	c.mu.Lock()
	if c.err == nil {
		c.err = err
	}
	c.mu.Unlock()
}

func (c *conn) error() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	return errClosed
}

func (c *conn) setBlocked(reason string) {
	c.mu.Lock()
	c.blocked = reason
	c.mu.Unlock()
}

// fail marks the connection unusable and closes the socket.
func (c *conn) fail(err error) {
	c.setErr(err)
	c.once.Do(func() {
		close(c.done)
		c.nc.Close()
	})
}

// shutdown sends connection.close and waits up to wait for close-ok.
func (c *conn) shutdown(err error, wait time.Duration) {
	c.setErr(err)
	if !c.dead() {
		if c.send(methodFrame(0, connClose, closeArgs()), time.Now().Add(250*time.Millisecond)) == nil && wait > 0 {
			t := time.NewTimer(wait)
			select {
			case <-c.done:
			case <-t.C:
			}
			t.Stop()
		}
	}
	c.fail(err)
}

// closeSync sends connection.close and reads up to close-ok, for a
// connection without a reader goroutine (a failed handshake).
func (c *conn) closeSync() {
	deadline := time.Now().Add(closeWait)
	c.nc.SetDeadline(deadline)
	if c.send(methodFrame(0, connClose, closeArgs()), deadline) != nil {
		return
	}
	for {
		id, _, err := c.readMethod(deadline)
		if err != nil || id == connCloseOK {
			return
		}
	}
}

func closeArgs() []byte {
	var a enc
	a.u16(200)
	a.shortstr("Goodbye")
	a.u16(0)
	a.u16(0)
	return a
}

func closeError(op string, d *dec) *Error {
	e := &Error{Op: op, Code: d.u16(), Text: d.shortstr()}
	e.ClassID, e.MethodID = d.u16(), d.u16()
	return e
}

// deadlineErr reports a socket timeout at the context deadline as the
// context error.
func deadlineErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var ne net.Error
	if d, ok := ctx.Deadline(); ok && errors.As(err, &ne) && ne.Timeout() && !time.Now().Before(d) {
		return context.DeadlineExceeded
	}
	return err
}

// dial connects, authenticates and opens channel 1.
func (p *Publisher) dial(ctx context.Context) (*conn, error) {
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(defaultTimeout)
	}
	var d net.Dialer
	nc, err := d.DialContext(ctx, "tcp", p.ep.addr)
	if err != nil {
		return nil, fmt.Errorf("amqp: connecting to %s: %w", p.ep.addr, deadlineErr(ctx, err))
	}
	if p.tls != nil {
		tc := tls.Client(nc, p.tls)
		if err := tc.HandshakeContext(ctx); err != nil {
			nc.Close()
			return nil, fmt.Errorf("amqp: TLS with %s: %w", p.ep.addr, deadlineErr(ctx, err))
		}
		nc = tc
	}
	nc.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { nc.SetDeadline(time.Now()) })
	c := &conn{nc: nc, r: bufio.NewReader(nc), frameMax: defaultFrameMax,
		events: make(chan event, 8), done: make(chan struct{})}
	err = c.handshake(&p.cfg, p.ep, deadline)
	stop()
	if err != nil {
		if c.opened {
			c.closeSync()
		}
		nc.Close()
		var ae *Error
		if errors.As(err, &ae) {
			return nil, err
		}
		return nil, fmt.Errorf("amqp: connecting to %s: %w", p.ep.addr, deadlineErr(ctx, err))
	}
	nc.SetDeadline(time.Time{})
	return c, nil
}

// readMethod reads frames until a method arrives (handshake only, before
// the reader goroutine runs). A close from the broker becomes an *Error.
func (c *conn) readMethod(deadline time.Time) (uint32, *dec, error) {
	for {
		f, err := readFrame(c.r, c.frameMax)
		if err != nil {
			return 0, nil, err
		}
		if f.typ == frameHeartbeat {
			continue
		}
		if f.typ != frameMethod {
			return 0, nil, fmt.Errorf("unexpected frame type %d", f.typ)
		}
		d := &dec{b: f.payload}
		id := d.u32()
		switch id {
		case connClose:
			e := closeError("connection.close", d)
			c.send(methodFrame(0, connCloseOK, nil), deadline)
			return 0, nil, e
		case chanClose:
			e := closeError("channel.close", d)
			c.send(methodFrame(f.ch, chanCloseOK, nil), deadline)
			return 0, nil, e
		case connBlocked:
			c.setBlocked(d.shortstr())
			continue
		case connUnblocked:
			c.setBlocked("")
			continue
		}
		return id, d, d.err
	}
}

func (c *conn) expect(want uint32, deadline time.Time) (*dec, error) {
	id, d, err := c.readMethod(deadline)
	if err != nil {
		return nil, err
	}
	if id != want {
		return nil, fmt.Errorf("expected %s, got %s", methodName(want), methodName(id))
	}
	return d, nil
}

func (c *conn) handshake(cfg *Config, ep endpoint, deadline time.Time) error {
	if err := c.send([]byte("AMQP\x00\x00\x09\x01"), deadline); err != nil {
		return err
	}
	// A broker that does not speak 0-9-1 answers with its own header.
	if b, err := c.r.Peek(8); err == nil && string(b[:4]) == "AMQP" {
		return fmt.Errorf("the broker does not support AMQP 0-9-1 (it offers %d-%d-%d)", b[5], b[6], b[7])
	}
	d, err := c.expect(connStart, deadline)
	if err != nil {
		return err
	}
	d.u8() // version-major
	d.u8() // version-minor
	d.longstr()
	mechs := string(d.longstr())
	if d.err != nil {
		return fmt.Errorf("malformed connection.start: %w", d.err)
	}
	if !containsField(mechs, "PLAIN") {
		return fmt.Errorf("the broker does not offer PLAIN authentication (it offers %q)", mechs)
	}
	var a enc
	a.longstr(clientProperties())
	a.shortstr("PLAIN")
	a.longstr([]byte("\x00" + ep.user + "\x00" + ep.pass))
	a.shortstr("en_US")
	if err := c.send(methodFrame(0, connStartOK, a), deadline); err != nil {
		return err
	}

	id, d, err := c.readMethod(deadline)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("the broker closed the connection after authentication (wrong user name or password?): %w", err)
	}
	if err != nil {
		return err
	}
	if id == connSecure {
		return errors.New("the broker asked for a SASL challenge, which PLAIN does not use")
	}
	if id != connTune {
		return fmt.Errorf("expected connection.tune, got %s", methodName(id))
	}
	d.u16() // channel-max: we use channel 1 only, which every broker allows
	srvFrameMax, srvHeartbeat := d.u32(), d.u16()
	if d.err != nil {
		return fmt.Errorf("malformed connection.tune: %w", d.err)
	}
	frameMax := uint32(defaultFrameMax)
	if srvFrameMax != 0 && srvFrameMax < frameMax {
		frameMax = srvFrameMax
	}
	if frameMax < minFrameMax {
		return fmt.Errorf("the broker's frame_max %d is below the protocol minimum %d", frameMax, minFrameMax)
	}
	c.frameMax = frameMax
	c.heartbeat = time.Duration(srvHeartbeat) * time.Second

	var t enc
	t.u16(1)
	t.u32(frameMax)
	t.u16(srvHeartbeat)
	var o enc
	o.shortstr(ep.vhost)
	o.shortstr("") // capabilities (reserved)
	o.u8(0)        // insist (reserved)
	b := append(methodFrame(0, connTuneOK, t), methodFrame(0, connOpen, o)...)
	if err := c.send(b, deadline); err != nil {
		return err
	}
	if _, err := c.expect(connOpenOK, deadline); err != nil {
		return err
	}
	c.opened = true
	if err := c.send(methodFrame(1, chanOpen, []byte{0}), deadline); err != nil {
		return err
	}
	if _, err := c.expect(chanOpenOK, deadline); err != nil {
		return err
	}
	if cfg.ExchangeType != "" {
		var x enc
		x.u16(0)
		x.shortstr(cfg.Exchange)
		x.shortstr(cfg.ExchangeType)
		var bits uint8 // passive is bit 0
		for i, f := range []bool{cfg.Durable, cfg.AutoDeleted, cfg.Internal, cfg.NoWait} {
			if f {
				bits |= 1 << (i + 1)
			}
		}
		x.u8(bits)
		x.u32(0) // arguments
		if err := c.send(methodFrame(1, exDeclare, x), deadline); err != nil {
			return err
		}
		if !cfg.NoWait {
			if _, err := c.expect(exDeclareOK, deadline); err != nil {
				return err
			}
		}
	}
	if cfg.PublisherConfirms {
		if err := c.send(methodFrame(1, confirmSelect, []byte{0}), deadline); err != nil {
			return err
		}
		if _, err := c.expect(confirmSelectOK, deadline); err != nil {
			return err
		}
	}
	return nil
}

func containsField(list, s string) bool {
	for _, f := range strings.Fields(list) {
		if f == s {
			return true
		}
	}
	return false
}

// start runs the reader and, when negotiated, the heartbeat sender.
func (c *conn) start() {
	go c.readLoop()
	if c.heartbeat > 0 {
		go c.heartbeats()
	}
}

func (c *conn) heartbeats() {
	t := time.NewTicker(c.heartbeat / 2)
	defer t.Stop()
	hb := appendFrame(nil, frameHeartbeat, 0, nil)
	for {
		select {
		case <-c.done:
			return
		case <-t.C:
			if err := c.send(hb, time.Now().Add(c.heartbeat)); err != nil {
				c.fail(fmt.Errorf("amqp: sending a heartbeat: %w", err))
				return
			}
		}
	}
}

// readLoop handles everything the broker sends after the handshake.
func (c *conn) readLoop() {
	emit := func(ev event) bool {
		select {
		case c.events <- ev:
			return true
		case <-c.done:
			return false
		}
	}
	var ret *Error // basic.return whose content is still arriving
	var remaining uint64
	for {
		if c.heartbeat > 0 {
			// Two missed heartbeats mean the broker is gone.
			c.nc.SetReadDeadline(time.Now().Add(2 * c.heartbeat))
		}
		f, err := readFrame(c.r, c.frameMax)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				err = errors.New("amqp: no heartbeat from the broker")
			} else {
				err = fmt.Errorf("amqp: connection lost: %w", err)
			}
			c.fail(err)
			return
		}
		switch f.typ {
		case frameHeader:
			if ret != nil {
				d := dec{b: f.payload}
				d.u16() // class
				d.u16() // weight
				if remaining = d.u64(); remaining == 0 {
					if !emit(event{id: basicReturn, ret: ret}) {
						return
					}
					ret = nil
				}
			}
		case frameBody:
			if ret != nil {
				remaining -= min(remaining, uint64(len(f.payload)))
				if remaining == 0 {
					if !emit(event{id: basicReturn, ret: ret}) {
						return
					}
					ret = nil
				}
			}
		case frameMethod:
			d := &dec{b: f.payload}
			id := d.u32()
			switch id {
			case connClose:
				e := closeError("connection.close", d)
				c.send(methodFrame(0, connCloseOK, nil), time.Now().Add(250*time.Millisecond))
				c.fail(e)
				return
			case connCloseOK:
				c.fail(errClosed)
				return
			case chanClose:
				e := closeError("channel.close", d)
				c.send(methodFrame(f.ch, chanCloseOK, nil), time.Now().Add(250*time.Millisecond))
				c.shutdown(e, 0)
				return
			case connBlocked:
				c.setBlocked(d.shortstr())
			case connUnblocked:
				c.setBlocked("")
			case chanFlow:
				c.send(methodFrame(f.ch, chanFlowOK, []byte{d.u8()}), time.Now().Add(time.Second))
			case basicReturn:
				ret = &Error{Op: "basic.return", Code: d.u16(), Text: d.shortstr()}
				ret.Exchange, ret.RoutingKey = d.shortstr(), d.shortstr()
			case basicAck, basicNack:
				ev := event{id: id, tag: d.u64(), multiple: d.u8()&1 != 0}
				if !emit(ev) {
					return
				}
			case basicQosOK:
				if !emit(event{id: id}) {
					return
				}
			}
		}
	}
}

// publish sends one message and waits for the broker (under Publisher.sem).
func (c *conn) publish(ctx context.Context, cfg *Config, key, contentType string, body []byte) error {
	var m enc
	m.u32(basicPublish)
	m.u16(0)
	m.shortstr(cfg.Exchange)
	m.shortstr(key)
	if cfg.Mandatory {
		m.u8(1)
	} else {
		m.u8(0)
	}
	b := appendFrame(make([]byte, 0, len(body)+256), frameMethod, 1, m)

	var h enc
	h.u16(60) // basic
	h.u16(0)  // weight
	h.u64(uint64(len(body)))
	flags := uint16(0x1000) // delivery-mode
	if contentType != "" {
		flags |= 0x8000
	}
	h.u16(flags)
	if contentType != "" {
		h.shortstr(contentType)
	}
	h.u8(cfg.DeliveryMode)
	b = appendFrame(b, frameHeader, 1, h)
	for chunk := int(c.frameMax) - 8; len(body) > 0; {
		n := min(len(body), chunk)
		b = appendFrame(b, frameBody, 1, body[:n])
		body = body[n:]
	}
	if !cfg.PublisherConfirms {
		// basic.qos-ok comes back only after the broker handled the publish.
		b = append(b, methodFrame(1, basicQos, []byte{0, 0, 0, 0, 0, 0, 0})...)
	}
	deadline, _ := ctx.Deadline()
	if err := c.send(b, deadline); err != nil {
		if c.dead() {
			return c.error()
		}
		return fmt.Errorf("amqp: publish: %w", deadlineErr(ctx, err))
	}
	tag := c.tag + 1
	if cfg.PublisherConfirms {
		c.tag = tag
	}
	var ret *Error
	for {
		select {
		case ev := <-c.events:
			switch ev.id {
			case basicReturn:
				ret = ev.ret
			case basicQosOK:
				if !cfg.PublisherConfirms {
					if ret != nil {
						return ret
					}
					return nil
				}
			case basicAck, basicNack:
				if !cfg.PublisherConfirms || !(ev.tag == tag || ev.multiple && (ev.tag == 0 || ev.tag > tag)) {
					continue // an older tag
				}
				if ev.id == basicNack {
					return ErrNacked
				}
				if ret != nil {
					return ret
				}
				return nil
			}
		case <-c.done:
			return c.error()
		case <-ctx.Done():
			c.mu.Lock()
			blocked := c.blocked
			c.mu.Unlock()
			if blocked != "" {
				return fmt.Errorf("amqp: the broker blocked publishing (%s): %w", blocked, ctx.Err())
			}
			return fmt.Errorf("amqp: waiting for the broker: %w", ctx.Err())
		}
	}
}
