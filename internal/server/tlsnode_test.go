// SPDX-License-Identifier: MIT OR Apache-2.0

package server_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/client"
)

// startWait bounds how long startTLSNode waits for a node to serve. A node
// of a new pool waits there until the pool is added, which takes seconds;
// without a bound a pool that is never added hangs the test until the
// timeout of `go test`, with no reason given.
var startWait = 90 * time.Second

// logTail keeps the last lines a node logged, to tell why a test failed
// (the logs are otherwise discarded, see testLog).
type logTail struct {
	mu    sync.Mutex
	lines []string
}

const logTailLines = 40

func (l *logTail) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		l.lines = append(l.lines, line)
	}
	if over := len(l.lines) - logTailLines; over > 0 {
		l.lines = append(l.lines[:0:0], l.lines[over:]...)
	}
	return len(p), nil
}

func (l *logTail) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// logger returns a logger that writes to the tail, and to stderr when
// PINION_TEST_LOG=1.
func (l *logTail) logger() *slog.Logger {
	var w io.Writer = l
	if os.Getenv("PINION_TEST_LOG") == "1" {
		w = io.MultiWriter(l, os.Stderr)
	}
	return slog.New(slog.NewTextHandler(w, nil))
}

// tlsNodes lists the nodes each test started, for clusterReport.
var tlsNodes = struct {
	sync.Mutex
	m map[*testing.T][]*tlsNode
}{m: map[*testing.T][]*tlsNode{}}

func registerNode(t *testing.T, nd *tlsNode) {
	tlsNodes.Lock()
	defer tlsNodes.Unlock()
	if _, ok := tlsNodes.m[t]; !ok {
		t.Cleanup(func() {
			tlsNodes.Lock()
			delete(tlsNodes.m, t)
			tlsNodes.Unlock()
		})
	}
	for _, n := range tlsNodes.m[t] {
		if n == nd {
			return
		}
	}
	tlsNodes.m[t] = append(tlsNodes.m[t], nd)
}

// clusterReport tells why a node did not start: the metadata group and the
// open pool request as each running node reports them (only the metadata
// leader, which adds the pool, knows why it is not added yet) and the last
// lines every node of the test logged.
func clusterReport(t *testing.T, nd *tlsNode, user, pass string) string {
	tlsNodes.Lock()
	nodes := append([]*tlsNode(nil), tlsNodes.m[t]...)
	tlsNodes.Unlock()
	var hc *http.Client
	if caPEM, err := os.ReadFile(nd.dir.CAFile()); err == nil {
		roots := x509.NewCertPool()
		roots.AppendCertsFromPEM(caPEM)
		hc = &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}
	}
	var b strings.Builder
	for _, n := range nodes {
		state := "stopped"
		switch {
		case n == nd:
			state = "starting"
		case n.inst != nil:
			state = "running"
		}
		fmt.Fprintf(&b, "\n--- %s (%s)", n.url, state)
		if n.inst != nil && hc != nil {
			var st struct {
				Request *struct {
					ID     string `json:"id"`
					Nodes  int    `json:"nodes"`
					Joined []struct {
						Node   string `json:"node"`
						Online bool   `json:"online"`
					} `json:"joined"`
					LastError string `json:"lastError"`
				} `json:"request"`
			}
			var cs struct {
				Metadata struct {
					Leader   string   `json:"leader"`
					Voters   []string `json:"voters"`
					Learners []string `json:"learners"`
				} `json:"metadata"`
			}
			c, err := client.New(n.url, user, pass, "us-east-1")
			if err == nil {
				c.HTTP = hc
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				if err = c.Admin(ctx, http.MethodGet, "/cluster", nil, nil, &cs); err == nil {
					fmt.Fprintf(&b, "\nmetadata leader %q, voters %v, learners %v", cs.Metadata.Leader, cs.Metadata.Voters, cs.Metadata.Learners)
				}
				err = c.Admin(ctx, http.MethodGet, "/cluster/add", nil, nil, &st)
				cancel()
			}
			switch {
			case err != nil:
				fmt.Fprintf(&b, "\npool request: %v", err)
			case st.Request == nil:
				fmt.Fprintf(&b, "\npool request: none open")
			default:
				fmt.Fprintf(&b, "\npool request %s for %d nodes, joined %+v, last error %q", st.Request.ID, st.Request.Nodes, st.Request.Joined, st.Request.LastError)
			}
		}
		if n.logs != nil {
			fmt.Fprintf(&b, "\nlast log lines:\n%s", n.logs)
		}
	}
	return b.String()
}
