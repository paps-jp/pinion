// SPDX-License-Identifier: MIT OR Apache-2.0

package s3

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/auth"
	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/s3err"
	"github.com/paps-jp/pinion/internal/storage"
)

// POST Object: browser uploads with an HTML form (multipart/form-data) and
// a signed policy document (Signature Version 4, or Version 2 as many
// form builders still use).

// isPostObject reports a POST to a bucket with a multipart form.
func isPostObject(r *http.Request, bucket, key string) bool {
	if r.Method != http.MethodPost || bucket == "" || key != "" || r.URL.RawQuery != "" {
		return false
	}
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mt == "multipart/form-data"
}

var (
	errPolicy = func(format string, args ...any) error {
		return s3err.AccessDenied.WithMessage("Invalid according to Policy: "+format, args...)
	}
	errPolicyDoc = func(format string, args ...any) error {
		return s3err.InvalidPolicyDocument.WithMessage("Invalid Policy: "+format, args...)
	}
)

// postFields holds the form fields (lowercase names) before the file.
type postFields struct {
	vals  map[string]string
	order []string
}

func (f *postFields) get(name string) (string, bool) {
	v, ok := f.vals[strings.ToLower(name)]
	return v, ok
}

const maxPostFields = 1 << 20

func (s *Server) servePostObject(q *request) {
	q.api = "PostObject"
	if err := s.postObject(q); err != nil {
		q.writeError(err)
	}
}

func (s *Server) postObject(q *request) error {
	_, params, _ := mime.ParseMediaType(q.r.Header.Get("Content-Type"))
	mr := multipart.NewReader(q.r.Body, params["boundary"])
	fields := &postFields{vals: map[string]string{}}
	var file *multipart.Part
	total := 0
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return s3err.MalformedPOSTRequest.WithMessage("The body of your POST request is not well-formed multipart/form-data: %v", err)
		}
		name := strings.ToLower(p.FormName())
		if name == "file" {
			file = p
			break // fields after the file are ignored, as in S3
		}
		v, err := io.ReadAll(io.LimitReader(p, maxPostFields-int64(total)+1))
		if err != nil {
			return err
		}
		total += len(v)
		if total > maxPostFields {
			return s3err.MalformedPOSTRequest.WithMessage("The form fields are larger than 1 MiB.")
		}
		if _, dup := fields.vals[name]; !dup {
			fields.order = append(fields.order, name)
		}
		fields.vals[name] = string(v)
	}
	if file == nil {
		return s3err.InvalidArgument.WithMessage("POST requires exactly one file upload per request.")
	}
	key, ok := fields.get("key")
	if !ok || key == "" {
		return s3err.InvalidArgument.WithMessage("Bucket POST must contain a field named 'key'.")
	}
	key = strings.ReplaceAll(key, "${filename}", file.FileName())
	if err := validKey(key); err != nil {
		return err
	}
	if b, ok := fields.get("bucket"); ok && b != q.bucket {
		return s3err.AccessDenied.WithMessage("The bucket field does not match the bucket of the URL.")
	}

	// Authenticate the policy.
	var ident iam.Identity
	var res *auth.Result
	policy, hasPolicy := fields.get("policy")
	var cond *postPolicy
	switch {
	case hasPolicy:
		ak, token, err := s.verifyPostSignature(fields, policy)
		if err != nil {
			return err
		}
		if cond, err = parsePostPolicy(policy); err != nil {
			return err
		}
		res = &auth.Result{AccessKey: ak, SessionToken: token, Service: "s3"}
		if ident, err = s.identity(res); err != nil {
			return err
		}
	default:
		if _, ok := fields.get("x-amz-signature"); ok {
			return errPolicyDoc("a signed POST needs a policy")
		}
		if _, ok := fields.get("signature"); ok {
			return errPolicyDoc("a signed POST needs a policy")
		}
		res = &auth.Result{Anonymous: true}
		ident = iam.Anonymous
	}
	q.auth, q.ident, q.key = res, ident, key
	if cond != nil {
		if err := cond.check(fields, q.bucket, key); err != nil {
			return err
		}
	}
	if err := q.authorize("s3:PutObject", arnObject(q.bucket, key)); err != nil {
		return err
	}

	// Spool the file to learn its size (and enforce content-length-range).
	tmp, err := os.CreateTemp("", "pinion-post-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	limit := int64(storage.MaxPutSize)
	if cond != nil && cond.maxLen >= 0 {
		limit = cond.maxLen
	}
	n, err := io.Copy(tmp, io.LimitReader(file, limit+1))
	if err != nil {
		return err
	}
	if n > limit {
		return s3err.EntityTooLarge.WithMessage("Your proposed upload exceeds the maximum allowed size.")
	}
	if cond != nil && n < cond.minLen {
		return s3err.EntityTooSmall.WithMessage("Your proposed upload is smaller than the minimum allowed size.")
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}

	// Run it as a PUT so hooks, encryption, Object Lock, events and
	// replication apply exactly as for any other write.
	put := q.r.Clone(q.ctx())
	put.Method = http.MethodPut
	put.URL = &url.URL{Path: "/" + q.bucket + "/" + key}
	put.Header = http.Header{}
	ct := file.Header.Get("Content-Type")
	for _, name := range fields.order {
		v := fields.vals[name]
		switch {
		case name == "content-type":
			ct = v
		case strings.HasPrefix(name, "x-amz-meta-"), strings.HasPrefix(name, "x-amz-server-side-encryption"),
			name == "cache-control", name == "content-disposition", name == "content-encoding", name == "content-language",
			name == "expires", name == "x-amz-storage-class", name == "x-amz-object-lock-mode",
			name == "x-amz-object-lock-retain-until-date", name == "x-amz-object-lock-legal-hold", name == "x-amz-checksum-algorithm":
			put.Header.Set(name, v)
		case name == "tagging":
			tags, err := parsePostTagging(v)
			if err != nil {
				return err
			}
			put.Header.Set("X-Amz-Tagging", tags)
		}
	}
	if ct != "" {
		put.Header.Set("Content-Type", ct)
	}
	put.ContentLength = n
	body, err := auth.NewBodyChecker(put.Header, tmp, n, "", nil)
	if err != nil {
		return err
	}
	rec := httptest.NewRecorder()
	pq := &request{s: s, w: rec, r: put, id: q.id, bucket: q.bucket, key: key, ident: ident,
		auth: &auth.Result{AccessKey: res.AccessKey, Anonymous: res.Anonymous, Body: body, ContentLength: n}}
	if err := pq.putObject(); err != nil {
		return err
	}
	etag := rec.Header().Get("ETag")
	h := q.w.Header()
	for _, k := range []string{"ETag", "X-Amz-Version-Id", "X-Amz-Server-Side-Encryption", "X-Amz-Server-Side-Encryption-Aws-Kms-Key-Id"} {
		if v := rec.Header().Get(k); v != "" {
			h.Set(k, v)
		}
	}
	scheme := "http"
	if q.r.TLS != nil {
		scheme = "https"
	}
	location := scheme + "://" + q.r.Host + "/" + q.bucket + "/" + url.PathEscape(key)
	h.Set("Location", location)
	if redirect, ok := fields.get("success_action_redirect"); ok && redirect != "" {
		if u, err := url.Parse(redirect); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
			v := u.Query()
			v.Set("bucket", q.bucket)
			v.Set("key", key)
			v.Set("etag", etag)
			u.RawQuery = v.Encode()
			h.Set("Location", u.String())
			q.w.WriteHeader(http.StatusSeeOther)
			return nil
		}
	}
	switch status, _ := fields.get("success_action_status"); status {
	case "200":
		q.w.WriteHeader(http.StatusOK)
	case "201":
		return q.writeXML(http.StatusCreated, postResponse{Location: location, Bucket: q.bucket, Key: key, ETag: etag})
	default:
		q.w.WriteHeader(http.StatusNoContent)
	}
	return nil
}

type postResponse struct {
	XMLName  xml.Name `xml:"PostResponse"`
	Location string   `xml:"Location"`
	Bucket   string   `xml:"Bucket"`
	Key      string   `xml:"Key"`
	ETag     string   `xml:"ETag"`
}

// parsePostTagging turns a <Tagging> document into an x-amz-tagging value.
func parsePostTagging(doc string) (string, error) {
	var t tagging
	if err := xml.Unmarshal([]byte(doc), &t); err != nil {
		return "", s3err.MalformedXML.WithMessage("The tagging field is not a valid Tagging document.")
	}
	v := url.Values{}
	for _, tg := range t.Tags {
		v.Set(tg.Key, tg.Value)
	}
	return v.Encode(), nil
}

// verifyPostSignature checks the policy's signature and returns the
// access key (and session token).
func (s *Server) verifyPostSignature(f *postFields, policy string) (string, string, error) {
	token, _ := f.get("x-amz-security-token")
	if alg, ok := f.get("x-amz-algorithm"); ok {
		if alg != auth.Algorithm {
			return "", "", s3err.InvalidArgument.WithMessage("x-amz-algorithm must be %s.", auth.Algorithm)
		}
		credential, _ := f.get("x-amz-credential")
		sig, ok := f.get("x-amz-signature")
		if !ok || sig == "" {
			return "", "", s3err.InvalidArgument.WithMessage("Bucket POST must contain a field named 'x-amz-signature'.")
		}
		parts := strings.Split(credential, "/")
		if len(parts) != 5 || parts[3] != "s3" || parts[4] != "aws4_request" {
			return "", "", s3err.InvalidArgument.WithMessage("x-amz-credential must be ACCESS_KEY/DATE/REGION/s3/aws4_request.")
		}
		creds, ok := s.Auth.Creds.Lookup(parts[0])
		if !ok {
			return "", "", s3err.InvalidAccessKeyID
		}
		key := auth.SigningKey(creds.SecretKey, parts[1], parts[2], "s3")
		want := hex.EncodeToString(hmacSHA256(key, policy))
		if subtle.ConstantTimeCompare([]byte(want), []byte(strings.ToLower(sig))) != 1 {
			return "", "", s3err.SignatureDoesNotMatch
		}
		if err := checkPostSession(creds, token); err != nil {
			return "", "", err
		}
		return creds.AccessKey, token, nil
	}
	ak, _ := f.get("awsaccesskeyid")
	sig, ok := f.get("signature")
	if ak == "" || !ok || sig == "" {
		return "", "", s3err.InvalidArgument.WithMessage("Bucket POST must contain the fields AWSAccessKeyId and signature (or the x-amz-* fields of Signature Version 4).")
	}
	creds, found := s.Auth.Creds.Lookup(ak)
	if !found {
		return "", "", s3err.InvalidAccessKeyID
	}
	m := hmac.New(sha1.New, []byte(creds.SecretKey))
	m.Write([]byte(policy))
	want := base64.StdEncoding.EncodeToString(m.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(want), []byte(sig)) != 1 {
		return "", "", s3err.SignatureDoesNotMatch
	}
	if err := checkPostSession(creds, token); err != nil {
		return "", "", err
	}
	return creds.AccessKey, token, nil
}

func checkPostSession(c auth.Credentials, token string) error {
	if c.Session == nil {
		return nil
	}
	if token == "" {
		return s3err.InvalidToken.WithMessage("Temporary credentials need the x-amz-security-token field.")
	}
	return c.Session(token)
}

func hmacSHA256(key []byte, s string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(s))
	return m.Sum(nil)
}

// ---------------------------------------------------------------- policy

type postCondition struct {
	op    string // eq, starts-with
	field string // lowercase, without $
	value string
}

type postPolicy struct {
	expires        time.Time
	conds          []postCondition
	minLen, maxLen int64
}

func parsePostPolicy(b64 string) (*postPolicy, error) {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, errPolicyDoc("the policy is not base64")
	}
	var doc map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, errPolicyDoc("the policy is not a JSON object")
	}
	exp, ok := doc["expiration"]
	if !ok {
		return nil, errPolicyDoc("Policy missing expiration.")
	}
	var es string
	if err := json.Unmarshal(exp, &es); err != nil {
		return nil, errPolicyDoc("Invalid 'expiration' value")
	}
	p := &postPolicy{minLen: 0, maxLen: -1}
	for _, layout := range []string{"2006-01-02T15:04:05Z", "2006-01-02T15:04:05.000Z", time.RFC3339} {
		if t, err := time.Parse(layout, es); err == nil {
			p.expires = t
			break
		}
	}
	if p.expires.IsZero() {
		return nil, errPolicyDoc("Invalid 'expiration' value: %q", es)
	}
	if !time.Now().Before(p.expires) {
		return nil, errPolicy("Policy expired.")
	}
	rawConds, ok := doc["conditions"]
	if !ok {
		return nil, errPolicyDoc("Policy missing conditions.")
	}
	var conds []json.RawMessage
	if err := json.Unmarshal(rawConds, &conds); err != nil {
		return nil, errPolicyDoc("conditions must be a list")
	}
	for _, c := range conds {
		var obj map[string]string
		if json.Unmarshal(c, &obj) == nil {
			if len(obj) != 1 {
				return nil, errPolicyDoc("a condition object must have exactly one field")
			}
			for k, v := range obj {
				p.conds = append(p.conds, postCondition{op: "eq", field: strings.ToLower(strings.TrimPrefix(k, "$")), value: v})
			}
			continue
		}
		var arr []any
		d := json.NewDecoder(bytes.NewReader(c))
		d.UseNumber()
		if err := d.Decode(&arr); err != nil || len(arr) == 0 {
			return nil, errPolicyDoc("invalid condition %s", c)
		}
		op, _ := arr[0].(string)
		op = strings.ToLower(op)
		switch op {
		case "content-length-range":
			if len(arr) != 3 {
				return nil, errPolicyDoc("content-length-range needs a minimum and a maximum")
			}
			lo, err1 := strconv.ParseInt(fmt.Sprint(arr[1]), 10, 64)
			hi, err2 := strconv.ParseInt(fmt.Sprint(arr[2]), 10, 64)
			if err1 != nil || err2 != nil || lo < 0 || hi < lo {
				return nil, errPolicyDoc("invalid content-length-range %v", arr[1:])
			}
			p.minLen, p.maxLen = lo, hi
		case "eq", "starts-with":
			if len(arr) != 3 {
				return nil, errPolicyDoc("%s needs a field and a value", op)
			}
			field, _ := arr[1].(string)
			value, ok := arr[2].(string)
			if !strings.HasPrefix(field, "$") || !ok {
				return nil, errPolicyDoc("invalid condition %s", c)
			}
			p.conds = append(p.conds, postCondition{op: op, field: strings.ToLower(field[1:]), value: value})
		default:
			return nil, errPolicyDoc("unknown condition %q", op)
		}
	}
	return p, nil
}

// Fields that need no condition.
var postFreeFields = map[string]bool{
	"policy": true, "signature": true, "awsaccesskeyid": true, "x-amz-signature": true, "file": true,
	"x-amz-algorithm": true, "x-amz-credential": true, "x-amz-date": true, "x-amz-security-token": true,
}

func (p *postPolicy) check(f *postFields, bucket, key string) error {
	covered := map[string]bool{}
	bucketChecked := false
	for _, c := range p.conds {
		covered[c.field] = true
		var v string
		var present bool
		switch c.field {
		case "bucket":
			v, present, bucketChecked = bucket, true, true
		case "key":
			v, present = key, true
		default:
			v, present = f.get(c.field)
		}
		if !present && !(c.op == "starts-with" && c.value == "") {
			return errPolicy("Policy Condition failed: [%q, \"$%s\", %q]", c.op, c.field, c.value)
		}
		switch c.op {
		case "eq":
			if v != c.value {
				return errPolicy("Policy Condition failed: [\"eq\", \"$%s\", %q]", c.field, c.value)
			}
		case "starts-with":
			if !strings.HasPrefix(v, c.value) {
				return errPolicy("Policy Condition failed: [\"starts-with\", \"$%s\", %q]", c.field, c.value)
			}
		}
	}
	if !bucketChecked {
		return errPolicy("Policy Condition failed: the policy has no condition for the bucket.")
	}
	var extra []string
	for _, name := range f.order {
		if postFreeFields[name] || strings.HasPrefix(name, "x-ignore-") || covered[name] {
			continue
		}
		extra = append(extra, name)
	}
	if len(extra) > 0 {
		return errPolicy("Extra input fields: %s", strings.Join(extra, ", "))
	}
	return nil
}
