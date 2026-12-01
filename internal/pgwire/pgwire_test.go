// SPDX-License-Identifier: MIT OR Apache-2.0

package pgwire

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------- ParseConfig

func TestParseConfig(t *testing.T) {
	cases := []struct {
		in   string
		want Config
	}{
		{"postgres://app:s%40cret@db.example:6432/events?sslmode=disable",
			Config{Host: "db.example", Port: 6432, User: "app", Password: "s@cret", Database: "events", SSLMode: "disable"}},
		{"postgresql://db.example",
			Config{Host: "db.example", Port: 5432, User: "postgres", Database: "postgres", SSLMode: "prefer"}},
		{"postgres://alice@[::1]/?sslmode=verify-full",
			Config{Host: "::1", Port: 5432, User: "alice", Database: "alice", SSLMode: "verify-full"}},
		{"host=db port=5433 user=app password=secret dbname=events sslmode=require",
			Config{Host: "db", Port: 5433, User: "app", Password: "secret", Database: "events", SSLMode: "require"}},
		{`host = db  user=bob password='it''s' dbname=x`, // '' is not an escape: an error
			Config{}},
		{`user=bob password='a b\'c\\d' dbname = 'my db'`,
			Config{Host: "localhost", Port: 5432, User: "bob", Password: `a b'c\d`, Database: "my db", SSLMode: "prefer"}},
		{`password=a\ b`,
			Config{Host: "localhost", Port: 5432, User: "postgres", Password: "a b", Database: "postgres", SSLMode: "prefer"}},
		{"user=carol", Config{Host: "localhost", Port: 5432, User: "carol", Database: "carol", SSLMode: "prefer"}},
		{"", Config{Host: "localhost", Port: 5432, User: "postgres", Database: "postgres", SSLMode: "prefer"}},
	}
	for _, tc := range cases {
		got, err := ParseConfig(tc.in)
		if tc.want == (Config{}) {
			if err == nil {
				t.Errorf("ParseConfig(%q) = %+v, want an error", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseConfig(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseConfig(%q)\n got %+v\nwant %+v", tc.in, got, tc.want)
		}
	}
	for _, bad := range []string{
		"host=db sslmode=allow",
		"host=db sslmod=disable",
		"password='unterminated",
		"host",
		"port=99999",
		"postgres://h:abc/db",
		"postgres://h/db?connect_timeout=5",
		"host=a,b",
		"host=/var/run/postgresql",
	} {
		if _, err := ParseConfig(bad); err == nil {
			t.Errorf("ParseConfig(%q) succeeded, want an error", bad)
		}
	}
	// Errors must not echo the password.
	_, err := ParseConfig("postgres://u:topsecret@h:port/db")
	if err == nil || strings.Contains(err.Error(), "topsecret") {
		t.Errorf("error %v leaks the password", err)
	}
}

// ---------------------------------------------------------------- SCRAM

// TestSCRAMVector checks the SCRAM-SHA-256 example of RFC 7677 section 3.
func TestSCRAMVector(t *testing.T) {
	old := scramNonce
	scramNonce = func() string { return "rOprNGfwEbeRWgbNEkqO" }
	defer func() { scramNonce = old }()
	s := newSCRAM("user", "pencil")
	if got := string(s.clientFirst()); got != "n,,n=user,r=rOprNGfwEbeRWgbNEkqO" {
		t.Fatalf("client-first %q", got)
	}
	final, err := s.clientFinal([]byte("r=rOprNGfwEbeRWgbNEkqO%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0,s=W22ZaJ0SNY7soEsUEjb6gQ==,i=4096"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "c=biws,r=rOprNGfwEbeRWgbNEkqO%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0,p=dHzbZapWIk4jUhN+Ute9ytag9zjfMHgsqmmiz7AndVQ="; string(final) != want {
		t.Fatalf("client-final %q", final)
	}
	if err := s.verify([]byte("v=6rriTRBi23WpRR/wtup+mMhUZUn/dB5nLTJRsjl95G4=")); err != nil {
		t.Fatal(err)
	}
	if err := s.verify([]byte("v=AAAATRBi23WpRR/wtup+mMhUZUn/dB5nLTJRsjl95G4=")); err == nil {
		t.Fatal("a wrong server signature was accepted")
	}
}

// ---------------------------------------------------------------- fake server

type fakeOpts struct {
	auth      string // trust, password, md5, scram
	password  string
	tls       *tls.Config // answer the SSLRequest with 'S' when set
	badSig    bool        // send a wrong SCRAM server signature
	skipFinal bool        // send AuthenticationOk without SASLFinal
}

type fakeExec struct {
	sql    string
	oids   []uint32
	params []*string // nil means NULL
}

type fakeServer struct {
	addr  string
	opts  fakeOpts
	execs chan fakeExec
	users chan string // user name of each startup
}

func startFake(t *testing.T, o fakeOpts) *fakeServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	s := &fakeServer{addr: ln.Addr().String(), opts: o, execs: make(chan fakeExec, 16), users: make(chan string, 16)}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return s
}

func (s *fakeServer) config(t *testing.T) Config {
	host, port, _ := net.SplitHostPort(s.addr)
	p, _ := strconv.Atoi(port)
	return Config{Host: host, Port: p, User: "app", Password: "secret", Database: "events", SSLMode: "disable"}
}

func readUntyped(r io.Reader) ([]byte, error) {
	var h [4]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, err
	}
	b := make([]byte, binary.BigEndian.Uint32(h[:])-4)
	_, err := io.ReadFull(r, b)
	return b, err
}

func readTyped(r io.Reader) (byte, []byte, error) {
	var t [1]byte
	if _, err := io.ReadFull(r, t[:]); err != nil {
		return 0, nil, err
	}
	b, err := readUntyped(r)
	return t[0], b, err
}

func send(w *bufio.Writer, t byte, parts ...[]byte) {
	n := 4
	for _, p := range parts {
		n += len(p)
	}
	w.WriteByte(t)
	binary.Write(w, binary.BigEndian, uint32(n))
	for _, p := range parts {
		w.Write(p)
	}
}

func be32(v int32) []byte  { return binary.BigEndian.AppendUint32(nil, uint32(v)) }
func cstr(s string) []byte { return append([]byte(s), 0) }

func sendError(w *bufio.Writer, sev, code, msg, detail string) {
	var b []byte
	b = append(b, 'S')
	b = append(b, cstr(sev)...)
	b = append(b, 'V')
	b = append(b, cstr(sev)...)
	b = append(b, 'C')
	b = append(b, cstr(code)...)
	b = append(b, 'M')
	b = append(b, cstr(msg)...)
	if detail != "" {
		b = append(b, 'D')
		b = append(b, cstr(detail)...)
	}
	b = append(b, 0)
	send(w, 'E', b)
}

func (s *fakeServer) serve(nc net.Conn) {
	defer nc.Close()
	var c net.Conn = nc
	var r io.Reader = c
	var params map[string]string
	for {
		body, err := readUntyped(r)
		if err != nil || len(body) < 4 {
			return
		}
		code := binary.BigEndian.Uint32(body)
		if code == sslRequestCode {
			if s.opts.tls == nil {
				nc.Write([]byte{'N'})
				continue
			}
			nc.Write([]byte{'S'})
			tc := tls.Server(nc, s.opts.tls)
			if tc.Handshake() != nil {
				return
			}
			c, r = tc, tc
			continue
		}
		if code != protocolVersion {
			return
		}
		params = map[string]string{}
		f := bytes.Split(body[4:], []byte{0})
		for i := 0; i+1 < len(f); i += 2 {
			params[string(f[i])] = string(f[i+1])
		}
		break
	}
	br := bufio.NewReader(c)
	w := bufio.NewWriter(c)
	defer w.Flush()
	s.users <- params["user"]
	if params["database"] != "events" || params["client_encoding"] != "UTF8" {
		sendError(w, "FATAL", "3D000", "database \""+params["database"]+"\" does not exist", "")
		return
	}
	authFailed := func() {
		sendError(w, "FATAL", "28P01", "password authentication failed for user \""+params["user"]+"\"", "")
	}
	readPassword := func() []byte {
		w.Flush()
		t, b, err := readTyped(br)
		if err != nil || t != 'p' {
			return nil
		}
		return b
	}
	switch s.opts.auth {
	case "trust":
	case "password":
		send(w, 'R', be32(3))
		if string(readPassword()) != s.opts.password+"\x00" {
			authFailed()
			return
		}
	case "md5":
		salt := []byte{0xde, 0xad, 0xbe, 0xef}
		send(w, 'R', be32(5), salt)
		if string(readPassword()) != md5Password(params["user"], s.opts.password, salt)+"\x00" {
			authFailed()
			return
		}
	case "scram":
		if !s.scram(w, readPassword) {
			authFailed()
			return
		}
	}
	send(w, 'R', be32(0))
	send(w, 'S', cstr("server_version"), cstr("16.0 (fake)"))
	send(w, 'K', be32(4242), be32(1))
	send(w, 'Z', []byte{'I'})
	w.Flush()

	var ex fakeExec
	failed := false
	for {
		t, body, err := readTyped(br)
		if err != nil {
			return
		}
		d := rbuf{b: body}
		switch t {
		case 'P':
			if failed {
				continue
			}
			d.cstr()
			ex = fakeExec{sql: d.cstr()}
			n := binary.BigEndian.Uint16(d.take(2))
			for range n {
				ex.oids = append(ex.oids, uint32(d.i32()))
			}
			if strings.Contains(ex.sql, "missing") {
				sendError(w, "ERROR", "42P01", `relation "missing" does not exist`, "")
				failed = true
				continue
			}
			send(w, '1')
		case 'B':
			if failed {
				continue
			}
			d.cstr()
			d.cstr()
			nf := binary.BigEndian.Uint16(d.take(2))
			d.take(2 * int(nf))
			np := binary.BigEndian.Uint16(d.take(2))
			for range np {
				n := d.i32()
				if n < 0 {
					ex.params = append(ex.params, nil)
					continue
				}
				v := string(d.take(int(n)))
				ex.params = append(ex.params, &v)
			}
			send(w, '2')
		case 'E':
			if failed {
				continue
			}
			if strings.Contains(ex.sql, "pg_sleep") {
				w.Flush()
				io.Copy(io.Discard, br) // hang until the client goes away
				return
			}
			s.execs <- ex
			switch {
			case strings.HasPrefix(ex.sql, "INSERT"):
				send(w, 'C', cstr("INSERT 0 1"))
			case strings.HasPrefix(ex.sql, "UPDATE"):
				send(w, 'C', cstr("UPDATE 3"))
			default:
				send(w, 'D', []byte{0, 1}, be32(1), []byte("1"))
				send(w, 'C', cstr("SELECT 1"))
			}
		case 'S':
			send(w, 'Z', []byte{'I'})
			w.Flush()
			failed = false
		case 'X':
			return
		}
	}
}

// scram runs the server side of SCRAM-SHA-256.
func (s *fakeServer) scram(w *bufio.Writer, readPassword func() []byte) bool {
	send(w, 'R', be32(10), cstr("SCRAM-SHA-256"), []byte{0})
	d := rbuf{b: readPassword()}
	if d.cstr() != "SCRAM-SHA-256" {
		return false
	}
	first := string(d.take(int(d.i32())))
	bare, ok := strings.CutPrefix(first, "n,,")
	if !ok || d.err != nil {
		return false
	}
	_, cnonce, _ := strings.Cut(bare, ",r=")
	salt := []byte("pinion-salt-1234")
	srvFirst := "r=" + cnonce + "srvnonce,s=" + base64.StdEncoding.EncodeToString(salt) + ",i=4096"
	send(w, 'R', be32(11), []byte(srvFirst))
	final := string(readPassword())
	noProof, proof64, ok := strings.Cut(final, ",p=")
	if !ok || noProof != "c=biws,r="+cnonce+"srvnonce" {
		return false
	}
	salted, _ := pbkdf2.Key(sha256.New, s.opts.password, salt, 4096, 32)
	mac := func(k []byte, m string) []byte { h := hmac.New(sha256.New, k); h.Write([]byte(m)); return h.Sum(nil) }
	stored := sha256.Sum256(mac(salted, "Client Key"))
	auth := bare + "," + srvFirst + "," + noProof
	sig := mac(stored[:], auth)
	proof, _ := base64.StdEncoding.DecodeString(proof64)
	if len(proof) != len(sig) {
		return false
	}
	for i := range proof {
		proof[i] ^= sig[i]
	}
	if got := sha256.Sum256(proof); !hmac.Equal(got[:], stored[:]) {
		return false
	}
	if s.opts.skipFinal {
		return true
	}
	srvSig := mac(mac(salted, "Server Key"), auth)
	if s.opts.badSig {
		srvSig[0] ^= 0xff
	}
	send(w, 'R', be32(12), []byte("v="+base64.StdEncoding.EncodeToString(srvSig)))
	return true
}

func ctx5(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// ---------------------------------------------------------------- tests

func TestAuthMethods(t *testing.T) {
	for _, auth := range []string{"trust", "password", "md5", "scram"} {
		t.Run(auth, func(t *testing.T) {
			s := startFake(t, fakeOpts{auth: auth, password: "secret"})
			cfg := s.config(t)
			c, err := Connect(ctx5(t), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if n, err := c.Exec(ctx5(t), "SELECT 1"); err != nil || n != 1 {
				t.Fatalf("Exec = %d, %v", n, err)
			}
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Exec(ctx5(t), "SELECT 1"); !errors.Is(err, ErrBroken) {
				t.Fatalf("Exec after Close: %v", err)
			}
			if auth == "trust" {
				return
			}
			cfg.Password = "wrong"
			_, err = Connect(ctx5(t), cfg)
			var pe *Error
			if !errors.As(err, &pe) || pe.Code != "28P01" || pe.Severity != "FATAL" {
				t.Fatalf("wrong password: %v", err)
			}
			cfg.Password = ""
			if _, err := Connect(ctx5(t), cfg); err == nil || !strings.Contains(err.Error(), "no password") {
				t.Fatalf("no password: %v", err)
			}
		})
	}
}

func TestSCRAMServerChecks(t *testing.T) {
	for name, o := range map[string]fakeOpts{
		"bad signature": {auth: "scram", password: "secret", badSig: true},
		"skipped final": {auth: "scram", password: "secret", skipFinal: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := startFake(t, o)
			if c, err := Connect(ctx5(t), s.config(t)); err == nil {
				c.Close()
				t.Fatal("connected to a server that did not prove the password")
			} else {
				t.Log(err)
			}
		})
	}
}

func TestExecParameters(t *testing.T) {
	s := startFake(t, fakeOpts{auth: "md5", password: "secret"})
	c, err := Connect(ctx5(t), s.config(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ts := time.Date(2026, 12, 1, 9, 30, 15, 123456789, time.FixedZone("JST", 9*3600))
	n, err := c.Exec(ctx5(t), "INSERT INTO events (key, body, size, ok, at, gone, raw) VALUES ($1, $2, $3, $4, $5, $6, $7)",
		"photos/a'; DROP TABLE x;--.jpg", `{"x":1}`, int64(-42), true, ts, nil, []byte{0x00, 0xff})
	if err != nil || n != 1 {
		t.Fatalf("Exec = %d, %v", n, err)
	}
	ex := <-s.execs
	if !strings.HasPrefix(ex.sql, "INSERT INTO events") || strings.Contains(ex.sql, "DROP") {
		t.Fatalf("sql %q", ex.sql)
	}
	want := []string{"photos/a'; DROP TABLE x;--.jpg", `{"x":1}`, "-42", "true", "2026-12-01 00:30:15.123456+00:00", "<NULL>", `\x00ff`}
	if len(ex.params) != len(want) {
		t.Fatalf("got %d params", len(ex.params))
	}
	for i, p := range ex.params {
		got := "<NULL>"
		if p != nil {
			got = *p
		}
		if got != want[i] {
			t.Errorf("$%d = %q, want %q", i+1, got, want[i])
		}
	}
	if got, want := fmt.Sprint(ex.oids), fmt.Sprint([]uint32{0, 0, 0, 0, 0, 0, oidBytea}); got != want {
		t.Errorf("parameter types %s, want %s", got, want)
	}
	if n, err := c.Exec(ctx5(t), "UPDATE events SET ok = $1", false); err != nil || n != 3 {
		t.Fatalf("UPDATE = %d, %v", n, err)
	}
	if _, err := c.Exec(ctx5(t), "SELECT $1", 1.5); err == nil || !strings.Contains(err.Error(), "float64") {
		t.Fatalf("float64 argument: %v", err)
	}
	// A bad argument is rejected before anything is sent.
	if n, err := c.Exec(ctx5(t), "SELECT 1"); err != nil || n != 1 {
		t.Fatalf("after bad argument: %d, %v", n, err)
	}
}

func TestErrorThenExec(t *testing.T) {
	s := startFake(t, fakeOpts{auth: "trust"})
	c, err := Connect(ctx5(t), s.config(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, err = c.Exec(ctx5(t), "INSERT INTO missing VALUES ($1)", "x")
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != "42P01" || errors.Is(err, ErrBroken) {
		t.Fatalf("err = %v", err)
	}
	if got, want := err.Error(), `postgres: ERROR 42P01: relation "missing" does not exist`; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	if n, err := c.Exec(ctx5(t), "INSERT INTO events VALUES ($1)", "y"); err != nil || n != 1 {
		t.Fatalf("Exec after error = %d, %v", n, err)
	}
}

func TestContextDeadline(t *testing.T) {
	s := startFake(t, fakeOpts{auth: "trust"})
	c, err := Connect(ctx5(t), s.config(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = c.Exec(ctx, "SELECT pg_sleep(60)")
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrBroken) {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Exec took %v", d)
	}
	if _, err := c.Exec(ctx5(t), "SELECT 1"); !errors.Is(err, ErrBroken) {
		t.Fatalf("Exec on a broken connection: %v", err)
	}

	// Cancellation without a deadline also interrupts the call.
	c2, err := Connect(ctx5(t), s.config(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	ctx2, cancel2 := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel2)
	if _, err := c2.Exec(ctx2, "SELECT pg_sleep(60)"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}

	// A server that accepts but never answers the startup.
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
	cfg := s.config(t)
	cfg.Port = ln.Addr().(*net.TCPAddr).Port
	ctx3, cancel3 := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel3()
	if _, err := Connect(ctx3, cfg); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Connect to a silent server: %v", err)
	}
}

func TestBrokenConnection(t *testing.T) {
	s := startFake(t, fakeOpts{auth: "trust"})
	c, err := Connect(ctx5(t), s.config(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.nc.Close() // simulate a dropped socket
	if _, err := c.Exec(ctx5(t), "SELECT 1"); !errors.Is(err, ErrBroken) || !strings.Contains(err.Error(), "reconnect") {
		t.Fatalf("err = %v", err)
	}
}

func TestStartupError(t *testing.T) {
	s := startFake(t, fakeOpts{auth: "trust"})
	cfg := s.config(t)
	cfg.Database = "nope"
	_, err := Connect(ctx5(t), cfg)
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != "3D000" {
		t.Fatalf("err = %v", err)
	}
	// The default user and database reach the server.
	cfg = s.config(t)
	cfg.User, cfg.Database = "", "events"
	c, err := Connect(ctx5(t), cfg)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	<-s.users
	if u := <-s.users; u != "postgres" {
		t.Fatalf("default user %q", u)
	}
}

func TestTLSModes(t *testing.T) {
	cert, pool := selfSigned(t)
	tlsSrv := startFake(t, fakeOpts{auth: "scram", password: "secret", tls: &tls.Config{Certificates: []tls.Certificate{cert}}})
	plainSrv := startFake(t, fakeOpts{auth: "trust"})
	cases := []struct {
		name   string
		srv    *fakeServer
		mode   string
		tls    *tls.Config
		ok     bool
		usesTL bool
	}{
		{"prefer falls back", plainSrv, "prefer", nil, true, false},
		{"require on plain server", plainSrv, "require", nil, false, false},
		{"prefer upgrades", tlsSrv, "prefer", nil, true, true},
		{"require skips verification", tlsSrv, "require", nil, true, true},
		{"verify-ca unknown CA", tlsSrv, "verify-ca", nil, false, false},
		{"verify-ca ignores the name", tlsSrv, "verify-ca", &tls.Config{RootCAs: pool, ServerName: "other.example"}, true, true},
		{"verify-full", tlsSrv, "verify-full", &tls.Config{RootCAs: pool}, true, true},
		{"verify-full wrong name", tlsSrv, "verify-full", &tls.Config{RootCAs: pool, ServerName: "other.example"}, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.srv.config(t)
			cfg.SSLMode, cfg.TLS = tc.mode, tc.tls
			c, err := Connect(ctx5(t), cfg)
			if !tc.ok {
				if err == nil {
					c.Close()
					t.Fatal("connected, want an error")
				}
				t.Log(err)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if _, isTLS := c.nc.(*tls.Conn); isTLS != tc.usesTL {
				t.Fatalf("TLS = %v, want %v", isTLS, tc.usesTL)
			}
			if _, err := c.Exec(ctx5(t), "SELECT 1"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// selfSigned returns a certificate for 127.0.0.1 and a pool that trusts it.
func selfSigned(t *testing.T) (tls.Certificate, *x509.CertPool) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"localhost"},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}
