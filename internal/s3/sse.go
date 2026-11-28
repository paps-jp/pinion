// SPDX-License-Identifier: MIT OR Apache-2.0

package s3

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/paps-jp/pinion/internal/kms"
	"github.com/paps-jp/pinion/internal/s3err"
	"github.com/paps-jp/pinion/internal/sse"
	"github.com/paps-jp/pinion/internal/storage"
)

// Server-side encryption (S3 API reference: "Protecting data with
// server-side encryption"). Objects are encrypted with internal/sse; data
// keys are sealed by the built-in KMS (SSE-S3, SSE-KMS) or by the customer's
// key (SSE-C).

const (
	algS3  = "AES256"
	algKMS = "aws:kms"
	algC   = "SSE-C"

	hdrSSE           = "X-Amz-Server-Side-Encryption"
	hdrSSEKMSKeyID   = "X-Amz-Server-Side-Encryption-Aws-Kms-Key-Id"
	hdrSSEKMSContext = "X-Amz-Server-Side-Encryption-Context"
	prefixSSEC       = "X-Amz-Server-Side-Encryption-Customer-"
	prefixCopySSEC   = "X-Amz-Copy-Source-Server-Side-Encryption-Customer-"
)

var (
	errKMSNotConfigured = s3err.InvalidRequest.WithMessage("Server-side encryption with SSE-S3 or SSE-KMS needs a KMS key on the server.").
				WithHint("Start the server with PINION_KMS_SECRET_KEY=name:base64-of-32-bytes (or MINIO_KMS_SECRET_KEY), or use SSE-C.")
	errSSECRequired = s3err.InvalidRequest.WithMessage("The object was stored using a form of Server Side Encryption. The correct parameters must be provided to retrieve the object.").
			WithHint("Send the x-amz-server-side-encryption-customer-* headers with the key used to store the object.")
	errSSECKey = s3err.AccessDenied.WithMessage("The provided customer key does not match the key used to encrypt the object.")
)

// sseRequest is the encryption a write asks for.
type sseRequest struct {
	alg         string
	keyID       string
	context     string
	customerKey []byte
	customerMD5 string
}

// customerKey reads SSE-C headers with the given prefix.
func (q *request) customerKey(prefix string) ([]byte, string, bool, error) {
	h := q.r.Header
	algo, key, sum := h.Get(prefix+"Algorithm"), h.Get(prefix+"Key"), h.Get(prefix+"Key-Md5")
	if algo == "" && key == "" && sum == "" {
		return nil, "", false, nil
	}
	if q.r.TLS == nil && !q.s.AllowInsecureSSEC {
		return nil, "", false, s3err.InvalidRequest.WithMessage("Requests specifying Server Side Encryption with Customer provided keys must be made over a secure connection.").
			WithHint("Use HTTPS (--certs-dir), or set PINION_SSEC_INSECURE=1 for local tests only.")
	}
	if algo != algS3 {
		return nil, "", false, s3err.InvalidArgument.WithMessage("The encryption algorithm must be AES256.")
	}
	raw, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(raw) != 32 {
		return nil, "", false, s3err.InvalidArgument.WithMessage("The secret key was invalid for the specified algorithm (256-bit base64 key expected).")
	}
	got := md5.Sum(raw)
	if sum != base64.StdEncoding.EncodeToString(got[:]) {
		return nil, "", false, s3err.InvalidArgument.WithMessage("The calculated MD5 hash of the key did not match the hash that was provided.")
	}
	return raw, sum, true, nil
}

type encryptionRule struct {
	SSEAlgorithm   string `xml:"ApplyServerSideEncryptionByDefault>SSEAlgorithm"`
	KMSMasterKeyID string `xml:"ApplyServerSideEncryptionByDefault>KMSMasterKeyID,omitempty"`
}

type encryptionConfiguration struct {
	XMLName xml.Name         `xml:"ServerSideEncryptionConfiguration"`
	Xmlns   string           `xml:"xmlns,attr,omitempty"`
	Rules   []encryptionRule `xml:"Rule"`
}

// writeEncryption returns the encryption of a write: request headers, then
// the bucket default, else nil.
func (q *request) writeEncryption() (*sseRequest, error) {
	key, sum, ok, err := q.customerKey(prefixSSEC)
	if err != nil {
		return nil, err
	}
	h := q.r.Header
	if ok {
		if h.Get(hdrSSE) != "" {
			return nil, s3err.InvalidArgument.WithMessage("Server Side Encryption with Customer provided key is incompatible with the encryption method specified.")
		}
		return &sseRequest{alg: algC, customerKey: key, customerMD5: sum}, nil
	}
	switch v := h.Get(hdrSSE); v {
	case "":
	case algS3:
		return &sseRequest{alg: algS3}, nil
	case algKMS:
		ctx := ""
		if c := h.Get(hdrSSEKMSContext); c != "" {
			raw, err := base64.StdEncoding.DecodeString(c)
			if err != nil {
				return nil, s3err.InvalidArgument.WithMessage("The encryption context must be base64-encoded JSON.")
			}
			ctx = string(raw)
		}
		return &sseRequest{alg: algKMS, keyID: h.Get(hdrSSEKMSKeyID), context: ctx}, nil
	default:
		return nil, s3err.InvalidArgument.WithMessage("The encryption method specified is not supported: %s.", v)
	}
	cfg, err := q.s.Layer.GetBucketConfig(q.ctx(), q.bucket)
	if err != nil || len(cfg.Encryption) == 0 {
		return nil, err
	}
	var ec encryptionConfiguration
	if err := xml.Unmarshal(cfg.Encryption, &ec); err != nil || len(ec.Rules) == 0 {
		return nil, err
	}
	r := ec.Rules[0]
	if r.SSEAlgorithm == algKMS {
		return &sseRequest{alg: algKMS, keyID: r.KMSMasterKeyID}, nil
	}
	return &sseRequest{alg: algS3}, nil
}

func objectAAD(bucket, key, context string) string { return bucket + "/" + key + "\x00" + context }

func (q *request) kek(keyID string) ([]byte, error) {
	if q.s.KMS == nil {
		return nil, errKMSNotConfigured
	}
	k, err := q.s.KMS.KEK(keyID)
	if err != nil {
		if errors.Is(err, kms.ErrUnknownKey) {
			return nil, s3err.InvalidArgument.WithMessage("%v", err).WithHint("List keys with `pinion admin kms status ALIAS`.")
		}
		return nil, err
	}
	return k, nil
}

// newEncryption creates the data key of a new object (or upload).
func (q *request) newEncryption(sr *sseRequest, bucket, key string) (*storage.Encryption, [32]byte, [12]byte, error) {
	dk, base := sse.NewDataKey()
	e := &storage.Encryption{Algorithm: sr.alg, Context: sr.context, CustomerKeyMD5: sr.customerMD5}
	var kek []byte
	var err error
	switch {
	case sr.alg == algC:
		kek, err = sse.CustomerKEK(sr.customerKey)
	case q.s.KMSPlugin != nil:
		e.KeyID, e.KMSPlugin = sr.keyID, q.s.KMSPlugin.Name()
		kek, e.External, err = q.s.KMSPlugin.GenerateKey(q.ctx(), e.KeyID, objectAAD(bucket, key, e.Context))
		if err == nil && len(kek) != 32 {
			err = fmt.Errorf("the KMS plugin %s returned a %d-byte key, want 32", e.KMSPlugin, len(kek))
		}
	default:
		e.KeyID = sr.keyID
		if e.KeyID == "" && q.s.KMS != nil {
			e.KeyID = q.s.KMS.DefaultKey()
		}
		kek, err = q.kek(e.KeyID)
	}
	if err != nil {
		return nil, dk, base, err
	}
	if e.SealedKey, err = sse.Seal(kek, dk, base, objectAAD(bucket, key, e.Context)); err != nil {
		return nil, dk, base, err
	}
	return e, dk, base, nil
}

// openEncryption recovers the data key of a stored object; prefix selects
// the SSE-C headers (source or destination of a copy).
func (q *request) openEncryption(e *storage.Encryption, bucket, key, prefix string) ([32]byte, [12]byte, error) {
	var kek []byte
	var err error
	if e.Algorithm == algC {
		ck, sum, ok, err := q.customerKey(prefix)
		if err != nil {
			return [32]byte{}, [12]byte{}, err
		}
		if !ok {
			return [32]byte{}, [12]byte{}, errSSECRequired
		}
		if sum != e.CustomerKeyMD5 {
			return [32]byte{}, [12]byte{}, errSSECKey
		}
		kek, err = sse.CustomerKEK(ck)
		if err != nil {
			return [32]byte{}, [12]byte{}, err
		}
	} else if e.KMSPlugin != "" {
		if q.s.KMSPlugin == nil || q.s.KMSPlugin.Name() != e.KMSPlugin {
			return [32]byte{}, [12]byte{}, s3err.InternalError.WithMessage("The object was encrypted by the KMS plugin %s, which is not configured.", e.KMSPlugin).
				WithHint("Set PINION_KMS_PLUGIN=" + e.KMSPlugin + " and load the plugin.")
		}
		if kek, err = q.s.KMSPlugin.Decrypt(q.ctx(), e.KeyID, e.External, objectAAD(bucket, key, e.Context)); err != nil {
			return [32]byte{}, [12]byte{}, err
		}
	} else if kek, err = q.kek(e.KeyID); err != nil {
		return [32]byte{}, [12]byte{}, err
	}
	dk, base, err := sse.Unseal(kek, e.SealedKey, objectAAD(bucket, key, e.Context))
	if err != nil {
		if e.Algorithm == algC {
			return dk, base, errSSECKey
		}
		return dk, base, err
	}
	return dk, base, nil
}

// sealingReader encrypts a body and records the plaintext size (and, for
// SSE-S3, the plaintext MD5 as the ETag) when it reaches EOF.
type sealingReader struct {
	er        *sse.EncryptReader
	enc       *storage.Encryption
	plainETag bool
}

func (s *sealingReader) Read(p []byte) (int, error) {
	n, err := s.er.Read(p)
	if err == io.EOF && s.enc != nil {
		s.enc.PlainSize = s.er.PlainSize()
		if s.plainETag {
			s.enc.PlainETag = hex.EncodeToString(s.er.PlainMD5())
		}
	}
	return n, err
}

func newSealingReader(r io.Reader, e *storage.Encryption, dk [32]byte, base [12]byte, part int) (*sealingReader, error) {
	er, err := sse.NewEncryptReader(r, dk, base, part)
	if err != nil {
		return nil, err
	}
	return &sealingReader{er: er, enc: e, plainETag: e != nil && e.Algorithm == algS3}, nil
}

// plainReader decrypts a plaintext range of an encrypted object.
func plainReader(obj storage.Object, dk [32]byte, base [12]byte, off, length int64) io.ReadCloser {
	info := obj.Info()
	parts := info.Parts
	if len(parts) == 0 {
		parts = []storage.PartInfo{{Number: 1, Size: info.Size, StoredSize: info.Stored()}}
	}
	type span struct {
		part                  int
		plainSize, storedBase int64
		off, length           int64
	}
	var spans []span
	var plainBase, storedBase int64
	for _, p := range parts {
		stored := p.StoredSize
		if stored == 0 {
			stored = sse.StoredSize(p.Size)
		}
		lo, hi := max(off, plainBase), min(off+length, plainBase+p.Size)
		if lo < hi {
			spans = append(spans, span{part: p.Number, plainSize: p.Size, storedBase: storedBase, off: lo - plainBase, length: hi - lo})
		}
		plainBase += p.Size
		storedBase += stored
	}
	return &chainReader{next: func(i int) (io.ReadCloser, error) {
		if i >= len(spans) {
			return nil, io.EOF
		}
		s := spans[i]
		so, sl, skip, first := sse.Range(s.plainSize, s.off, s.length)
		rd, err := obj.Reader(s.storedBase+so, sl)
		if err != nil {
			return nil, err
		}
		dr, err := sse.NewDecryptReader(rd, dk, base, s.part, s.plainSize, first, skip, s.length)
		if err != nil {
			rd.Close()
			return nil, err
		}
		return struct {
			io.Reader
			io.Closer
		}{dr, rd}, nil
	}}
}

// chainReader reads the readers returned by next(0), next(1), ... in order.
type chainReader struct {
	next func(i int) (io.ReadCloser, error)
	i    int
	cur  io.ReadCloser
	err  error
}

func (c *chainReader) Read(p []byte) (int, error) {
	for {
		if c.err != nil {
			return 0, c.err
		}
		if c.cur == nil {
			rc, err := c.next(c.i)
			if err != nil {
				c.err = err
				continue
			}
			c.cur = rc
			c.i++
		}
		n, err := c.cur.Read(p)
		if err == io.EOF {
			c.cur.Close()
			c.cur = nil
			if n > 0 {
				return n, nil
			}
			continue
		}
		if errors.Is(err, sse.ErrTampered) {
			err = s3err.InternalError.WithMessage("The stored data failed authentication; it may be corrupted.")
		}
		return n, err
	}
}

func (c *chainReader) Close() error {
	if c.cur != nil {
		return c.cur.Close()
	}
	return nil
}

// setSSEHeaders reports the encryption of an object in a response.
func setSSEHeaders(h http.Header, e *storage.Encryption) {
	if e == nil {
		return
	}
	switch e.Algorithm {
	case algS3:
		h.Set(hdrSSE, algS3)
	case algKMS:
		h.Set(hdrSSE, algKMS)
		h.Set(hdrSSEKMSKeyID, e.KeyID)
	case algC:
		h.Set(prefixSSEC+"Algorithm", algS3)
		h.Set(prefixSSEC+"Key-Md5", e.CustomerKeyMD5)
	}
}

// ---------------------------------------------------------------- bucket default

func (q *request) getBucketEncryption() error {
	cfg, err := q.s.Layer.GetBucketConfig(q.ctx(), q.bucket)
	if err != nil {
		return err
	}
	if len(cfg.Encryption) == 0 {
		return s3err.ServerSideEncryptionConfigurationNotFound
	}
	q.w.Header().Set("Content-Type", "application/xml")
	q.w.WriteHeader(http.StatusOK)
	_, err = io.WriteString(q.w, xml.Header+strings.Replace(string(cfg.Encryption), "<ServerSideEncryptionConfiguration>",
		`<ServerSideEncryptionConfiguration xmlns="`+xmlns+`">`, 1))
	return err
}

func (q *request) putBucketEncryption() error {
	var req encryptionConfiguration
	if err := readXMLBody(q.auth.Body, &req); err != nil {
		return err
	}
	if len(req.Rules) != 1 {
		return s3err.MalformedXML.WithMessage("The configuration needs exactly one Rule.")
	}
	r := &req.Rules[0]
	switch r.SSEAlgorithm {
	case algS3:
		r.KMSMasterKeyID = ""
	case algKMS:
	default:
		return s3err.MalformedXML.WithMessage("SSEAlgorithm must be AES256 or aws:kms.")
	}
	if q.s.KMSPlugin == nil {
		if _, err := q.kek(r.KMSMasterKeyID); err != nil {
			return err
		}
	}
	req.Xmlns = ""
	raw, err := xml.Marshal(req)
	if err != nil {
		return err
	}
	if err := q.s.Layer.UpdateBucketConfig(q.ctx(), q.bucket, func(c *storage.BucketConfig) error {
		c.Encryption = raw
		return nil
	}); err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusOK)
	return nil
}

func (q *request) deleteBucketEncryption() error {
	if err := q.s.Layer.UpdateBucketConfig(q.ctx(), q.bucket, func(c *storage.BucketConfig) error {
		c.Encryption = nil
		return nil
	}); err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusNoContent)
	return nil
}

// KMSPlugin is an external key manager (a kms/v1 plugin): GenerateKey
// returns a fresh 32-byte key-encryption key and its sealed form; Decrypt
// opens the sealed form. context binds the key to the object.
type KMSPlugin interface {
	Name() string
	GenerateKey(ctx context.Context, keyID, context string) (plaintext, sealed []byte, err error)
	Decrypt(ctx context.Context, keyID string, sealed []byte, context string) ([]byte, error)
}
