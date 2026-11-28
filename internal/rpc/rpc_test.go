// SPDX-License-Identifier: MIT OR Apache-2.0

package rpc

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/paps-jp/pinion/internal/proto"
)

func startH2C(t *testing.T, h http.Handler) *httptest.Server {
	ts := httptest.NewUnstartedServer(h)
	ts.Config.Protocols = new(http.Protocols)
	ts.Config.Protocols.SetHTTP1(true)
	ts.Config.Protocols.SetUnencryptedHTTP2(true)
	ts.Start()
	t.Cleanup(ts.Close)
	return ts
}

func TestRPC(t *testing.T) {
	key := Key("ak", "sk")
	s := NewServer(key)
	s.Unary("/pinion.test.v1.T/Echo", func(ctx context.Context, req []byte) ([]byte, error) {
		var name string
		proto.Decode(req, func(f proto.Field) error {
			if f.Num == 1 {
				name = f.String()
			}
			return nil
		})
		if name == "" {
			return nil, Errorf(NotFound, "no name")
		}
		e := proto.NewEncoder(32)
		e.String(1, "hello "+name)
		return e.Bytes(), nil
	})
	s.Handle("/pinion.test.v1.T/Sum", func(st *Stream) error {
		total := 0
		for {
			m, err := st.Recv()
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
			total += len(m)
		}
		e := proto.NewEncoder(8)
		e.Uint64(1, uint64(total))
		return st.Send(e.Bytes())
	})
	s.Handle("/pinion.test.v1.T/Count", func(st *Stream) error {
		if _, err := st.Recv(); err != nil {
			return err
		}
		for i := 0; i < 3; i++ {
			if err := st.Send(bytes.Repeat([]byte{byte(i)}, 100000)); err != nil {
				return err
			}
		}
		return Errorf(AlreadyExists, "done with a status")
	})
	ts := startH2C(t, s)
	ctx := context.Background()
	c := NewClient(ts.URL, key, NewTransport(nil))

	e := proto.NewEncoder(8)
	e.String(1, "node")
	resp, err := c.Unary(ctx, "/pinion.test.v1.T/Echo", e.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	var got string
	proto.Decode(resp, func(f proto.Field) error { got = f.String(); return nil })
	if got != "hello node" {
		t.Fatalf("echo: %q", got)
	}
	if _, err := c.Unary(ctx, "/pinion.test.v1.T/Echo", nil); Code(err) != NotFound {
		t.Fatalf("status: %v", err)
	}
	if _, err := c.Unary(ctx, "/pinion.test.v1.T/Nope", nil); Code(err) != 12 {
		t.Fatalf("unknown method: %v", err)
	}
	bad := NewClient(ts.URL, Key("ak", "other"), NewTransport(nil))
	if _, err := bad.Unary(ctx, "/pinion.test.v1.T/Echo", e.Bytes()); Code(err) != Unauthenticated {
		t.Fatalf("bad key: %v", err)
	}

	cs, err := c.SendStream(ctx, "/pinion.test.v1.T/Sum")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		if err := cs.Send(make([]byte, 64<<10)); err != nil {
			t.Fatal(err)
		}
	}
	resp, err = cs.CloseAndRecv()
	if err != nil {
		t.Fatal(err)
	}
	var sum uint64
	proto.Decode(resp, func(f proto.Field) error { sum = f.U; return nil })
	if sum != 50*64<<10 {
		t.Fatalf("sum %d", sum)
	}

	ss, err := c.RecvStream(ctx, "/pinion.test.v1.T/Count", []byte{1})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for {
		m, err := ss.Recv()
		if err != nil {
			if Code(err) != AlreadyExists {
				t.Fatalf("stream end: %v", err)
			}
			break
		}
		if len(m) != 100000 {
			t.Fatal("short message")
		}
		n++
	}
	ss.Close()
	if n != 3 {
		t.Fatalf("got %d messages", n)
	}

	// A node that is down is Unavailable.
	ts.Close()
	if _, err := c.Unary(ctx, "/pinion.test.v1.T/Echo", e.Bytes()); Code(err) != Unavailable {
		t.Fatalf("down: %v", err)
	}
	var re *Error
	if !errors.As(err, &re) && err != nil {
		t.Fatal("not an *Error")
	}
}
