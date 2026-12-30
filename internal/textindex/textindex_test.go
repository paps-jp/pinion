// SPDX-License-Identifier: MIT OR Apache-2.0

package textindex

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/plugin"
	"github.com/paps-jp/pinion/internal/storage"
)

// brokenLayer has one enabled bucket whose objects cannot be read.
type brokenLayer struct{ Layer }

func (brokenLayer) GetBucketConfig(context.Context, string) (storage.BucketConfig, error) {
	return storage.BucketConfig{TextIndex: &storage.BucketTextIndex{}}, nil
}

func (brokenLayer) OpenObject(context.Context, string, string, string) (storage.Object, error) {
	return nil, errors.New("bitrot: no healthy shard")
}

type recorder struct {
	Plugin
	items []plugin.IndexItem
}

func (r *recorder) Index(_ context.Context, req plugin.IndexRequest) error {
	r.items = append(r.items, req.Items...)
	return nil
}

// An object that cannot be read is retried, then sent as skipped, so it
// does not hold up the events queued behind it (the queue never drops
// events of this target).
func TestUnreadableObjectIsSkipped(t *testing.T) {
	rec := &recorder{}
	f := &Feeder{Layer: brokenLayer{}, Plugin: func() Plugin { return rec }}
	if !f.Target().NoDeadLetter {
		t.Fatal("the internal target may move events to the dead-letter queue")
	}
	ev := []byte(`{"Records":[{"s3":{"bucket":{"name":"docs"},"object":{"key":"a+b%E8%AB%8B.txt"}}}]}`)
	for i := 1; i < maxReadAttempts; i++ {
		if err := f.deliver(context.Background(), ev); err == nil {
			t.Fatalf("attempt %d succeeded", i)
		}
	}
	if err := f.deliver(context.Background(), ev); err != nil {
		t.Fatalf("last attempt: %v", err)
	}
	if len(rec.items) != 1 || rec.items[0].Skipped != SkipReadFailed || rec.items[0].Key != "a b請.txt" {
		t.Fatalf("sent %+v", rec.items)
	}
}

// goneLayer has one enabled bucket whose objects are all gone.
type goneLayer struct{ Layer }

func (goneLayer) ListBuckets(context.Context) ([]storage.BucketInfo, error) {
	return []storage.BucketInfo{{Name: "docs"}}, nil
}

func (goneLayer) GetBucketConfig(context.Context, string) (storage.BucketConfig, error) {
	return storage.BucketConfig{TextIndex: &storage.BucketTextIndex{}}, nil
}

func (goneLayer) OpenObject(context.Context, string, string, string) (storage.Object, error) {
	return nil, storage.ErrObjectNotFound
}

// retryPlugin reports objects worth sending again.
type retryPlugin struct {
	recorder
	sent chan []string
}

func (p *retryPlugin) IndexStatus(context.Context, plugin.IndexStatusRequest) ([]plugin.BucketIndexStatus, error) {
	return []plugin.BucketIndexStatus{{Bucket: "docs", BackfillDone: true, Retry: 3}}, nil
}

func (p *retryPlugin) ListSkipped(_ context.Context, req plugin.ListSkippedRequest) (plugin.ListSkippedResponse, error) {
	if !req.RetryOnly {
		return plugin.ListSkippedResponse{}, errors.New("not retry only")
	}
	all := []plugin.SkippedObject{{Key: "a.pdf"}, {Key: "b.docx"}, {Key: "c.pdf"}}
	var out plugin.ListSkippedResponse
	for _, o := range all {
		if o.Key > req.After && len(out.Objects) < 2 {
			out.Objects = append(out.Objects, o)
		}
	}
	out.Truncated = out.Objects[len(out.Objects)-1].Key != "c.pdf"
	return out, nil
}

func (p *retryPlugin) Index(_ context.Context, req plugin.IndexRequest) error {
	var keys []string
	for _, it := range req.Items {
		keys = append(keys, it.Key)
	}
	p.sent <- keys
	return nil
}

// Objects the plugin can now handle are sent again by Resume.
func TestResendSkipped(t *testing.T) {
	p := &retryPlugin{sent: make(chan []string, 10)}
	f := &Feeder{Layer: goneLayer{}, Plugin: func() Plugin { return p }}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.Start(ctx, time.Hour)
	var got []string
	for len(got) < 3 {
		select {
		case keys := <-p.sent:
			got = append(got, keys...)
		case <-time.After(5 * time.Second):
			t.Fatalf("sent only %v", got)
		}
	}
	if strings.Join(got, ",") != "a.pdf,b.docx,c.pdf" {
		t.Fatalf("sent %v", got)
	}
}

// slowPlugin answers IndexStatus only when told to, whatever happens to
// the context, and counts what it is sent.
type slowPlugin struct {
	recorder
	asked   chan chan struct{}
	indexed atomic.Int32
}

func (p *slowPlugin) IndexStatus(context.Context, plugin.IndexStatusRequest) ([]plugin.BucketIndexStatus, error) {
	answer := make(chan struct{})
	p.asked <- answer
	<-answer
	return []plugin.BucketIndexStatus{{Bucket: "docs", BackfillDone: true}}, nil
}

func (p *slowPlugin) Index(context.Context, plugin.IndexRequest) error {
	p.indexed.Add(1)
	return nil
}

// A stopped backfill or job that ends after its successor started leaves
// the successor's entry: it is not started twice, and can be stopped.
func TestStoppedJobKeepsSuccessor(t *testing.T) {
	p := &slowPlugin{asked: make(chan chan struct{}, 10)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := &Feeder{Layer: goneLayer{}, Plugin: func() Plugin { return p }, ctx: ctx}
	job := func(ctx context.Context) error { _, err := p.IndexStatus(ctx, plugin.IndexStatusRequest{}); return err }
	for name, c := range map[string]struct {
		start, stop func()
		running     func() bool
	}{
		"backfill": {func() { f.startBackfill("docs") }, func() { f.stopBackfill("docs") }, func() bool { return f.backfills["docs"] != nil }},
		"job":      {func() { f.startJob("docs", "retry", job) }, func() { f.stopJobs("docs") }, func() bool { return f.jobs["retry\x00docs"] != nil }},
	} {
		running := func() bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			return c.running()
		}
		c.start()
		old := <-p.asked
		c.stop()
		c.start()
		successor := <-p.asked
		close(old)
		for end := time.Now().Add(100 * time.Millisecond); time.Now().Before(end); time.Sleep(time.Millisecond) {
			if !running() {
				t.Fatalf("%s: the stopped one removed its successor", name)
			}
		}
		close(successor)
		for end := time.Now().Add(5 * time.Second); running(); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: still listed after its end", name)
			}
		}
	}
}

// listedLayer has one object, whatever the context.
type listedLayer struct{ goneLayer }

func (listedLayer) ListObjects(context.Context, string, string, string, string, int) (storage.ListResult, error) {
	return storage.ListResult{Objects: []storage.ObjectInfo{{Key: "a.txt"}}}, nil
}

// freshPlugin has an index whose backfill has not started.
type freshPlugin struct{ slowPlugin }

func (p *freshPlugin) IndexStatus(context.Context, plugin.IndexStatusRequest) ([]plugin.BucketIndexStatus, error) {
	return nil, nil
}

// A backfill or job stopped while it waits for the bucket's lock, which a
// reindex holds to drop the index, sends nothing to the new index.
func TestStoppedWhileWaitingSendsNothing(t *testing.T) {
	p := &freshPlugin{}
	f := &Feeder{Layer: listedLayer{}, Plugin: func() Plugin { return p }}
	for name, run := range map[string]func(context.Context) error{
		"backfill": func(ctx context.Context) error { return f.Backfill(ctx, "docs") },
		"send":     func(ctx context.Context) error { return f.send(ctx, "docs", []string{"a.txt"}) },
	} {
		if err := run(context.Background()); err != nil || p.indexed.Swap(0) != 1 {
			t.Fatalf("%s: %v", name, err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		l := f.lock("docs")
		l.Lock()
		done := make(chan error, 1)
		go func() { done <- run(ctx) }()
		time.Sleep(50 * time.Millisecond) // until it waits
		cancel()
		l.Unlock()
		if err := <-done; !errors.Is(err, context.Canceled) || p.indexed.Load() != 0 {
			t.Fatalf("%s: %v, sent %d", name, err, p.indexed.Load())
		}
	}
}
