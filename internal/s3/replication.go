// SPDX-License-Identifier: MIT OR Apache-2.0

package s3

import (
	"context"
	"io"
	"net/http"
	"strings"

	"github.com/paps-jp/pinion/internal/replication"
	"github.com/paps-jp/pinion/internal/s3err"
	"github.com/paps-jp/pinion/internal/storage"
)

// Replicator is the part of the replication engine the S3 layer uses.
type Replicator interface {
	// Wants reports whether a new version of key must be replicated.
	Wants(ctx context.Context, bucket, key string, tags map[string]string) bool
	// KnownTarget reports whether a replication target exists.
	KnownTarget(id string) bool
}

// replicationStatus returns the status of a new version: REPLICA for writes
// made by a replicator, PENDING when a rule matches, else "".
func (q *request) replicationStatus(key string, tags map[string]string) string {
	if q.r.Header.Get(replication.HeaderReplica) != "" {
		return replication.StatusReplica
	}
	if q.s.Replication != nil && q.s.Replication.Wants(q.ctx(), q.bucket, key, tags) {
		return replication.StatusPending
	}
	return ""
}

func setReplicationHeader(h http.Header, info storage.ObjectInfo) {
	if info.ReplicationStatus != "" {
		h.Set("X-Amz-Replication-Status", info.ReplicationStatus)
	}
}

func (q *request) getBucketReplication() error {
	cfg, err := q.s.Layer.GetBucketConfig(q.ctx(), q.bucket)
	if err != nil {
		return err
	}
	if len(cfg.Replication) == 0 {
		return s3err.ReplicationConfigurationNotFound
	}
	q.w.Header().Set("Content-Type", "application/xml")
	q.w.WriteHeader(http.StatusOK)
	_, err = io.WriteString(q.w, `<?xml version="1.0" encoding="UTF-8"?>`+"\n"+strings.Replace(string(cfg.Replication),
		"<ReplicationConfiguration>", `<ReplicationConfiguration xmlns="`+xmlns+`">`, 1))
	return err
}

func (q *request) putBucketReplication() error {
	if q.s.Replication == nil {
		return s3err.NotImplemented.WithMessage("Replication is not enabled on this server.")
	}
	raw, err := io.ReadAll(io.LimitReader(q.auth.Body, 1<<20))
	if err != nil {
		return err
	}
	c, err := replication.Parse(raw, q.s.Replication.KnownTarget)
	if err != nil {
		return s3err.MalformedXML.WithMessage("%v", err).WithHint("Register the destination with `pinion replicate add ALIAS/BUCKET --to ALIAS2/BUCKET2`.")
	}
	err = q.s.Layer.UpdateBucketConfig(q.ctx(), q.bucket, func(cfg *storage.BucketConfig) error {
		if cfg.Versioning != storage.VersioningEnabled {
			return s3err.InvalidRequest.WithMessage("Versioning must be 'Enabled' on the bucket to apply a replication configuration.")
		}
		cfg.Replication = c.Marshal()
		return nil
	})
	if err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusOK)
	return nil
}

func (q *request) deleteBucketReplication() error {
	if err := q.s.Layer.UpdateBucketConfig(q.ctx(), q.bucket, func(cfg *storage.BucketConfig) error {
		cfg.Replication = nil
		return nil
	}); err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusNoContent)
	return nil
}

// OpenPlain opens the plaintext of an object version for internal readers
// (the replicator): SSE-S3 and SSE-KMS objects are decrypted; SSE-C objects
// cannot be (the server does not keep the key).
func (s *Server) OpenPlain(ctx context.Context, bucket, key, versionID string) (io.ReadCloser, storage.ObjectInfo, error) {
	obj, err := s.Layer.OpenObject(ctx, bucket, key, versionID)
	if err != nil {
		return nil, storage.ObjectInfo{}, err
	}
	info := obj.Info()
	if info.Encryption == nil {
		rd, err := obj.Reader(0, info.Stored())
		if err != nil {
			obj.Close()
			return nil, info, err
		}
		return closeBoth{rd, obj}, info, nil
	}
	if info.Encryption.Algorithm == algC {
		obj.Close()
		return nil, info, s3err.InvalidRequest.WithMessage("SSE-C objects cannot be read without the customer key.")
	}
	q := &request{s: s, r: &http.Request{Header: http.Header{}}}
	dk, base, err := q.openEncryption(info.Encryption, bucket, key, prefixSSEC)
	if err != nil {
		obj.Close()
		return nil, info, err
	}
	return closeBoth{plainReader(obj, dk, base, 0, info.Size), obj}, info, nil
}

type closeBoth struct {
	io.ReadCloser
	obj storage.Object
}

func (c closeBoth) Close() error {
	c.ReadCloser.Close()
	return c.obj.Close()
}
