// SPDX-License-Identifier: MIT OR Apache-2.0

// Package auth implements AWS Signature Version 4 for S3, both for
// verifying incoming requests and for signing outgoing ones.
//
// Implemented from the public AWS documentation ("Authenticating Requests
// (AWS Signature Version 4)" in the Amazon S3 API Reference).
package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Payload hash markers (x-amz-content-sha256 values).
const (
	Algorithm                = "AWS4-HMAC-SHA256"
	UnsignedPayload          = "UNSIGNED-PAYLOAD"
	StreamingSigned          = "STREAMING-AWS4-HMAC-SHA256-PAYLOAD"
	StreamingSignedTrailer   = "STREAMING-AWS4-HMAC-SHA256-PAYLOAD-TRAILER"
	StreamingUnsignedTrailer = "STREAMING-UNSIGNED-PAYLOAD-TRAILER"
	StreamingECDSA           = "STREAMING-AWS4-ECDSA-P256-SHA256-PAYLOAD"
	StreamingECDSATrailer    = "STREAMING-AWS4-ECDSA-P256-SHA256-PAYLOAD-TRAILER"
	EmptySHA256              = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	TimeFormat               = "20060102T150405Z"
	DateFormat               = "20060102"
	scopeTerminator          = "aws4_request"
	maxPresignExpires        = 7 * 24 * 3600
	defaultService           = "s3"
)

// URIEncode encodes s as required by SigV4: every byte except the
// unreserved characters A-Z a-z 0-9 - _ . ~ is percent-encoded with
// uppercase hex. '/' is kept when encodeSlash is false.
func URIEncode(s string, encodeSlash bool) string {
	const hexd = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' || (c == '/' && !encodeSlash) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexd[c>>4])
		b.WriteByte(hexd[c&15])
	}
	return b.String()
}

// CanonicalQuery builds the canonical query string, skipping exclude.
func CanonicalQuery(q url.Values, exclude string) string {
	type kv struct{ k, v string }
	var pairs []kv
	for k, vs := range q {
		if k == exclude {
			continue
		}
		ek := URIEncode(k, true)
		for _, v := range vs {
			pairs = append(pairs, kv{ek, URIEncode(v, true)})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = p.k + "=" + p.v
	}
	return strings.Join(parts, "&")
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

// HexSHA256 returns the lowercase hex SHA-256 of b.
func HexSHA256(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// SigningKey derives the SigV4 signing key.
func SigningKey(secret, date, region, service string) []byte {
	k := hmacSHA256([]byte("AWS4"+secret), date)
	k = hmacSHA256(k, region)
	k = hmacSHA256(k, service)
	return hmacSHA256(k, scopeTerminator)
}

// Scope returns "<date>/<region>/<service>/aws4_request".
func Scope(t time.Time, region, service string) string {
	return t.UTC().Format(DateFormat) + "/" + region + "/" + service + "/" + scopeTerminator
}

// StringToSign builds the string to sign for a canonical request.
func StringToSign(t time.Time, scope, canonicalRequest string) string {
	return Algorithm + "\n" + t.UTC().Format(TimeFormat) + "\n" + scope + "\n" + HexSHA256([]byte(canonicalRequest))
}

// Sign returns the hex signature of stringToSign.
func Sign(key []byte, stringToSign string) string {
	return hex.EncodeToString(hmacSHA256(key, stringToSign))
}

func collapseSpaces(s string) string {
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "  ") {
		return s
	}
	return strings.Join(strings.Fields(s), " ")
}

// headerValues returns the values of a (lowercase) header as seen by the
// client, including the fields Go's http server promotes out of Header.
func headerValues(r *http.Request, name string) []string {
	switch name {
	case "host":
		return []string{r.Host}
	case "content-length":
		if v := r.Header.Values("Content-Length"); len(v) > 0 {
			return v
		}
		if r.ContentLength >= 0 && (r.ContentLength > 0 || r.Method == http.MethodPut || r.Method == http.MethodPost) {
			return []string{strconv.FormatInt(r.ContentLength, 10)}
		}
		return nil
	case "transfer-encoding":
		if len(r.TransferEncoding) > 0 {
			return []string{strings.Join(r.TransferEncoding, ",")}
		}
	}
	return r.Header.Values(name)
}

// CanonicalHeaders builds the canonical header block for signedHeaders
// (which must be lowercase and sorted).
func CanonicalHeaders(r *http.Request, signedHeaders []string) string {
	var b strings.Builder
	for _, h := range signedHeaders {
		vals := headerValues(r, h)
		for i := range vals {
			vals[i] = collapseSpaces(vals[i])
		}
		b.WriteString(h)
		b.WriteByte(':')
		b.WriteString(strings.Join(vals, ","))
		b.WriteByte('\n')
	}
	return b.String()
}

// CanonicalRequest assembles the canonical request.
func CanonicalRequest(method, canonicalURI, canonicalQuery, canonicalHeaders string, signedHeaders []string, payloadHash string) string {
	return method + "\n" + canonicalURI + "\n" + canonicalQuery + "\n" + canonicalHeaders + "\n" +
		strings.Join(signedHeaders, ";") + "\n" + payloadHash
}

// CanonicalURI returns the canonical URI for a decoded request path.
func CanonicalURI(path string) string {
	if path == "" {
		return "/"
	}
	return URIEncode(path, false)
}
