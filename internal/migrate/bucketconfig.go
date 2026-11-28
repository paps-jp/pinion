// SPDX-License-Identifier: MIT OR Apache-2.0

package migrate

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/paps-jp/pinion/internal/client"
)

// EventConfig reports a bucket configuration: copied, already set on the
// target (kept), planned (dry run), or not copied (Error set; the run
// continues).
const EventConfig = "config"

// bucketConfigs are the bucket configurations copied as they are (the S3
// documents are portable). Notifications and replication name targets that
// exist only on the source, so they are recreated by hand.
var bucketConfigs = []struct{ sub, name string }{
	{"policy", "bucket policy"},
	{"tagging", "bucket tags"},
	{"lifecycle", "lifecycle rules"},
	{"cors", "CORS rules"},
	{"encryption", "default encryption"},
	{"object-lock", "object lock configuration"},
}

// sourceLocked reports whether the source bucket has Object Lock enabled.
func sourceLocked(ctx context.Context, src *client.Client, bucket string) bool {
	body, found, err := src.BucketSubresource(ctx, bucket, "object-lock")
	return err == nil && found && bytes.Contains(body, []byte("<ObjectLockEnabled>Enabled</ObjectLockEnabled>"))
}

// makeTargetBucket creates the bucket on the target, with Object Lock when
// the source has it (it can only be enabled at creation). It reports
// whether the target bucket has Object Lock, so object retention and legal
// holds can be carried over.
func makeTargetBucket(ctx context.Context, src, dst *client.Client, bucket string, dryRun bool) (bool, error) {
	locked := sourceLocked(ctx, src, bucket)
	if dryRun {
		return locked, nil
	}
	mk := dst.MakeBucket
	if locked {
		mk = dst.MakeBucketWithLock
	}
	if err := mk(ctx, bucket); err != nil && !client.IsCode(err, "BucketAlreadyOwnedByYou") {
		return false, fmt.Errorf("create bucket on target: %w", err)
	}
	return sourceLocked(ctx, dst, bucket), nil
}

// copyBucketConfig copies the bucket configurations that the target does not
// have yet. A configuration already set on the target is kept.
func copyBucketConfig(ctx context.Context, src, dst *client.Client, bucket string, dryRun bool, report func(Event)) {
	for _, c := range bucketConfigs {
		body, found, err := src.BucketSubresource(ctx, bucket, c.sub)
		if err != nil {
			report(Event{Type: EventConfig, Bucket: bucket, Reason: c.name, Error: "read source: " + err.Error()})
			continue
		}
		if !found || len(bytes.TrimSpace(body)) == 0 {
			continue
		}
		if c.sub == "object-lock" && !bytes.Contains(body, []byte("<Rule>")) {
			continue // enabled at creation; no default retention to copy
		}
		if dryRun {
			report(Event{Type: EventPlanned, Bucket: bucket, Reason: "copy " + c.name})
			continue
		}
		existing, has, err := dst.BucketSubresource(ctx, bucket, c.sub)
		if err != nil {
			report(Event{Type: EventConfig, Bucket: bucket, Reason: c.name, Error: "read target: " + err.Error()})
			continue
		}
		if has && (c.sub != "object-lock" || bytes.Contains(existing, []byte("<Rule>"))) {
			report(Event{Type: EventConfig, Bucket: bucket, Reason: c.name + ": already set on the target (kept)"})
			continue
		}
		if err := dst.PutBucketSubresource(ctx, bucket, c.sub, body); err != nil {
			report(Event{Type: EventConfig, Bucket: bucket, Reason: c.name, Error: err.Error()})
			continue
		}
		report(Event{Type: EventConfig, Bucket: bucket, Reason: c.name + ": copied"})
	}
}

// objectLockHeader carries the retention (when it has not expired) and the
// legal hold of a source version to its copy.
func objectLockHeader(info client.ObjectInfo) http.Header {
	h := http.Header{}
	if info.LockMode != "" {
		if until, err := time.Parse(time.RFC3339Nano, info.RetainUntil); err == nil && until.After(time.Now()) {
			h.Set("X-Amz-Object-Lock-Mode", info.LockMode)
			h.Set("X-Amz-Object-Lock-Retain-Until-Date", info.RetainUntil)
		}
	}
	if info.LegalHold {
		h.Set("X-Amz-Object-Lock-Legal-Hold", "ON")
	}
	if len(h) == 0 {
		return nil
	}
	return h
}

// finishBucket runs after the objects of a bucket were copied: the bucket
// configurations follow (after the objects, so that a default retention or
// lifecycle rule does not apply to the copies), and the versioning status is
// matched when the source is versioned.
func finishBucket(ctx context.Context, src, dst *client.Client, bucket string, o RunOptions, report func(Event)) {
	if ctx.Err() != nil {
		return
	}
	copyBucketConfig(ctx, src, dst, bucket, o.DryRun, report)
	sv, err := src.Versioning(ctx, bucket)
	if err != nil || sv == "" {
		return
	}
	if o.DryRun {
		report(Event{Type: EventPlanned, Bucket: bucket, Reason: "set versioning " + sv})
		return
	}
	if tv, err := dst.Versioning(ctx, bucket); err == nil && tv == sv {
		return
	}
	if err := dst.SetVersioning(ctx, bucket, sv); err != nil {
		report(Event{Type: EventConfig, Bucket: bucket, Reason: "versioning", Error: err.Error()})
		return
	}
	report(Event{Type: EventConfig, Bucket: bucket, Reason: "versioning " + sv + ": copied"})
}
