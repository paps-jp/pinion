// SPDX-License-Identifier: MIT OR Apache-2.0

package admin

import (
	"errors"
	"io"
	"net/http"

	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/storage"
)

// quotaInfo is the body of GET and PUT /buckets/NAME/quota.
type quotaInfo struct {
	Bucket  string `json:"bucket"`
	Size    int64  `json:"size"`    // quota in bytes; 0 means no quota
	Used    int64  `json:"used"`    // size of the current versions
	Objects int64  `json:"objects"` // number of current versions
}

// quota reads (GET), sets (PUT {"size": N}) or removes (DELETE) the quota
// of a bucket.
func (h *Handler) quota(w http.ResponseWriter, r *http.Request, id iam.Identity, bucket string, body io.Reader) error {
	if bucket == "" {
		return errf(http.StatusNotFound, "NotFound", "", "no such buckets endpoint")
	}
	action := "admin:GetBucketQuota"
	if r.Method != http.MethodGet {
		action = "admin:SetBucketQuota"
	}
	if err := h.allow(id, action); err != nil {
		return err
	}
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet:
	case http.MethodPut:
		var req struct {
			Size int64 `json:"size"`
		}
		if err := decode(body, &req); err != nil {
			return err
		}
		if req.Size <= 0 {
			return errf(http.StatusBadRequest, "InvalidQuota", "Give a size in bytes above 0, or DELETE the quota to remove it.", "invalid quota size %d", req.Size)
		}
		if err := h.Layer.UpdateBucketConfig(ctx, bucket, func(c *storage.BucketConfig) error {
			c.Quota = &storage.BucketQuota{Size: req.Size}
			return nil
		}); err != nil {
			return bucketErr(err)
		}
		h.Log.Info("bucket quota set", "bucket", bucket, "size", req.Size, "by", id.Username)
	case http.MethodDelete:
		if err := h.Layer.UpdateBucketConfig(ctx, bucket, func(c *storage.BucketConfig) error {
			c.Quota = nil
			return nil
		}); err != nil {
			return bucketErr(err)
		}
		h.Log.Info("bucket quota removed", "bucket", bucket, "by", id.Username)
	default:
		return errf(http.StatusMethodNotAllowed, "MethodNotAllowed", "Use GET, PUT or DELETE.", "method %s not allowed", r.Method)
	}
	cfg, err := h.Layer.GetBucketConfig(ctx, bucket)
	if err != nil {
		return bucketErr(err)
	}
	info := quotaInfo{Bucket: bucket}
	if cfg.Quota != nil {
		info.Size = cfg.Quota.Size
	}
	info.Objects, info.Used, _ = h.Layer.BucketUsage(bucket)
	writeJSON(w, http.StatusOK, info)
	return nil
}

func bucketErr(err error) error {
	if errors.Is(err, storage.ErrBucketNotFound) {
		return errf(http.StatusNotFound, "NoSuchBucket", "List the buckets with `pinion ls ALIAS`.", "the bucket does not exist")
	}
	return err
}
