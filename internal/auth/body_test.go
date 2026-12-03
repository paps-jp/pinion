// SPDX-License-Identifier: MIT OR Apache-2.0

package auth

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/paps-jp/pinion/internal/checksum"
	"github.com/paps-jp/pinion/internal/s3err"
)

// An x-amz-checksum-* header is a checksum of the body unless the handler
// takes it as the checksum of the object (CompleteMultipartUpload).
func TestBodyCheckerObjectChecksum(t *testing.T) {
	const body = "<CompleteMultipartUpload/>"
	newChecker := func(h http.Header) *BodyChecker {
		t.Helper()
		c, err := NewBodyChecker(h, strings.NewReader(body), int64(len(body)), "", nil)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	declared := http.Header{"X-Amz-Checksum-Crc32c": {"AAAAAA=="}, "X-Amz-Checksum-Type": {"COMPOSITE"}}

	c := newChecker(declared)
	if _, err := io.ReadAll(c); s3err.As(err).Code != "BadDigest" {
		t.Fatalf("body checksum not verified: %v", err)
	}

	c = newChecker(declared)
	if algo, v := c.ObjectChecksum(); algo != checksum.CRC32C || v != "AAAAAA==" {
		t.Fatalf("ObjectChecksum = %q %q", algo, v)
	}
	if algo, v := c.ObjectChecksum(); algo != "" || v != "" {
		t.Fatalf("second ObjectChecksum = %q %q", algo, v)
	}
	if got, err := io.ReadAll(c); err != nil || string(got) != body {
		t.Fatalf("body after ObjectChecksum: %q %v", got, err)
	}

	c = newChecker(http.Header{})
	if algo, v := c.ObjectChecksum(); algo != "" || v != "" {
		t.Fatalf("no header: %q %q", algo, v)
	}

	// Too late once the body is being read: the header stays a body checksum.
	c = newChecker(declared)
	if _, err := c.Read(make([]byte, 4)); err != nil {
		t.Fatal(err)
	}
	if algo, _ := c.ObjectChecksum(); algo != "" {
		t.Fatal("ObjectChecksum after the first read")
	}
	if _, err := io.ReadAll(c); s3err.As(err).Code != "BadDigest" {
		t.Fatalf("body checksum dropped after the first read: %v", err)
	}

	// A trailer checksum is always one of the body.
	tr := http.Header{"X-Amz-Trailer": {"x-amz-checksum-crc32c"}, "X-Amz-Checksum-Crc32c": {"AAAAAA=="}}
	tc, err := NewBodyChecker(tr, strings.NewReader(body), int64(len(body)), "", func() map[string]string {
		return map[string]string{"x-amz-checksum-crc32c": "AAAAAA=="}
	})
	if err != nil {
		t.Fatal(err)
	}
	if algo, _ := tc.ObjectChecksum(); algo != "" {
		t.Fatal("ObjectChecksum took a trailer checksum")
	}
	if _, err := io.ReadAll(tc); s3err.As(err).Code != "BadDigest" {
		t.Fatalf("trailer checksum not verified: %v", err)
	}
}
