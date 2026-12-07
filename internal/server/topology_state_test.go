// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"slices"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/replication"
)

func TestTopologySendState(t *testing.T) {
	failed := &replication.ResyncStatus{State: replication.ResyncFailed}
	running := &replication.ResyncStatus{State: replication.ResyncRunning}
	for _, c := range []struct {
		name          string
		st            replication.TargetStatus
		resync        *replication.ResyncStatus
		state, reason string
	}{
		{"idle", replication.TargetStatus{}, nil, stateOK, ""},
		{"sending", replication.TargetStatus{Queued: 40, OldestSeconds: 12}, running, stateOK, ""},
		// An error that is over: nothing is set aside any more.
		{"recovered", replication.TargetStatus{Completed: 9, Failed: 3, LastError: "connection refused"}, nil, stateOK, ""},
		{"retrying", replication.TargetStatus{Queued: 3, Retrying: 1, OldestSeconds: 30, LastError: "connection refused"}, nil, stateDegraded, "retrying"},
		{"retrying, just under the limit", replication.TargetStatus{Queued: 3, Retrying: 3, OldestSeconds: downAfter.Seconds() - 1}, nil, stateDegraded, "retrying"},
		{"failing for long", replication.TargetStatus{Queued: 3, Retrying: 3, OldestSeconds: downAfter.Seconds()}, nil, stateDown, "failing"},
		// A long queue that moves is late, not down.
		{"lag", replication.TargetStatus{Queued: 90000, OldestSeconds: lagLimit.Seconds() + 5}, nil, stateDegraded, "lag"},
		{"lag under the limit", replication.TargetStatus{Queued: 90000, OldestSeconds: lagLimit.Seconds() - 5}, nil, stateOK, ""},
		{"resync failed", replication.TargetStatus{}, failed, stateDegraded, "resync-failed"},
		{"failing wins over a failed resync", replication.TargetStatus{Queued: 1, Retrying: 1, OldestSeconds: 3 * 3600}, failed, stateDown, "failing"},
	} {
		if state, reason := sendState(c.st, c.resync); state != c.state || reason != c.reason {
			t.Errorf("%s: %s (%s), want %s (%s)", c.name, state, reason, c.state, c.reason)
		}
	}
}

func TestTopologyReceiveState(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name          string
		stopped       string
		last          time.Time
		state, reason string
	}{
		{"nothing since the start", "", time.Time{}, stateUnknown, "no-replica-yet"},
		{"a replica just now", "", now.Add(-time.Minute), stateOK, ""},
		{"a replica long ago", "", now.Add(-lagLimit), stateUnknown, "no-recent-replica"},
		{"stopped", "sender", now.Add(-time.Minute), stateUnknown, "stopped"},
	} {
		if state, reason := receiveState(c.stopped, c.last, now); state != c.state || reason != c.reason {
			t.Errorf("%s: %s (%s), want %s (%s)", c.name, state, reason, c.state, c.reason)
		}
	}
}

func TestTopologyWorse(t *testing.T) {
	for _, c := range [][3]string{
		{stateUnknown, stateOK, stateOK},
		{stateOK, stateUnknown, stateOK},
		{stateOK, stateDegraded, stateDegraded},
		{stateDown, stateDegraded, stateDown},
		{stateUnknown, stateUnknown, stateUnknown},
	} {
		if got := worse(c[0], c[1]); got != c[2] {
			t.Errorf("worse(%s, %s) = %s, want %s", c[0], c[1], got, c[2])
		}
	}
}

func TestTopologyChecks(t *testing.T) {
	send := func(bucket, state, reason string, lag float64) topoFlow {
		return topoFlow{Direction: "send", SourceBucket: bucket, Rule: "enabled", State: state, Reason: reason,
			flowCounters: &flowCounters{LagSeconds: lag}}
	}
	versioned := func(name string, days int) topoBucket {
		return topoBucket{Name: name, Versioning: "Enabled", NoncurrentDays: days}
	}
	target := func(flows ...topoFlow) []*topoPeer {
		return []*topoPeer{{Roles: []string{"replication-target"}, Flows: flows}}
	}
	type want struct {
		state, reason string
		buckets       []string
	}
	for _, c := range []struct {
		name                   string
		buckets                []topoBucket
		peers                  []*topoPeer
		replica, versions, lag want
	}{
		{name: "no buckets",
			replica: want{checkUnknown, "no-buckets", nil}, versions: want{checkUnknown, "no-buckets", nil}, lag: want{checkUnknown, "no-replication", nil}},
		{name: "a bucket and no target", buckets: []topoBucket{{Name: "a"}},
			replica: want{checkFail, "no-replication", []string{"a"}}, versions: want{checkFail, "versioning-off", []string{"a"}},
			lag: want{checkUnknown, "no-replication", nil}},
		{name: "every bucket is sent", buckets: []topoBucket{versioned("a", 30), versioned("b", 0)},
			peers:   target(send("a", stateOK, "", 2), send("b", stateOK, "", 0)),
			replica: want{checkOK, "", nil}, versions: want{checkOK, "", nil}, lag: want{checkOK, "", nil}},
		{name: "one bucket is not sent, old versions go after 3 days", buckets: []topoBucket{versioned("a", 3), versioned("b", 30)},
			peers:   target(send("a", stateOK, "", 0)),
			replica: want{checkWarn, "some-buckets", []string{"b"}}, versions: want{checkWarn, "short-retention", []string{"a"}}, lag: want{checkOK, "", nil}},
		{name: "the target is down", buckets: []topoBucket{versioned("a", 0)},
			peers:   target(send("a", stateDown, "failing", 7200)),
			replica: want{checkFail, "target-down", []string{"a"}}, versions: want{checkOK, "", nil}, lag: want{checkFail, "failing", nil}},
		// A second target that takes the bucket keeps the replica check ok;
		// the flow that is down still shows in the lag check.
		{name: "one of two targets is down", buckets: []topoBucket{versioned("a", 0)},
			peers:   target(send("a", stateDown, "failing", 7200), send("a", stateOK, "", 0)),
			replica: want{checkOK, "", nil}, versions: want{checkOK, "", nil}, lag: want{checkFail, "failing", nil}},
		{name: "late", buckets: []topoBucket{versioned("a", 0)},
			peers:   target(send("a", stateDegraded, "lag", 4000)),
			replica: want{checkOK, "", nil}, versions: want{checkOK, "", nil}, lag: want{checkWarn, "lag", nil}},
		// A bucket that holds replicas is not sent on, and a disabled rule
		// or a link that is not set up yet sends nothing.
		{name: "a receiving server", buckets: []topoBucket{{Name: "r", Versioning: "Enabled", Receiving: true}},
			peers:   []*topoPeer{{Roles: []string{"replication-source"}, Flows: []topoFlow{{Direction: "receive", SourceBucket: "x", TargetBucket: "r", State: stateOK}}}},
			replica: want{checkUnknown, "no-buckets", nil}, versions: want{checkOK, "", nil}, lag: want{checkUnknown, "no-replication", nil}},
		{name: "a disabled rule", buckets: []topoBucket{versioned("a", 0)},
			peers:   target(topoFlow{Direction: "send", SourceBucket: "a", Rule: "disabled", State: stateUnknown, flowCounters: &flowCounters{}}),
			replica: want{checkFail, "no-replication", []string{"a"}}, versions: want{checkOK, "", nil}, lag: want{checkUnknown, "no-replication", nil}},
	} {
		checks := topologyChecks(c.buckets, c.peers)
		if len(checks) != 7 {
			t.Fatalf("%s: %d checks", c.name, len(checks))
		}
		for i, ch := range checks {
			if ch.N != i+1 {
				t.Fatalf("%s: check %d has number %d", c.name, i+1, ch.N)
			}
		}
		for _, x := range []struct {
			got  topoCheck
			want want
		}{{checks[0], c.replica}, {checks[1], c.versions}, {checks[4], c.lag}} {
			if x.got.State != x.want.state || x.got.Reason != x.want.reason || !slices.Equal(x.got.Buckets, x.want.buckets) {
				t.Errorf("%s: %s is %s (%s) %v, want %s (%s) %v", c.name, x.got.ID, x.got.State, x.got.Reason, x.got.Buckets,
					x.want.state, x.want.reason, x.want.buckets)
			}
		}
		// What needs the other server, or a record that is not kept, is
		// never guessed.
		for _, i := range []int{2, 3, 5, 6} {
			if checks[i].State != checkUnknown || checks[i].Reason == "" {
				t.Errorf("%s: %s is %s (%s), want unknown with a reason", c.name, checks[i].ID, checks[i].State, checks[i].Reason)
			}
		}
	}

	// The shortest retention is reported, and the other side is said not to
	// be checked once something is sent.
	checks := topologyChecks([]topoBucket{versioned("a", 30), versioned("b", 14), versioned("c", 0)}, target(send("a", stateOK, "", 0)))
	if v := checks[1]; v.Days != 14 || v.ThresholdDays != minRetentionDays || !v.Partial {
		t.Errorf("versions: %+v", v)
	}
	// Many buckets: the names are cut, the count is not.
	var many []topoBucket
	for i := range checkBucketsMax + 5 {
		many = append(many, topoBucket{Name: "b" + string(rune('a'+i))})
	}
	if r := topologyChecks(many, nil)[0]; len(r.Buckets) != checkBucketsMax || r.Count != checkBucketsMax+5 {
		t.Errorf("replica with many buckets: %d names, count %d", len(r.Buckets), r.Count)
	}
}

func TestTopologyHelpers(t *testing.T) {
	if got := listenURLs("https", "192.0.2.16:9000"); !slices.Equal(got, []string{"https://192.0.2.16:9000"}) {
		t.Errorf("one address: %v", got)
	}
	if got := listenURLs("http", "s3.example.com:9000"); !slices.Equal(got, []string{"http://s3.example.com:9000"}) {
		t.Errorf("a name: %v", got)
	}
	for _, addr := range []string{"0.0.0.0:9000", "[::]:9000", ":9000"} {
		got := listenURLs("http", addr)
		if len(got) == 0 {
			t.Errorf("%s: no URL", addr)
		}
		for _, u := range got {
			if u == "http://0.0.0.0:9000" || u == "http://[::]:9000" || u == "http://:9000" {
				t.Errorf("%s: %v", addr, got)
			}
		}
	}
	if got := listenURLs("http", "nonsense"); len(got) != 0 {
		t.Errorf("no port: %v", got)
	}
	if endpointKey("HTTPS://S3.Example.com:9000/ ") != endpointKey("https://s3.example.com:9000") {
		t.Error("endpoints of one server differ")
	}
	if endpointHost("https://s3.example.com:9000") != "s3.example.com:9000" {
		t.Errorf("host: %s", endpointHost("https://s3.example.com:9000"))
	}
	lock := func(doc string) *topoLock { return lockOf([]byte(doc)) }
	if l := lock(""); l != nil {
		t.Errorf("no Object Lock: %+v", l)
	}
	if l := lock(`<ObjectLockConfiguration><ObjectLockEnabled>Enabled</ObjectLockEnabled></ObjectLockConfiguration>`); l == nil || l.Mode != "" || l.Days != 0 {
		t.Errorf("Object Lock without a default retention: %+v", l)
	}
	if l := lock(`<ObjectLockConfiguration><ObjectLockEnabled>Enabled</ObjectLockEnabled><Rule><DefaultRetention><Mode>COMPLIANCE</Mode><Years>1</Years></DefaultRetention></Rule></ObjectLockConfiguration>`); l == nil || l.Mode != "COMPLIANCE" || l.Days != 365 {
		t.Errorf("a year: %+v", l)
	}
}

// Rules of one bucket for a target are one entry: enabled when one of them
// is, and deletions as the enabled ones say.
func TestTopologyAddRule(t *testing.T) {
	var refs []ruleRef
	refs = addRule(refs, "a", false, true)
	refs = addRule(refs, "b", true, false)
	refs = addRule(refs, "a", true, false)
	refs = addRule(refs, "a", true, true)
	refs = addRule(refs, "a", false, false)
	want := []ruleRef{{bucket: "a", enabled: true, deletes: true, count: 4}, {bucket: "b", enabled: true, count: 1}}
	if !slices.Equal(refs, want) {
		t.Fatalf("rules: %+v, want %+v", refs, want)
	}
	// A disabled rule that sends deletions says nothing about the enabled one.
	refs = addRule(addRule(nil, "c", false, true), "c", true, false)
	if !slices.Equal(refs, []ruleRef{{bucket: "c", enabled: true, count: 2}}) {
		t.Fatalf("a disabled rule first: %+v", refs)
	}
}
