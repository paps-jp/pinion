// SPDX-License-Identifier: MIT OR Apache-2.0

package auth

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/checksum"
	"github.com/paps-jp/pinion/internal/s3err"
)

func TestSignedTrailer(t *testing.T) {
	now := time.Now().UTC()
	data := bytes.Repeat([]byte("pinion"), 20000)
	crc, _ := checksum.Compute(checksum.CRC32C, bytes.NewReader(data))
	trailerEnd, sigEnd := "\r\n", "\r\n\r\n" // as the AWS SDKs send it
	run := func(trailerValue string, tamperSig bool) error {
		scope := Scope(now, "us-east-1", "s3")
		key := SigningKey("secretsecret", now.Format(DateFormat), "us-east-1", "s3")
		r := httptest.NewRequest("PUT", "http://localhost:9000/b/k", nil)
		r.Header.Set("X-Amz-Date", now.Format(TimeFormat))
		r.Header.Set("X-Amz-Content-Sha256", StreamingSignedTrailer)
		r.Header.Set("X-Amz-Trailer", "x-amz-checksum-crc32c")
		r.Header.Set("X-Amz-Decoded-Content-Length", strconv.Itoa(len(data)))
		signed := []string{"host", "x-amz-content-sha256", "x-amz-date", "x-amz-decoded-content-length", "x-amz-trailer"}
		canon := CanonicalRequest("PUT", "/b/k", "", CanonicalHeaders(r, signed), signed, StreamingSignedTrailer)
		seed := Sign(key, StringToSign(now, scope, canon))
		r.Header.Set("Authorization", fmt.Sprintf("%s Credential=ak/%s, SignedHeaders=%s, Signature=%s", Algorithm, scope,
			"host;x-amz-content-sha256;x-amz-date;x-amz-decoded-content-length;x-amz-trailer", seed))
		var b bytes.Buffer
		prev := seed
		chunk := func(p []byte) {
			h := sha256.Sum256(p)
			sts := "AWS4-HMAC-SHA256-PAYLOAD\n" + now.Format(TimeFormat) + "\n" + scope + "\n" + prev + "\n" + EmptySHA256 + "\n" + hex.EncodeToString(h[:])
			prev = Sign(key, sts)
			fmt.Fprintf(&b, "%x;chunk-signature=%s\r\n", len(p), prev)
			if len(p) > 0 {
				b.Write(p)
				b.WriteString("\r\n")
			}
		}
		for off := 0; off < len(data); off += 64 << 10 {
			chunk(data[off:min(off+64<<10, len(data))])
		}
		chunk(nil)
		trailer := "x-amz-checksum-crc32c:" + trailerValue + "\n"
		sts := "AWS4-HMAC-SHA256-TRAILER\n" + now.Format(TimeFormat) + "\n" + scope + "\n" + prev + "\n" + HexSHA256([]byte(trailer))
		sig := Sign(key, sts)
		if tamperSig {
			sig = Sign(key, sts+"x")
		}
		fmt.Fprintf(&b, "x-amz-checksum-crc32c:%s%sx-amz-trailer-signature:%s%s", trailerValue, trailerEnd, sig, sigEnd)
		r.Body = io.NopCloser(bytes.NewReader(b.Bytes()))
		r.ContentLength = int64(b.Len())
		v := &Verifier{Creds: StaticProvider{"ak": "secretsecret"}}
		res, err := v.Verify(r)
		if err != nil {
			return err
		}
		got, err := io.ReadAll(res.Body)
		if err != nil {
			return err
		}
		if !bytes.Equal(got, data) {
			return fmt.Errorf("decoded body mismatch")
		}
		if res.Body.Checksums()[checksum.CRC32C] != crc {
			return fmt.Errorf("checksum not recorded")
		}
		return nil
	}
	if err := run(crc, false); err != nil {
		t.Fatalf("valid: %v", err)
	}
	if err := run("AAAAAA==", false); s3err.As(err).Code != "BadDigest" {
		t.Fatalf("wrong checksum: %v", err)
	}
	if err := run(crc, true); s3err.As(err).Code != "SignatureDoesNotMatch" {
		t.Fatalf("wrong trailer signature: %v", err)
	}
	// minio-go ends the trailing header with "\n\r\n": an empty line comes
	// before the signature line. It is still verified.
	trailerEnd = "\n\r\n"
	if err := run(crc, false); err != nil {
		t.Fatalf("minio-go form: %v", err)
	}
	if err := run("AAAAAA==", false); s3err.As(err).Code != "BadDigest" {
		t.Fatalf("minio-go form, wrong checksum: %v", err)
	}
	if err := run(crc, true); s3err.As(err).Code != "SignatureDoesNotMatch" {
		t.Fatalf("minio-go form, wrong trailer signature: %v", err)
	}
	// A signed stream that ends without a signature line is refused.
	trailerEnd, sigEnd = "\n\r\nx-ignored:", ""
	if err := run(crc, false); err == nil {
		t.Fatal("trailers without a signature line were accepted")
	}
}
