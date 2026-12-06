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

// Announce sends b every interval until ctx ends, from every network
// interface: to the multicast group and as a broadcast on the interface's
// network. Sending from each interface reaches the LAN on a machine whose
// default route is a virtual adapter (Hyper-V, WSL, VPN), and the broadcast
// reaches the networks where multicast is filtered. The listener's socket
// takes both.
func Announce(ctx context.Context, b Beacon, interval time.Duration, log *slog.Logger) {
	raw := b.Encode()
	warned := false
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		sent, err := announceOnce(raw)
		if sent == 0 && err != nil && !warned && log != nil {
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

// announceOnce sends raw to every target and returns how many sends
// succeeded and the last error.
func announceOnce(raw []byte) (int, error) {
	sent := 0
	var last error
	send := func(from net.IP, to net.IP) {
		var laddr *net.UDPAddr
		if from != nil {
			laddr = &net.UDPAddr{IP: from}
		}
		conn, err := net.DialUDP("udp4", laddr, &net.UDPAddr{IP: to, Port: Port})
		if err == nil {
			_, err = conn.Write(raw)
			conn.Close()
		}
		if err != nil {
			last = err
			return
		}
		sent++
	}
	group := net.ParseIP(Group)
	targets := announceTargets()
	for _, tg := range targets {
		// The source address picks the interface the datagram leaves by.
		send(tg.from, group)
		if tg.broadcast != nil {
			send(tg.from, tg.broadcast)
		}
	}
	if len(targets) == 0 {
		send(nil, group) // the default route
	}
	return sent, last
}

type announceTarget struct{ from, broadcast net.IP }

// announceTargets lists the IPv4 addresses of the interfaces that are up,
// with the broadcast address of their network (nil for a point-to-point
// link or a single-address network).
func announceTargets() []announceTarget {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []announceTarget
	for _, ifi := range ifs {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipn.IP.To4()
			if ip4 == nil || ip4.IsLinkLocalUnicast() {
				continue
			}
			tg := announceTarget{from: ip4}
			if ifi.Flags&net.FlagBroadcast != 0 {
				tg.broadcast = broadcastOf(ipn)
			}
			out = append(out, tg)
		}
	}
	return out
}

// Interface is an IPv4 address of a network interface that is up, with the
// broadcast address of its network (nil when it has none).
type Interface struct{ IP, Broadcast net.IP }

// Interfaces lists the addresses announcements leave from (loopback and
// link-local left out).
func Interfaces() []Interface {
	var out []Interface
	for _, tg := range announceTargets() {
		out = append(out, Interface{IP: tg.from, Broadcast: tg.broadcast})
	}
	return out
}

// Addresses returns this machine's IPv4 addresses that announcements leave
// from (loopback and link-local left out).
func Addresses() []string {
	var out []string
	for _, tg := range announceTargets() {
		out = append(out, tg.from.String())
	}
	return out
}

// broadcastOf returns the broadcast address of an IPv4 network (nil for a
// /31 or /32, which have none).
func broadcastOf(n *net.IPNet) net.IP {
	ip4, mask := n.IP.To4(), net.IP(n.Mask).To4()
	if ip4 == nil || mask == nil {
		return nil
	}
	if ones, bits := n.Mask.Size(); bits != 32 || ones == 0 || ones >= 31 {
		return nil
	}
	b := make(net.IP, 4)
	for i := range b {
		b[i] = ip4[i] | ^mask[i]
	}
	return b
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
