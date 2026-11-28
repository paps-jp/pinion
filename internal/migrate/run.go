// SPDX-License-Identifier: MIT OR Apache-2.0

package migrate

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/checksum"
	"github.com/paps-jp/pinion/internal/client"
)

// Event types reported during a run.
const (
	EventBucket  = "bucket"  // bucket created (or already present) on the target
	EventCopied  = "copied"  // object copied
	EventSkipped = "skipped" // already up to date on the target
	EventFailed  = "failed"
	EventRemoved = "removed" // removed from the target (sync --remove)
	EventPlanned = "planned" // dry run: would be copied or removed
)

// Event is one progress record.
type Event struct {
	Type     string `json:"type"`
	Bucket   string `json:"bucket"`
	Key      string `json:"key,omitempty"`
	Size     int64  `json:"size,omitempty"`
	Verified bool   `json:"verified,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Error    string `json:"error,omitempty"`
}

// RunOptions controls Run.
type RunOptions struct {
	Buckets []string
	Workers int
	DryRun  bool
	// Remove deletes target objects that no longer exist on the source.
	Remove bool
	// Retries per object on transient errors.
	Retries int
	// Versions is "latest" (default) or "all" (replay the full version
	// history, delete markers included, into a versioned target bucket).
	Versions string

	// targetLock is set per bucket when the target bucket has Object Lock,
	// so retention and legal holds are copied.
	targetLock bool
}

// Summary is the result of a run.
type Summary struct {
	Buckets  int64 `json:"buckets"`
	Copied   int64 `json:"copied"`
	Skipped  int64 `json:"skipped"`
	Failed   int64 `json:"failed"`
	Removed  int64 `json:"removed"`
	Planned  int64 `json:"planned"`
	Bytes    int64 `json:"bytes"`
	Verified int64 `json:"verified"`
	// Configs counts bucket configurations copied; ConfigErrors those that
	// could not be (reported as config events with an error).
	Configs      int64         `json:"configs"`
	ConfigErrors int64         `json:"configErrors"`
	Unverified   int64         `json:"unverified"`
	Duration     time.Duration `json:"-"`
	DurationMs   int64         `json:"durationMs"`
}

type targetEntry struct {
	size int64
	etag string
	mod  time.Time
}

// upToDate reports whether the target copy can be kept. The ETag differs for
// objects re-uploaded with different multipart sizes, so a target copy that
// has the same size and is not older than the source also counts.
func upToDate(src client.Object, t targetEntry) bool {
	if src.Size != t.size {
		return false
	}
	if src.ETag == t.etag {
		return true
	}
	sm, err := time.Parse(time.RFC3339, src.LastModified)
	return err == nil && !t.mod.Before(sm)
}

// Run copies every bucket and object from src to dst.
func Run(ctx context.Context, src, dst *client.Client, o RunOptions, emit func(Event)) (Summary, error) {
	start := time.Now()
	if o.Workers <= 0 {
		o.Workers = 4
	}
	if o.Retries <= 0 {
		o.Retries = 3
	}
	var sum Summary
	var mu sync.Mutex
	report := func(e Event) {
		mu.Lock()
		defer mu.Unlock()
		switch e.Type {
		case EventCopied:
			sum.Copied++
			sum.Bytes += e.Size
			if e.Verified {
				sum.Verified++
			} else {
				sum.Unverified++
			}
		case EventSkipped:
			sum.Skipped++
		case EventFailed:
			sum.Failed++
		case EventRemoved:
			sum.Removed++
		case EventPlanned:
			sum.Planned++
		case EventBucket:
			sum.Buckets++
		case EventConfig:
			if e.Error != "" {
				sum.ConfigErrors++
			} else if strings.HasSuffix(e.Reason, ": copied") {
				sum.Configs++
			}
		}
		if emit != nil {
			emit(e)
		}
	}
	names, err := ListSourceBuckets(ctx, src, o.Buckets)
	if err != nil {
		return sum, fmt.Errorf("list source buckets: %w", err)
	}
	for _, b := range names {
		run := runBucket
		if o.Versions == "all" {
			run = runBucketVersions
		}
		if err := run(ctx, src, dst, b, o, report); err != nil {
			return sum, fmt.Errorf("bucket %s: %w", b, err)
		}
	}
	sum.Duration = time.Since(start)
	sum.DurationMs = sum.Duration.Milliseconds()
	if sum.Failed > 0 {
		return sum, fmt.Errorf("%d objects failed to migrate; rerun the same command to retry them", sum.Failed)
	}
	return sum, nil
}

func runBucket(ctx context.Context, src, dst *client.Client, bucket string, o RunOptions, report func(Event)) error {
	lock, err := makeTargetBucket(ctx, src, dst, bucket, o.DryRun)
	if err != nil {
		return err
	}
	o.targetLock = lock
	report(Event{Type: EventBucket, Bucket: bucket})
	defer finishBucket(ctx, src, dst, bucket, o, report)
	// Index the target once so every object needs only one comparison.
	target := map[string]targetEntry{}
	err = dst.List(ctx, bucket, "", "", func(pg client.ListPage) error {
		for _, t := range pg.Objects {
			mod, _ := time.Parse(time.RFC3339, t.LastModified)
			target[t.Key] = targetEntry{t.Size, t.ETag, mod}
		}
		return nil
	})
	if err != nil && !(o.DryRun && client.IsCode(err, "NoSuchBucket")) {
		return fmt.Errorf("list target: %w", err)
	}
	seen := make(map[string]bool, len(target))
	work := make(chan client.Object, o.Workers*4)
	var wg sync.WaitGroup
	for i := 0; i < o.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for obj := range work {
				if o.DryRun {
					report(Event{Type: EventPlanned, Bucket: bucket, Key: obj.Key, Size: obj.Size, Reason: "copy"})
					continue
				}
				var ev Event
				for attempt := 0; attempt <= o.Retries; attempt++ {
					ev = copyVersion(ctx, src, dst, bucket, obj, "", o.targetLock)
					if ev.Type != EventFailed || ctx.Err() != nil {
						break
					}
					time.Sleep(time.Duration(attempt+1) * 200 * time.Millisecond)
				}
				report(ev)
			}
		}()
	}
	listErr := src.List(ctx, bucket, "", "", func(pg client.ListPage) error {
		for _, obj := range pg.Objects {
			seen[obj.Key] = true
			if t, ok := target[obj.Key]; ok && upToDate(obj, t) {
				report(Event{Type: EventSkipped, Bucket: bucket, Key: obj.Key, Size: obj.Size, Reason: "up to date"})
				continue
			}
			select {
			case work <- obj:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	close(work)
	wg.Wait()
	if listErr != nil {
		return fmt.Errorf("list source: %w", listErr)
	}
	if !o.Remove {
		return nil
	}
	var extra []string
	for k := range target {
		if !seen[k] {
			extra = append(extra, k)
		}
	}
	if len(extra) == 0 {
		return nil
	}
	if o.DryRun {
		for _, k := range extra {
			report(Event{Type: EventPlanned, Bucket: bucket, Key: k, Reason: "remove"})
		}
		return nil
	}
	failed, err := dst.DeleteMany(ctx, bucket, extra)
	if err != nil {
		return fmt.Errorf("remove extra objects: %w", err)
	}
	for _, k := range extra {
		if e, ok := failed[k]; ok {
			report(Event{Type: EventFailed, Bucket: bucket, Key: k, Error: "remove: " + e.Error()})
			continue
		}
		report(Event{Type: EventRemoved, Bucket: bucket, Key: k})
	}
	return nil
}

type countingReader struct {
	r io.Reader
	n int64
	h []hash.Hash
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	for _, h := range c.h {
		h.Write(p[:n])
	}
	return n, err
}

// copyVersion streams one version of obj.Key ("" = latest) and verifies it
// end to end:
//   - the bytes read from the source match its Content-Length and, for
//     single-part unencrypted objects, its MD5 ETag;
//   - the target's CRC64NVME of the stored object matches the CRC64NVME of
//     the bytes that were read.
func copyVersion(ctx context.Context, src, dst *client.Client, bucket string, obj client.Object, versionID string, lock bool) Event {
	fail := func(err error) Event {
		return Event{Type: EventFailed, Bucket: bucket, Key: obj.Key, Size: obj.Size, Error: err.Error()}
	}
	rc, info, err := src.GetVersion(ctx, bucket, obj.Key, versionID)
	if err != nil {
		if client.IsCode(err, "NoSuchKey") {
			return Event{Type: EventSkipped, Bucket: bucket, Key: obj.Key, Reason: "deleted on source during migration"}
		}
		return fail(fmt.Errorf("read source: %w", err))
	}
	defer rc.Close()
	if info.Size < 0 {
		return fail(errors.New("source did not send Content-Length"))
	}
	var tags map[string]string
	if info.TagCount > 0 {
		if tags, err = src.GetTagsVersion(ctx, bucket, obj.Key, versionID); err != nil {
			return fail(fmt.Errorf("read source tags: %w", err))
		}
	}
	md5h, crc := md5.New(), checksum.New(checksum.CRC64NVME)
	cr := &countingReader{r: rc, h: []hash.Hash{md5h, crc}}
	var lockHeader http.Header
	if lock {
		lockHeader = objectLockHeader(info)
	}
	res, err := dst.PutObject(ctx, bucket, obj.Key, cr, info.Size, client.PutOptions{
		ContentType: info.ContentType, Metadata: info.Metadata, SysMeta: info.SysMeta, Tags: tags, Checksum: true,
		Header: lockHeader,
	})
	if err != nil {
		return fail(fmt.Errorf("write target: %w", err))
	}
	if cr.n != info.Size {
		return fail(fmt.Errorf("read %d of %d bytes from the source", cr.n, info.Size))
	}
	etag := strings.Trim(info.ETag, `"`)
	if len(etag) == 32 && !info.Encrypted && hex.EncodeToString(md5h.Sum(nil)) != etag {
		return fail(errors.New("the bytes read from the source do not match its ETag (MD5)"))
	}
	local := checksum.Encode(crc)
	if res.CRC64NVME != "" && res.CRC64NVME != local {
		return fail(fmt.Errorf("target checksum %s does not match the copied bytes (%s)", res.CRC64NVME, local))
	}
	return Event{Type: EventCopied, Bucket: bucket, Key: obj.Key, Size: info.Size, Verified: res.CRC64NVME != ""}
}
