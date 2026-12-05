// SPDX-License-Identifier: MIT OR Apache-2.0

package discover

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"
)

// Waiter is the pairing endpoint of a server waiting to be added: it tells
// who it is and takes the join token of a cluster that knows its code.
type Waiter struct {
	ID     Identity
	Beacon Beacon

	mu     sync.Mutex
	fails  int
	until  time.Time
	tokens chan string
}

// NewWaiter returns the pairing endpoint of id, describing itself with b
// (its ID and FP are set from id).
func NewWaiter(id Identity, b Beacon) *Waiter {
	b.V, b.ID, b.FP = 1, id.ID, id.FP
	return &Waiter{ID: id, Beacon: b, tokens: make(chan string, 1)}
}

// ServeHTTP serves the hello and adopt requests.
func (w *Waiter) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == PathHello && r.Method == http.MethodGet:
		rw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rw).Encode(w.Beacon)
	case r.URL.Path == PathAdopt && r.Method == http.MethodPost:
		w.adopt(rw, r)
	default:
		http.Error(rw, "this server waits to be added to a Pinion cluster: add it in the cluster's Console (Cluster → New servers)", http.StatusServiceUnavailable)
	}
}

func (w *Waiter) adopt(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	if time.Now().Before(w.until) {
		w.mu.Unlock()
		http.Error(rw, "too many wrong codes; wait a minute", http.StatusTooManyRequests)
		return
	}
	w.mu.Unlock()
	var a Adopt
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&a); err != nil {
		http.Error(rw, "invalid request", http.StatusBadRequest)
		return
	}
	if err := a.Verify(w.ID.Code()); err != nil {
		w.mu.Lock()
		// Guessing the code online: a minute's pause after every five
		// wrong ones.
		if w.fails++; w.fails%5 == 0 {
			w.until = time.Now().Add(time.Minute)
		}
		w.mu.Unlock()
		http.Error(rw, err.Error(), http.StatusForbidden)
		return
	}
	select {
	case w.tokens <- a.Token:
		rw.WriteHeader(http.StatusOK)
		_, _ = rw.Write([]byte(`{"ok":true}`))
	default:
		http.Error(rw, "this server is being added already", http.StatusConflict)
	}
}

// Wait returns the join token once a cluster delivered it.
func (w *Waiter) Wait(ctx context.Context) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case t := <-w.tokens:
		return t, nil
	}
}

// ErrNoToken is returned by Wait when it is stopped.
var ErrNoToken = errors.New("no cluster added this server")
