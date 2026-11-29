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
	// Parallel > 1 splits every bucket by its top-level prefixes and
	// migrates up to Parallel of them at the same time (each with Workers
	// copies in flight).
	Parallel int
	// StateFile records the progress, so an interrupted run of the same
	// command resumes where it stopped ("" = no state). Fresh ignores a
	// saved state. SourceID and TargetID identify the two sides in it
	// (default: the endpoints).
	StateFile          string
	Fresh              bool
	SourceID, TargetID string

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
	Configs      int64 `json:"configs"`
	ConfigErrors int64 `json:"configErrors"`
	Unverified   int64 `json:"unverified"`
	// Resumed reports that the run continued an interrupted one.
	Resumed    bool          `json:"resumed,omitempty"`
	Duration   time.Duration `json:"-"`
	DurationMs int64         `json:"durationMs"`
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
	var cp *checkpoint
	if o.StateFile != "" && !o.DryRun {
		srcID, dstID := o.SourceID, o.TargetID
		if srcID == "" {
			srcID = src.Endpoint.String()
		}
		if dstID == "" {
			dstID = dst.Endpoint.String()
		}
		if cp, err = openCheckpoint(o.StateFile, srcID, dstID, checkpointMode(o), o.Fresh); err != nil {
			return sum, err
		}
		sum.Resumed = cp.resumed
	}
	for _, b := range names {
		if err := runBucket(ctx, src, dst, b, o, cp, report); err != nil {
			return sum, fmt.Errorf("bucket %s: %w", b, err)
		}
	}
	if sum.Failed == 0 {
		if err := cp.finish(); err != nil {
			return sum, fmt.Errorf("save the migration state: %w", err)
		}
	}
	sum.Duration = time.Since(start)
	sum.DurationMs = sum.Duration.Milliseconds()
	if sum.Failed > 0 {
		return sum, fmt.Errorf("%d objects failed to migrate; rerun the same command to retry them", sum.Failed)
	}
	return sum, nil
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
