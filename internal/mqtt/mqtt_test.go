// SPDX-License-Identifier: MIT OR Apache-2.0

package mqtt

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeBroker speaks enough MQTT 3.1.1 to check what a publisher sends: it
// parses CONNECT and PUBLISH, checks the user name and password, acks QoS 1
// (in random order) and answers PINGREQ.
type fakeBroker struct {
	t          *testing.T
	ln         net.Listener
	user, pass string // required credentials; "" accepts anonymous clients

	drop   atomic.Int32 // close the connection instead of acking this many QoS 1 PUBLISHes
	noAck  atomic.Bool  // never send PUBACK
	silent atomic.Bool  // never answer CONNECT

	connects atomic.Int32
	pings    atomic.Int32

	mu        sync.Mutex
	conns     []net.Conn
	msgs      []message
	clientIDs []string
	keepAlive []uint16
}

type message struct {
	topic   string
	qos     byte
	id      uint16
	payload []byte
}

func newBroker(t *testing.T, user, pass string) *fakeBroker {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return startBroker(t, ln, user, pass)
}

func startBroker(t *testing.T, ln net.Listener, user, pass string) *fakeBroker {
	b := &fakeBroker{t: t, ln: ln, user: user, pass: pass}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go b.serve(c)
		}
	}()
	return b
}

// kick closes every client connection, as a broker restart would.
func (b *fakeBroker) kick() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.conns {
		c.Close()
	}
}

func (b *fakeBroker) url() string { return "tcp://" + b.ln.Addr().String() }

func (b *fakeBroker) messages() []message {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]message(nil), b.msgs...)
}

// waitMessages waits until the broker has n messages (QoS 0 has no ack).
func (b *fakeBroker) waitMessages(n int) []message {
	b.t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if m := b.messages(); len(m) >= n {
			return m
		}
	}
	b.t.Fatalf("broker got %d messages, want %d", len(b.messages()), n)
	return nil
}

// readFrame decodes a packet independently of the code under test.
func readFrame(r *bufio.Reader) (byte, []byte, error) {
	h, err := r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	n, shift := 0, 0
	for {
		c, err := r.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		n |= int(c&127) << shift
		if c < 128 {
			break
		}
		if shift += 7; shift > 21 {
			return 0, nil, errors.New("remaining length longer than 4 bytes")
		}
	}
	body := make([]byte, n)
	_, err = io.ReadFull(r, body)
	return h, body, err
}

func takeString(b []byte) (string, []byte) {
	if len(b) < 2 {
		return "", nil
	}
	n := int(binary.BigEndian.Uint16(b))
	if len(b) < 2+n {
		return "", nil
	}
	return string(b[2 : 2+n]), b[2+n:]
}

func (b *fakeBroker) serve(c net.Conn) {
	defer c.Close()
	b.connects.Add(1)
	b.mu.Lock()
	b.conns = append(b.conns, c)
	b.mu.Unlock()
	r := bufio.NewReader(c)
	var wmu sync.Mutex
	send := func(p ...byte) {
		wmu.Lock()
		c.Write(p)
		wmu.Unlock()
	}
	h, body, err := readFrame(r)
	if err != nil {
		return
	}
	if b.silent.Load() {
		io.Copy(io.Discard, r)
		return
	}
	proto, rest := takeString(body)
	if h != 0x10 || proto != "MQTT" || len(rest) < 4 || rest[0] != 4 {
		b.t.Errorf("bad CONNECT header %#x %q %x", h, proto, rest)
		return
	}
	flags, ka := rest[1], binary.BigEndian.Uint16(rest[2:])
	if flags&0x02 == 0 || flags&0x01 != 0 || flags&0x3c != 0 {
		b.t.Errorf("CONNECT flags %08b: want clean session, no will, reserved bit 0", flags)
	}
	id, rest := takeString(rest[4:])
	var user, pass string
	if flags&0x80 != 0 {
		user, rest = takeString(rest)
	}
	if flags&0x40 != 0 {
		pass, rest = takeString(rest)
	}
	if len(rest) != 0 {
		b.t.Errorf("%d trailing bytes in CONNECT", len(rest))
	}
	b.mu.Lock()
	b.clientIDs = append(b.clientIDs, id)
	b.keepAlive = append(b.keepAlive, ka)
	b.mu.Unlock()
	switch {
	case b.user != "" && user != b.user:
		send(0x20, 2, 0, 5) // not authorized
		return
	case b.user != "" && pass != b.pass:
		send(0x20, 2, 0, 4) // bad user name or password
		return
	}
	send(0x20, 2, 0, 0)
	for {
		h, body, err := readFrame(r)
		if err != nil {
			return
		}
		switch h >> 4 {
		case 3: // PUBLISH
			qos := (h >> 1) & 3
			topic, rest := takeString(body)
			m := message{topic: topic, qos: qos}
			if qos > 0 {
				m.id, rest = binary.BigEndian.Uint16(rest), rest[2:]
			}
			m.payload = rest
			b.mu.Lock()
			b.msgs = append(b.msgs, m)
			b.mu.Unlock()
			if qos == 0 || b.noAck.Load() {
				continue
			}
			if b.drop.Load() > 0 {
				b.drop.Add(-1)
				return
			}
			go func() {
				time.Sleep(time.Duration(rand.IntN(3000)) * time.Microsecond)
				send(0x40, 2, byte(m.id>>8), byte(m.id))
			}()
		case 12: // PINGREQ
			b.pings.Add(1)
			send(0xd0, 0)
		case 14: // DISCONNECT
			return
		default:
			b.t.Errorf("unexpected packet type %d", h>>4)
			return
		}
	}
}

func ctxTimeout(t *testing.T, d time.Duration) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

func TestNew(t *testing.T) {
	for _, tc := range []struct {
		broker, addr string
		tls          bool
	}{
		{"tcp://broker:1883", "broker:1883", false},
		{"broker:1884", "broker:1884", false},
		{"broker", "broker:1883", false},
		{"ssl://broker", "broker:8883", true},
		{"tls://broker:8884", "broker:8884", true},
		{"mqtts://broker", "broker:8883", true},
		{"TCP://[::1]:1883/", "[::1]:1883", false},
	} {
		p, err := New(Config{Broker: tc.broker})
		if err != nil {
			t.Errorf("%s: %v", tc.broker, err)
			continue
		}
		if p.addr != tc.addr || (p.tls != nil) != tc.tls {
			t.Errorf("%s: addr %q tls %v", tc.broker, p.addr, p.tls != nil)
			continue
		}
		if p.tls != nil && p.tls.ServerName != "broker" {
			t.Errorf("%s: ServerName %q", tc.broker, p.tls.ServerName)
		}
	}
	p, _ := New(Config{Broker: "broker"})
	if id := p.cfg.ClientID; !strings.HasPrefix(id, "pinion-") || len(id) != 23 {
		t.Errorf("default client ID %q", id)
	}
	if p.cfg.KeepAlive != time.Minute || p.keepAlive != 60 {
		t.Errorf("default keep-alive %v / %d", p.cfg.KeepAlive, p.keepAlive)
	}
	for _, tc := range []struct {
		c    Config
		want string
	}{
		{Config{}, "not host:port"},
		{Config{Broker: "ws://broker:80"}, "WebSocket"},
		{Config{Broker: "http://broker"}, "unknown broker scheme"},
		{Config{Broker: "tcp://broker:x"}, "not host:port"},
		{Config{Broker: "broker", QoS: 2}, "QoS 2"},
		{Config{Broker: "broker", Password: "p"}, "needs a Username"},
		{Config{Broker: "broker", TLS: &tls.Config{}}, "plain TCP"},
		{Config{Broker: "broker", KeepAlive: 19 * time.Hour}, "65535 seconds"},
		{Config{Broker: "broker", ClientID: "a\x00b"}, "ClientID"},
	} {
		if _, err := New(tc.c); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: error %v, want %q", tc.c, err, tc.want)
		}
	}
	p, _ = New(Config{Broker: "broker"})
	for _, topic := range []string{"", "a/+/b", "a/#", "a\x00"} {
		if err := p.Publish(context.Background(), topic, nil); err == nil {
			t.Errorf("topic %q accepted", topic)
		}
	}
}

func TestPublishQoS0(t *testing.T) {
	b := newBroker(t, "", "")
	p, err := New(Config{Broker: b.url()})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if err := p.Publish(ctxTimeout(t, 5*time.Second), "pinion/events", []byte(`{"k":1}`)); err != nil {
		t.Fatal(err)
	}
	m := b.waitMessages(1)[0]
	if m.topic != "pinion/events" || m.qos != 0 || string(m.payload) != `{"k":1}` {
		t.Fatalf("got %+v", m)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.clientIDs[0] != p.cfg.ClientID || b.keepAlive[0] != 60 {
		t.Errorf("CONNECT client ID %q keep-alive %d", b.clientIDs[0], b.keepAlive[0])
	}
}

func TestPublishQoS1(t *testing.T) {
	b := newBroker(t, "pinion", "s3cret")
	p, _ := New(Config{Broker: b.url(), Username: "pinion", Password: "s3cret", QoS: 1, ClientID: "test1"})
	defer p.Close()
	for i := 0; i < 3; i++ {
		if err := p.Publish(ctxTimeout(t, 5*time.Second), "t", []byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
		// Acked means the broker has it.
		if m := b.messages(); len(m) != i+1 || m[i].qos != 1 || m[i].id == 0 || m[i].payload[0] != byte(i) {
			t.Fatalf("after %d: %+v", i, m)
		}
	}
	if n := b.connects.Load(); n != 1 {
		t.Errorf("%d connections, want 1", n)
	}
}

func TestConcurrentQoS1(t *testing.T) {
	b := newBroker(t, "", "")
	p, _ := New(Config{Broker: b.url(), QoS: 1})
	defer p.Close()
	ctx := ctxTimeout(t, 10*time.Second)
	var wg sync.WaitGroup
	errs := make(chan error, 200)
	for g := 0; g < 25; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 8; i++ {
				errs <- p.Publish(ctx, "t", []byte(fmt.Sprintf("%d-%d", g, i)))
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if m, n := b.messages(), b.connects.Load(); len(m) != 200 || n != 1 {
		t.Fatalf("%d messages on %d connections", len(m), n)
	}
}

func TestBadCredentials(t *testing.T) {
	b := newBroker(t, "pinion", "s3cret")
	for _, tc := range []struct {
		user, pass, want string
	}{
		{"pinion", "wrong", "bad user name or password"},
		{"other", "s3cret", "not authorized"},
		{"", "", "not authorized"},
	} {
		p, _ := New(Config{Broker: b.url(), Username: tc.user, Password: tc.pass, QoS: 1})
		err := p.Publish(ctxTimeout(t, 5*time.Second), "t", []byte("x"))
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "refused the connection") {
			t.Errorf("%s/%s: %v", tc.user, tc.pass, err)
		}
	}
	if n := b.connects.Load(); n != 3 {
		t.Errorf("%d connections, want 3 (no retry on refusal)", n)
	}
	if len(b.messages()) != 0 {
		t.Error("a refused client published")
	}
}

func TestRetryAfterDrop(t *testing.T) {
	b := newBroker(t, "", "")
	b.drop.Store(1)
	p, _ := New(Config{Broker: b.url(), QoS: 1})
	defer p.Close()
	if err := p.Publish(ctxTimeout(t, 5*time.Second), "t", []byte("once")); err != nil {
		t.Fatal(err)
	}
	if m, n := b.messages(), b.connects.Load(); len(m) != 2 || n != 2 || string(m[1].payload) != "once" {
		t.Fatalf("%d messages on %d connections", len(m), n)
	}

	// Dropped twice: one retry only, and the error says what happened.
	b.drop.Store(2)
	err := p.Publish(ctxTimeout(t, 5*time.Second), "t", []byte("twice"))
	var lost *connError
	if !errors.As(err, &lost) || !strings.Contains(err.Error(), "lost") {
		t.Fatalf("got %v", err)
	}
	if n := b.connects.Load(); n != 3 { // the first attempt reused connection 2
		t.Fatalf("%d connections, want 3", n)
	}
	// The next call reconnects.
	if err := p.Publish(ctxTimeout(t, 5*time.Second), "t", []byte("again")); err != nil {
		t.Fatal(err)
	}
}

func TestReconnectQoS0(t *testing.T) {
	b := newBroker(t, "", "")
	p, _ := New(Config{Broker: b.url()})
	defer p.Close()
	ctx := ctxTimeout(t, 5*time.Second)
	if err := p.Publish(ctx, "t", []byte("1")); err != nil {
		t.Fatal(err)
	}
	b.waitMessages(1)
	b.kick()
	// The read loop notices, so the next call reconnects instead of writing
	// into a dead connection.
	for end := time.Now().Add(5 * time.Second); !p.cur.dead() && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	if err := p.Publish(ctx, "t", []byte("2")); err != nil {
		t.Fatal(err)
	}
	b.waitMessages(2)
	if n := b.connects.Load(); n != 2 {
		t.Fatalf("%d connections, want 2", n)
	}
}

func TestContextDeadline(t *testing.T) {
	t.Run("no PUBACK", func(t *testing.T) {
		b := newBroker(t, "", "")
		b.noAck.Store(true)
		p, _ := New(Config{Broker: b.url(), QoS: 1})
		defer p.Close()
		start := time.Now()
		err := p.Publish(ctxTimeout(t, 200*time.Millisecond), "t", []byte("x"))
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "no PUBACK") {
			t.Fatalf("got %v", err)
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("took %v", d)
		}
		// The connection is still good.
		b.noAck.Store(false)
		if err := p.Publish(ctxTimeout(t, 5*time.Second), "t", []byte("y")); err != nil {
			t.Fatal(err)
		}
		if n := b.connects.Load(); n != 1 {
			t.Errorf("%d connections, want 1", n)
		}
	})
	t.Run("no CONNACK", func(t *testing.T) {
		b := newBroker(t, "", "")
		b.silent.Store(true)
		p, _ := New(Config{Broker: b.url()})
		start := time.Now()
		err := p.Publish(ctxTimeout(t, 200*time.Millisecond), "t", []byte("x"))
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "no CONNACK") {
			t.Fatalf("got %v", err)
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("took %v", d)
		}
	})
	t.Run("cancel", func(t *testing.T) {
		b := newBroker(t, "", "")
		b.noAck.Store(true)
		p, _ := New(Config{Broker: b.url(), QoS: 1})
		defer p.Close()
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(100*time.Millisecond, cancel)
		if err := p.Publish(ctx, "t", []byte("x")); !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
	})
}

func TestRemainingLength(t *testing.T) {
	// The boundaries from the table in section 2.2.3.
	for _, tc := range []struct {
		n    int
		want []byte
	}{
		{0, []byte{0x00}},
		{127, []byte{0x7f}},
		{128, []byte{0x80, 0x01}},
		{16383, []byte{0xff, 0x7f}},
		{16384, []byte{0x80, 0x80, 0x01}},
		{2097151, []byte{0xff, 0xff, 0x7f}},
		{2097152, []byte{0x80, 0x80, 0x80, 0x01}},
		{268435455, []byte{0xff, 0xff, 0xff, 0x7f}},
	} {
		if got := appendLength(nil, tc.n); !bytes.Equal(got, tc.want) {
			t.Errorf("%d: % x, want % x", tc.n, got, tc.want)
		}
	}

	// Payloads over 16 KiB need 3 and 4 length bytes.
	b := newBroker(t, "", "")
	for _, qos := range []byte{0, 1} {
		p, _ := New(Config{Broker: b.url(), QoS: qos})
		for _, size := range []int{16 << 10, 20000, 3 << 20} {
			payload := make([]byte, size)
			for i := range payload {
				payload[i] = byte(i * 7)
			}
			before := len(b.messages())
			if err := p.Publish(ctxTimeout(t, 10*time.Second), "big/topic", payload); err != nil {
				t.Fatal(err)
			}
			m := b.waitMessages(before + 1)[before]
			if m.topic != "big/topic" || !bytes.Equal(m.payload, payload) {
				t.Fatalf("QoS %d, %d bytes: got topic %q and %d bytes", qos, size, m.topic, len(m.payload))
			}
		}
		p.Close()
	}
}

func TestKeepAlive(t *testing.T) {
	b := newBroker(t, "", "")
	p, _ := New(Config{Broker: b.url(), KeepAlive: 100 * time.Millisecond})
	defer p.Close()
	if err := p.Publish(ctxTimeout(t, 5*time.Second), "t", nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if n := b.pings.Load(); n < 2 {
		t.Fatalf("%d PINGREQs while idle", n)
	}
	b.mu.Lock()
	ka := b.keepAlive[0]
	b.mu.Unlock()
	if ka != 1 {
		t.Errorf("CONNECT keep-alive %d, want 1 (rounded up)", ka)
	}
	if err := p.Publish(ctxTimeout(t, 5*time.Second), "t", nil); err != nil || b.connects.Load() != 1 {
		t.Fatalf("after pings: %v, %d connections", err, b.connects.Load())
	}
}

func TestTLS(t *testing.T) {
	// Borrow httptest's certificate for 127.0.0.1.
	hs := httptest.NewTLSServer(nil)
	cert := hs.TLS.Certificates
	roots := x509.NewCertPool()
	roots.AddCert(hs.Certificate())
	hs.Close()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: cert})
	if err != nil {
		t.Fatal(err)
	}
	b := startBroker(t, ln, "u", "p")
	addr := ln.Addr().String()

	p, _ := New(Config{Broker: "ssl://" + addr, Username: "u", Password: "p", QoS: 1, TLS: &tls.Config{RootCAs: roots}})
	defer p.Close()
	if err := p.Publish(ctxTimeout(t, 5*time.Second), "t", []byte("secure")); err != nil {
		t.Fatal(err)
	}
	if m := b.messages(); len(m) != 1 || string(m[0].payload) != "secure" {
		t.Fatalf("got %+v", m)
	}
	// Without the CA the handshake fails with a hint.
	p2, _ := New(Config{Broker: "tls://" + addr})
	if err := p2.Publish(ctxTimeout(t, 5*time.Second), "t", nil); err == nil || !strings.Contains(err.Error(), "TLS handshake") {
		t.Fatalf("got %v", err)
	}
}

func TestCloseThenPublish(t *testing.T) {
	b := newBroker(t, "", "")
	p, _ := New(Config{Broker: b.url(), QoS: 1})
	ctx := ctxTimeout(t, 5*time.Second)
	if err := p.Publish(ctx, "t", nil); err != nil {
		t.Fatal(err)
	}
	p.Close()
	p.Close()
	if err := p.Publish(ctx, "t", nil); err != nil || b.connects.Load() != 2 {
		t.Fatalf("after Close: %v, %d connections", err, b.connects.Load())
	}
	p.Close()
}

func TestUnreachable(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	p, _ := New(Config{Broker: addr})
	err := p.Publish(ctxTimeout(t, 5*time.Second), "t", nil)
	if err == nil || !strings.Contains(err.Error(), "cannot reach broker") {
		t.Fatalf("got %v", err)
	}
}
