// SPDX-License-Identifier: MIT OR Apache-2.0

package auth

import (
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Presign returns a presigned URL (query-string SigV4, host header only,
// UNSIGNED-PAYLOAD) for method on u, valid for expires (max 7 days).
func Presign(method string, u *url.URL, ak, sk, region string, t time.Time, expires time.Duration) string {
	t = t.UTC()
	if expires <= 0 || expires > maxPresignExpires*time.Second {
		expires = maxPresignExpires * time.Second
	}
	scope := Scope(t, region, defaultService)
	q := u.Query()
	q.Set("X-Amz-Algorithm", Algorithm)
	q.Set("X-Amz-Credential", ak+"/"+scope)
	q.Set("X-Amz-Date", t.Format(TimeFormat))
	q.Set("X-Amz-Expires", strconv.Itoa(int(expires/time.Second)))
	q.Set("X-Amz-SignedHeaders", "host")
	req := &http.Request{Method: method, Host: u.Host, Header: http.Header{}, URL: u}
	canon := CanonicalRequest(method, CanonicalURI(u.Path), CanonicalQuery(q, ""), CanonicalHeaders(req, []string{"host"}),
		[]string{"host"}, UnsignedPayload)
	sig := Sign(SigningKey(sk, t.Format(DateFormat), region, defaultService), StringToSign(t, scope, canon))
	q.Set("X-Amz-Signature", sig)
	out := *u
	out.RawPath = CanonicalURI(u.Path)
	out.RawQuery = CanonicalQuery(q, "")
	return out.String()
}
