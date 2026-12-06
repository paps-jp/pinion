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
	found := make(chan string, 16)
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
				var a answer
				if json.Unmarshal(buf[:n], &a) != nil || a.P != "backup-here" || a.ID != k.ID {
					continue
				}
				// Keep the scheme and port the receiver states; take the host
				// the answer came from (the receiver may not know which of
				// its addresses the sender reaches).
				u, err := url.Parse(a.URL)
				if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
					continue
				}
				_, port, _ := net.SplitHostPort(u.Host)
				if port == "" {
					continue
				}
				select {
				case found <- u.Scheme + "://" + net.JoinHostPort(from.IP.String(), port):
				default:
				}
			}
		}()
		// Ask a few times: UDP may be dropped.
		go func() {
			for i := 0; i < 3; i++ {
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
	var out []string
	for {
		select {
		case u := <-found:
			if !slices.Contains(out, u) {
				out = append(out, u)
			}
			// The first answer is enough; wait a moment for others.
			if len(out) == 1 {
				t := time.NewTimer(300 * time.Millisecond)
				select {
				case <-t.C:
				case <-ctx.Done():
				}
				for {
					select {
					case u := <-found:
						if !slices.Contains(out, u) {
							out = append(out, u)
						}
						continue
					default:
					}
					break
				}
				return out
			}
		case <-ctx.Done():
			return out
		}
	}
}

// Respond answers the senders that ask for the code holder with id() (""
// while no code is active) with url(), the scheme and port of this
// server's S3 API, until ctx ends. port 0 uses Port.
func Respond(ctx context.Context, port int, id func() string, url func() string, log *slog.Logger) {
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
		if json.Unmarshal(buf[:n], &q) != nil || q.P != "backup-who" || q.ID == "" {
			continue
		}
		if cur := id(); cur == "" || cur != q.ID {
			continue
		}
		raw, _ := json.Marshal(answer{P: "backup-here", ID: q.ID, URL: url()})
		_, _ = conn.WriteToUDP(raw, from)
	}
}
