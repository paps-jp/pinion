// SPDX-License-Identifier: MIT OR Apache-2.0

package s3

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/s3err"
	"github.com/paps-jp/pinion/internal/storage"
)

const maxPolicyBytes = 20 << 10

var malformedPolicy = &s3err.Error{Code: "MalformedPolicy", StatusCode: http.StatusBadRequest,
	Message: "Policy has invalid resource.", Hint: "Bucket policies need a Principal in every statement and may only reference this bucket."}

// validateBucketPolicy checks a bucket policy document for bucket.
func validateBucketPolicy(bucket string, raw []byte) (*iam.Policy, error) {
	p, err := iam.Parse(raw)
	if err != nil {
		return nil, malformedPolicy.WithMessage("%v", err)
	}
	own := arnBucket(bucket)
	for i, st := range p.Statement {
		if st.Principal == nil && st.NotPrincipal == nil {
			return nil, malformedPolicy.WithMessage("Statement %d is missing a Principal.", i)
		}
		for _, r := range append(append([]string{}, st.Resource...), st.NotResource...) {
			if r != own && !strings.HasPrefix(r, own+"/") {
				return nil, malformedPolicy.WithMessage("Policy has invalid resource %q (must be %s or %s/...).", r, own, own)
			}
		}
	}
	return p, nil
}

func (q *request) getBucketPolicy() error {
	cfg, err := q.s.Layer.GetBucketConfig(q.ctx(), q.bucket)
	if err != nil {
		return err
	}
	if len(cfg.Policy) == 0 {
		return s3err.NoSuchBucketPolicy
	}
	q.w.Header().Set("Content-Type", "application/json")
	q.w.WriteHeader(http.StatusOK)
	_, err = q.w.Write(cfg.Policy)
	return err
}

func (q *request) putBucketPolicy() error {
	raw, err := io.ReadAll(io.LimitReader(q.auth.Body, maxPolicyBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > maxPolicyBytes {
		return s3err.InvalidRequest.WithMessage("Policies are limited to 20 KB.")
	}
	if _, err := validateBucketPolicy(q.bucket, raw); err != nil {
		return err
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return malformedPolicy.WithMessage("%v", err)
	}
	err = q.s.Layer.UpdateBucketConfig(q.ctx(), q.bucket, func(c *storage.BucketConfig) error {
		c.Policy = compact.Bytes()
		return nil
	})
	if err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusNoContent)
	return nil
}

func (q *request) deleteBucketPolicy() error {
	err := q.s.Layer.UpdateBucketConfig(q.ctx(), q.bucket, func(c *storage.BucketConfig) error {
		c.Policy = nil
		return nil
	})
	if err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusNoContent)
	return nil
}

func (q *request) getBucketPolicyStatus() error {
	cfg, err := q.s.Layer.GetBucketConfig(q.ctx(), q.bucket)
	if err != nil {
		return err
	}
	if len(cfg.Policy) == 0 {
		return s3err.NoSuchBucketPolicy
	}
	public := false
	if p, err := iam.Parse(cfg.Policy); err == nil {
		public = p.IsPublic()
	}
	return q.writeRaw(http.StatusOK, fmt.Sprintf(`<PolicyStatus xmlns="%s"><IsPublic>%t</IsPublic></PolicyStatus>`, xmlns, public))
}
