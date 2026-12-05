// SPDX-License-Identifier: MIT OR Apache-2.0

package textindex

import (
	"context"
	"errors"
	"strings"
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

// A lifecycle transition moves an object to another pool unchanged: it is
// not sent again.
func TestTransitionNotSent(t *testing.T) {
	rec := &recorder{}
	f := &Feeder{Layer: goneLayer{}, Plugin: func() Plugin { return rec }}
	moved := []byte(`{"Records":[{"eventName":"s3:LifecycleTransition","s3":{"bucket":{"name":"docs"},"object":{"key":"a.txt"}}}]}`)
	if err := f.deliver(context.Background(), moved); err != nil || len(rec.items) != 0 {
		t.Fatalf("transition: %v, sent %+v", err, rec.items)
	}
	put := []byte(`{"Records":[{"eventName":"s3:ObjectCreated:Put","s3":{"bucket":{"name":"docs"},"object":{"key":"a.txt"}}}]}`)
	if err := f.deliver(context.Background(), put); err != nil || len(rec.items) != 1 {
		t.Fatalf("put: %v, sent %+v", err, rec.items)
	}
}
