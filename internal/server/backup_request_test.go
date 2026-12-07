// SPDX-License-Identifier: MIT OR Apache-2.0

package server_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/client"
)

type requestsReply struct {
	Requests []struct {
		ID, Name, From, Number, State, LastError, Link, Peer string
		Approved                                             bool
	} `json:"requests"`
}

func (s *backupServer) incoming(t *testing.T) requestsReply {
	t.Helper()
	var rr requestsReply
	if err := s.c.Admin(context.Background(), http.MethodGet, "/backup/requests", nil, nil, &rr); err != nil {
		t.Fatal(err)
	}
	return rr
}

func (s *backupServer) outgoing(t *testing.T) requestsReply {
	t.Helper()
	var rr requestsReply
	if err := s.c.Admin(context.Background(), http.MethodGet, "/backup/links/requests", nil, nil, &rr); err != nil {
		t.Fatal(err)
	}
	return rr
}

// A backup set up by a request: the receiver's administrator compares the
// number and approves.
func TestBackupByRequest(t *testing.T) {
	ctx := context.Background()
	src, dst := startBackupServer(t, false), startBackupServer(t, true)
	if err := src.c.MakeBucket(ctx, "photos"); err != nil {
		t.Fatal(err)
	}
	put(t, src.c, "photos", "a.txt", "sent after approval")

	var req struct {
		ID, Number, Peer, State string
	}
	addr := strings.TrimPrefix(dst.hs.URL, "https://")
	if err := src.c.Admin(ctx, http.MethodPost, "/backup/links/request", nil, map[string]any{
		"address": addr, "buckets": []string{"photos"},
	}, &req); err != nil {
		t.Fatal(err)
	}
	if req.State != "waiting" || len(req.Number) != 7 || req.Peer == "" {
		t.Fatalf("request: %+v", req)
	}
	// The receiver shows the same number and waits.
	in := dst.incoming(t)
	if len(in.Requests) != 1 || in.Requests[0].Number != req.Number || in.Requests[0].Approved {
		t.Fatalf("incoming: %+v (number %s)", in, req.Number)
	}
	// A second request from the same address is refused while one waits.
	err := src.c.Admin(ctx, http.MethodPost, "/backup/links/request", nil, map[string]any{"address": addr, "buckets": []string{"photos"}}, nil)
	var ae *client.APIError
	if !errors.As(err, &ae) || ae.Code != "Busy" {
		t.Fatalf("a second request: %v", err)
	}
	time.Sleep(2500 * time.Millisecond) // the sender asks meanwhile: still waiting
	if o := src.outgoing(t); len(o.Requests) != 1 || o.Requests[0].State != "waiting" {
		t.Fatalf("outgoing before approval: %+v", o)
	}
	if exists(dst.c, "photos", "a.txt") {
		t.Fatal("data arrived before approval")
	}

	if err := dst.c.Admin(ctx, http.MethodPost, "/backup/requests/"+in.Requests[0].ID+"/approve", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the link after approval", 20*time.Second, func() bool {
		o := src.outgoing(t)
		return len(o.Requests) == 1 && o.Requests[0].State == "done"
	})
	ls := src.links(t)
	if len(ls) != 1 || !ls[0].Pinned {
		t.Fatalf("links: %+v", ls)
	}
	waitFor(t, "the object on the receiver", 20*time.Second, func() bool { return exists(dst.c, "photos", "a.txt") })
	if in := dst.incoming(t); len(in.Requests) != 0 {
		t.Fatalf("the request is still listed: %+v", in)
	}
	if rr := dst.receiving(t); len(rr.Links) != 1 {
		t.Fatalf("receiving: %+v", rr)
	}
}

func TestBackupRequestDeclined(t *testing.T) {
	ctx := context.Background()
	src, dst := startBackupServer(t, false), startBackupServer(t, false)
	if err := src.c.MakeBucket(ctx, "photos"); err != nil {
		t.Fatal(err)
	}
	var req struct{ ID string }
	if err := src.c.Admin(ctx, http.MethodPost, "/backup/links/request", nil, map[string]any{
		"address": dst.hs.URL, "buckets": []string{"photos"},
	}, &req); err != nil {
		t.Fatal(err)
	}
	in := dst.incoming(t)
	if len(in.Requests) != 1 {
		t.Fatalf("incoming: %+v", in)
	}
	if err := dst.c.Admin(ctx, http.MethodDelete, "/backup/requests/"+in.Requests[0].ID, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the sender sees the refusal", 20*time.Second, func() bool {
		o := src.outgoing(t)
		return len(o.Requests) == 1 && o.Requests[0].State == "declined"
	})
	if rr := dst.receiving(t); len(rr.Links) != 0 {
		t.Fatalf("a declined request made a link: %+v", rr)
	}
	// Asking again at once is refused for a minute.
	err := src.c.Admin(ctx, http.MethodPost, "/backup/links/request", nil, map[string]any{"address": dst.hs.URL, "buckets": []string{"photos"}}, nil)
	var ae *client.APIError
	if !errors.As(err, &ae) || ae.Code != "Busy" {
		t.Fatalf("asking again: %v", err)
	}
	// A bucket that is not there is refused before asking.
	err = src.c.Admin(ctx, http.MethodPost, "/backup/links/request", nil, map[string]any{"address": dst.hs.URL, "buckets": []string{"nope"}}, nil)
	if !errors.As(err, &ae) || ae.Code != "BadInput" {
		t.Fatalf("a missing bucket: %v", err)
	}
}

func TestBackupNearbyOff(t *testing.T) {
	s := startBackupServer(t, false)
	var out struct {
		Enabled bool             `json:"enabled"`
		Servers []map[string]any `json:"servers"`
	}
	if err := s.c.Admin(context.Background(), http.MethodGet, "/backup/nearby", nil, nil, &out); err != nil {
		t.Fatal(err)
	}
	if out.Enabled || len(out.Servers) != 0 {
		t.Fatalf("nearby with the pairing port off: %+v", out)
	}
}
