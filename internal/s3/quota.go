// SPDX-License-Identifier: MIT OR Apache-2.0

package s3

import (
	"github.com/paps-jp/pinion/internal/s3err"
	"github.com/paps-jp/pinion/internal/search"
	"github.com/paps-jp/pinion/internal/storage"
)

// checkQuota refuses a write of size bytes (negative when unknown) that
// would take the bucket above its quota. The usage is the size of the
// current versions, from the listing index; an overwrite is counted in full.
func (q *request) checkQuota(size int64) error {
	cfg, err := q.s.Layer.GetBucketConfig(q.ctx(), q.bucket)
	if err != nil || cfg.Quota == nil || cfg.Quota.Size <= 0 {
		return nil // a missing bucket fails later with its own error
	}
	_, used, err := q.s.Layer.BucketUsage(q.bucket)
	if err != nil {
		return nil
	}
	limit := cfg.Quota.Size
	if used+max(size, 0) > limit || size < 0 && used >= limit {
		return s3err.BucketQuotaExceeded.WithMessage("The write would exceed the quota of bucket %s: %s used of %s, this write %s.",
			q.bucket, search.FormatSize(used), search.FormatSize(limit), sizeOrUnknown(size))
	}
	return nil
}

func sizeOrUnknown(n int64) string {
	if n < 0 {
		return "of unknown size"
	}
	return search.FormatSize(n)
}

// checkUploadQuota checks the parts a CompleteMultipartUpload names: their
// bytes are not counted in the usage until the upload completes.
func (q *request) checkUploadQuota(parts []storage.CompletePart) error {
	cfg, err := q.s.Layer.GetBucketConfig(q.ctx(), q.bucket)
	if err != nil || cfg.Quota == nil || cfg.Quota.Size <= 0 {
		return nil
	}
	stored, err := q.s.Layer.ListParts(q.ctx(), q.bucket, q.key, q.uploadID())
	if err != nil {
		return nil // CompleteMultipartUpload reports the missing upload
	}
	sizes := make(map[int]int64, len(stored))
	for _, p := range stored {
		sizes[p.Number] = p.Size
	}
	var total int64
	for _, p := range parts {
		total += sizes[p.Number]
	}
	return q.checkQuota(total)
}
