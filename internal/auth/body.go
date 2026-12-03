// SPDX-License-Identifier: MIT OR Apache-2.0

package auth

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"net/http"
	"strings"

	"github.com/paps-jp/pinion/internal/checksum"
	"github.com/paps-jp/pinion/internal/s3err"
)

// BodyChecker wraps a request body and verifies, at EOF, the declared
// length, Content-MD5, x-amz-content-sha256 and flexible checksums (from
// headers or trailers). When verification fails, the final Read returns an
// *s3err.Error instead of io.EOF, so storage backends never commit a
// corrupted body.
type BodyChecker struct {
	r       io.Reader
	wantLen int64
	n       int64

	md5     hash.Hash
	wantMD5 []byte
	sha     hash.Hash
	wantSHA string

	algo        string // algorithm being computed
	h           hash.Hash
	want        string // expected value from header, if any
	fromTrailer bool
	trailers    func() map[string]string
	defaulted   bool // algorithm chosen by the server (no client checksum)

	done   bool
	err    error
	result string
}

// NewBodyChecker builds a checker from the request headers.
func NewBodyChecker(h http.Header, body io.Reader, wantLen int64, wantSHA string, trailers func() map[string]string) (*BodyChecker, error) {
	c := &BodyChecker{r: body, wantLen: wantLen, wantSHA: wantSHA, trailers: trailers}
	if body == nil {
		c.r = http.NoBody
	}
	if wantSHA != "" {
		c.sha = sha256.New()
	}
	if v := h.Get("Content-Md5"); v != "" {
		raw, err := base64.StdEncoding.DecodeString(v)
		if err != nil || len(raw) != md5.Size {
			return nil, s3err.InvalidDigest
		}
		c.wantMD5, c.md5 = raw, md5.New()
	}
	// Explicit checksum headers.
	for name, vals := range h {
		a := checksum.FromHeaderName(name)
		if a == "" || len(vals) == 0 {
			continue
		}
		if c.algo != "" && c.algo != a {
			return nil, s3err.InvalidRequest.WithMessage("Expecting a single x-amz-checksum- header. Multiple checksum Types are not allowed.")
		}
		c.algo, c.want = a, vals[0]
	}
	// Checksum delivered in a trailer.
	if tr := strings.TrimSpace(h.Get("X-Amz-Trailer")); tr != "" {
		a := checksum.FromHeaderName(tr)
		if a == "" {
			return nil, s3err.InvalidRequest.WithMessage("The value specified in the x-amz-trailer header is not supported.")
		}
		if trailers == nil {
			return nil, s3err.InvalidRequest.WithMessage("x-amz-trailer requires an aws-chunked STREAMING-*-TRAILER payload.")
		}
		if c.algo != "" && c.algo != a {
			return nil, s3err.InvalidRequest.WithMessage("Expecting a single x-amz-checksum- header. Multiple checksum Types are not allowed.")
		}
		c.algo, c.fromTrailer = a, true
	}
	if c.algo == "" {
		if a := strings.ToUpper(h.Get("X-Amz-Sdk-Checksum-Algorithm")); checksum.Valid(a) {
			c.algo = a
		} else {
			// Like Amazon S3, compute a CRC64NVME checksum by default.
			c.algo, c.defaulted = checksum.CRC64NVME, true
		}
	}
	c.h = checksum.New(c.algo)
	return c, nil
}

// Read implements io.Reader.
func (c *BodyChecker) Read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	if c.done {
		return 0, io.EOF
	}
	n, err := c.r.Read(p)
	if n > 0 {
		c.n += int64(n)
		if c.wantLen >= 0 && c.n > c.wantLen {
			c.err = s3err.IncompleteBody.WithMessage("The request body is longer than the declared content length.")
			return 0, c.err
		}
		b := p[:n]
		if c.md5 != nil {
			c.md5.Write(b)
		}
		if c.sha != nil {
			c.sha.Write(b)
		}
		c.h.Write(b)
	}
	if err == io.EOF {
		if verr := c.finish(); verr != nil {
			c.err = verr
			return n, verr
		}
		c.done = true
		return n, io.EOF
	}
	if err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			err = s3err.IncompleteBody
		}
		c.err = err
	}
	return n, err
}

func (c *BodyChecker) finish() error {
	if c.wantLen >= 0 && c.n != c.wantLen {
		return s3err.IncompleteBody
	}
	if c.md5 != nil && !bytes.Equal(c.md5.Sum(nil), c.wantMD5) {
		return s3err.BadDigest
	}
	if c.sha != nil && hex.EncodeToString(c.sha.Sum(nil)) != c.wantSHA {
		return s3err.ContentSHA256Mismatch
	}
	got := checksum.Encode(c.h)
	want := c.want
	if c.fromTrailer {
		want = c.trailers()[checksum.HeaderName(c.algo)]
		if want == "" {
			return s3err.InvalidRequest.WithMessage("The %s trailer declared in x-amz-trailer was not sent.", checksum.HeaderName(c.algo))
		}
	}
	if want != "" && want != got {
		return s3err.BadDigest.WithMessage("The %s you specified did not match the calculated checksum.", checksum.HeaderName(c.algo))
	}
	c.result = got
	return nil
}

// Checksums returns the verified checksum of the body (algorithm -> base64).
// It is only meaningful after the body has been read to EOF.
func (c *BodyChecker) Checksums() map[string]string {
	if c.result == "" {
		return nil
	}
	return map[string]string{c.algo: c.result}
}

// ObjectChecksum hands over the checksum declared in an x-amz-checksum-*
// header (algorithm, base64 value) for a request where that header describes
// the object and not the request body: CompleteMultipartUpload. The body is
// then no longer compared with it. It must be called before the body is
// read; it returns "", "" when no such header was sent. A checksum sent as a
// trailer is always a checksum of the body and stays one.
func (c *BodyChecker) ObjectChecksum() (algo, value string) {
	if c.want == "" || c.fromTrailer || c.n > 0 {
		return "", ""
	}
	algo, value = c.algo, c.want
	c.want = ""
	return algo, value
}

// PreferAlgorithm switches the computed algorithm to algo when the client
// did not specify one (e.g. the multipart upload was created with a
// checksum algorithm). It must be called before the body is read.
func (c *BodyChecker) PreferAlgorithm(algo string) {
	if c.defaulted && c.n == 0 && checksum.Valid(algo) {
		c.algo, c.h, c.defaulted = strings.ToUpper(algo), checksum.New(algo), false
	}
}

// Algorithm returns the checksum algorithm in use and whether the server
// chose it because the client sent none.
func (c *BodyChecker) Algorithm() (string, bool) { return c.algo, c.defaulted }

// BytesRead returns the number of decoded body bytes read so far.
func (c *BodyChecker) BytesRead() int64 { return c.n }
