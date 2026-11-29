// SPDX-License-Identifier: MIT OR Apache-2.0

package auth

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/s3err"
)

// Credentials is an access key pair.
type Credentials struct {
	AccessKey string
	SecretKey string
	// Session validates the security token of temporary (STS) credentials;
	// nil for long-term credentials.
	Session func(token string) error
}

// CredentialProvider resolves access keys. It is an extension point: P0
// ships a static root provider; IAM users and STS are planned for P1.
type CredentialProvider interface {
	Lookup(accessKey string) (Credentials, bool)
}

// StaticProvider maps access keys to secret keys.
type StaticProvider map[string]string

// Lookup implements CredentialProvider.
func (p StaticProvider) Lookup(ak string) (Credentials, bool) {
	sk, ok := p[ak]
	return Credentials{AccessKey: ak, SecretKey: sk}, ok
}

// Verifier authenticates incoming S3 requests.
type Verifier struct {
	Creds   CredentialProvider
	Now     func() time.Time
	MaxSkew time.Duration
}

// Result describes an authenticated request.
type Result struct {
	AccessKey string
	// Body is the decoded and verified request body. Reading it to EOF
	// returns an *s3err.Error if any integrity check fails.
	Body *BodyChecker
	// ContentLength is the decoded body length, or -1 if unknown.
	ContentLength int64
	// Chunked reports aws-chunked transfer encoding.
	Chunked bool
	// Anonymous reports an unsigned request; authorization decides whether
	// it is allowed (bucket policies with Principal "*").
	Anonymous bool
	// Service is the credential scope service ("s3" or "sts").
	Service string
	// SessionToken is the security token of temporary credentials.
	SessionToken string
}

func (v *Verifier) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}

func (v *Verifier) skew() time.Duration {
	if v.MaxSkew > 0 {
		return v.MaxSkew
	}
	return 15 * time.Minute
}

type parsedAuth struct {
	accessKey, date, region, service string
	signedHeaders                    []string
	signature                        string
}

func parseCredential(cred string, malformed *s3err.Error) (parsedAuth, error) {
	parts := strings.Split(cred, "/")
	if len(parts) != 5 || parts[4] != scopeTerminator {
		return parsedAuth{}, malformed.WithMessage("The credential %q is malformed; expected \"<YOUR-AKID>/YYYYMMDD/REGION/SERVICE/aws4_request\".", cred)
	}
	if parts[3] != defaultService && parts[3] != "sts" {
		return parsedAuth{}, malformed.WithMessage("The service %q in the credential scope is not valid; expected \"s3\".", parts[3])
	}
	return parsedAuth{accessKey: parts[0], date: parts[1], region: parts[2], service: parts[3]}, nil
}

func parseSignedHeaders(s string) []string {
	hs := strings.Split(strings.ToLower(s), ";")
	sort.Strings(hs)
	return hs
}

func parseAuthHeader(h string) (parsedAuth, error) {
	rest := strings.TrimSpace(strings.TrimPrefix(h, Algorithm))
	var pa parsedAuth
	var cred, signed, sig string
	for _, f := range strings.Split(rest, ",") {
		f = strings.TrimSpace(f)
		k, val, ok := strings.Cut(f, "=")
		if !ok {
			return pa, s3err.AuthorizationHeaderMalformed
		}
		switch k {
		case "Credential":
			cred = val
		case "SignedHeaders":
			signed = val
		case "Signature":
			sig = val
		}
	}
	if cred == "" || signed == "" || sig == "" {
		return pa, s3err.AuthorizationHeaderMalformed.WithMessage("The authorization header must contain Credential, SignedHeaders and Signature.")
	}
	pa, err := parseCredential(cred, s3err.AuthorizationHeaderMalformed)
	if err != nil {
		return pa, err
	}
	pa.signedHeaders = parseSignedHeaders(signed)
	pa.signature = sig
	return pa, nil
}

// Verify authenticates r. Anonymous requests are rejected in P0.
func (v *Verifier) Verify(r *http.Request) (*Result, error) {
	authz := r.Header.Get("Authorization")
	q := r.URL.Query()
	switch {
	case strings.HasPrefix(authz, Algorithm):
		return v.verifyHeader(r, authz)
	case authz != "":
		return nil, s3err.SignatureVersionNotSupported
	case q.Get("X-Amz-Algorithm") == Algorithm:
		return v.verifyPresigned(r)
	case q.Get("X-Amz-Algorithm") != "" || q.Get("AWSAccessKeyId") != "":
		return nil, s3err.SignatureVersionNotSupported
	}
	bc, err := NewBodyChecker(r.Header, r.Body, r.ContentLength, "", nil)
	if err != nil {
		return nil, err
	}
	return &Result{Anonymous: true, Body: bc, ContentLength: r.ContentLength}, nil
}

func (v *Verifier) checkTime(t time.Time) error {
	d := v.now().Sub(t)
	if d < 0 {
		d = -d
	}
	if d > v.skew() {
		return s3err.RequestTimeTooSkewed.WithMessage(
			"The difference between the request time (%s) and the server's time (%s) is too large.",
			t.UTC().Format(TimeFormat), v.now().UTC().Format(TimeFormat))
	}
	return nil
}

func (v *Verifier) verifyHeader(r *http.Request, authz string) (*Result, error) {
	pa, err := parseAuthHeader(authz)
	if err != nil {
		return nil, err
	}
	var t time.Time
	if d := r.Header.Get("X-Amz-Date"); d != "" {
		t, err = time.Parse(TimeFormat, d)
	} else if d := r.Header.Get("Date"); d != "" {
		t, err = http.ParseTime(d)
	} else {
		return nil, s3err.AccessDenied.WithMessage("AWS authentication requires a valid Date or x-amz-date header.")
	}
	if err != nil {
		return nil, s3err.AccessDenied.WithMessage("AWS authentication requires a valid Date or x-amz-date header.")
	}
	if t.UTC().Format(DateFormat) != pa.date {
		return nil, s3err.AuthorizationHeaderMalformed.WithMessage("The credential scope date %s does not match the request date.", pa.date)
	}
	if err := v.checkTime(t); err != nil {
		return nil, err
	}
	payload := r.Header.Get("X-Amz-Content-Sha256")
	if payload == "" && pa.service == "sts" {
		// STS clients sign the form body without x-amz-content-sha256.
		b, err := io.ReadAll(io.LimitReader(r.Body, maxSTSBody+1))
		if err != nil || len(b) > maxSTSBody {
			return nil, s3err.InvalidRequest.WithMessage("The STS request body is too large or unreadable.")
		}
		sum := sha256.Sum256(b)
		payload = hex.EncodeToString(sum[:])
		r.Body = io.NopCloser(bytes.NewReader(b))
	}
	if payload == "" {
		return nil, s3err.MissingSecurityHeader
	}
	creds, ok := v.Creds.Lookup(pa.accessKey)
	if !ok {
		return nil, s3err.InvalidAccessKeyID
	}
	if !containsStr(pa.signedHeaders, "host") {
		return nil, s3err.AuthorizationHeaderMalformed.WithMessage("The host header must be signed.")
	}
	canon := CanonicalRequest(r.Method, CanonicalURI(r.URL.Path), CanonicalQuery(r.URL.Query(), ""),
		CanonicalHeaders(r, pa.signedHeaders), pa.signedHeaders, payload)
	scope := pa.date + "/" + pa.region + "/" + pa.service + "/" + scopeTerminator
	key := cachedSigningKey(creds.SecretKey, pa.date, pa.region, pa.service)
	want := Sign(key, StringToSign(t, scope, canon))
	if !hmac.Equal([]byte(want), []byte(pa.signature)) {
		return nil, s3err.SignatureDoesNotMatch
	}
	token := r.Header.Get("X-Amz-Security-Token")
	if err := checkSession(creds, token); err != nil {
		return nil, err
	}
	res := &Result{AccessKey: creds.AccessKey, ContentLength: r.ContentLength, Service: pa.service, SessionToken: token}
	var body io.Reader = r.Body
	var trailers func() map[string]string
	wantSHA := ""
	switch payload {
	case UnsignedPayload:
	case StreamingSigned, StreamingSignedTrailer, StreamingUnsignedTrailer:
		cr := &chunkedReader{
			br:      bufio.NewReaderSize(r.Body, 64<<10),
			signed:  payload != StreamingUnsignedTrailer,
			trailer: payload != StreamingSigned,
			key:     key, scope: scope, t: t, prevSig: pa.signature,
		}
		body, trailers = cr, cr.Trailers
		res.Chunked = true
		res.ContentLength = -1
		if d := r.Header.Get("X-Amz-Decoded-Content-Length"); d != "" {
			n, err := strconv.ParseInt(d, 10, 64)
			if err != nil || n < 0 {
				return nil, s3err.InvalidArgument.WithMessage("x-amz-decoded-content-length is not valid.")
			}
			res.ContentLength = n
		}
	case StreamingECDSA, StreamingECDSATrailer:
		return nil, s3err.SignatureVersionNotSupported
	default:
		if len(payload) != 64 || !isHex(payload) {
			return nil, s3err.InvalidArgument.WithMessage(
				"x-amz-content-sha256 must be UNSIGNED-PAYLOAD, STREAMING-UNSIGNED-PAYLOAD-TRAILER, STREAMING-AWS4-HMAC-SHA256-PAYLOAD, STREAMING-AWS4-HMAC-SHA256-PAYLOAD-TRAILER or a valid sha256 value.")
		}
		wantSHA = strings.ToLower(payload)
	}
	bc, err := NewBodyChecker(r.Header, body, res.ContentLength, wantSHA, trailers)
	if err != nil {
		return nil, err
	}
	res.Body = bc
	return res, nil
}

func (v *Verifier) verifyPresigned(r *http.Request) (*Result, error) {
	q := r.URL.Query()
	pa, err := parseCredential(q.Get("X-Amz-Credential"), s3err.AuthorizationQueryParametersError)
	if err != nil {
		return nil, err
	}
	t, err := time.Parse(TimeFormat, q.Get("X-Amz-Date"))
	if err != nil {
		return nil, s3err.AuthorizationQueryParametersError.WithMessage("X-Amz-Date must be in the ISO8601 Long Format \"yyyyMMdd'T'HHmmss'Z'\".")
	}
	if t.UTC().Format(DateFormat) != pa.date {
		return nil, s3err.AuthorizationQueryParametersError.WithMessage("The credential scope date does not match X-Amz-Date.")
	}
	exp, err := strconv.Atoi(q.Get("X-Amz-Expires"))
	if err != nil || exp < 1 || exp > maxPresignExpires {
		return nil, s3err.AuthorizationQueryParametersError.WithMessage("X-Amz-Expires must be between 1 and 604800 seconds.")
	}
	now := v.now()
	if now.After(t.Add(time.Duration(exp) * time.Second)) {
		return nil, s3err.ExpiredPresignedRequest
	}
	if t.After(now.Add(v.skew())) {
		return nil, s3err.AccessDenied.WithMessage("Request is not valid yet.").WithHint("The presigned URL was created with a clock that is ahead of the server; enable NTP time sync.")
	}
	creds, ok := v.Creds.Lookup(pa.accessKey)
	if !ok {
		return nil, s3err.InvalidAccessKeyID
	}
	signed := parseSignedHeaders(q.Get("X-Amz-SignedHeaders"))
	if !containsStr(signed, "host") {
		return nil, s3err.AuthorizationQueryParametersError.WithMessage("The host header must be signed.")
	}
	payload := q.Get("X-Amz-Content-Sha256")
	if payload == "" {
		payload = UnsignedPayload
	}
	canon := CanonicalRequest(r.Method, CanonicalURI(r.URL.Path), CanonicalQuery(q, "X-Amz-Signature"),
		CanonicalHeaders(r, signed), signed, payload)
	scope := pa.date + "/" + pa.region + "/" + pa.service + "/" + scopeTerminator
	key := cachedSigningKey(creds.SecretKey, pa.date, pa.region, pa.service)
	want := Sign(key, StringToSign(t, scope, canon))
	if !hmac.Equal([]byte(want), []byte(q.Get("X-Amz-Signature"))) {
		return nil, s3err.SignatureDoesNotMatch
	}
	wantSHA := ""
	if payload != UnsignedPayload && len(payload) == 64 && isHex(payload) {
		wantSHA = strings.ToLower(payload)
	}
	bc, err := NewBodyChecker(r.Header, r.Body, r.ContentLength, wantSHA, nil)
	if err != nil {
		return nil, err
	}
	token := q.Get("X-Amz-Security-Token")
	if err := checkSession(creds, token); err != nil {
		return nil, err
	}
	return &Result{AccessKey: creds.AccessKey, Body: bc, ContentLength: r.ContentLength, Service: pa.service, SessionToken: token}, nil
}

const maxSTSBody = 64 << 10

// checkSession validates the security token of temporary credentials.
func checkSession(c Credentials, token string) error {
	if c.Session == nil {
		return nil // long-term credentials: a stray token is ignored
	}
	if token == "" {
		return s3err.InvalidToken.WithMessage("Temporary credentials need the x-amz-security-token header.")
	}
	return c.Session(token)
}

func containsStr(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}
