// SPDX-License-Identifier: MIT OR Apache-2.0

package migrate

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/client"
)

// runBucketVersions replays the full version history of every key, oldest
// first, into a versioned target bucket. Delete markers are recreated with a
// DELETE request. Version IDs are new on the target (S3 cannot set them), but
// the order and the content of the history are preserved.
//
// Resumable at key granularity: a key whose target history already has the
// same shape (count, sizes and delete markers in order) is skipped.
func runBucketVersions(ctx context.Context, src, dst *client.Client, bucket string, o RunOptions, report func(Event)) error {
	status, err := src.Versioning(ctx, bucket)
	if err != nil {
		return fmt.Errorf("read source versioning: %w", err)
	}
	lock, err := makeTargetBucket(ctx, src, dst, bucket, o.DryRun)
	if err != nil {
		return err
	}
	o.targetLock = lock
	// An unversioned source bucket has one (null) version per key: it is
	// replayed without turning versioning on for the target.
	if !o.DryRun && status != "" {
		if err := dst.SetVersioning(ctx, bucket, "Enabled"); err != nil {
			return fmt.Errorf("enable versioning on target: %w", err)
		}
	}
	report(Event{Type: EventBucket, Bucket: bucket})
	defer finishBucket(ctx, src, dst, bucket, o, report)

	srcHist, err := histories(ctx, src, bucket)
	if err != nil {
		return fmt.Errorf("list source versions: %w", err)
	}
	dstHist := map[string][]client.Version{}
	if !o.DryRun {
		if dstHist, err = histories(ctx, dst, bucket); err != nil {
			return fmt.Errorf("list target versions: %w", err)
		}
	}
	keys := make(chan string, o.Workers*4)
	var wg sync.WaitGroup
	for i := 0; i < o.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for key := range keys {
				replayKey(ctx, src, dst, bucket, key, srcHist[key], dstHist[key], o, report)
			}
		}()
	}
	for key := range srcHist {
		select {
		case keys <- key:
		case <-ctx.Done():
		}
	}
	close(keys)
	wg.Wait()
	if !o.DryRun && status == "Suspended" {
		if err := dst.SetVersioning(ctx, bucket, "Suspended"); err != nil {
			return fmt.Errorf("suspend versioning on target: %w", err)
		}
	}
	return ctx.Err()
}

// histories returns, per key, all versions oldest first.
func histories(ctx context.Context, c *client.Client, bucket string) (map[string][]client.Version, error) {
	h := map[string][]client.Version{}
	err := c.ListVersions(ctx, bucket, "", func(v client.Version) error {
		h[v.Key] = append(h[v.Key], v)
		return nil
	})
	if err != nil {
		return nil, err
	}
	for k, vs := range h { // S3 lists newest first
		for i, j := 0, len(vs)-1; i < j; i, j = i+1, j-1 {
			vs[i], vs[j] = vs[j], vs[i]
		}
		h[k] = vs
	}
	return h, nil
}

func sameShape(a, b []client.Version) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].DeleteMarker != b[i].DeleteMarker || a[i].Size != b[i].Size {
			return false
		}
	}
	return true
}

func replayKey(ctx context.Context, src, dst *client.Client, bucket, key string, hist, target []client.Version, o RunOptions, report func(Event)) {
	if len(target) > 0 {
		if sameShape(hist, target) {
			for _, v := range hist {
				report(Event{Type: EventSkipped, Bucket: bucket, Key: key, Size: v.Size, Reason: "history already migrated"})
			}
			return
		}
		report(Event{Type: EventFailed, Bucket: bucket, Key: key,
			Error: fmt.Sprintf("the target already has a different history for this key (%d versions vs %d on the source); delete the key on the target and rerun", len(target), len(hist))})
		return
	}
	for _, v := range hist {
		if o.DryRun {
			reason := "copy version"
			if v.DeleteMarker {
				reason = "create delete marker"
			}
			report(Event{Type: EventPlanned, Bucket: bucket, Key: key, Size: v.Size, Reason: reason})
			continue
		}
		if v.DeleteMarker {
			if err := dst.Delete(ctx, bucket, key); err != nil {
				report(Event{Type: EventFailed, Bucket: bucket, Key: key, Error: "create delete marker: " + err.Error()})
				return
			}
			report(Event{Type: EventCopied, Bucket: bucket, Key: key, Reason: "delete marker", Verified: true})
			continue
		}
		obj := client.Object{Key: key, Size: v.Size, ETag: v.ETag, LastModified: v.LastModified}
		var ev Event
		for attempt := 0; attempt <= o.Retries; attempt++ {
			ev = copyVersion(ctx, src, dst, bucket, obj, v.VersionID, o.targetLock)
			if ev.Type != EventFailed || ctx.Err() != nil {
				break
			}
			time.Sleep(time.Duration(attempt+1) * 200 * time.Millisecond)
		}
		report(ev)
		if ev.Type == EventFailed {
			return // keep the target history consistent: stop at the first failure
		}
	}
}
