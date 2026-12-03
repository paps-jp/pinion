// SPDX-License-Identifier: MIT OR Apache-2.0

package textindex

import (
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"io"

	"github.com/paps-jp/pinion/internal/sse"
	"github.com/paps-jp/pinion/internal/storage"
)

// Encrypted buckets. The index of a bucket whose objects are encrypted by
// default (SSE-S3 or SSE-KMS with the built-in KMS) is encrypted by the
// plugin with a key Pinion derives from the bucket's KMS key and sends with
// every call about the bucket; it is never written to disk. Pinion then
// decrypts the bucket's encrypted objects to send their contents. Objects
// encrypted with a customer key (SSE-C) are skipped, as are encrypted
// objects of a bucket without default encryption (its index is plain).

// KMS is the built-in key management (kms.KMS).
type KMS interface {
	KEK(id string) ([]byte, error)
	DefaultKey() string
}

// Algorithms of server-side encryption (storage.Encryption.Algorithm).
const (
	algS3  = "AES256"
	algKMS = "aws:kms"
)

type encryptionRule struct {
	SSEAlgorithm   string `xml:"ApplyServerSideEncryptionByDefault>SSEAlgorithm"`
	KMSMasterKeyID string `xml:"ApplyServerSideEncryptionByDefault>KMSMasterKeyID"`
}

type encryptionConfiguration struct {
	Rules []encryptionRule `xml:"Rule"`
}

// indexKey returns the key of a bucket's index: nil for a plain index (no
// default encryption), else 32 bytes derived from the bucket's KMS key. It
// fails (ErrEncrypted) when the index cannot be encrypted.
func (f *Feeder) indexKey(ctx context.Context, bucket string) ([]byte, error) {
	cfg, err := f.Layer.GetBucketConfig(ctx, bucket)
	if errors.Is(err, storage.ErrBucketNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(cfg.Encryption) == 0 {
		return nil, nil
	}
	var ec encryptionConfiguration
	if err := xml.Unmarshal(cfg.Encryption, &ec); err != nil || len(ec.Rules) == 0 {
		return nil, fmt.Errorf("%w: its default encryption cannot be read", ErrEncrypted)
	}
	if f.ExternalKMS {
		return nil, fmt.Errorf("%w: its keys come from a KMS plugin (PINION_KMS_PLUGIN), which cannot encrypt the index yet", ErrEncrypted)
	}
	if f.KMS == nil {
		return nil, fmt.Errorf("%w: the server has no KMS key (PINION_KMS_SECRET_KEY)", ErrEncrypted)
	}
	id := ""
	if r := ec.Rules[0]; r.SSEAlgorithm == algKMS {
		id = r.KMSMasterKeyID
	}
	if id == "" {
		id = f.KMS.DefaultKey()
	}
	kek, err := f.KMS.KEK(id)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrEncrypted, err)
	}
	return hkdf.Key(sha256.New, kek, nil, "pinion-text-index-v1:"+bucket, 32)
}

// indexKeys returns the index keys of the encrypted buckets among buckets,
// for a status request. A bucket whose key cannot be made is left out: the
// plugin then reports what it has without opening its index.
func (f *Feeder) indexKeys(ctx context.Context, buckets []string) map[string][]byte {
	var out map[string][]byte
	for _, b := range buckets {
		key, err := f.indexKey(ctx, b)
		if err != nil {
			f.log().Warn("text index key", "bucket", b, "err", err)
			continue
		}
		if key != nil {
			if out == nil {
				out = map[string][]byte{}
			}
			out[b] = key
		}
	}
	return out
}

// enabledBuckets lists the buckets with text search.
func (f *Feeder) enabledBuckets(ctx context.Context) []string {
	bs, err := f.Layer.ListBuckets(ctx)
	if err != nil {
		return nil
	}
	var on []string
	for _, b := range bs {
		if f.Enabled(b.Name) {
			on = append(on, b.Name)
		}
	}
	return on
}

// openable reports whether Pinion can decrypt an object's body to index it
// (built-in KMS keys; not SSE-C or a KMS plugin).
func (f *Feeder) openable(e *storage.Encryption) bool {
	return f.KMS != nil && e.KMSPlugin == "" && (e.Algorithm == algS3 || e.Algorithm == algKMS)
}

// plainBody decrypts the whole body of an encrypted object (the layout of
// internal/sse: each part sealed on its own).
func (f *Feeder) plainBody(bucket, key string, obj storage.Object) ([]byte, error) {
	info := obj.Info()
	e := info.Encryption
	kek, err := f.KMS.KEK(e.KeyID)
	if err != nil {
		return nil, err
	}
	dk, base, err := sse.Unseal(kek, e.SealedKey, sse.ObjectAAD(bucket, key, e.Context))
	if err != nil {
		return nil, err
	}
	parts := info.Parts
	if len(parts) == 0 {
		parts = []storage.PartInfo{{Number: 1, Size: info.Size, StoredSize: info.Stored()}}
	}
	var buf bytes.Buffer
	buf.Grow(int(info.Size))
	var stored int64
	for _, p := range parts {
		n := p.StoredSize
		if n == 0 {
			n = sse.StoredSize(p.Size)
		}
		rd, err := obj.Reader(stored, n)
		if err != nil {
			return nil, err
		}
		dr, err := sse.NewDecryptReader(rd, dk, base, p.Number, p.Size, 0, 0, p.Size)
		if err == nil {
			_, err = io.Copy(&buf, dr)
		}
		rd.Close()
		if err != nil {
			return nil, err
		}
		stored += n
	}
	return buf.Bytes(), nil
}

// keyOf is the IndexKeys of a request about one bucket.
func keyOf(bucket string, key []byte) map[string][]byte {
	if key == nil {
		return nil
	}
	return map[string][]byte{bucket: key}
}
