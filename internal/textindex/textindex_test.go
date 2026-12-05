// SPDX-License-Identifier: MIT OR Apache-2.0

package textindex

import (
	"context"
	"errors"
	"testing"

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
