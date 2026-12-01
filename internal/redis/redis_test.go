// SPDX-License-Identifier: MIT OR Apache-2.0

package redis

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeServer speaks enough RESP2 to stand in for Redis: AUTH (password or
// ACL user), SELECT, PING, HSET, HDEL, RPUSH and BLPOP (which only waits),
// with the data in memory.
type fakeServer struct {
	addr string
	user string // "" means the default user
	pass string // "" means no authentication
	done chan struct{}

	mu       sync.Mutex
	hashes   map[string]map[string]string // keyed "db/key"
	lists    map[string][]string
	log      []string // commands as received, arguments joined by spaces
	conns    []net.Conn
	accepted int
}

func startFake(t *testing.T, user, pass string, tlsCfg *tls.Config) *fakeServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeServer{addr: ln.Addr().String(), user: user, pass: pass, done: make(chan struct{}),
		hashes: map[string]map[string]string{}, lists: map[string][]string{}}
	if tlsCfg != nil {
		ln = tls.NewListener(ln, tlsCfg)
	}
	t.Cleanup(func() {
		close(f.done)
		ln.Close()
		f.drop()
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.accepted++
			f.conns = append(f.conns, c)
			f.mu.Unlock()
			go f.serve(c)
		}
	}()
	return f
}

// drop closes every client connection, as a restarting server would.
func (f *fakeServer) drop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.conns {
		c.Close()
	}
	f.conns = nil
}

func (f *fakeServer) stats() (accepted int, log []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.accepted, append([]string(nil), f.log...)
}

func (f *fakeServer) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	s := &session{authed: f.pass == ""}
	for {
		args, err := readCommand(r)
		if err != nil {
			return
		}
		if _, err := io.WriteString(c, f.exec(s, args)); err != nil {
			return
		}
	}
}

// readCommand reads one command sent as a RESP array of bulk strings.
func readCommand(r *bufio.Reader) ([]string, error) {
	header := func(prefix byte) (int, error) {
		line, err := r.ReadString('\n')
		if err != nil {
			return 0, err
		}
		if len(line) < 4 || line[0] != prefix || !strings.HasSuffix(line, "\r\n") {
			return 0, fmt.Errorf("unexpected line %q", line)
		}
		return strconv.Atoi(line[1 : len(line)-2])
	}
	n, err := header('*')
	if err != nil || n < 1 {
		return nil, fmt.Errorf("bad array header: %v", err)
	}
	args := make([]string, n)
	for i := range args {
		size, err := header('$')
		if err != nil || size < 0 {
			return nil, fmt.Errorf("bad bulk header: %v", err)
		}
		buf := make([]byte, size+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		if string(buf[size:]) != "\r\n" {
			return nil, errors.New("bulk string not followed by CRLF")
		}
		args[i] = string(buf[:size])
	}
	return args, nil
}

type session struct {
	authed bool
	db     int
}

func bulk(s string) string                            { return "$" + strconv.Itoa(len(s)) + "\r\n" + s + "\r\n" }
func integer(n int) string                            { return ":" + strconv.Itoa(n) + "\r\n" }
func (f *fakeServer) key(s *session, k string) string { return strconv.Itoa(s.db) + "/" + k }

const wrongType = "-WRONGTYPE Operation against a key holding the wrong kind of value\r\n"

func (f *fakeServer) exec(s *session, args []string) string {
	name := strings.ToUpper(args[0])
	wrongArgs := "-ERR wrong number of arguments for '" + strings.ToLower(name) + "' command\r\n"
	f.mu.Lock()
	f.log = append(f.log, strings.Join(args, " "))
	f.mu.Unlock()
	if name == "AUTH" {
		user, pass := "default", ""
		switch len(args) {
		case 2:
			pass = args[1]
			if f.pass == "" {
				return "-ERR AUTH <password> called without any password configured for the default user. Are you sure your configuration is correct?\r\n"
			}
		case 3:
			user, pass = args[1], args[2]
		default:
			return wrongArgs
		}
		want := f.user
		if want == "" {
			want = "default"
		}
		if user != want || pass != f.pass {
			return "-WRONGPASS invalid username-password pair or user is disabled.\r\n"
		}
		s.authed = true
		return "+OK\r\n"
	}
	if !s.authed {
		return "-NOAUTH Authentication required.\r\n"
	}
	if name == "BLPOP" {
		if len(args) < 3 {
			return wrongArgs
		}
		secs, _ := strconv.ParseFloat(args[len(args)-1], 64)
		select {
		case <-time.After(time.Duration(secs * float64(time.Second))):
		case <-f.done:
		}
		return "*-1\r\n"
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch name {
	case "PING":
		switch len(args) {
		case 1:
			return "+PONG\r\n"
		case 2:
			return bulk(args[1])
		}
		return wrongArgs
	case "SELECT":
		if len(args) != 2 {
			return wrongArgs
		}
		n, err := strconv.Atoi(args[1])
		if err != nil {
			return "-ERR value is not an integer or out of range\r\n"
		}
		if n < 0 || n > 15 {
			return "-ERR DB index is out of range\r\n"
		}
		s.db = n
		return "+OK\r\n"
	case "HSET":
		if len(args) < 4 || len(args)%2 != 0 {
			return wrongArgs
		}
		k := f.key(s, args[1])
		if _, ok := f.lists[k]; ok {
			return wrongType
		}
		h := f.hashes[k]
		if h == nil {
			h = map[string]string{}
			f.hashes[k] = h
		}
		added := 0
		for i := 2; i < len(args); i += 2 {
			if _, ok := h[args[i]]; !ok {
				added++
			}
			h[args[i]] = args[i+1]
		}
		return integer(added)
	case "HDEL":
		if len(args) < 3 {
			return wrongArgs
		}
		k := f.key(s, args[1])
		if _, ok := f.lists[k]; ok {
			return wrongType
		}
		h, removed := f.hashes[k], 0
		for _, field := range args[2:] {
			if _, ok := h[field]; ok {
				delete(h, field)
				removed++
			}
		}
		if h != nil && len(h) == 0 {
			delete(f.hashes, k)
		}
		return integer(removed)
	case "RPUSH":
		if len(args) < 3 {
			return wrongArgs
		}
		k := f.key(s, args[1])
		if _, ok := f.hashes[k]; ok {
			return wrongType
		}
		f.lists[k] = append(f.lists[k], args[2:]...)
		return integer(len(f.lists[k]))
	}
	return "-ERR unknown command '" + args[0] + "'\r\n"
}

func newClient(t *testing.T, cfg Config) *Client {
	t.Helper()
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func TestNewAddressForms(t *testing.T) {
	custom := &tls.Config{ServerName: "other"}
	for _, tc := range []struct {
		cfg              Config
		addr, user, pass string
		db               int
		serverName       string // "" means no TLS
	}{
		{cfg: Config{Address: "localhost"}, addr: "localhost:6379"},
		{cfg: Config{Address: " 10.0.0.1:6380 "}, addr: "10.0.0.1:6380"},
		{cfg: Config{Address: "::1"}, addr: "[::1]:6379"},
		{cfg: Config{Address: "[::1]:7000"}, addr: "[::1]:7000"},
		{cfg: Config{Address: "h", Password: "p", DB: 3}, addr: "h:6379", pass: "p", db: 3},
		{cfg: Config{Address: "redis://h"}, addr: "h:6379"},
		{cfg: Config{Address: "redis://[::1]:6390/"}, addr: "[::1]:6390"},
		{cfg: Config{Address: "redis://alice:p%40ss@h:6380/2"}, addr: "h:6380", user: "alice", pass: "p@ss", db: 2},
		{cfg: Config{Address: "redis://:secret@h/0"}, addr: "h:6379", pass: "secret"},
		{cfg: Config{Address: "redis://u:p@h/1", Username: "x", Password: "y", DB: 5}, addr: "h:6379", user: "x", pass: "y", db: 5},
		{cfg: Config{Address: "rediss://cache.example:6390"}, addr: "cache.example:6390", serverName: "cache.example"},
		{cfg: Config{Address: "h", TLS: &tls.Config{}}, addr: "h:6379", serverName: "h"},
		{cfg: Config{Address: "rediss://h", TLS: custom}, addr: "h:6379", serverName: "other"},
	} {
		c, err := New(tc.cfg)
		if err != nil {
			t.Errorf("%q: %v", tc.cfg.Address, err)
			continue
		}
		got := c.cfg
		if got.Address != tc.addr || got.Username != tc.user || got.Password != tc.pass || got.DB != tc.db {
			t.Errorf("%q: got %q user %q pass %q db %d, want %q %q %q %d", tc.cfg.Address,
				got.Address, got.Username, got.Password, got.DB, tc.addr, tc.user, tc.pass, tc.db)
		}
		switch {
		case tc.serverName == "" && c.tls != nil:
			t.Errorf("%q: TLS on", tc.cfg.Address)
		case tc.serverName != "" && (c.tls == nil || c.tls.ServerName != tc.serverName):
			t.Errorf("%q: want TLS with ServerName %q, got %+v", tc.cfg.Address, tc.serverName, c.tls)
		}
	}
	if custom.ServerName != "other" {
		t.Error("the caller's tls.Config was modified")
	}
}

func TestNewErrors(t *testing.T) {
	for _, cfg := range []Config{
		{},
		{Address: "http://h"},
		{Address: "redis://"},
		{Address: "redis://h/x"},
		{Address: "redis://h/-1"},
		{Address: "redis://h:99999"},
		{Address: "redis://h?db=1"},
		{Address: "h:abc"},
		{Address: "h:"},
		{Address: "h", DB: -1},
		{Address: "redis://u:topsecret@h/x"},
		{Address: "redis://u:topsecret@h:port/"},
	} {
		_, err := New(cfg)
		if err == nil {
			t.Errorf("%q: no error", cfg.Address)
			continue
		}
		if strings.Contains(err.Error(), "topsecret") {
			t.Errorf("%q: the error shows the password: %v", cfg.Address, err)
		}
	}
}

func TestCommands(t *testing.T) {
	f := startFake(t, "", "", nil)
	c := newClient(t, Config{Address: f.addr})
	ctx := context.Background()
	for _, tc := range []struct {
		args []string
		want Value
	}{
		{[]string{"PING"}, Value{Kind: '+', Str: "PONG"}},
		{[]string{"PING", "a\r\nb"}, Value{Kind: '$', Str: "a\r\nb"}},
		{[]string{"PING", ""}, Value{Kind: '$', Str: ""}},
		{[]string{"HSET", "h", "a", "1", "b", "x\r\n*1\r\n$4\r\nPING\r\n"}, Value{Kind: ':', Int: 2}},
		{[]string{"HSET", "h", "a", "2"}, Value{Kind: ':', Int: 0}},
		{[]string{"HDEL", "h", "a", "zz"}, Value{Kind: ':', Int: 1}},
		{[]string{"RPUSH", "l", "one", "two\r\n"}, Value{Kind: ':', Int: 2}},
		{[]string{"RPUSH", "l", "three"}, Value{Kind: ':', Int: 3}},
		{[]string{"BLPOP", "empty", "0.01"}, Value{Kind: '*', Null: true}},
	} {
		v, err := c.Do(ctx, tc.args...)
		if err != nil {
			t.Fatalf("%q: %v", tc.args, err)
		}
		if !reflect.DeepEqual(v, tc.want) {
			t.Errorf("%q: got %+v, want %+v", tc.args, v, tc.want)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if want := map[string]string{"b": "x\r\n*1\r\n$4\r\nPING\r\n"}; !reflect.DeepEqual(f.hashes["0/h"], want) {
		t.Errorf("hash = %q, want %q", f.hashes["0/h"], want)
	}
	if want := []string{"one", "two\r\n", "three"}; !reflect.DeepEqual(f.lists["0/l"], want) {
		t.Errorf("list = %q, want %q", f.lists["0/l"], want)
	}
	if len(f.log) != 9 || f.accepted != 1 {
		t.Errorf("server saw %d commands on %d connections: %q", len(f.log), f.accepted, f.log)
	}
}

func TestErrorReply(t *testing.T) {
	f := startFake(t, "", "", nil)
	c := newClient(t, Config{Address: f.addr})
	ctx := context.Background()
	if _, err := c.Do(ctx, "HSET", "h", "f", "v"); err != nil {
		t.Fatal(err)
	}
	v, err := c.Do(ctx, "RPUSH", "h", "x")
	if err == nil || err.Error() != "redis: WRONGTYPE Operation against a key holding the wrong kind of value" {
		t.Fatalf("got %v", err)
	}
	var re *Error
	if !errors.As(err, &re) || v.Kind != '-' || !strings.HasPrefix(v.Str, "WRONGTYPE ") {
		t.Errorf("got %T %+v", err, v)
	}
	if _, err := c.Do(ctx, "NOPE"); err == nil || err.Error() != "redis: ERR unknown command 'NOPE'" {
		t.Errorf("got %v", err)
	}
	if _, err := c.Do(ctx); err == nil {
		t.Error("empty command accepted")
	}
	// Error replies leave the connection usable.
	if v, err := c.Do(ctx, "PING"); err != nil || v.Str != "PONG" {
		t.Fatalf("PING: %+v %v", v, err)
	}
	if n, _ := f.stats(); n != 1 {
		t.Errorf("%d connections, want 1", n)
	}
}

func TestAuthPassword(t *testing.T) {
	f := startFake(t, "", "s3cret", nil)
	c := newClient(t, Config{Address: f.addr, Password: "s3cret"})
	if v, err := c.Do(context.Background(), "PING"); err != nil || v.Str != "PONG" {
		t.Fatalf("%+v %v", v, err)
	}
	if _, log := f.stats(); !reflect.DeepEqual(log, []string{"AUTH s3cret", "PING"}) {
		t.Errorf("server saw %q", log)
	}
}

func TestAuthUserAndSelectFromURL(t *testing.T) {
	f := startFake(t, "alice", "pw", nil)
	c := newClient(t, Config{Address: "redis://alice:pw@" + f.addr + "/3"})
	if v, err := c.Do(context.Background(), "RPUSH", "events", "e1"); err != nil || v.Int != 1 {
		t.Fatalf("%+v %v", v, err)
	}
	_, log := f.stats()
	if !reflect.DeepEqual(log, []string{"AUTH alice pw", "SELECT 3", "RPUSH events e1"}) {
		t.Errorf("server saw %q", log)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if got := f.lists["3/events"]; len(got) != 1 {
		t.Errorf("db 3 holds %q", got)
	}
}

func TestAuthFailures(t *testing.T) {
	f := startFake(t, "", "right", nil)
	ctx := context.Background()

	wrong := newClient(t, Config{Address: f.addr, Password: "wrong"})
	for i := 0; i < 2; i++ {
		_, err := wrong.Do(ctx, "PING")
		if err == nil || !strings.Contains(err.Error(), "AUTH refused: WRONGPASS") {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	if n, _ := f.stats(); n != 2 {
		t.Errorf("%d connections, want a new one per attempt", n)
	}

	user := newClient(t, Config{Address: f.addr, Username: "bob", Password: "right"})
	if _, err := user.Do(ctx, "PING"); err == nil || !strings.Contains(err.Error(), "WRONGPASS") {
		t.Errorf("unknown user: %v", err)
	}

	none := newClient(t, Config{Address: f.addr})
	_, err := none.Do(ctx, "PING")
	var re *Error
	if !errors.As(err, &re) || re.Msg != "NOAUTH Authentication required." {
		t.Errorf("no password: %v", err)
	}

	badDB := newClient(t, Config{Address: f.addr, Password: "right", DB: 99})
	if _, err := badDB.Do(ctx, "PING"); err == nil || err.Error() != "redis: SELECT refused: ERR DB index is out of range" {
		t.Errorf("bad db: %v", err)
	}
}

func TestReconnect(t *testing.T) {
	f := startFake(t, "", "pw", nil)
	c := newClient(t, Config{Address: f.addr, Password: "pw"})
	ctx := context.Background()
	if _, err := c.Do(ctx, "RPUSH", "l", "a"); err != nil {
		t.Fatal(err)
	}
	f.drop()
	// The first call after the drop may fail (the command was written to a
	// dead connection); the one after it must reconnect.
	pushed := []string{"a"}
	failures := 0
	for _, e := range []string{"b", "c"} {
		if _, err := c.Do(ctx, "RPUSH", "l", e); err != nil {
			failures++
			t.Logf("after the drop: %v", err)
			continue
		}
		pushed = append(pushed, e)
	}
	if failures > 1 {
		t.Fatalf("%d failures after the drop; the client did not reconnect", failures)
	}
	n, log := f.stats()
	if n != 2 {
		t.Errorf("%d connections, want 2", n)
	}
	if log[len(log)-2] != "AUTH pw" {
		t.Errorf("no AUTH on the new connection: %q", log)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !reflect.DeepEqual(f.lists["0/l"], pushed) {
		t.Errorf("list = %q, want %q", f.lists["0/l"], pushed)
	}
}

func TestConcurrent(t *testing.T) {
	f := startFake(t, "", "", nil)
	c := newClient(t, Config{Address: f.addr})
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				if _, err := c.Do(context.Background(), "RPUSH", "l", strings.Repeat("x", g*100+i)); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.lists["0/l"]) != 200 || f.accepted != 1 {
		t.Errorf("%d elements over %d connections", len(f.lists["0/l"]), f.accepted)
	}
}

func TestContextDeadline(t *testing.T) {
	f := startFake(t, "", "", nil)
	c := newClient(t, Config{Address: f.addr})

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.Do(ctx, "BLPOP", "k", "5")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want a deadline error", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("returned after %v", d)
	}

	ctx, cancel = context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	if _, err := c.Do(ctx, "BLPOP", "k", "5"); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
	if _, err := c.Do(ctx, "PING"); !errors.Is(err, context.Canceled) {
		t.Fatalf("done context: %v", err)
	}

	// The late BLPOP replies must not be read as the answer to this PING.
	if v, err := c.Do(context.Background(), "PING"); err != nil || v.Str != "PONG" {
		t.Fatalf("after the timeouts: %+v %v", v, err)
	}
	if n, _ := f.stats(); n != 3 {
		t.Errorf("%d connections, want 3", n)
	}
}

func TestDeadlineWhileConnecting(t *testing.T) {
	// A listener that never accepts: the TCP handshake completes but AUTH
	// gets no answer.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	c := newClient(t, Config{Address: ln.Addr().String(), Password: "x"})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := c.Do(ctx, "PING"); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "AUTH") {
		t.Fatalf("got %v", err)
	}
}

func TestDialError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	c := newClient(t, Config{Address: addr})
	if _, err := c.Do(context.Background(), "PING"); err == nil || !strings.HasPrefix(err.Error(), "redis: ") {
		t.Fatalf("got %v", err)
	}
}

func TestClose(t *testing.T) {
	f := startFake(t, "", "", nil)
	c := newClient(t, Config{Address: f.addr})
	if _, err := c.Do(context.Background(), "PING"); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if _, err := c.Do(context.Background(), "PING"); err == nil {
		t.Fatal("Do after Close succeeded")
	}
}

// selfSigned returns a server certificate for 127.0.0.1 and a pool that
// trusts it.
func selfSigned(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

func TestTLS(t *testing.T) {
	cert, pool := selfSigned(t)
	f := startFake(t, "", "pw", &tls.Config{Certificates: []tls.Certificate{cert}})
	// rediss:// with a config that has no ServerName: the host is used.
	c := newClient(t, Config{Address: "rediss://:pw@" + f.addr, TLS: &tls.Config{RootCAs: pool}})
	if v, err := c.Do(context.Background(), "PING"); err != nil || v.Str != "PONG" {
		t.Fatalf("%+v %v", v, err)
	}
	// The default config verifies the certificate against the system roots.
	untrusted := newClient(t, Config{Address: "rediss://" + f.addr})
	if _, err := untrusted.Do(context.Background(), "PING"); err == nil || !strings.Contains(err.Error(), "TLS") {
		t.Fatalf("untrusted certificate: %v", err)
	}
}

func TestReadReplies(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Value
	}{
		{"+OK\r\n", Value{Kind: '+', Str: "OK"}},
		{"+\r\n", Value{Kind: '+'}},
		{"-ERR bad\r\n", Value{Kind: '-', Str: "ERR bad"}},
		{":-42\r\n", Value{Kind: ':', Int: -42}},
		{"$0\r\n\r\n", Value{Kind: '$'}},
		{"$4\r\n\r\n\r\n\r\n", Value{Kind: '$', Str: "\r\n\r\n"}},
		{"$-1\r\n", Value{Kind: '$', Null: true}},
		{"*-1\r\n", Value{Kind: '*', Null: true}},
		{"*0\r\n", Value{Kind: '*', Array: []Value{}}},
		{"*3\r\n$1\r\na\r\n*2\r\n:1\r\n$-1\r\n-ERR x\r\n", Value{Kind: '*', Array: []Value{
			{Kind: '$', Str: "a"},
			{Kind: '*', Array: []Value{{Kind: ':', Int: 1}, {Kind: '$', Null: true}}},
			{Kind: '-', Str: "ERR x"},
		}}},
	} {
		c := &Client{r: bufio.NewReader(strings.NewReader(tc.in))}
		v, err := c.read(0)
		if err != nil || !reflect.DeepEqual(v, tc.want) {
			t.Errorf("%q: got %+v %v, want %+v", tc.in, v, err, tc.want)
		}
	}
	for _, in := range []string{
		"", "+OK\n", "\r\n", "?x\r\n", ":abc\r\n", "$-2\r\n", "$3\r\nab\r\n", "$2\r\nabcd", "$x\r\n",
		"*2\r\n:1\r\n", "*-5\r\n", strings.Repeat("*1\r\n", 40) + ":1\r\n",
		"+" + strings.Repeat("a", maxLine) + "\r\n",
	} {
		c := &Client{r: bufio.NewReaderSize(strings.NewReader(in), maxLine)}
		if v, err := c.read(0); err == nil {
			t.Errorf("%.40q: no error, got %+v", in, v)
		}
	}
}

func TestAppendCommand(t *testing.T) {
	got := string(appendCommand(nil, []string{"HSET", "k", "", "a\r\nb"}))
	if want := "*4\r\n$4\r\nHSET\r\n$1\r\nk\r\n$0\r\n\r\n$4\r\na\r\nb\r\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
