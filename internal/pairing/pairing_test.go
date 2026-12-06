// SPDX-License-Identifier: MIT OR Apache-2.0

package pairing

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

func TestCodeFormat(t *testing.T) {
	c := NewCode()
	if len(c) != CodeLen {
		t.Fatalf("code %q", c)
	}
	f := Format(c)
	if len(f) != CodeLen+3 || strings.Count(f, "-") != 3 {
		t.Fatalf("formatted %q", f)
	}
	for _, in := range []string{f, strings.ToLower(f), strings.ReplaceAll(f, "-", " "), c} {
		if got, ok := Normalize(in); !ok || got != c {
			t.Fatalf("Normalize(%q) = %q, %v", in, got, ok)
		}
	}
	if got, ok := Normalize("ABCD-EFGH-JKMN-PQRO"); !ok || got != "ABCDEFGHJKMNPQR0" {
		t.Fatalf("O is read as 0: %q %v", got, ok)
	}
	for _, bad := range []string{"", "ABC", "ABCD-EFGH-JKMN-PQRSX", "ABCD-EFGH-JKMN-PQR!"} {
		if _, ok := Normalize(bad); ok {
			t.Fatalf("Normalize(%q) accepted", bad)
		}
	}
}

func TestParse(t *testing.T) {
	c := NewCode()
	for in, want := range map[string]string{
		Format(c):                               "",
		"http://10.0.0.8:9100 " + Format(c):     "http://10.0.0.8:9100",
		Format(c) + "  10.0.0.8":                "10.0.0.8",
		"nas.local:9000\t" + Format(c):          "nas.local:9000",
		strings.ReplaceAll(Format(c), "-", " "): "",
	} {
		addr, code, err := Parse(in)
		if err != nil || code != c || addr != want {
			t.Fatalf("Parse(%q) = %q, %q, %v", in, addr, code, err)
		}
	}
	if _, _, err := Parse("10.0.0.8"); err == nil {
		t.Fatal("an address alone is accepted")
	}
}

func TestCandidates(t *testing.T) {
	for in, want := range map[string]string{
		"10.0.0.8":            "https://10.0.0.8:9000 http://10.0.0.8:9000",
		"nas:9100":            "https://nas:9100 http://nas:9100",
		"http://nas:9100/":    "http://nas:9100",
		"HTTPS://[::1]:9000":  "https://[::1]:9000",
		"https://nas.example": "https://nas.example:9000",
	} {
		got, err := candidates(in)
		if err != nil || strings.Join(got, " ") != want {
			t.Fatalf("candidates(%q) = %v, %v", in, got, err)
		}
	}
}

func TestSealOpen(t *testing.T) {
	k := Derive(NewCode())
	env, err := k.Seal(HelloRequest{Nonce: "n1"}, adHello)
	if err != nil {
		t.Fatal(err)
	}
	var got HelloRequest
	if err := k.Open(env, adHello, &got); err != nil || got.Nonce != "n1" {
		t.Fatalf("open: %v %+v", err, got)
	}
	// Another purpose, another code, a changed box: refused.
	if err := k.Open(env, adAccept, &got); !errors.Is(err, ErrBadCode) {
		t.Fatalf("other purpose: %v", err)
	}
	other := Derive(NewCode())
	if other.ID == k.ID {
		t.Fatal("two codes share an ID")
	}
	env2 := env
	env2.ID = other.ID
	if err := other.Open(env2, adHello, &got); !errors.Is(err, ErrBadCode) {
		t.Fatalf("other code: %v", err)
	}
	b := []byte(env.Box)
	b[len(b)-2] ^= 1
	if err := k.Open(Envelope{ID: k.ID, Box: string(b)}, adHello, &got); !errors.Is(err, ErrBadCode) {
		t.Fatalf("changed box: %v", err)
	}
}

func TestCodes(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	var c Codes
	c.Now = func() time.Time { return now }
	if _, _, _, ok := c.Current(); ok {
		t.Fatal("a code before New")
	}
	code, exp := c.New()
	if !exp.Equal(now.Add(TTL)) {
		t.Fatalf("expires %v", exp)
	}
	k := Derive(code)
	env, _ := k.Seal(HelloRequest{Nonce: "a"}, adHello)
	if _, _, err := c.OpenHello(env); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.OpenHello(env); !errors.Is(err, ErrReplay) {
		t.Fatalf("replay: %v", err)
	}
	// Wrong codes: the fifth discards the code.
	bad := Derive(NewCode())
	for i := 0; i < MaxFailures; i++ {
		e, _ := bad.Seal(HelloRequest{Nonce: "x"}, adHello)
		e.ID = k.ID
		if _, _, err := c.OpenHello(e); !errors.Is(err, ErrBadCode) {
			t.Fatalf("wrong code %d: %v", i, err)
		}
	}
	env, _ = k.Seal(HelloRequest{Nonce: "b"}, adHello)
	if _, _, err := c.OpenHello(env); !errors.Is(err, ErrNoCode) {
		t.Fatalf("after %d wrong codes: %v", MaxFailures, err)
	}
	// Expiry and Consume.
	code, _ = c.New()
	k = Derive(code)
	now = now.Add(TTL)
	env, _ = k.Seal(AcceptRequest{Nonce: "c"}, adAccept)
	if _, _, err := c.OpenAccept(env); !errors.Is(err, ErrNoCode) {
		t.Fatalf("expired: %v", err)
	}
	code, _ = c.New()
	k = Derive(code)
	env, _ = k.Seal(AcceptRequest{Nonce: "d", Buckets: []string{"photos"}}, adAccept)
	req, got, err := c.OpenAccept(env)
	if err != nil || req.Buckets[0] != "photos" {
		t.Fatalf("accept: %v %+v", err, req)
	}
	c.Consume(got)
	if _, _, _, ok := c.Current(); ok {
		t.Fatal("the code is still active after Consume")
	}
}

func TestFindLoopback(t *testing.T) {
	ln, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Skip(err)
	}
	port := ln.LocalAddr().(*net.UDPAddr).Port
	ln.Close()
	k := Derive(NewCode())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	id := k.ID
	go Respond(ctx, port, func() string { return id }, func() string { return "http://0.0.0.0:9100" }, nil)
	time.Sleep(100 * time.Millisecond)
	to := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
	got := Find(context.Background(), k, 3*time.Second, to)
	if len(got) == 0 || got[0] != "http://127.0.0.1:9100" {
		t.Fatalf("found %v", got)
	}
	// Another code: no answer.
	if got := Find(context.Background(), Derive(NewCode()), 700*time.Millisecond, to); len(got) != 0 {
		t.Fatalf("another code found %v", got)
	}
}
