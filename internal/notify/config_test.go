// SPDX-License-Identifier: MIT OR Apache-2.0

package notify

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
)

func TestParseAndMatch(t *testing.T) {
	raw := `<NotificationConfiguration>
	  <QueueConfiguration><Id>imgs</Id><Queue>arn:pinion:sqs::a:webhook</Queue><Event>s3:ObjectCreated:*</Event>
	    <Filter><S3Key><FilterRule><Name>prefix</Name><Value>img/</Value></FilterRule><FilterRule><Name>suffix</Name><Value>.jpg</Value></FilterRule></S3Key></Filter></QueueConfiguration>
	  <TopicConfiguration><Id>all-deletes</Id><Topic>arn:minio:sqs::b:webhook</Topic><Event>s3:ObjectRemoved:Delete</Event></TopicConfiguration>
	</NotificationConfiguration>`
	c, err := Parse([]byte(raw), map[string]bool{"a": true, "b": true})
	if err != nil {
		t.Fatal(err)
	}
	if m := c.Match("s3:ObjectCreated:Put", "img/x.jpg"); len(m) != 1 || m[0] != [2]string{"imgs", "a"} {
		t.Fatalf("match: %v", m)
	}
	for _, k := range []string{"img/x.png", "doc/x.jpg"} {
		if m := c.Match("s3:ObjectCreated:Put", k); len(m) != 0 {
			t.Fatalf("filtered %s: %v", k, m)
		}
	}
	if m := c.Match("s3:ObjectRemoved:Delete", "anything"); len(m) != 1 || m[0][1] != "b" {
		t.Fatalf("delete match: %v", m)
	}
	if m := c.Match("s3:ObjectRemoved:DeleteMarkerCreated", "anything"); len(m) != 0 {
		t.Fatalf("exact event name: %v", m)
	}
	if _, err := Parse([]byte(raw), map[string]bool{"a": true}); err == nil {
		t.Fatal("unknown target accepted")
	}
	bad := `<NotificationConfiguration><QueueConfiguration><Queue>arn:pinion:sqs::a:webhook</Queue><Event>s3:Bogus</Event></QueueConfiguration></NotificationConfiguration>`
	if _, err := Parse([]byte(bad), map[string]bool{"a": true}); err == nil {
		t.Fatal("unknown event accepted")
	}
}

// An internal (subscribed) target cannot be named by a bucket's
// notification configuration.
func TestSubscribedTargetIsInternal(t *testing.T) {
	n, err := New(Options{Dir: t.TempDir(), Targets: []Target{
		{ID: "hook", Endpoint: "http://127.0.0.1:1/x"},
		{ID: "text-index", Type: TypePlugin, Deliver: func(context.Context, []byte) error { return nil }, Subscribe: func(string) bool { return true }},
	}})
	if err != nil {
		t.Fatal(err)
	}
	known := n.Known()
	if !known["hook"] || known["text-index"] {
		t.Fatalf("known targets: %v", known)
	}
	if _, err := Parse([]byte(`<NotificationConfiguration><QueueConfiguration><Queue>arn:pinion:sqs::text-index:plugin</Queue><Event>s3:ObjectCreated:*</Event></QueueConfiguration></NotificationConfiguration>`), known); err == nil {
		t.Fatal("a configuration named the internal target")
	}
}

// A NoDeadLetter target keeps its events queued however often delivery
// fails; others move them to the dead-letter queue.
func TestNoDeadLetter(t *testing.T) {
	fail := func(context.Context, []byte) error { return errors.New("down") }
	n, err := New(Options{Dir: t.TempDir(), MaxAttempts: 2, Log: slog.New(slog.DiscardHandler), Targets: []Target{
		{ID: "keep", Type: TypePlugin, Deliver: fail, NoDeadLetter: true},
		{ID: "drop", Type: TypePlugin, Deliver: fail},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"keep", "drop"} {
		w, _ := n.target(id)
		if err := w.enqueue(Message{EventName: "s3:ObjectCreated:Put", Key: "b/k"}); err != nil {
			t.Fatal(err)
		}
		name := listJSON(filepath.Join(w.dir, "queue"))[0]
		for i := 0; i < 5; i++ {
			w.deliver(context.Background(), name)
		}
		queued, dead := len(listJSON(filepath.Join(w.dir, "queue"))), len(listJSON(filepath.Join(w.dir, "dlq")))
		if id == "keep" && (queued != 1 || dead != 0) || id == "drop" && (queued != 0 || dead != 1) {
			t.Errorf("%s: queued %d, dead-letter %d", id, queued, dead)
		}
	}
}
