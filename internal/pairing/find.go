// SPDX-License-Identifier: MIT OR Apache-2.0

package pairing

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/url"
	"slices"
	"time"

	"github.com/paps-jp/pinion/internal/discover"
)

// Group and Port are where a sender asks who holds a code (UDP). The port
// differs from the announcements of new cluster servers (discover.Port).
const (
	Group = discover.Group
	Port  = 9079
)

type question struct {
	P  string `json:"pinion"` // "backup-who"
	ID string `json:"id"`
}

type answer struct {
	P   string `json:"pinion"` // "backup-here"
	ID  string `json:"id"`
	URL string `json:"url"` // scheme://host:port of the S3 API
}

// Find asks the network who holds the code with keys k and returns the base
// URLs that answered within wait. also lists more addresses to ask directly
// (tests).
func Find(ctx context.Context, k Keys, wait time.Duration, also ...*net.UDPAddr) []string {
	raw, _ := json.Marshal(question{P: "backup-who", ID: k.ID})
	var out []string
	var first time.Time
	ask(ctx, raw, wait, also, func(buf []byte, from *net.UDPAddr) bool {
		var a answer
		if json.Unmarshal(buf, &a) != nil || a.P != "backup-here" || a.ID != k.ID {
			return false
		}
		// Keep the scheme and port the receiver states; take the host the
		// answer came from (the receiver may not know which of its addresses
		// the sender reaches).
		if u := withHost(a.URL, from.IP); u != "" && !slices.Contains(out, u) {
			out = append(out, u)
		}
		// The first answer is enough; others that come with it are kept.
		if len(out) > 0 && first.IsZero() {
			first = time.Now()
		}
		return false
	}, func() bool { return !first.IsZero() && time.Since(first) >= 300*time.Millisecond })
	return out
}

// Here is how a Pinion server answers "who is on this network" (the
// Topology map): its name, version and where its S3 API and Console listen.
// Nothing secret.
type Here struct {
	P          string `json:"pinion"` // "here"
	Name       string `json:"name"`
	Version    string `json:"version"`
	Deployment string `json:"deployment,omitempty"`
	// URL and Console are scheme://host:port; with the host 0.0.0.0 the asker
	// puts the address the answer came from in its place.
	URL     string `json:"url"`
	Console string `json:"console,omitempty"`
	// Nodes is the number of servers of the deployment (a cluster).
	Nodes int `json:"nodes,omitempty"`
	// Requests: the server takes backup requests (it answers PathRequest).
	Requests bool `json:"requests,omitempty"`
}

// Responder says what a server answers on the network.
type Responder struct {
	// ID is the ID of the receiving code ("" while none is active).
	ID func() string
	// URL is the scheme and port of the S3 API (any host).
	URL func() string
	// Here answers "who is on this network"; nil: not answered.
	Here func() *Here
}

// Scan asks the network which Pinion servers are on it and returns those
// that answered within wait (the URLs hold the address each answered
// from). also lists more addresses to ask directly (tests).
func Scan(ctx context.Context, wait time.Duration, also ...*net.UDPAddr) []Here {
	raw, _ := json.Marshal(question{P: "who"})
	var out []Here
	ask(ctx, raw, wait, also, func(buf []byte, from *net.UDPAddr) bool {
		var h Here
		if json.Unmarshal(buf, &h) != nil || h.P != "here" {
			return false
		}
		if h.URL = withHost(h.URL, from.IP); h.URL == "" {
			return false
		}
		h.Console = withHost(h.Console, from.IP)
		for _, o := range out {
			if o.URL == h.URL {
				return false
			}
		}
		out = append(out, h)
		return false
	}, nil)
	return out
}

// withHost puts ip in place of the host of a scheme://host:port URL when the
// host is unspecified (0.0.0.0: the server listens on every address); a
// specific host is kept. "" if it is not such a URL.
func withHost(raw string, ip net.IP) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	host, port, _ := net.SplitHostPort(u.Host)
	if port == "" {
		return ""
	}
	if h := net.ParseIP(host); h == nil || !h.IsUnspecified() {
		return u.Scheme + "://" + u.Host
	}
	return u.Scheme + "://" + net.JoinHostPort(ip.String(), port)
}

// ask sends raw on every interface (multicast and broadcast) a few times
// and hands each answer to got until it returns true, stop (checked every
// 50 ms; nil: never) returns true, or wait ends.
func ask(ctx context.Context, raw []byte, wait time.Duration, also []*net.UDPAddr, got func([]byte, *net.UDPAddr) bool, stop func() bool) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	type sock struct {
		conn *net.UDPConn
		to   []*net.UDPAddr
	}
	group := &net.UDPAddr{IP: net.ParseIP(Group), Port: Port}
	var socks []sock
	for _, ifc := range discover.Interfaces() {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ifc.IP})
		if err != nil {
			continue
		}
		s := sock{conn: conn, to: []*net.UDPAddr{group}}
		if ifc.Broadcast != nil {
			s.to = append(s.to, &net.UDPAddr{IP: ifc.Broadcast, Port: Port})
		}
		socks = append(socks, s)
	}
	if conn, err := net.ListenUDP("udp4", nil); err == nil {
		to := also
		if len(socks) == 0 {
			to = append(to, group)
		}
		socks = append(socks, sock{conn: conn, to: to})
	}
	type msg struct {
		b    []byte
		from *net.UDPAddr
	}
	answers := make(chan msg, 64)
	for _, s := range socks {
		go func() {
			<-ctx.Done()
			s.conn.Close()
		}()
		go func() {
			buf := make([]byte, 2048)
			for {
				n, from, err := s.conn.ReadFromUDP(buf)
				if err != nil {
					return
				}
				select {
				case answers <- msg{slices.Clone(buf[:n]), from}:
				default:
				}
			}
		}()
		go func() {
			for i := 0; i < 3; i++ { // UDP may be dropped
				for _, to := range s.to {
					_, _ = s.conn.WriteToUDP(raw, to)
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(400 * time.Millisecond):
				}
			}
		}()
	}
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case m := <-answers:
			if got(m.b, m.from) {
				return
			}
		case <-tick.C:
			if stop != nil && stop() {
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

// Respond answers on the network until ctx ends: the senders that ask for
// the holder of the receiving code r.ID(), and, with r.Here, who is on the
// network. port 0 uses Port.
func Respond(ctx context.Context, port int, r Responder, log *slog.Logger) {
	if port == 0 {
		port = Port
	}
	conn, err := net.ListenMulticastUDP("udp4", nil, &net.UDPAddr{IP: net.ParseIP(Group), Port: port})
	if err != nil {
		// No multicast: broadcasts and direct questions still arrive.
		if conn, err = net.ListenUDP("udp4", &net.UDPAddr{Port: port}); err != nil {
			if log != nil {
				log.Info("not answering on the network for the receiving code; the sending server needs this server's address", "err", err)
			}
			return
		}
	}
	go func() {
		<-ctx.Done()
		conn.Close()
	}()
	buf := make([]byte, 2048)
	for {
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		var q question
		if json.Unmarshal(buf[:n], &q) != nil {
			continue
		}
		var raw []byte
		switch {
		case q.P == "who" && r.Here != nil:
			h := r.Here()
			if h == nil {
				continue
			}
			h.P = "here"
			raw, _ = json.Marshal(h)
		case q.P == "backup-who" && q.ID != "" && r.ID != nil:
			if cur := r.ID(); cur == "" || cur != q.ID {
				continue
			}
			raw, _ = json.Marshal(answer{P: "backup-here", ID: q.ID, URL: r.URL()})
		default:
			continue
		}
		_, _ = conn.WriteToUDP(raw, from)
	}
}
