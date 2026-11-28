// SPDX-License-Identifier: MIT OR Apache-2.0

package auth

import (
	"bytes"
	"fmt"
	"io"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/s3err"
)

// Test vectors from the public Amazon S3 API Reference
// ("Signature Calculations for the Authorization Header", "Query String
// Authentication" and "Signature Calculation: Transfer Payload in Multiple
// Chunks").
const (
	exAK = "AKIAIOSFODNN7EXAMPLE"
	exSK = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
)

var exTime = time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)

func exVerifier() *Verifier {
	return &Verifier{Creds: StaticProvider{exAK: exSK}, Now: func() time.Time { return exTime.Add(time.Minute) }}
}

func TestHeaderAuthVector(t *testing.T) {
	r := httptest.NewRequest("GET", "http://examplebucket.s3.amazonaws.com/test.txt", nil)
	r.Header.Set("Range", "bytes=0-9")
	r.Header.Set("X-Amz-Content-Sha256", EmptySHA256)
	r.Header.Set("X-Amz-Date", "20130524T000000Z")
	r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request,"+
		"SignedHeaders=host;range;x-amz-content-sha256;x-amz-date,"+
		"Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41")
	if _, err := exVerifier().Verify(r); err != nil {
		t.Fatalf("verify: %v", err)
	}
	r.Header.Set("Range", "bytes=0-10")
	if _, err := exVerifier().Verify(r); s3err.As(err).Code != "SignatureDoesNotMatch" {
		t.Fatalf("tampered request: got %v", err)
	}
}

func TestPresignedVector(t *testing.T) {
	u := "http://examplebucket.s3.amazonaws.com/test.txt?X-Amz-Algorithm=AWS4-HMAC-SHA256" +
		"&X-Amz-Credential=AKIAIOSFODNN7EXAMPLE%2F20130524%2Fus-east-1%2Fs3%2Faws4_request" +
		"&X-Amz-Date=20130524T000000Z&X-Amz-Expires=86400&X-Amz-SignedHeaders=host" +
		"&X-Amz-Signature=aeeed9bbccd4d02ee5c0109b86d86835f995330da4c265957d157751f604d404"
	if _, err := exVerifier().Verify(httptest.NewRequest("GET", u, nil)); err != nil {
		t.Fatalf("verify: %v", err)
	}
	late := &Verifier{Creds: StaticProvider{exAK: exSK}, Now: func() time.Time { return exTime.Add(25 * time.Hour) }}
	if _, err := late.Verify(httptest.NewRequest("GET", u, nil)); s3err.As(err).Message != "Request has expired." {
		t.Fatalf("expired: got %v", err)
	}
}

func chunkedVectorBody(sigs []string, sizes []int) []byte {
	var b bytes.Buffer
	for i, n := range sizes {
		fmt.Fprintf(&b, "%x;chunk-signature=%s\r\n", n, sigs[i])
		b.Write(bytes.Repeat([]byte{'a'}, n))
		b.WriteString("\r\n")
	}
	fmt.Fprintf(&b, "0;chunk-signature=%s\r\n\r\n", sigs[len(sizes)])
	return b.Bytes()
}

func TestChunkedVector(t *testing.T) {
	sigs := []string{
		"ad80c730a21e5b8d04586a2213dd63b9a0e99e0e2307b0ade35a65485a288648",
		"0055627c9e194cb4542bae2aa5492e3c1575bbb81b612b7d234b86a503ef5497",
		"b6c6ea8a5354eaf15b3cb7646744f4275b71ea724fed81ceb9323e279d449df9",
	}
	run := func(body []byte) error {
		r := httptest.NewRequest("PUT", "http://s3.amazonaws.com/examplebucket/chunkObject.txt", bytes.NewReader(body))
		r.Header.Set("X-Amz-Date", "20130524T000000Z")
		r.Header.Set("X-Amz-Storage-Class", "REDUCED_REDUNDANCY")
		r.Header.Set("Content-Encoding", "aws-chunked")
		r.Header.Set("X-Amz-Decoded-Content-Length", "66560")
		r.Header.Set("Content-Length", "66824")
		r.ContentLength = int64(len(body))
		r.Header.Set("X-Amz-Content-Sha256", StreamingSigned)
		r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request,"+
			"SignedHeaders=content-encoding;content-length;host;x-amz-content-sha256;x-amz-date;x-amz-decoded-content-length;x-amz-storage-class,"+
			"Signature=4f232c4386841ef735655705268965c44a0e4690baa4adea153f7db9fa80a0a9")
		res, err := exVerifier().Verify(r)
		if err != nil {
			return err
		}
		data, err := io.ReadAll(res.Body)
		if err != nil {
			return err
		}
		if len(data) != 66560 || strings.Trim(string(data), "a") != "" {
			return fmt.Errorf("decoded %d bytes", len(data))
		}
		return nil
	}
	good := chunkedVectorBody(sigs, []int{65536, 1024})
	if len(good) != 66824 {
		t.Fatalf("encoded length %d, want 66824", len(good))
	}
	if err := run(good); err != nil {
		t.Fatalf("valid chunked body: %v", err)
	}
	bad := append([]byte(nil), good...)
	bad[200] = 'b' // tamper with the first chunk
	if err := run(bad); s3err.As(err).Code != "SignatureDoesNotMatch" {
		t.Fatalf("tampered chunk: got %v", err)
	}
}

func TestSignRequestRoundTrip(t *testing.T) {
	now := time.Now()
	r := httptest.NewRequest("PUT", "http://localhost:9000/bucket/a%20b+c/%E3%81%82.txt?uploads=&x=1", strings.NewReader("hello"))
	r.Header.Set("Content-Type", "text/plain")
	SignRequest(r, "ak", "secretsecret", "us-east-1", now, UnsignedPayload)
	v := &Verifier{Creds: StaticProvider{"ak": "secretsecret"}}
	res, err := v.Verify(r)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if b, _ := io.ReadAll(res.Body); string(b) != "hello" {
		t.Fatalf("body %q", b)
	}
}

func TestSkew(t *testing.T) {
	r := httptest.NewRequest("GET", "http://localhost:9000/", nil)
	SignRequest(r, "ak", "secretsecret", "us-east-1", time.Now().Add(-time.Hour), UnsignedPayload)
	v := &Verifier{Creds: StaticProvider{"ak": "secretsecret"}}
	if _, err := v.Verify(r); s3err.As(err).Code != "RequestTimeTooSkewed" {
		t.Fatalf("got %v", err)
	}
}

func TestPresignRoundTrip(t *testing.T) {
	u, _ := url.Parse("http://localhost:9000/bucket/dir/a b+c.txt")
	signed := Presign("GET", u, "ak", "secretsecret", "us-east-1", time.Now(), time.Hour)
	v := &Verifier{Creds: StaticProvider{"ak": "secretsecret"}}
	if _, err := v.Verify(httptest.NewRequest("GET", signed, nil)); err != nil {
		t.Fatalf("verify presigned: %v (%s)", err, signed)
	}
	tampered := strings.Replace(signed, "a%20b", "x%20b", 1)
	if _, err := v.Verify(httptest.NewRequest("GET", tampered, nil)); s3err.As(err).Code != "SignatureDoesNotMatch" {
		t.Fatalf("tampered: %v", err)
	}
}
