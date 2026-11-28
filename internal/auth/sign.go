// SPDX-License-Identifier: MIT OR Apache-2.0

package auth

import (
	"net/http"
	"sort"
	"strings"
	"time"
)

// SignRequest signs req with SigV4 (header-based). payloadHash is the hex
// SHA-256 of the body or UnsignedPayload. Used by the pinion CLI.
func SignRequest(req *http.Request, ak, sk, region string, t time.Time, payloadHash string) {
	t = t.UTC()
	if req.Host == "" {
		req.Host = req.URL.Host
	}
	req.Header.Set("X-Amz-Date", t.Format(TimeFormat))
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	signed := []string{"host"}
	for name := range req.Header {
		l := strings.ToLower(name)
		if strings.HasPrefix(l, "x-amz-") || l == "content-md5" || l == "content-type" {
			signed = append(signed, l)
		}
	}
	sort.Strings(signed)
	// Send the path with exactly the encoding used for the signature.
	req.URL.RawPath = CanonicalURI(req.URL.Path)
	canon := CanonicalRequest(req.Method, CanonicalURI(req.URL.Path), CanonicalQuery(req.URL.Query(), ""),
		CanonicalHeaders(req, signed), signed, payloadHash)
	scope := Scope(t, region, defaultService)
	sig := Sign(SigningKey(sk, t.Format(DateFormat), region, defaultService), StringToSign(t, scope, canon))
	req.Header.Set("Authorization", Algorithm+" Credential="+ak+"/"+scope+
		", SignedHeaders="+strings.Join(signed, ";")+", Signature="+sig)
}
