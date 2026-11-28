// SPDX-License-Identifier: MIT OR Apache-2.0

package nats

import (
	"bufio"
	"context"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

// mockServer speaks enough of the NATS protocol to check what a publisher
// sends; it records published payloads and answers PINGs.
func mockServer(t *testing.T, token string) (string, chan string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got := make(chan string, 10)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				io.WriteString(c, `INFO {"server_id":"mock","auth_required":true,"max_payload":1048576}`+"\r\n")
				r := bufio.NewReader(c)
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					line = strings.TrimRight(line, "\r\n")
					switch {
					case strings.HasPrefix(line, "CONNECT "):
						if !strings.Contains(line, `"auth_token":"`+token+`"`) {
							io.WriteString(c, "-ERR 'Authorization Violation'\r\n")
							return
						}
					case line == "PING":
						io.WriteString(c, "PONG\r\n")
					case strings.HasPrefix(line, "PUB "):
						f := strings.Fields(line)
						n := 0
						for _, ch := range f[len(f)-1] {
							n = n*10 + int(ch-'0')
						}
						buf := make([]byte, n+2)
						io.ReadFull(r, buf)
						got <- f[1] + " " + string(buf[:n])
					}
				}
			}(c)
		}
	}()
	return ln.Addr().String(), got
}

func TestPublishAndAuth(t *testing.T) {
	addr, got := mockServer(t, "s3cret")
	ctx := context.Background()
	p, _ := New(Config{Address: addr, Token: "s3cret"})
	defer p.Close()
	if err := p.Publish(ctx, "pinion.events", []byte(`{"k":1}`)); err != nil {
		t.Fatal(err)
	}
	if m := <-got; m != `pinion.events {"k":1}` {
		t.Fatalf("got %q", m)
	}
	bad, _ := New(Config{Address: addr, Token: "wrong"})
	if err := bad.Publish(ctx, "x", []byte("y")); err == nil || !strings.Contains(err.Error(), "Authorization") {
		t.Fatalf("bad token: %v", err)
	}
	if err := p.Publish(ctx, "bad subject", nil); err == nil {
		t.Fatal("invalid subject accepted")
	}
}

// TestRealServer runs against nats-server when PINION_NATS_E2E is set
// (e.g. docker run -p 4222:4222 nats -js).
func TestRealServer(t *testing.T) {
	addr := os.Getenv("PINION_NATS_E2E")
	if addr == "" {
		t.Skip("set PINION_NATS_E2E=host:port to test against nats-server")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	core, _ := New(Config{Address: addr})
	defer core.Close()
	if err := core.Publish(ctx, "pinion.core", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	js, _ := New(Config{Address: addr, JetStream: true})
	defer js.Close()
	if err := js.Publish(ctx, "nostream.subject", []byte("x")); err == nil {
		t.Fatal("JetStream publish without a stream succeeded")
	}
	// Create a stream through the JetStream API, then publish into it.
	if err := js.Publish(ctx, "$JS.API.STREAM.CREATE.PINIONE2E", []byte(`{"name":"PINIONE2E","subjects":["pinion.e2e.>"]}`)); err != nil {
		t.Fatalf("create stream: %v", err)
	}
	for i := 0; i < 3; i++ {
		if err := js.Publish(ctx, "pinion.e2e.events", []byte(`{"n":1}`)); err != nil {
			t.Fatalf("JetStream publish: %v", err)
		}
	}
}
