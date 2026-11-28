// SPDX-License-Identifier: MIT OR Apache-2.0

// Package migrate copies buckets and objects from any S3 compatible server
// (typically MinIO) into Pinion over the S3 API, and reports beforehand what
// can and cannot be carried over.
package migrate

import (
	"context"
	"fmt"
	"sort"
	"strings"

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
	Name               string    `json:"name"`
	Objects            int64     `json:"objects"`
	Bytes              int64     `json:"bytes"`
	MultipartObjects   int64     `json:"multipartObjects"`
	Versioning         string    `json:"versioning,omitempty"`
	NoncurrentVersions int64     `json:"noncurrentVersions"`
	DeleteMarkers      int64     `json:"deleteMarkers"`
	Sampled            int       `json:"sampled"`
	SampledTagged      int       `json:"sampledTagged"`
	SampledEncrypted   int       `json:"sampledEncrypted"`
	TargetExists       bool      `json:"targetExists"`
	TargetObjects      int64     `json:"targetObjects"`
	Features           []Feature `json:"features"`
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
	{"policy", "bucket policy", ImpactNotMigrated,
		"Bucket policies are planned for P1. Anonymous (public) access stops working until then; use presigned URLs.", always},
	{"lifecycle", "lifecycle rules", ImpactNotMigrated,
		"Lifecycle (expiration) is planned for P1; objects will not expire automatically on Pinion yet.", always},
	{"cors", "CORS rules", ImpactPartial,
		"Pinion P0 answers CORS with a permissive default; per-bucket rules arrive in P1.", always},
	{"notification", "event notifications", ImpactNotMigrated,
		"Bucket notifications (webhook/Kafka/NATS...) are planned for P1-P2.",
		anyOf("QueueConfiguration", "TopicConfiguration", "CloudFunctionConfiguration")},
	{"replication", "bucket replication", ImpactNotMigrated, "Replication is planned for P2-P3.", always},
	{"encryption", "default encryption (SSE)", ImpactNotMigrated,
		"Server-side encryption is planned for P2; objects are copied decrypted and stored unencrypted.", always},
	{"object-lock", "object lock / retention", ImpactNotMigrated,
		"Object Lock is planned for P2; retention and legal holds are not carried over.", anyOf("Enabled")},
	{"tagging", "bucket tags", ImpactNotMigrated, "Bucket-level tags are not supported yet (object tags are migrated).", always},
}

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
	for _, name := range names {
		bp, err := planBucket(ctx, src, dst, name, o.Sample, targetBuckets[name])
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
		"object tags",
		"root credentials, if you start Pinion with the same MINIO_ROOT_USER / MINIO_ROOT_PASSWORD",
	}
	p.NotMigrated = []string{
		"Last-Modified timestamps (they become the copy time; S3 does not allow setting them)",
		"ETags of objects that were uploaded with multipart (re-uploaded with different part sizes)",
		"non-current versions and delete markers, unless you pass --versions all (version IDs are new on the target)",
		"IAM users, groups, policies and service accounts (P1)",
		"bucket policies, lifecycle, notifications, replication, Object Lock, SSE configuration (see per-bucket notes)",
	}
	p.ManualSteps = []string{
		"List IAM users and service accounts on MinIO (`mc admin user ls`, `mc admin user svcacct ls`): apps that use non-root keys must switch to the root key until IAM lands in P1.",
		"Check MinIO-only settings that the S3 API cannot see: bucket quotas, ILM tiers, site replication, KMS keys.",
		"For a short downtime: run `pinion migrate run`, stop writes to MinIO, run `pinion migrate sync`, then switch clients to Pinion.",
	}
	return p, nil
}

func planBucket(ctx context.Context, src, dst *client.Client, name string, sample int, targetExists bool) (BucketPlan, error) {
	bp := BucketPlan{Name: name, TargetExists: targetExists, Features: []Feature{}}
	if err := s3.ValidBucketName(name); err != nil {
		bp.Features = append(bp.Features, Feature{"bucket name", ImpactBlocker, err.Error()})
	}
	var sampled []client.Object
	err := src.List(ctx, name, "", "", func(pg client.ListPage) error {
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
		return nil
	})
	if err != nil {
		return bp, err
	}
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
		bp.NoncurrentVersions, bp.DeleteMarkers, _ = src.CountVersions(ctx, name)
		bp.Features = append(bp.Features, Feature{"versioning " + strings.ToLower(v), ImpactPartial,
			fmt.Sprintf("%d older versions and %d delete markers: add --versions all to replay the full history (version IDs change; order and content are kept), otherwise only current versions are migrated",
				bp.NoncurrentVersions, bp.DeleteMarkers)})
	}
	for _, pr := range probes {
		body, found, err := src.BucketSubresource(ctx, name, pr.sub)
		if err != nil || !found || !pr.present(body) {
			continue
		}
		bp.Features = append(bp.Features, Feature{pr.name, pr.impact, pr.detail})
	}
	if targetExists {
		_ = dst.List(ctx, name, "", "", func(pg client.ListPage) error {
			bp.TargetObjects += int64(len(pg.Objects))
			return nil
		})
	}
	return bp, nil
}
