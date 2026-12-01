// SPDX-License-Identifier: MIT OR Apache-2.0

package amqp

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"
)

// rawConn is a second connection that declares, binds and reads a queue
// with the package's frame helpers (the publisher has no consumer side).
type rawConn struct {
	t        *testing.T
	c        *conn
	deadline time.Time
}

func dialRaw(t *testing.T, ctx context.Context, u string) *rawConn {
	p, err := New(Config{URL: u})
	if err != nil {
		t.Fatal(err)
	}
	c, err := p.dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := &rawConn{t: t, c: c, deadline: time.Now().Add(30 * time.Second)}
	c.nc.SetDeadline(r.deadline)
	t.Cleanup(func() { c.closeSync(); c.nc.Close() })
	return r
}

func (r *rawConn) call(id uint32, args enc, want uint32) *dec {
	r.t.Helper()
	if err := r.c.send(methodFrame(1, id, args), r.deadline); err != nil {
		r.t.Fatal(err)
	}
	d, err := r.c.expect(want, r.deadline)
	if err != nil {
		r.t.Fatalf("%s: %v", methodName(id), err)
	}
	return d
}

// queue declares an exclusive server-named queue bound to exchange.
func (r *rawConn) queue(exchange, key string) string {
	var a enc
	a.u16(0)
	a.shortstr("")
	a.u8(4 | 8) // exclusive, auto-delete
	a.u32(0)
	name := r.call(50<<16|10, a, 50<<16|11).shortstr()
	var b enc
	b.u16(0)
	b.shortstr(name)
	b.shortstr(exchange)
	b.shortstr(key)
	b.u8(0)
	b.u32(0)
	r.call(50<<16|20, b, 50<<16|21)
	return name
}

func (r *rawConn) deleteExchange(name string) {
	var a enc
	a.u16(0)
	a.shortstr(name)
	a.u8(0)
	r.call(40<<16|20, a, 40<<16|21)
}

type message struct {
	key, contentType string
	mode             uint8
	body             []byte
}

// get fetches one message with basic.get (no-ack).
func (r *rawConn) get(queue string) message {
	r.t.Helper()
	for try := 0; try < 20; try++ {
		var a enc
		a.u16(0)
		a.shortstr(queue)
		a.u8(1)
		if err := r.c.send(methodFrame(1, 60<<16|70, a), r.deadline); err != nil {
			r.t.Fatal(err)
		}
		id, d, err := r.c.readMethod(r.deadline)
		if err != nil {
			r.t.Fatal(err)
		}
		if id == 60<<16|72 { // get-empty
			time.Sleep(100 * time.Millisecond)
			continue
		}
		if id != 60<<16|71 {
			r.t.Fatalf("basic.get: got %s", methodName(id))
		}
		d.u64()
		d.u8()
		d.shortstr()
		m := message{key: d.shortstr()}
		f, err := readFrame(r.c.r, r.c.frameMax)
		if err != nil || f.typ != frameHeader {
			r.t.Fatalf("content header: %v %d", err, f.typ)
		}
		h := &dec{b: f.payload}
		h.u16()
		h.u16()
		size := h.u64()
		flags := h.u16()
		if flags&0x8000 != 0 {
			m.contentType = h.shortstr()
		}
		if flags&0x1000 != 0 {
			m.mode = h.u8()
		}
		for uint64(len(m.body)) < size {
			f, err := readFrame(r.c.r, r.c.frameMax)
			if err != nil || f.typ != frameBody {
				r.t.Fatalf("body: %v %d", err, f.typ)
			}
			m.body = append(m.body, f.payload...)
		}
		return m
	}
	r.t.Fatalf("queue %s stayed empty", queue)
	return message{}
}

// TestRealBroker runs against a real RabbitMQ when PINION_AMQP_E2E is set
// (e.g. docker run -p 5672:5672 rabbitmq:3 and
// PINION_AMQP_E2E=amqp://guest:guest@localhost:5672/).
func TestRealBroker(t *testing.T) {
	u := os.Getenv("PINION_AMQP_E2E")
	if u == "" {
		t.Skip("set PINION_AMQP_E2E=amqp://guest:guest@host:5672/ to test against a real broker")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	ex := "pinion-e2e-" + strconv.FormatInt(time.Now().UnixNano(), 36)

	// Declare a topic exchange; an unroutable message is still confirmed.
	p, err := New(Config{URL: u, Exchange: ex, ExchangeType: "topic", PublisherConfirms: true})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if err := p.Publish(ctx, "warmup", "text/plain", []byte("x")); err != nil {
		t.Fatalf("declare and publish: %v", err)
	}
	raw := dialRaw(t, ctx, u)
	defer raw.deleteExchange(ex)
	q := raw.queue(ex, "bucket.#")

	// Small and multi-frame bodies arrive intact (frame_max is 128 KiB).
	big := make([]byte, 300<<10)
	rand.Read(big)
	for _, body := range [][]byte{[]byte(`{"EventName":"s3:ObjectCreated:Put"}`), big} {
		if err := p.Publish(ctx, "bucket.put", "application/json", body); err != nil {
			t.Fatal(err)
		}
		m := raw.get(q)
		if m.key != "bucket.put" || m.contentType != "application/json" || m.mode != 2 || !bytes.Equal(m.body, body) {
			t.Fatalf("got key=%q type=%q mode=%d len=%d", m.key, m.contentType, m.mode, len(m.body))
		}
	}

	// Without confirms the basic.qos round trip still delivers in order.
	nc, _ := New(Config{URL: u, Exchange: ex, DeliveryMode: 1})
	defer nc.Close()
	if err := nc.Publish(ctx, "bucket.delete", "", []byte("gone")); err != nil {
		t.Fatal(err)
	}
	if m := raw.get(q); m.mode != 1 || string(m.body) != "gone" {
		t.Fatalf("no-confirm message %+v", m)
	}

	// Mandatory: an unroutable message is returned; the connection stays.
	mp, _ := New(Config{URL: u, Exchange: ex, Mandatory: true, PublisherConfirms: true})
	defer mp.Close()
	var ae *Error
	if err := mp.Publish(ctx, "nobody.listens", "", []byte("x")); !errors.As(err, &ae) || ae.Code != 312 {
		t.Fatalf("mandatory: %v", err)
	}
	if err := mp.Publish(ctx, "bucket.mandatory", "", []byte("routed")); err != nil {
		t.Fatal(err)
	}
	raw.get(q)

	// A missing exchange closes the channel with 404; once it exists the
	// next Publish reconnects.
	missing := ex + "-later"
	lp, _ := New(Config{URL: u, Exchange: missing, PublisherConfirms: true})
	defer lp.Close()
	err = lp.Publish(ctx, "k", "", []byte("x"))
	if !errors.As(err, &ae) || ae.Code != 404 || ae.Op != "channel.close" {
		t.Fatalf("missing exchange: %v", err)
	}
	t.Logf("missing exchange: %v", err)
	dp, _ := New(Config{URL: u, Exchange: missing, ExchangeType: "fanout", PublisherConfirms: true})
	defer dp.Close()
	if err := dp.Publish(ctx, "k", "", []byte("declare")); err != nil {
		t.Fatal(err)
	}
	defer raw.deleteExchange(missing)
	if err := lp.Publish(ctx, "k", "", []byte("x")); err != nil {
		t.Fatalf("after reconnect: %v", err)
	}

	// Redeclaring with other flags is 406 PRECONDITION_FAILED.
	rp, _ := New(Config{URL: u, Exchange: ex, ExchangeType: "direct"})
	if err = rp.Publish(ctx, "k", "", nil); !errors.As(err, &ae) || ae.Code != 406 {
		t.Fatalf("redeclare: %v", err)
	}
	t.Logf("redeclare: %v", err)

	// Bad credentials and an unknown vhost.
	pu, _ := url.Parse(u)
	pu.User = url.UserPassword("guest", "definitely-wrong")
	bp, _ := New(Config{URL: pu.String()})
	if err = bp.Publish(ctx, "k", "", nil); !errors.As(err, &ae) || ae.Code != 403 {
		t.Fatalf("bad credentials: %v", err)
	}
	t.Logf("bad credentials: %v", err)
	pu, _ = url.Parse(u)
	pu.Path = "/no-such-vhost"
	vp, _ := New(Config{URL: pu.String()})
	if err = vp.Publish(ctx, "k", "", nil); !errors.As(err, &ae) || ae.Code != 530 {
		t.Fatalf("unknown vhost: %v", err)
	}
	t.Logf("unknown vhost: %v", err)
}
