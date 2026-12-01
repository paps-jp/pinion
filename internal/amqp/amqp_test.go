// SPDX-License-Identifier: MIT OR Apache-2.0

package amqp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// published is one basic.publish as the fake broker received it.
type published struct {
	exchange, key, contentType string
	mandatory                  bool
	mode                       uint8
	body                       []byte
	bodyFrames                 int
}

type declared struct {
	name, typ string
	bits      uint8
}

// broker is an in-process AMQP 0-9-1 server: it runs the handshake, checks
// PLAIN credentials, records publishes and answers them as configured.
type broker struct {
	t         *testing.T
	ln        net.Listener
	user      string
	pass      string
	frameMax  uint32
	heartbeat uint16

	mu         sync.Mutex
	conns      int
	vhosts     []string
	tuneOK     [][3]uint32 // channel-max, frame-max, heartbeat
	clientCaps []string
	declares   []declared
	pubs       []published
	heartbeats int
	missing    map[string]bool // exchanges that do not exist
	nack       bool            // nack every message in confirm mode
	silent     bool            // never answer a publish
	unroutable bool            // return mandatory messages
}

func newBroker(t *testing.T, opts ...func(*broker)) *broker {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b := &broker{t: t, ln: ln, user: "guest", pass: "guest", frameMax: 131072, missing: map[string]bool{}}
	for _, o := range opts {
		o(b)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go b.handle(c)
		}
	}()
	return b
}

func (b *broker) url(userinfo, vhost string) string {
	if userinfo != "" {
		userinfo += "@"
	}
	return "amqp://" + userinfo + b.ln.Addr().String() + "/" + vhost
}

func (b *broker) lock(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f()
}

func (b *broker) handle(nc net.Conn) {
	defer nc.Close()
	r := bufio.NewReader(nc)
	hdr := make([]byte, 8)
	if _, err := io.ReadFull(r, hdr); err != nil || string(hdr) != "AMQP\x00\x00\x09\x01" {
		return
	}
	b.lock(func() { b.conns++ })
	send := func(ch uint16, id uint32, args []byte) { nc.Write(methodFrame(ch, id, args)) }
	next := func() (frame, *dec, uint32) {
		for {
			f, err := readFrame(r, b.frameMax)
			if err != nil {
				return frame{}, nil, 0
			}
			if f.typ == frameHeartbeat {
				b.lock(func() { b.heartbeats++ })
				continue
			}
			d := &dec{b: f.payload}
			if f.typ != frameMethod {
				return f, d, 0
			}
			return f, d, d.u32()
		}
	}

	var props, caps enc
	caps.shortstr("publisher_confirms")
	caps.u8('t')
	caps.u8(1)
	props.shortstr("product")
	props.u8('S')
	props.longstr([]byte("fake"))
	props.shortstr("capabilities")
	props.u8('F')
	props.longstr(caps)
	var a enc
	a.u8(0)
	a.u8(9)
	a.longstr(props)
	a.longstr([]byte("AMQPLAIN PLAIN"))
	a.longstr([]byte("en_US"))
	send(0, connStart, a)

	_, d, id := next()
	if id != connStartOK {
		return
	}
	cp := string(d.longstr())
	mech, resp := d.shortstr(), string(d.longstr())
	b.lock(func() {
		for _, c := range []string{"authentication_failure_close", "publisher_confirms", "basic.nack"} {
			if strings.Contains(cp, c) {
				b.clientCaps = append(b.clientCaps, c)
			}
		}
	})
	if mech != "PLAIN" || resp != "\x00"+b.user+"\x00"+b.pass {
		var c enc
		c.u16(403)
		c.shortstr("ACCESS_REFUSED - Login was refused using authentication mechanism PLAIN.")
		c.u16(0)
		c.u16(0)
		send(0, connClose, c)
		next() // close-ok
		return
	}
	var t enc
	t.u16(2047)
	t.u32(b.frameMax)
	t.u16(b.heartbeat)
	send(0, connTune, t)
	if _, d, id = next(); id != connTuneOK {
		return
	}
	tune := [3]uint32{uint32(d.u16()), d.u32(), uint32(d.u16())}
	if _, d, id = next(); id != connOpen {
		return
	}
	vhost := d.shortstr()
	b.lock(func() { b.tuneOK = append(b.tuneOK, tune); b.vhosts = append(b.vhosts, vhost) })
	send(0, connOpenOK, []byte{0})

	var confirms bool
	var tag uint64
	for {
		f, d, id := next()
		if d == nil {
			return
		}
		switch id {
		case chanOpen:
			send(f.ch, chanOpenOK, []byte{0, 0, 0, 0})
		case exDeclare:
			d.u16()
			x := declared{name: d.shortstr(), typ: d.shortstr(), bits: d.u8()}
			b.lock(func() { b.declares = append(b.declares, x) })
			if x.bits&16 == 0 {
				send(f.ch, exDeclareOK, nil)
			}
		case confirmSelect:
			confirms = true
			send(f.ch, confirmSelectOK, nil)
		case basicQos:
			send(f.ch, basicQosOK, nil)
		case chanCloseOK:
		case connClose:
			send(0, connCloseOK, nil)
			return
		case basicPublish:
			d.u16()
			p := published{exchange: d.shortstr(), key: d.shortstr(), mandatory: d.u8()&1 != 0}
			hf, hd, _ := next()
			if hf.typ != frameHeader {
				b.t.Errorf("expected a content header, got frame type %d", hf.typ)
				return
			}
			hd.u16()
			hd.u16()
			size := hd.u64()
			flags := hd.u16()
			if flags&0x8000 != 0 {
				p.contentType = hd.shortstr()
			}
			if flags&0x1000 != 0 {
				p.mode = hd.u8()
			}
			for uint64(len(p.body)) < size {
				bf, _, _ := next()
				if bf.typ != frameBody {
					b.t.Errorf("expected a body frame, got frame type %d", bf.typ)
					return
				}
				p.body = append(p.body, bf.payload...)
				p.bodyFrames++
			}
			tag++
			var missing, nack, silent, unroutable bool
			b.lock(func() {
				b.pubs = append(b.pubs, p)
				missing, nack, silent, unroutable = b.missing[p.exchange], b.nack, b.silent, b.unroutable
			})
			switch {
			case missing:
				var c enc
				c.u16(404)
				c.shortstr(fmt.Sprintf("NOT_FOUND - no exchange '%s' in vhost '%s'", p.exchange, vhost))
				c.u16(60)
				c.u16(40)
				send(f.ch, chanClose, c)
				continue
			case silent:
				continue
			case unroutable && p.mandatory:
				var rt enc
				rt.u16(312)
				rt.shortstr("NO_ROUTE")
				rt.shortstr(p.exchange)
				rt.shortstr(p.key)
				send(f.ch, basicReturn, rt)
				var h enc
				h.u16(60)
				h.u16(0)
				h.u64(uint64(len(p.body)))
				h.u16(0)
				out := appendFrame(nil, frameHeader, f.ch, h)
				if len(p.body) > 0 {
					out = appendFrame(out, frameBody, f.ch, p.body)
				}
				nc.Write(out)
			}
			if confirms {
				var ack enc
				ack.u64(tag)
				ack.u8(0)
				if nack {
					send(f.ch, basicNack, ack)
				} else {
					send(f.ch, basicAck, ack)
				}
			}
		}
	}
}

func ctx5(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func mustNew(t *testing.T, c Config) *Publisher {
	p, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func TestHandshakeAndPublish(t *testing.T) {
	b := newBroker(t, func(b *broker) { b.user, b.pass, b.frameMax = "pinion", "s@cret:/", 8192 })
	p := mustNew(t, Config{URL: b.url("pinion:"+url.QueryEscape("s@cret:/"), "my%2Fvhost")})
	ctx := ctx5(t)
	for i := 0; i < 2; i++ {
		if err := p.Publish(ctx, "bucket.put", "application/json", []byte(`{"k":1}`)); err != nil {
			t.Fatal(err)
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conns != 1 || len(b.pubs) != 2 {
		t.Fatalf("conns=%d pubs=%d", b.conns, len(b.pubs))
	}
	if b.vhosts[0] != "my/vhost" {
		t.Errorf("vhost %q", b.vhosts[0])
	}
	if b.tuneOK[0] != [3]uint32{1, 8192, 0} {
		t.Errorf("tune-ok %v", b.tuneOK[0])
	}
	if len(b.clientCaps) != 3 {
		t.Errorf("client capabilities %v", b.clientCaps)
	}
	got := b.pubs[0]
	want := published{exchange: "", key: "bucket.put", contentType: "application/json", mode: 2, body: []byte(`{"k":1}`), bodyFrames: 1}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("publish %+v, want %+v", got, want)
	}
	if len(b.declares) != 0 {
		t.Errorf("unexpected exchange.declare %v", b.declares)
	}
}

func TestDefaultVhostAndCredentials(t *testing.T) {
	b := newBroker(t)
	for _, u := range []string{b.url("", ""), "amqp://" + b.ln.Addr().String()} {
		p := mustNew(t, Config{URL: u, DeliveryMode: 1})
		if err := p.Publish(ctx5(t), "q", "", nil); err != nil {
			t.Fatal(err)
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.vhosts) != 2 || b.vhosts[0] != "/" || b.vhosts[1] != "/" {
		t.Errorf("vhosts %q", b.vhosts)
	}
	if p := b.pubs[0]; p.mode != 1 || p.contentType != "" || p.bodyFrames != 0 {
		t.Errorf("publish %+v", p)
	}
}

func TestConfirmsAckNack(t *testing.T) {
	b := newBroker(t)
	p := mustNew(t, Config{URL: b.url("", ""), PublisherConfirms: true})
	ctx := ctx5(t)
	if err := p.Publish(ctx, "q", "text/plain", []byte("one")); err != nil {
		t.Fatal(err)
	}
	b.lock(func() { b.nack = true })
	if err := p.Publish(ctx, "q", "text/plain", []byte("two")); !errors.Is(err, ErrNacked) {
		t.Fatalf("nack: %v", err)
	}
	b.lock(func() { b.nack = false })
	if err := p.Publish(ctx, "q", "text/plain", []byte("three")); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conns != 1 || len(b.pubs) != 3 {
		t.Errorf("a nack should keep the connection: conns=%d pubs=%d", b.conns, len(b.pubs))
	}
}

func TestExchangeDeclare(t *testing.T) {
	b := newBroker(t)
	for _, noWait := range []bool{false, true} {
		p := mustNew(t, Config{URL: b.url("", ""), Exchange: "events", ExchangeType: "topic",
			Durable: true, AutoDeleted: true, NoWait: noWait, PublisherConfirms: true})
		for i := 0; i < 2; i++ {
			if err := p.Publish(ctx5(t), "bucket.put", "", []byte("x")); err != nil {
				t.Fatal(err)
			}
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	want := []declared{{"events", "topic", 2 | 4}, {"events", "topic", 2 | 4 | 16}}
	if fmt.Sprint(b.declares) != fmt.Sprint(want) {
		t.Errorf("declares %v, want %v", b.declares, want)
	}
	if b.pubs[0].exchange != "events" {
		t.Errorf("published to %q", b.pubs[0].exchange)
	}
}

func TestLargeBodySplit(t *testing.T) {
	b := newBroker(t, func(b *broker) { b.frameMax = 4096 })
	p := mustNew(t, Config{URL: b.url("", ""), PublisherConfirms: true})
	body := make([]byte, 10000)
	rand.Read(body)
	if err := p.Publish(ctx5(t), "q", "application/octet-stream", body); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if got := b.pubs[0]; got.bodyFrames != 3 || !bytes.Equal(got.body, body) {
		t.Errorf("body frames %d, body equal %v", got.bodyFrames, bytes.Equal(got.body, body))
	}
	if b.tuneOK[0][1] != 4096 {
		t.Errorf("frame_max %d", b.tuneOK[0][1])
	}
}

func TestChannelCloseThenReconnect(t *testing.T) {
	for _, confirms := range []bool{true, false} {
		t.Run(fmt.Sprint("confirms=", confirms), func(t *testing.T) {
			b := newBroker(t, func(b *broker) { b.missing["gone"] = true })
			p := mustNew(t, Config{URL: b.url("", ""), Exchange: "gone", PublisherConfirms: confirms})
			ctx := ctx5(t)
			err := p.Publish(ctx, "k", "", []byte("x"))
			var ae *Error
			if !errors.As(err, &ae) || ae.Op != "channel.close" || ae.Code != 404 || ae.ClassID != 60 || ae.MethodID != 40 {
				t.Fatalf("got %v", err)
			}
			if !strings.Contains(err.Error(), "404 NOT_FOUND - no exchange 'gone'") || !strings.Contains(err.Error(), "basic.publish") {
				t.Errorf("message %q", err)
			}
			b.lock(func() { delete(b.missing, "gone") })
			if err := p.Publish(ctx, "k", "", []byte("y")); err != nil {
				t.Fatal(err)
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.conns != 2 {
				t.Errorf("conns=%d, want a reconnect", b.conns)
			}
		})
	}
}

func TestMandatoryReturn(t *testing.T) {
	for _, confirms := range []bool{true, false} {
		b := newBroker(t, func(b *broker) { b.unroutable = true })
		p := mustNew(t, Config{URL: b.url("", ""), Exchange: "ex", Mandatory: true, PublisherConfirms: confirms})
		ctx := ctx5(t)
		err := p.Publish(ctx, "nowhere", "", []byte("x"))
		var ae *Error
		if !errors.As(err, &ae) || ae.Op != "basic.return" || ae.Code != 312 || ae.RoutingKey != "nowhere" {
			t.Fatalf("confirms=%v: got %v", confirms, err)
		}
		b.lock(func() { b.unroutable = false })
		if err := p.Publish(ctx, "somewhere", "", []byte("x")); err != nil {
			t.Fatal(err)
		}
		b.mu.Lock()
		if b.conns != 1 || !b.pubs[0].mandatory {
			t.Errorf("conns=%d mandatory=%v", b.conns, b.pubs[0].mandatory)
		}
		b.mu.Unlock()
	}
}

func TestBadCredentials(t *testing.T) {
	b := newBroker(t)
	p := mustNew(t, Config{URL: b.url("guest:wrong", "")})
	err := p.Publish(ctx5(t), "q", "", []byte("x"))
	var ae *Error
	if !errors.As(err, &ae) || ae.Op != "connection.close" || ae.Code != 403 || !strings.Contains(err.Error(), "ACCESS_REFUSED") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), "wrong") {
		t.Errorf("the error leaks the password: %v", err)
	}
}

func TestContextDeadline(t *testing.T) {
	b := newBroker(t, func(b *broker) { b.silent = true })
	p := mustNew(t, Config{URL: b.url("", ""), PublisherConfirms: true})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := p.Publish(ctx, "q", "", []byte("x")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v", d)
	}
	b.lock(func() { b.silent = false })
	if err := p.Publish(ctx5(t), "q", "", []byte("y")); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	if b.conns != 2 {
		t.Errorf("conns=%d, want a reconnect after the timeout", b.conns)
	}
	b.mu.Unlock()

	// A server that accepts but never answers the handshake.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	q := mustNew(t, Config{URL: "amqp://" + ln.Addr().String()})
	ctx, cancel = context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := q.Publish(ctx, "q", "", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("handshake: got %v", err)
	}
}

func TestHeartbeats(t *testing.T) {
	b := newBroker(t, func(b *broker) { b.heartbeat = 1 })
	p := mustNew(t, Config{URL: b.url("", "")})
	if err := p.Publish(ctx5(t), "q", "", []byte("x")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1300 * time.Millisecond)
	b.mu.Lock()
	n, tune := b.heartbeats, b.tuneOK[0]
	b.mu.Unlock()
	if n < 1 || tune[2] != 1 {
		t.Errorf("heartbeats=%d tune-ok heartbeat=%d", n, tune[2])
	}
	if err := p.Publish(ctx5(t), "q", "", []byte("y")); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentPublish(t *testing.T) {
	b := newBroker(t)
	p := mustNew(t, Config{URL: b.url("", ""), PublisherConfirms: true})
	ctx := ctx5(t)
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 4; j++ {
				if err := p.Publish(ctx, "q", "", []byte("x")); err != nil {
					errs <- err
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conns != 1 || len(b.pubs) != 64 {
		t.Errorf("conns=%d pubs=%d", b.conns, len(b.pubs))
	}
}

func TestCloseThenPublish(t *testing.T) {
	b := newBroker(t)
	p := mustNew(t, Config{URL: b.url("", "")})
	if err := p.Publish(ctx5(t), "q", "", nil); err != nil {
		t.Fatal(err)
	}
	p.Close()
	p.Close()
	if err := p.Publish(ctx5(t), "q", "", nil); err != nil {
		t.Fatal(err)
	}
}

func TestParseURL(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want endpoint
	}{
		{"amqp://h", endpoint{addr: "h:5672", host: "h", vhost: "/", user: "guest", pass: "guest"}},
		{"amqp://h/", endpoint{addr: "h:5672", host: "h", vhost: "/", user: "guest", pass: "guest"}},
		{"amqps://u:p@h/", endpoint{addr: "h:5671", host: "h", vhost: "/", user: "u", pass: "p", tls: true}},
		{"amqp://u%40x:p%3Aw%2F@h:1234/%2f", endpoint{addr: "h:1234", host: "h", vhost: "/", user: "u@x", pass: "p:w/", tls: false}},
		{"amqp://u@[::1]/prod%20eu", endpoint{addr: "[::1]:5672", host: "::1", vhost: "prod eu", user: "u", pass: ""}},
		{"amqp:///v", endpoint{addr: "localhost:5672", host: "localhost", vhost: "v", user: "guest", pass: "guest"}},
	} {
		got, err := parseURL(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("%s: %+v %v, want %+v", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"http://h", "amqp://h/a/b", "amqp:h", "amqp://u:secret@h:x/"} {
		_, err := parseURL(bad)
		if err == nil {
			t.Errorf("%s: no error", bad)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: error leaks the password: %v", bad, err)
		}
	}
}

func TestNewValidation(t *testing.T) {
	for _, c := range []Config{
		{},
		{URL: "amqp://h", ExchangeType: "topic"},
		{URL: "amqp://h", Exchange: "x", ExchangeType: "bogus"},
		{URL: "amqp://h", DeliveryMode: 3},
		{URL: "amqp://h", Exchange: strings.Repeat("x", 256)},
		{URL: "amqp://h", TLS: &tls.Config{}},
	} {
		if _, err := New(c); err == nil {
			t.Errorf("%+v: no error", c)
		}
	}
	p, err := New(Config{URL: "amqps://broker.example/"})
	if err != nil || p.tls.ServerName != "broker.example" {
		t.Fatalf("amqps: %v", err)
	}
	if _, err := New(Config{URL: "amqp://h", Exchange: "x", ExchangeType: "x-delayed-message"}); err != nil {
		t.Error(err)
	}
	if err := p.Publish(context.Background(), strings.Repeat("k", 256), "", nil); err == nil {
		t.Error("long routing key accepted")
	}
}
