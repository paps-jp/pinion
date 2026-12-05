// SPDX-License-Identifier: MIT OR Apache-2.0

package discover

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// Announce sends b to the multicast group every interval until ctx ends.
func Announce(ctx context.Context, b Beacon, interval time.Duration, log *slog.Logger) {
	addr := &net.UDPAddr{IP: net.ParseIP(Group), Port: Port}
	raw := b.Encode()
	warned := false
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		conn, err := net.DialUDP("udp4", nil, addr)
		if err == nil {
			_, err = conn.Write(raw)
			conn.Close()
		}
		if err != nil && !warned && log != nil {
			warned = true
			log.Warn("cannot announce this server on the network; add it by its address in the Console", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Seen is a waiting server a node heard of.
type Seen struct {
	Beacon
	From     string    `json:"from"` // address the announcement came from
	LastSeen time.Time `json:"lastSeen"`
	// Probed: found by address rather than announced.
	Probed bool `json:"probed,omitempty"`
}

// Listener keeps the waiting servers announced on the network.
type Listener struct {
	mu   sync.Mutex
	seen map[string]Seen
	// TTL is how long a server stays listed without a new announcement
	// (default 20 s).
	TTL time.Duration
}

// NewListener returns an empty listener.
func NewListener() *Listener { return &Listener{seen: map[string]Seen{}, TTL: 20 * time.Second} }

// Run listens to the multicast group until ctx ends. A machine without
// multicast leaves the list to Add (servers found by address).
func (l *Listener) Run(ctx context.Context, log *slog.Logger) {
	conn, err := net.ListenMulticastUDP("udp4", nil, &net.UDPAddr{IP: net.ParseIP(Group), Port: Port})
	if err != nil {
		if log != nil {
			log.Info("not listening for new servers on the network; they can be added by address", "err", err)
		}
		return
	}
	go func() {
		<-ctx.Done()
		conn.Close()
	}()
	buf := make([]byte, 4096)
	for {
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		b, ok := Decode(buf[:n])
		if !ok {
			continue
		}
		// The announced address may be one the sender guessed wrong (a
		// container, several interfaces): keep its port, take the host the
		// datagram came from.
		if u, err := url.Parse(b.URL); err == nil && from != nil {
			_, port, _ := net.SplitHostPort(u.Host)
			if port != "" {
				b.URL = "https://" + net.JoinHostPort(from.IP.String(), port)
			}
		}
		l.Add(b, from.String(), false)
	}
}

// Add records a server (announced, or found by address).
func (l *Listener) Add(b Beacon, from string, probed bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seen[b.ID] = Seen{Beacon: b, From: from, LastSeen: time.Now(), Probed: probed}
}

// Remove forgets a server (it was added).
func (l *Listener) Remove(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.seen, id)
}

// Get returns the server with id.
func (l *Listener) Get(id string) (Seen, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s, ok := l.seen[id]
	if ok && time.Since(s.LastSeen) > l.ttl(s) {
		return Seen{}, false
	}
	return s, ok
}

func (l *Listener) ttl(s Seen) time.Duration {
	ttl := l.TTL
	if ttl <= 0 {
		ttl = 20 * time.Second
	}
	if s.Probed {
		ttl *= 15 // found by hand: kept for five minutes
	}
	return ttl
}

// List returns the servers heard of recently, by name.
func (l *Listener) List() []Seen {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Seen
	for id, s := range l.seen {
		if time.Since(s.LastSeen) > l.ttl(s) {
			delete(l.seen, id)
			continue
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name+out[i].ID < out[j].Name+out[j].ID })
	return out
}

// Probe asks the pairing endpoint at address (host, host:port or a URL) who
// it is. The beacon it answers must name the certificate it presents.
func Probe(ctx context.Context, address string) (Beacon, error) {
	u := strings.TrimSpace(address)
	if !strings.Contains(u, "://") {
		if _, _, err := net.SplitHostPort(u); err != nil {
			u = net.JoinHostPort(strings.Trim(u, "[]"), "9000")
		}
		u = "https://" + u
	}
	pu, err := url.Parse(u)
	if err != nil || pu.Host == "" {
		return Beacon{}, fmt.Errorf("%q is not an address", address)
	}
	var fp string
	hc := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: pinned("", &fp)}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+pu.Host+PathHello, nil)
	resp, err := hc.Do(req)
	if err != nil {
		return Beacon{}, fmt.Errorf("no new server answers at %s (is `pinion join` running there, with TCP %s open?): %w", pu.Host, pu.Port(), err)
	}
	defer resp.Body.Close()
	var b Beacon
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&b) != nil {
		return Beacon{}, fmt.Errorf("%s answers, but not as a new Pinion server waiting to be added", pu.Host)
	}
	if b.FP != fp {
		return Beacon{}, errors.New("the server's certificate is not the one it describes")
	}
	b.URL = "https://" + pu.Host
	return b, nil
}

// Deliver gives a join token to the waiting server b, whose code the
// administrator entered. The connection trusts only the certificate b
// announced, and the code must be the one derived from it.
func Deliver(ctx context.Context, b Beacon, code, token string) error {
	code = NormalizeCode(code)
	if code != Code(b.FP) {
		return ErrBadCode
	}
	raw, _ := json.Marshal(NewAdopt(token, code))
	hc := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{TLSClientConfig: pinned(b.FP, nil)}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(b.URL, "/")+PathAdopt, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("deliver the join to %s: %w", b.URL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("%s refused: %s", b.URL, strings.TrimSpace(string(msg)))
	}
	return nil
}
