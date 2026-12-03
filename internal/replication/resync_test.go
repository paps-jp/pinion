// SPDX-License-Identifier: MIT OR Apache-2.0

package replication

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestParseStatuses(t *testing.T) {
	for in, want := range map[string][]string{
		"":                       nil,
		"pending":                {"PENDING"},
		" Failed , pending,":     {"FAILED", "PENDING"},
		"none,completed":         {"NONE", "COMPLETED"},
		"pending,PENDING,failed": {"PENDING", "FAILED"},
	} {
		got, err := ParseStatuses(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("ParseStatuses(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"replica", "sent", "pending;failed"} {
		if got, err := ParseStatuses(in); err == nil {
			t.Errorf("ParseStatuses(%q) = %v, want an error", in, got)
		}
	}
}

func TestResyncWants(t *testing.T) {
	statuses := []string{"", StatusPending, StatusFailed, StatusCompleted, StatusReplica}
	for _, c := range []struct {
		o    ResyncOptions
		want []bool
	}{
		{ResyncOptions{}, []bool{true, true, true, false, false}},
		{ResyncOptions{All: true}, []bool{true, true, true, true, false}},
		{ResyncOptions{Status: []string{StatusPending, StatusFailed}}, []bool{false, true, true, false, false}},
		{ResyncOptions{Status: []string{StatusNone}}, []bool{true, false, false, false, false}},
		{ResyncOptions{Status: []string{StatusCompleted}}, []bool{false, false, false, true, false}},
	} {
		for i, st := range statuses {
			if got := c.o.wants(st); got != c.want[i] {
				t.Errorf("%+v wants %q = %v, want %v", c.o, st, got, c.want[i])
			}
		}
	}
}

// The directory of the resyncs lies next to the queues of the targets and
// must not be taken for a target: no queue is laid out in it.
func TestResyncDirIsNotATarget(t *testing.T) {
	if ValidID(resyncDir) {
		t.Fatalf("%q could be the ID of a target", resyncDir)
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, resyncDir), 0o700); err != nil {
		t.Fatal(err)
	}
	// A finished resync is shown again after a restart, and not run again.
	saved := `{"bucket":"prod","prefix":"a/","state":"finished","started":"2026-01-02T03:04:05Z","finished":"2026-01-02T03:05:00Z","scanned":7,"queued":3,"after":"a/z"}`
	if err := os.WriteFile(filepath.Join(dir, resyncDir, "b-prod.json"), []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	r := New(Options{Dir: dir, Targets: &memTargets{}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.Start(ctx)
	if _, err := os.Stat(filepath.Join(dir, resyncDir, layoutFile)); !os.IsNotExist(err) {
		t.Fatalf("a queue was laid out in the directory of the resyncs (%v)", err)
	}
	rs := r.Resyncs()
	if len(rs) != 1 || rs[0].Bucket != "prod" || rs[0].State != ResyncFinished || rs[0].Scanned != 7 || rs[0].Queued != 3 ||
		rs[0].Prefix != "a/" || rs[0].After != "a/z" || !rs[0].Started.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Fatalf("resyncs after a restart: %+v", rs)
	}
	if _, err := r.StopResync("prod"); err != ErrNoResync {
		t.Fatalf("stopping a finished resync: %v, want ErrNoResync", err)
	}
	if _, err := r.StopResync("other"); err != ErrNoResync {
		t.Fatalf("stopping a resync that never was: %v, want ErrNoResync", err)
	}
}
