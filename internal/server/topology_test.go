// SPDX-License-Identifier: MIT OR Apache-2.0

package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/server"
)

type topoFlowReply struct {
	Direction, SourceBucket, TargetBucket, Target, Link, Rule, State, Reason, LastError string
	// Nil when the flow has no counters (the receiving side).
	Queued       *int
	Completed    *int64
	Retrying     *int
	LastReceived time.Time
}

type topoPeerReply struct {
	ID, Name, Kind, State, From string
	Roles, Endpoints            []string
	Links                       []struct{ ID, Stopped string }
	Flows                       []topoFlowReply
	LastReceived                time.Time
	Info                        any
}

type topoReply struct {
	Self struct {
		Name, Version, DeploymentID string
		TLS                         bool
		Endpoints                   struct{ S3, Console []string }
		Capacity                    *struct{ TotalBytes, FreeBytes uint64 }
		ProtectionLevel             *int
		Buckets                     []struct {
			Name, Versioning      string
			Replicated, Receiving bool
		}
	}
	Peers  []topoPeerReply
	Checks []struct {
		N                 int
		ID, State, Reason string
		Buckets           []string
		Partial           bool
	}
}

func (s *backupServer) topology(t *testing.T) topoReply {
	t.Helper()
	var tr topoReply
	if err := s.c.Admin(context.Background(), http.MethodGet, "/topology", nil, nil, &tr); err != nil {
		t.Fatal(err)
	}
	return tr
}

// check returns the state and reason of a check ("state reason").
func (tr topoReply) check(id string) string {
	for _, c := range tr.Checks {
		if c.ID == id {
			return strings.TrimSpace(c.State + " " + c.Reason)
		}
	}
	return "missing"
}

const ruleToDR = `<ReplicationConfiguration><Rule><ID>to-dr</ID><Status>Enabled</Status><Priority>1</Priority><Filter></Filter>` +
	`<DeleteMarkerReplication><Status>Disabled</Status></DeleteMarkerReplication>` +
	`<Destination><Bucket>arn:pinion:replication::dr:copies</Bucket></Destination></Rule></ReplicationConfiguration>`

// A server alone, then with a replication target registered by hand, then
// with that target stopped.
func TestTopologyManualTarget(t *testing.T) {
	ctx := context.Background()
	src, dst := startBackupServer(t, false), startBackupServer(t, false)

	// No peers, no buckets.
	tr := src.topology(t)
	if tr.Self.Name == "" || tr.Self.Version == "" || tr.Self.DeploymentID == "" || tr.Self.TLS || tr.Self.ProtectionLevel == nil {
		t.Fatalf("self: %+v", tr.Self)
	}
	if len(tr.Self.Endpoints.S3) != 1 || tr.Self.Endpoints.S3[0] != src.hs.URL || tr.Self.Endpoints.Console == nil {
		t.Fatalf("endpoints: %+v, want %s", tr.Self.Endpoints, src.hs.URL)
	}
	if tr.Self.Capacity == nil || tr.Self.Capacity.TotalBytes == 0 || tr.Self.Capacity.FreeBytes > tr.Self.Capacity.TotalBytes {
		t.Fatalf("capacity: %+v", tr.Self.Capacity)
	}
	if tr.Peers == nil || len(tr.Peers) != 0 || len(tr.Checks) != 7 {
		t.Fatalf("a server alone: peers %+v, %d checks", tr.Peers, len(tr.Checks))
	}
	if got := tr.check("replica"); got != "unknown no-buckets" {
		t.Fatalf("replica without buckets: %s", got)
	}

	// A bucket that goes nowhere.
	if err := src.c.MakeBucket(ctx, "data"); err != nil {
		t.Fatal(err)
	}
	tr = src.topology(t)
	if len(tr.Self.Buckets) != 1 || tr.Self.Buckets[0].Name != "data" || tr.Self.Buckets[0].Replicated {
		t.Fatalf("buckets: %+v", tr.Self.Buckets)
	}
	if r, v, l := tr.check("replica"), tr.check("versions"), tr.check("lag"); r != "fail no-replication" || v != "fail versioning-off" || l != "unknown no-replication" {
		t.Fatalf("checks of a bucket that goes nowhere: %s / %s / %s", r, v, l)
	}

	// A target registered by hand: listed even before a bucket uses it.
	if err := dst.c.MakeBucket(ctx, "copies"); err != nil {
		t.Fatal(err)
	}
	if err := dst.c.SetVersioning(ctx, "copies", "Enabled"); err != nil {
		t.Fatal(err)
	}
	if err := src.c.Admin(ctx, http.MethodPost, "/replication/targets", nil, map[string]any{
		"id": "dr", "endpoint": dst.hs.URL, "bucket": "copies", "accessKey": rootUser, "secretKey": rootPass}, nil); err != nil {
		t.Fatal(err)
	}
	tr = src.topology(t)
	if len(tr.Peers) != 1 || len(tr.Peers[0].Flows) != 1 {
		t.Fatalf("a target without a rule: %+v", tr.Peers)
	}
	p := tr.Peers[0]
	if p.Kind != "s3" || strings.Join(p.Roles, ",") != "replication-target" || len(p.Endpoints) != 1 || p.Endpoints[0] != dst.hs.URL ||
		p.Name != strings.TrimPrefix(dst.hs.URL, "http://") || p.State != "unknown" || p.Info != nil || len(p.Links) != 0 {
		t.Fatalf("peer: %+v", p)
	}
	if f := p.Flows[0]; f.Direction != "send" || f.Rule != "none" || f.SourceBucket != "" || f.TargetBucket != "copies" || f.Target != "dr" || f.State != "unknown" || f.Reason != "no-rule" {
		t.Fatalf("flow without a rule: %+v", f)
	}

	// The answer holds no key of the target, and no counters that would
	// read as zero where there are none.
	var raw json.RawMessage
	if err := src.c.Admin(ctx, http.MethodGet, "/topology", nil, nil, &raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), rootPass) || strings.Contains(string(raw), "secretKey") || strings.Contains(string(raw), "accessKey") {
		t.Fatalf("a key in the topology: %s", raw)
	}
	if !strings.Contains(string(raw), `"info":null`) || !strings.Contains(string(raw), `"queued":0`) {
		t.Fatalf("topology: %s", raw)
	}

	// With a rule, what is written arrives and the flow is ok.
	if err := src.c.SetVersioning(ctx, "data", "Enabled"); err != nil {
		t.Fatal(err)
	}
	if err := src.c.PutReplication(ctx, "data", []byte(ruleToDR)); err != nil {
		t.Fatal(err)
	}
	put(t, src.c, "data", "a.txt", "one")
	waitFor(t, "the object on the target", 20*time.Second, func() bool { return exists(dst.c, "copies", "a.txt") })
	var f topoFlowReply
	waitFor(t, "the flow to be ok", 20*time.Second, func() bool {
		tr = src.topology(t)
		f = tr.Peers[0].Flows[0]
		return f.Completed != nil && *f.Completed == 1 && *f.Queued == 0
	})
	if len(tr.Peers) != 1 || len(tr.Peers[0].Flows) != 1 || tr.Peers[0].ID != p.ID || tr.Peers[0].State != "ok" {
		t.Fatalf("peers: %+v", tr.Peers)
	}
	if f.Direction != "send" || f.Rule != "enabled" || f.SourceBucket != "data" || f.TargetBucket != "copies" || f.State != "ok" || f.Reason != "" || *f.Retrying != 0 {
		t.Fatalf("flow: %+v", f)
	}
	if !tr.Self.Buckets[0].Replicated {
		t.Fatalf("bucket: %+v", tr.Self.Buckets[0])
	}
	if r, v, l := tr.check("replica"), tr.check("versions"), tr.check("lag"); r != "ok" || v != "ok" || l != "ok" {
		t.Fatalf("checks with a target: %s / %s / %s", r, v, l)
	}
	for _, c := range tr.Checks {
		if c.ID == "versions" && !c.Partial {
			t.Fatalf("versions: the target's side is not checked, and the answer does not say so: %+v", c)
		}
	}
	for _, id := range []string{"object-lock", "source-compromise", "expected", "config-backup"} {
		if got := tr.check(id); !strings.HasPrefix(got, "unknown ") {
			t.Fatalf("%s: %s", id, got)
		}
	}

	// The target stops: the next version fails and waits for its retry.
	dst.hs.Close()
	put(t, src.c, "data", "b.txt", "two")
	waitFor(t, "the flow to be degraded", 20*time.Second, func() bool {
		tr = src.topology(t)
		f = tr.Peers[0].Flows[0]
		return f.State == "degraded"
	})
	if f.Reason != "retrying" || *f.Retrying != 1 || *f.Queued != 1 || f.LastError == "" || tr.Peers[0].State != "degraded" {
		t.Fatalf("flow to a stopped target: %+v", f)
	}
	if r, l := tr.check("replica"), tr.check("lag"); r != "ok" || l != "warn retrying" {
		t.Fatalf("checks with a stopped target: %s / %s", r, l)
	}
}

// A backup link, seen from the server that sends and from the one that
// receives.
func TestTopologyBackupLink(t *testing.T) {
	ctx := context.Background()
	src, dst := startBackupServer(t, false), startBackupServer(t, false)
	for _, b := range []string{"photos", "docs"} {
		if err := src.c.MakeBucket(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	put(t, src.c, "photos", "a.txt", "a")
	var lr linkReply
	if err := src.c.Admin(ctx, http.MethodPost, "/backup/links", nil, map[string]any{
		"code": dst.newCode(t), "address": dst.hs.URL, "buckets": []string{"photos", "docs"},
	}, &lr); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the object on the receiver", 20*time.Second, func() bool { return exists(dst.c, "photos", "a.txt") })

	// The sending side: one peer for the link, its two targets under it and
	// nowhere else.
	var tr topoReply
	waitFor(t, "the flows to be ok", 20*time.Second, func() bool {
		tr = src.topology(t)
		return len(tr.Peers) == 1 && tr.Peers[0].State == "ok"
	})
	p := tr.Peers[0]
	if p.Kind != "pinion" || strings.Join(p.Roles, ",") != "replication-target" || p.Name != lr.Peer || p.Name == "" ||
		len(p.Endpoints) != 1 || p.Endpoints[0] != dst.hs.URL || len(p.Links) != 1 || p.Links[0].ID != lr.ID || p.Info != nil {
		t.Fatalf("peer of the sending side: %+v", p)
	}
	if len(p.Flows) != 2 || len(src.inst.Replication.Status()) != 2 {
		t.Fatalf("flows: %+v", p.Flows)
	}
	for i, source := range []string{"docs", "photos"} {
		f := p.Flows[i]
		if f.Direction != "send" || f.SourceBucket != source || f.TargetBucket != source || f.Link != lr.ID || !strings.HasPrefix(f.Target, "bk-") ||
			f.Rule != "enabled" || f.State != "ok" || f.Queued == nil {
			t.Fatalf("flow %d of the sending side: %+v", i, f)
		}
	}
	if r, l := tr.check("replica"), tr.check("lag"); r != "ok" || l != "ok" {
		t.Fatalf("checks of the sending side: %s / %s", r, l)
	}

	// The receiving side: the sender with what it sends, and when the last
	// replica came. The buckets that hold replicas are not asked to be sent
	// on.
	waitFor(t, "the receiving side to see a replica", 20*time.Second, func() bool {
		tr = dst.topology(t)
		return len(tr.Peers) == 1 && !tr.Peers[0].LastReceived.IsZero()
	})
	p = tr.Peers[0]
	if p.Kind != "pinion" || strings.Join(p.Roles, ",") != "replication-source" || p.Name == "" || p.From == "" || p.Endpoints == nil || len(p.Endpoints) != 0 ||
		len(p.Links) != 1 || p.Links[0].ID != lr.ID || p.State != "ok" || p.Info != nil {
		t.Fatalf("peer of the receiving side: %+v", p)
	}
	if len(p.Flows) != 2 {
		t.Fatalf("flows of the receiving side: %+v", p.Flows)
	}
	for i, source := range []string{"docs", "photos"} {
		f := p.Flows[i]
		if f.Direction != "receive" || f.SourceBucket != source || f.TargetBucket != source || f.Link != lr.ID || f.State != "ok" ||
			f.LastReceived.IsZero() || f.Queued != nil || f.Completed != nil || f.Rule != "" || f.Target != "" {
			t.Fatalf("flow %d of the receiving side: %+v", i, f)
		}
	}
	for _, b := range tr.Self.Buckets {
		if !b.Receiving || b.Versioning != "Enabled" {
			t.Fatalf("receiving bucket: %+v", b)
		}
	}
	if r, v := tr.check("replica"), tr.check("versions"); r != "unknown no-buckets" || v != "ok" {
		t.Fatalf("checks of the receiving side: %s / %s", r, v)
	}

	// Receiving stops: the link stays listed and says so.
	if err := dst.c.Admin(ctx, http.MethodDelete, "/backup/receive/"+lr.ID, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	tr = dst.topology(t)
	if p := tr.Peers[0]; p.State != "unknown" || p.Links[0].Stopped != "here" || p.Flows[0].Reason != "stopped" {
		t.Fatalf("a stopped link: %+v", p)
	}
}

// The topology names endpoints and buckets: only admin:Topology reads it.
func TestTopologyAuthorization(t *testing.T) {
	ctx := context.Background()
	s := startBackupServer(t, false)
	if _, err := s.inst.IAM.PutPolicy("topology-read", []byte(
		`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["admin:Topology"],"Resource":["arn:pinion:admin:::*"]}]}`)); err != nil {
		t.Fatal(err)
	}
	for user, policy := range map[string]string{"reader": "readwrite", "replicator": "", "viewer": "topology-read"} {
		var policies []string
		if policy != "" {
			policies = []string{policy}
		}
		if _, err := s.inst.IAM.AddUser(user, "secret-of-"+user, policies); err != nil {
			t.Fatal(err)
		}
		c, err := client.New(s.hs.URL, user, "secret-of-"+user, "us-east-1")
		if err != nil {
			t.Fatal(err)
		}
		var raw json.RawMessage
		err = c.Admin(ctx, http.MethodGet, "/topology", nil, nil, &raw)
		var ae *client.APIError
		switch {
		case user == "viewer" && (err != nil || !strings.Contains(string(raw), `"self"`)):
			t.Fatalf("a user with admin:Topology: %v %s", err, raw)
		case user != "viewer" && (!errors.As(err, &ae) || ae.Code != "AccessDenied" || !strings.Contains(ae.Hint, "admin:Topology")):
			t.Fatalf("user %s: %v", user, err)
		}
	}
	// Only GET.
	err := s.c.Admin(ctx, http.MethodPost, "/topology", nil, nil, nil)
	var ae *client.APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusNotFound {
		t.Fatalf("POST /topology: %v", err)
	}
}

// Two rules that send a bucket to the same target are one flow, which says
// how many rules there are.
func TestTopologyRulesOfOneTarget(t *testing.T) {
	ctx := context.Background()
	src, dst := startBackupServer(t, false), startBackupServer(t, false)
	for _, s := range []struct {
		c      *client.Client
		bucket string
	}{{src.c, "data"}, {dst.c, "copies"}} {
		if err := s.c.MakeBucket(ctx, s.bucket); err != nil {
			t.Fatal(err)
		}
		if err := s.c.SetVersioning(ctx, s.bucket, "Enabled"); err != nil {
			t.Fatal(err)
		}
	}
	if err := src.c.Admin(ctx, http.MethodPost, "/replication/targets", nil, map[string]any{
		"id": "dr", "endpoint": dst.hs.URL, "bucket": "copies", "accessKey": rootUser, "secretKey": rootPass}, nil); err != nil {
		t.Fatal(err)
	}
	rule := func(id string, priority int) string {
		return `<Rule><ID>` + id + `</ID><Status>Enabled</Status><Priority>` + string(rune('0'+priority)) + `</Priority><Filter></Filter>` +
			`<DeleteMarkerReplication><Status>Disabled</Status></DeleteMarkerReplication>` +
			`<Destination><Bucket>arn:pinion:replication::dr:copies</Bucket></Destination></Rule>`
	}
	two := `<ReplicationConfiguration>` + rule("first", 1) + rule("second", 2) + `</ReplicationConfiguration>`
	if err := src.c.PutReplication(ctx, "data", []byte(two)); err != nil {
		t.Fatal(err)
	}
	var tr struct {
		Peers []struct {
			Flows []struct {
				SourceBucket, Rule string
				Rules              int
				SharedTarget       bool
			}
		}
	}
	if err := src.c.Admin(ctx, http.MethodGet, "/topology", nil, nil, &tr); err != nil {
		t.Fatal(err)
	}
	if len(tr.Peers) != 1 || len(tr.Peers[0].Flows) != 1 {
		t.Fatalf("two rules to one target: %+v", tr.Peers)
	}
	if f := tr.Peers[0].Flows[0]; f.SourceBucket != "data" || f.Rule != "enabled" || f.Rules != 2 || f.SharedTarget {
		t.Fatalf("flow: %+v", f)
	}
}

// The name and the S3 endpoint a server was given are what the topology
// shows, and a server in a container says so: its own host name and
// addresses are those inside the container.
func TestTopologyNameURLAndContainer(t *testing.T) {
	type reply struct {
		Self struct {
			Name      string
			Container bool
			Endpoints struct {
				S3         []string
				Configured bool
			}
		}
	}
	get := func(s *backupServer) reply {
		t.Helper()
		var r reply
		if err := s.c.Admin(context.Background(), http.MethodGet, "/topology", nil, nil, &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	defer server.SetInContainer(false)()
	plain := startBackupServer(t, false)
	if r := get(plain); r.Self.Name == "" || r.Self.Container || r.Self.Endpoints.Configured || len(r.Self.Endpoints.S3) != 1 || r.Self.Endpoints.S3[0] != plain.hs.URL {
		t.Fatalf("no settings: %+v", r.Self)
	}
	named := startBackupServer(t, false, func(cfg *server.Config) {
		cfg.ServerName, cfg.ServerURL = "attic", "http://attic.example.com:9000"
	})
	server.SetInContainer(true)
	r := get(named)
	if r.Self.Name != "attic" || !r.Self.Container || !r.Self.Endpoints.Configured || len(r.Self.Endpoints.S3) != 1 || r.Self.Endpoints.S3[0] != "http://attic.example.com:9000" {
		t.Fatalf("a name and a URL in a container: %+v", r.Self)
	}
	if r := get(plain); !r.Self.Container || r.Self.Endpoints.Configured || r.Self.Endpoints.S3[0] != plain.hs.URL {
		t.Fatalf("a container without settings: %+v", r.Self)
	}
}
