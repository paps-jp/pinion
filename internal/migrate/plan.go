// SPDX-License-Identifier: MIT OR Apache-2.0

// Package migrate copies buckets and objects from any S3 compatible server
// (typically MinIO) into Pinion over the S3 API, and reports beforehand what
// can and cannot be carried over.
package migrate

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/s3"
)

// Impact values for a Feature.
const (
	ImpactNotMigrated = "not-migrated" // must be recreated by hand (or waits for a later phase)
	ImpactPartial     = "partial"      // data is migrated, but something is lost
	ImpactBlocker     = "blocker"      // migration of some objects will fail
	ImpactInfo        = "info"
)

// Feature is a bucket feature found on the source.
type Feature struct {
	Name   string `json:"name"`
	Impact string `json:"impact"`
	Detail string `json:"detail"`
}

// BucketPlan describes one source bucket.
type BucketPlan struct {
	Name               string `json:"name"`
	Objects            int64  `json:"objects"`
	Bytes              int64  `json:"bytes"`
	MultipartObjects   int64  `json:"multipartObjects"`
	Versioning         string `json:"versioning,omitempty"`
	NoncurrentVersions int64  `json:"noncurrentVersions"`
	DeleteMarkers      int64  `json:"deleteMarkers"`
	Sampled            int    `json:"sampled"`
	SampledTagged      int    `json:"sampledTagged"`
	SampledEncrypted   int    `json:"sampledEncrypted"`
	TargetExists       bool   `json:"targetExists"`
	TargetObjects      int64  `json:"targetObjects"`
	// Truncated reports that counting stopped at PlanOptions.MaxObjects:
	// Objects, Bytes and the version counts are lower bounds.
	Truncated bool      `json:"truncated,omitempty"`
	Features  []Feature `json:"features"`
}

// Plan is the pre-migration report.
type Plan struct {
	Source       string       `json:"source"`
	Target       string       `json:"target"`
	SourceServer string       `json:"sourceServer"`
	TargetServer string       `json:"targetServer"`
	Buckets      []BucketPlan `json:"buckets"`
	Objects      int64        `json:"objects"`
	Bytes        int64        `json:"bytes"`
	WillMigrate  []string     `json:"willMigrate"`
	NotMigrated  []string     `json:"notMigrated"`
	ManualSteps  []string     `json:"manualSteps"`
	Blockers     []string     `json:"blockers"`
}

// PlanOptions controls MakePlan.
type PlanOptions struct {
	Buckets []string
	// Sample is the number of objects per bucket inspected with HEAD to
	// detect tags and server-side encryption.
	Sample int
	// MaxObjects > 0 stops counting a bucket after that many objects (and as
	// many versions): the bucket is then reported with Truncated set, its
	// counts being lower bounds. For a first look at very large buckets.
	MaxObjects int64
	// Progress, when set, is called while the buckets are scanned: at least
	// every ProgressInterval (default 2s) and whenever the phase changes
	// (including once when a bucket is done).
	Progress         func(PlanProgress)
	ProgressInterval time.Duration
}

// Scan phases reported in PlanProgress.
const (
	PhaseObjects  = "objects"  // listing the current objects
	PhaseSample   = "sample"   // inspecting sampled objects (HEAD)
	PhaseVersions = "versions" // counting old versions and delete markers
	PhaseTarget   = "target"   // counting what the target already has
	PhaseDone     = "done"     // the bucket is done
)

// PlanProgress reports how far MakePlan got.
type PlanProgress struct {
	Bucket  string `json:"bucket"`
	Index   int    `json:"index"`   // 1-based position of the bucket
	Buckets int    `json:"buckets"` // number of buckets to scan
	Phase   string `json:"phase"`
	// Objects and Bytes counted so far in the bucket; Versions counts the
	// versions and delete markers seen in the versions phase.
	Objects   int64         `json:"objects"`
	Bytes     int64         `json:"bytes"`
	Versions  int64         `json:"versions,omitempty"`
	Elapsed   time.Duration `json:"-"`
	ElapsedMs int64         `json:"elapsedMs"`
}

// progress throttles PlanOptions.Progress.
type progress struct {
	fn    func(PlanProgress)
	every time.Duration
	start time.Time
	last  time.Time
	cur   PlanProgress
}

func (p *progress) report(force bool) {
	if p == nil || p.fn == nil {
		return
	}
	now := time.Now()
	if !force && now.Sub(p.last) < p.every {
		return
	}
	p.last = now
	p.cur.Elapsed = now.Sub(p.start)
	p.cur.ElapsedMs = p.cur.Elapsed.Milliseconds()
	p.fn(p.cur)
}

func (p *progress) phase(name string) {
	if p != nil {
		changed := p.cur.Phase != name
		p.cur.Phase = name
		p.report(changed || name == PhaseDone)
	}
}

type probe struct {
	sub, name, impact, detail string
	present                   func(body []byte) bool
}

func anyOf(subs ...string) func([]byte) bool {
	return func(b []byte) bool {
		for _, s := range subs {
			if strings.Contains(string(b), s) {
				return true
			}
		}
		return false
	}
}

func always([]byte) bool { return true }

var probes = []probe{
	{"policy", "bucket policy", ImpactInfo, "Copied to the target after the objects (kept if the target bucket already has one).", always},
	{"lifecycle", "lifecycle rules", ImpactInfo,
		"Copied after the objects. Ages restart: the copies get the time of the copy as Last-Modified.", always},
	{"cors", "CORS rules", ImpactInfo, "Copied after the objects.", always},
	{"notification", "event notifications", ImpactNotMigrated,
		"Notification targets exist only on the source: recreate them with `pinion events add` (webhook, Kafka, NATS).",
		anyOf("QueueConfiguration", "TopicConfiguration", "CloudFunctionConfiguration")},
	{"replication", "bucket replication", ImpactNotMigrated,
		"Replication targets exist only on the source: recreate them with `pinion replicate add`.", always},
	{"encryption", "default encryption (SSE)", ImpactPartial,
		"The default encryption is copied (the target needs a KMS key: PINION_KMS_SECRET_KEY). Objects are read decrypted and encrypted again by the target.", always},
	{"object-lock", "object lock / retention", ImpactPartial,
		"The bucket is created with Object Lock and its default retention is copied; unexpired retention and legal holds of the objects are carried over. Version IDs and dates of the copies are new.", anyOf("Enabled")},
	{"tagging", "bucket tags", ImpactInfo, "Copied after the objects.", always},
}

// errStopCounting ends a listing at PlanOptions.MaxObjects.
var errStopCounting = errors.New("stop counting")

// ListSourceBuckets returns the buckets to migrate.
func ListSourceBuckets(ctx context.Context, src *client.Client, only []string) ([]string, error) {
	if len(only) > 0 {
		return only, nil
	}
	bs, err := src.ListBuckets(ctx)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(bs))
	for i, b := range bs {
		names[i] = b.Name
	}
	sort.Strings(names)
	return names, nil
}

// MakePlan inspects the source and the target.
func MakePlan(ctx context.Context, src, dst *client.Client, o PlanOptions) (*Plan, error) {
	if o.Sample <= 0 {
		o.Sample = 50
	}
	p := &Plan{Source: src.Endpoint.String(), Target: dst.Endpoint.String()}
	var err error
	if p.SourceServer, err = src.ServerHeader(ctx); err != nil {
		return nil, fmt.Errorf("source: %w", err)
	}
	if p.TargetServer, err = dst.ServerHeader(ctx); err != nil {
		return nil, fmt.Errorf("target: %w", err)
	}
	names, err := ListSourceBuckets(ctx, src, o.Buckets)
	if err != nil {
		return nil, fmt.Errorf("source: %w", err)
	}
	targetBuckets := map[string]bool{}
	if bs, err := dst.ListBuckets(ctx); err == nil {
		for _, b := range bs {
			targetBuckets[b.Name] = true
		}
	}
	every := o.ProgressInterval
	if every <= 0 {
		every = 2 * time.Second
	}
	for i, name := range names {
		var pr *progress
		if o.Progress != nil {
			now := time.Now()
			pr = &progress{fn: o.Progress, every: every, start: now, // the first report is sent at once
				cur: PlanProgress{Bucket: name, Index: i + 1, Buckets: len(names), Phase: PhaseObjects}}
		}
		bp, err := planBucket(ctx, src, dst, name, o.Sample, o.MaxObjects, targetBuckets[name], pr)
		if err != nil {
			return nil, fmt.Errorf("bucket %s: %w", name, err)
		}
		p.Buckets = append(p.Buckets, bp)
		p.Objects += bp.Objects
		p.Bytes += bp.Bytes
		for _, f := range bp.Features {
			if f.Impact == ImpactBlocker {
				p.Blockers = append(p.Blockers, name+": "+f.Detail)
			}
		}
	}
	p.WillMigrate = []string{
		"buckets",
		"objects (current version) with Content-Type, x-amz-meta-* metadata and Cache-Control/Content-Disposition/Content-Encoding/Content-Language/Expires",
		"object tags, and the unexpired retention and legal holds of objects in Object Lock buckets",
		"bucket policies, tags, lifecycle and CORS rules, default encryption, Object Lock configuration and the versioning status (after the objects; settings the target already has are kept)",
		"root credentials, if you start Pinion with the same MINIO_ROOT_USER / MINIO_ROOT_PASSWORD",
	}
	p.NotMigrated = []string{
		"Last-Modified timestamps (they become the copy time; S3 does not allow setting them)",
		"ETags of objects that were uploaded with multipart (re-uploaded with different part sizes)",
		"non-current versions and delete markers, unless you pass --versions all (version IDs are new on the target)",
		"IAM users, groups, policies and service accounts (recreate them with `pinion admin user add`, `pinion admin policy create` or `pinion apply`; the same access keys can be kept)",
		"event notifications and replication rules (their targets exist only on the source)",
	}
	p.ManualSteps = []string{
		"List the IAM users, policies and service accounts on MinIO and recreate the ones the applications use on Pinion (with the same keys, applications need no change).",
		"Check MinIO-only settings that the S3 API cannot see: bucket quotas, ILM tiers, site replication, KMS keys.",
		"For a short downtime: run `pinion migrate run`, stop writes to MinIO, run `pinion migrate sync`, then switch clients to Pinion.",
	}
	return p, nil
}

func planBucket(ctx context.Context, src, dst *client.Client, name string, sample int, maxObjects int64, targetExists bool, pr *progress) (BucketPlan, error) {
	defer pr.phase(PhaseDone)
	bp := BucketPlan{Name: name, TargetExists: targetExists, Features: []Feature{}}
	if err := s3.ValidBucketName(name); err != nil {
		bp.Features = append(bp.Features, Feature{"bucket name", ImpactBlocker, err.Error()})
	}
	var sampled []client.Object
	err := src.List(ctx, name, "", "", func(pg client.ListPage) error {
		// Stop when another page comes after the limit was reached, so a
		// bucket that fits is not marked truncated.
		if maxObjects > 0 && bp.Objects >= maxObjects {
			bp.Truncated = true
			return errStopCounting
		}
		for _, o := range pg.Objects {
			bp.Objects++
			bp.Bytes += o.Size
			if strings.Contains(o.ETag, "-") {
				bp.MultipartObjects++
			}
			if len(sampled) < sample {
				sampled = append(sampled, o)
			}
			if len(o.Key) > 1024 {
				bp.Features = append(bp.Features, Feature{"key too long", ImpactBlocker, fmt.Sprintf("key %.40q... exceeds 1024 bytes", o.Key)})
			}
		}
		if pr != nil {
			pr.cur.Objects, pr.cur.Bytes = bp.Objects, bp.Bytes
			pr.report(false)
		}
		return nil
	})
	if errors.Is(err, errStopCounting) {
		err = nil
	}
	if err != nil {
		return bp, err
	}
	pr.phase(PhaseSample)
	for _, o := range sampled {
		st, err := src.Stat(ctx, name, o.Key)
		if err != nil {
			if client.IsCode(err, "InvalidRequest") || client.IsCode(err, "BadRequest") {
				bp.SampledEncrypted++ // SSE-C objects cannot be read without the key
				continue
			}
			return bp, err
		}
		bp.Sampled++
		if st.TagCount > 0 {
			bp.SampledTagged++
		}
		if st.Encrypted {
			bp.SampledEncrypted++
		}
	}
	if bp.SampledEncrypted > 0 {
		bp.Features = append(bp.Features, Feature{"encrypted objects", ImpactPartial,
			fmt.Sprintf("%d of %d sampled objects are server-side encrypted; they are copied decrypted (SSE-C objects cannot be read without their key and will fail)", bp.SampledEncrypted, bp.Sampled)})
	}
	if v, err := src.Versioning(ctx, name); err == nil && v != "" {
		bp.Versioning = v
		pr.phase(PhaseVersions)
		reached := false
		bp.NoncurrentVersions, bp.DeleteMarkers, _ = src.CountVersionsProgress(ctx, name, func(seen int64) bool {
			if pr != nil {
				pr.cur.Versions = seen
				pr.report(false)
			}
			if maxObjects > 0 && reached { // another page after the limit
				bp.Truncated = true
				return false
			}
			reached = maxObjects > 0 && seen >= maxObjects
			return true
		})
		bp.Features = append(bp.Features, Feature{"versioning " + strings.ToLower(v), ImpactPartial,
			fmt.Sprintf("%d older versions and %d delete markers: add --versions all to replay the full history (version IDs change; order and content are kept), otherwise only current versions are migrated",
				bp.NoncurrentVersions, bp.DeleteMarkers)})
	}
	for _, pb := range probes {
		body, found, err := src.BucketSubresource(ctx, name, pb.sub)
		if err != nil || !found || !pb.present(body) {
			continue
		}
		bp.Features = append(bp.Features, Feature{pb.name, pb.impact, pb.detail})
	}
	if targetExists {
		pr.phase(PhaseTarget)
		_ = dst.List(ctx, name, "", "", func(pg client.ListPage) error {
			bp.TargetObjects += int64(len(pg.Objects))
			if maxObjects > 0 && bp.TargetObjects >= maxObjects {
				return errStopCounting
			}
			return nil
		})
	}
	return bp, nil
}
