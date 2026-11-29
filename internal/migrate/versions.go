// SPDX-License-Identifier: MIT OR Apache-2.0

package migrate

import (
	"context"
	"fmt"
	"time"

	"github.com/paps-jp/pinion/internal/client"
)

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

// replayKey replays the history of one key (oldest first) onto the target.
// A target history that is the beginning of the source history (an earlier
// run stopped in the middle of the key) is continued. It reports whether the
// key is complete on the target.
func replayKey(ctx context.Context, src, dst *client.Client, bucket, key string, hist, target []client.Version, o RunOptions, report func(Event)) bool {
	if len(target) > 0 {
		if sameShape(hist, target) {
			for _, v := range hist {
				report(Event{Type: EventSkipped, Bucket: bucket, Key: key, Size: v.Size, Reason: "history already migrated"})
			}
			return true
		}
		if len(target) > len(hist) || !sameShape(hist[:len(target)], target) {
			report(Event{Type: EventFailed, Bucket: bucket, Key: key,
				Error: fmt.Sprintf("the target already has a different history for this key (%d versions vs %d on the source); delete the key on the target and rerun", len(target), len(hist))})
			return false
		}
		for _, v := range hist[:len(target)] {
			report(Event{Type: EventSkipped, Bucket: bucket, Key: key, Size: v.Size, Reason: "history already migrated"})
		}
		hist = hist[len(target):]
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
				return false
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
			return false // keep the target history consistent: stop at the first failure
		}
	}
	return true
}
