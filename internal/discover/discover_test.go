// SPDX-License-Identifier: MIT OR Apache-2.0

package discover

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestBeaconAndCode(t *testing.T) {
	b := Beacon{V: 1, ID: "abc", URL: "https://10.0.0.5:9000", FP: "ff00", Name: "n5", Drives: []string{"/data1"}, Version: "v1"}
	got, ok := Decode(b.Encode())
	if !ok || got.ID != "abc" || got.Drives[0] != "/data1" {
		t.Fatalf("decode: %+v %v", got, ok)
	}
	for _, bad := range []string{`{}`, `{"pinion":"pair","v":2}`, `{"pinion":"pair","v":1,"id":"x","fp":"y","url":"http://a"}`, `garbage`} {
		if _, ok := Decode([]byte(bad)); ok {
			t.Errorf("decoded %s", bad)
		}
	}
	c := Code("00112233")
	if len(c) != 6 || c != Code("00112233") || c == Code("00112234") {
		t.Fatalf("code %s", c)
	}
	if NormalizeCode(" 482-913 ") != "482913" || FormatCode("482913") != "482 913" {
		t.Fatal("code formatting")
	}
	a := NewAdopt("tok", c)
	if a.Verify(c) != nil || a.Verify("000000") == nil || (Adopt{Token: "other", MAC: a.MAC}).Verify(c) == nil {
		t.Fatal("adopt verification")
	}
}

func TestListenerExpires(t *testing.T) {
	l := NewListener()
	l.TTL = 50 * time.Millisecond
	l.Add(Beacon{ID: "a", Name: "a"}, "x", false)
	l.Add(Beacon{ID: "b", Name: "b"}, "y", true)
	if len(l.List()) != 2 {
		t.Fatal("list")
	}
	time.Sleep(80 * time.Millisecond)
	if ls := l.List(); len(ls) != 1 || ls[0].ID != "b" {
		t.Fatalf("after the TTL: %+v (a server found by address stays longer)", ls)
	}
}

// Announcements reach a listener on the same machine (skipped where the
// network has no multicast).
func TestBroadcastOf(t *testing.T) {
	for in, want := range map[string]string{
		"192.168.1.23/24": "192.168.1.255",
		"172.25.0.3/16":   "172.25.255.255",
		"10.1.2.3/8":      "10.255.255.255",
		"10.0.0.5/30":     "10.0.0.7",
		"10.0.0.5/31":     "<nil>",
		"10.0.0.5/32":     "<nil>",
		"fd00::1/64":      "<nil>",
	} {
		ip, n, err := net.ParseCIDR(in)
		if err != nil {
			t.Fatal(err)
		}
		n.IP = ip
		if got := broadcastOf(n).String(); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func TestAnnounceAndListen(t *testing.T) {
	l := NewListener()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	go l.Run(ctx, nil)
	b := Beacon{V: 1, ID: "multicast-test", URL: "https://127.0.0.1:9000", FP: "ab", Name: "mc", Version: "v"}
	go Announce(ctx, b, 300*time.Millisecond, nil)
	for ctx.Err() == nil {
		if s, ok := l.Get("multicast-test"); ok {
			if !strings.HasPrefix(s.URL, "https://") || !strings.HasSuffix(s.URL, ":9000") {
				t.Fatalf("url %s", s.URL)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Skip("no multicast on this machine's network")
}

// A waiting server is found by address, refuses a wrong code and takes the
// token from a cluster that knows its code; its identity (and code) stays
// the same across restarts.
func TestProbeAndDeliver(t *testing.T) {
	dir := t.TempDir()
	id, err := LoadIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	again, err := LoadIdentity(dir)
	if err != nil || again.FP != id.FP {
		t.Fatal("the identity changed")
	}
	w := NewWaiter(id, Beacon{Name: "new", Drives: []string{"/data1", "/data2"}, Version: "v9"})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: w, TLSConfig: &tls.Config{Certificates: []tls.Certificate{id.Cert}}}
	go hs.ServeTLS(ln, "", "")
	defer hs.Close()
	ctx := context.Background()
	b, err := Probe(ctx, ln.Addr().String())
	if err != nil || b.FP != id.FP || b.Name != "new" || len(b.Drives) != 2 || !strings.HasPrefix(b.URL, "https://127.0.0.1:") {
		t.Fatalf("probe: %+v %v", b, err)
	}
	if err := Deliver(ctx, b, "000000", "tok"); err != ErrBadCode && Code(id.FP) != "000000" {
		t.Fatalf("a wrong code: %v", err)
	}
	// A certificate that is not the announced one is refused.
	other := b
	other.FP = strings.Repeat("0", 64)
	if err := Deliver(ctx, other, Code(other.FP), "tok"); err == nil {
		t.Fatal("delivered to another certificate")
	}
	if err := Deliver(ctx, b, FormatCode(id.Code()), "the-token"); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	wctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if tok, err := w.Wait(wctx); err != nil || tok != "the-token" {
		t.Fatalf("wait: %q %v", tok, err)
	}
}
