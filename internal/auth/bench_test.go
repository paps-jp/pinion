// SPDX-License-Identifier: MIT OR Apache-2.0

package auth

import (
	"net/http"
	"testing"
	"time"
)

// BenchmarkVerifyHeader measures the SigV4 check of one header-signed
// request (canonical request, signing key derivation and HMACs), without
// the body.
func BenchmarkVerifyHeader(b *testing.B) {
	t := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:9000/bench/some/key.txt?versionId=abc", nil)
	if err != nil {
		b.Fatal(err)
	}
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("X-Amz-Meta-Owner", "bench")
	SignRequest(req, "benchaccess", "benchsecretkey123", "us-east-1", t, UnsignedPayload)
	v := &Verifier{Creds: StaticProvider{"benchaccess": "benchsecretkey123"}, Now: func() time.Time { return t }}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := v.Verify(req); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkSigningKey measures the HMAC chain that derives the SigV4
// signing key (date, region, service), which is computed per request.
func BenchmarkSigningKey(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		SigningKey("benchsecretkey123", "20261130", "us-east-1", "s3")
	}
}
