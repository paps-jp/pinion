// SPDX-License-Identifier: MIT OR Apache-2.0

package s3

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/ext"
	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/s3err"
	"github.com/paps-jp/pinion/internal/storage"
)

// op is a resolved S3 operation: the IAM action and resource to authorize,
// and the handler that performs it.
type op struct {
	action   string // empty: the handler authorizes itself (e.g. DeleteObjects)
	resource string
	run      func() error
}

func arnBucket(b string) string    { return "arn:aws:s3:::" + b }
func arnObject(b, k string) string { return "arn:aws:s3:::" + b + "/" + k }

// conditions returns the policy condition context of the request.
func (q *request) conditions() map[string][]string {
	c := map[string][]string{
		"aws:SecureTransport": {fmt.Sprint(q.r.TLS != nil)},
		"aws:CurrentTime":     {time.Now().UTC().Format(time.RFC3339)},
		"aws:username":        {q.ident.Username},
		"aws:userid":          {q.ident.Username},
	}
	if host, _, err := net.SplitHostPort(q.r.RemoteAddr); err == nil {
		c["aws:SourceIp"] = []string{host}
	}
	if ua := q.r.UserAgent(); ua != "" {
		c["aws:UserAgent"] = []string{ua}
	}
	if ref := q.r.Referer(); ref != "" {
		c["aws:Referer"] = []string{ref}
	}
	v := q.r.URL.Query()
	for _, k := range []string{"prefix", "delimiter", "max-keys"} {
		if _, ok := v[k]; ok {
			c["s3:"+k] = []string{v.Get(k)}
		}
	}
	if vid := v.Get("versionId"); vid != "" {
		c["s3:versionid"] = []string{vid}
	}
	// Request headers S3 exposes as condition keys.
	for _, h := range []string{"x-amz-server-side-encryption", "x-amz-server-side-encryption-aws-kms-key-id",
		"x-amz-server-side-encryption-customer-algorithm", "x-amz-copy-source", "x-amz-metadata-directive",
		"x-amz-acl", "x-amz-storage-class", "x-amz-object-lock-mode", "x-amz-object-lock-retain-until-date",
		"x-amz-object-lock-legal-hold", "x-amz-object-lock-remaining-retention-days"} {
		if val := q.r.Header.Get(h); val != "" {
			c["s3:"+h] = []string{val}
		}
	}
	if tg := q.r.Header.Get("X-Amz-Tagging"); tg != "" {
		if tags, err := url.ParseQuery(tg); err == nil {
			var keys []string
			for k, vs := range tags {
				c["s3:RequestObjectTag/"+k] = vs
				keys = append(keys, k)
			}
			c["s3:RequestObjectTagKeys"] = keys
		}
	}
	return c
}

// addExistingTags adds s3:ExistingObjectTag/<key> when a policy uses it
// (it costs a metadata read).
func (q *request) addExistingTags(c map[string][]string, bucket string, policies ...[]byte) {
	if q.key == "" {
		return
	}
	used := false
	for _, p := range policies {
		if bytes.Contains(p, []byte("ExistingObjectTag")) {
			used = true
		}
	}
	if !used {
		return
	}
	oi, err := q.s.Layer.StatObject(q.ctx(), bucket, q.key, q.r.URL.Query().Get("versionId"))
	if err != nil {
		return
	}
	for k, v := range oi.Tags {
		c["s3:ExistingObjectTag/"+k] = []string{v}
	}
}

// bucketPolicyCache avoids re-parsing a bucket policy on every request.
var bucketPolicyCache sync.Map // string(raw) -> *iam.Policy

func (q *request) bucketPolicy(bucket string) *iam.Policy {
	if bucket == "" {
		return nil
	}
	cfg, err := q.s.Layer.GetBucketConfig(q.ctx(), bucket)
	if err != nil || len(cfg.Policy) == 0 {
		return nil
	}
	key := string(cfg.Policy)
	if p, ok := bucketPolicyCache.Load(key); ok {
		return p.(*iam.Policy)
	}
	p, err := iam.Parse(cfg.Policy)
	if err != nil {
		return nil
	}
	bucketPolicyCache.Store(key, p)
	return p
}

// authorize decides whether the identity may perform action on resource.
// Identity policies and the bucket policy are combined like in AWS for a
// single account: an explicit Deny in either wins, otherwise an Allow in
// either grants access.
func (q *request) authorize(action, resource string) error {
	return q.authorizeIn(q.bucket, action, resource)
}

func (q *request) authorizeIn(bucket, action, resource string) error {
	if action == "" || q.ident.Root {
		return nil
	}
	req := iam.Request{Action: action, Resource: resource, Principal: q.ident.Username, Conditions: q.conditions()}
	if cfg, err := q.s.Layer.GetBucketConfig(q.ctx(), bucket); err == nil && bucket != "" {
		q.addExistingTags(req.Conditions, bucket, cfg.Policy)
	}
	idDec := iam.NoMatch
	if !q.auth.Anonymous && q.s.IAM != nil {
		idDec = q.s.IAM.Authorize(q.ident, req)
	}
	bpDec := iam.NoMatch
	if p := q.bucketPolicy(bucket); p != nil {
		bp := req
		bp.Principal = principalName(q)
		bp.Vars = map[string]string{"aws:username": q.ident.Username, "aws:userid": q.ident.Username}
		bpDec = iam.Evaluate(bp, p)
	}
	if idDec == iam.Deny || bpDec == iam.Deny {
		return q.denied(action, resource, true)
	}
	if idDec == iam.Allow || bpDec == iam.Allow {
		return nil
	}
	if bucket != "" && action != "s3:CreateBucket" {
		// Like S3, a bucket that does not exist is reported as such.
		if _, err := q.s.Layer.BucketInfo(q.ctx(), bucket); errors.Is(err, storage.ErrBucketNotFound) {
			return s3err.NoSuchBucket
		}
	}
	return q.denied(action, resource, false)
}

// principalName is matched against bucket policy principals: "*" matches
// everyone; named principals match the user name or an ARN ending in
// ":user/<name>".
func principalName(q *request) string {
	if q.auth.Anonymous {
		return "*"
	}
	return q.ident.Username
}

func (q *request) denied(action, resource string, explicit bool) error {
	e := s3err.AccessDenied
	switch {
	case q.auth.Anonymous:
		return e.WithHint("Anonymous requests are only allowed by a bucket policy with Principal \"*\"; sign the request with an access key.")
	case explicit:
		return e.WithHint(fmt.Sprintf("%s is explicitly denied %s on %s by a policy.", q.ident.Username, action, resource))
	}
	return e.WithHint(fmt.Sprintf("%s is not allowed to %s on %s; attach a policy that allows it (e.g. `pinion admin policy attach`).",
		q.ident.Username, action, resource))
}

// ---------------------------------------------------------------- operation table

var bucketGetActions = map[string]string{
	"policy": "s3:GetBucketPolicy", "policyStatus": "s3:GetBucketPolicyStatus", "cors": "s3:GetBucketCORS",
	"lifecycle": "s3:GetLifecycleConfiguration", "tagging": "s3:GetBucketTagging", "website": "s3:GetBucketWebsite",
	"encryption": "s3:GetEncryptionConfiguration", "object-lock": "s3:GetBucketObjectLockConfiguration",
	"replication": "s3:GetReplicationConfiguration", "notification": "s3:GetBucketNotification",
	"acl": "s3:GetBucketAcl", "versioning": "s3:GetBucketVersioning", "logging": "s3:GetBucketLogging",
}

var bucketPutActions = map[string]string{
	"policy": "s3:PutBucketPolicy", "cors": "s3:PutBucketCORS", "lifecycle": "s3:PutLifecycleConfiguration",
	"tagging": "s3:PutBucketTagging", "notification": "s3:PutBucketNotification", "versioning": "s3:PutBucketVersioning",
	"encryption": "s3:PutEncryptionConfiguration", "replication": "s3:PutReplicationConfiguration",
	"object-lock": "s3:PutBucketObjectLockConfiguration", "website": "s3:PutBucketWebsite", "acl": "s3:PutBucketAcl",
}

var bucketDeleteActions = map[string]string{
	"policy": "s3:DeleteBucketPolicy", "cors": "s3:PutBucketCORS", "lifecycle": "s3:PutLifecycleConfiguration",
	"tagging": "s3:PutBucketTagging", "website": "s3:DeleteBucketWebsite", "encryption": "s3:PutEncryptionConfiguration",
	"replication": "s3:PutReplicationConfiguration",
}

func (q *request) resolve() (op, error) {
	r := q.r
	if q.bucket == "" {
		if r.Method == http.MethodGet {
			return op{"s3:ListAllMyBuckets", "arn:aws:s3:::*", q.listBuckets}, nil
		}
		return op{}, s3err.MethodNotAllowed
	}
	if err := validBucketName(q.bucket); err != nil && !(r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodDelete) {
		return op{}, err
	}
	if q.key == "" {
		return q.resolveBucket()
	}
	if err := validKey(q.key); err != nil {
		return op{}, err
	}
	return q.resolveObject()
}

func (q *request) resolveBucket() (op, error) {
	r, b := q.r, arnBucket(q.bucket)
	sub := q.subresource()
	switch r.Method {
	case http.MethodGet:
		switch {
		case has(r, "location"):
			return op{"s3:GetBucketLocation", b, q.getBucketLocation}, nil
		case has(r, "uploads"):
			return op{"s3:ListBucketMultipartUploads", b, q.listMultipartUploads}, nil
		case has(r, "versions"):
			return op{"s3:ListBucketVersions", b, q.listObjectVersions}, nil
		case sub == "versioning":
			return op{bucketGetActions[sub], b, q.getBucketVersioning}, nil
		case sub == "acl":
			return op{bucketGetActions[sub], b, q.getACL}, nil
		case sub == "policy":
			return op{bucketGetActions[sub], b, q.getBucketPolicy}, nil
		case sub == "policyStatus":
			return op{bucketGetActions[sub], b, q.getBucketPolicyStatus}, nil
		case sub == "lifecycle":
			return op{bucketGetActions[sub], b, q.getBucketLifecycle}, nil
		case sub == "cors":
			return op{bucketGetActions[sub], b, q.getBucketCORS}, nil
		case sub == "notification":
			return op{bucketGetActions[sub], b, q.getBucketNotification}, nil
		case sub == "object-lock":
			return op{bucketGetActions[sub], b, q.getObjectLockConfiguration}, nil
		case sub == "encryption":
			return op{bucketGetActions[sub], b, q.getBucketEncryption}, nil
		case sub == "replication":
			return op{"s3:GetReplicationConfiguration", b, q.getBucketReplication}, nil
		case sub == "tagging":
			return op{bucketGetActions[sub], b, q.getBucketTagging}, nil
		case sub != "":
			action := bucketGetActions[sub]
			if action == "" {
				action = "s3:GetBucket" + sub
			}
			return op{action, b, func() error { return q.getUnconfigured(sub) }}, nil
		case r.URL.Query().Get("list-type") == "2":
			return op{"s3:ListBucket", b, q.listObjectsV2}, nil
		}
		return op{"s3:ListBucket", b, q.listObjectsV1}, nil
	case http.MethodHead:
		return op{"s3:ListBucket", b, q.headBucket}, nil
	case http.MethodPut:
		switch sub {
		case "":
			return op{"s3:CreateBucket", b, q.createBucket}, nil
		case "versioning":
			return op{bucketPutActions[sub], b, q.putBucketVersioning}, nil
		case "policy":
			return op{bucketPutActions[sub], b, q.putBucketPolicy}, nil
		case "lifecycle":
			return op{bucketPutActions[sub], b, q.putBucketLifecycle}, nil
		case "cors":
			return op{bucketPutActions[sub], b, q.putBucketCORS}, nil
		case "notification":
			return op{bucketPutActions[sub], b, q.putBucketNotification}, nil
		case "object-lock":
			return op{bucketPutActions[sub], b, q.putObjectLockConfiguration}, nil
		case "encryption":
			return op{bucketPutActions[sub], b, q.putBucketEncryption}, nil
		case "replication":
			return op{"s3:PutReplicationConfiguration", b, q.putBucketReplication}, nil
		case "tagging":
			return op{bucketPutActions[sub], b, q.putBucketTagging}, nil
		}
		return op{}, s3err.NotImplemented.WithMessage("PutBucket %s is not implemented yet.", sub)
	case http.MethodDelete:
		switch sub {
		case "":
			return op{"s3:DeleteBucket", b, q.deleteBucket}, nil
		case "policy":
			return op{bucketDeleteActions[sub], b, q.deleteBucketPolicy}, nil
		case "lifecycle":
			return op{bucketDeleteActions[sub], b, q.deleteBucketLifecycle}, nil
		case "cors":
			return op{bucketDeleteActions[sub], b, q.deleteBucketCORS}, nil
		case "encryption":
			return op{"s3:PutEncryptionConfiguration", b, q.deleteBucketEncryption}, nil
		case "replication":
			return op{"s3:PutReplicationConfiguration", b, q.deleteBucketReplication}, nil
		case "tagging":
			return op{bucketDeleteActions[sub], b, q.deleteBucketTagging}, nil
		}
		if action, ok := bucketDeleteActions[sub]; ok {
			return op{action, b, func() error {
				if _, err := q.s.Layer.BucketInfo(q.ctx(), q.bucket); err != nil {
					return err
				}
				q.w.WriteHeader(http.StatusNoContent)
				return nil
			}}, nil
		}
		return op{}, s3err.NotImplemented
	case http.MethodPost:
		if has(r, "delete") {
			return op{"", b, q.deleteObjects}, nil // authorized per key
		}
		return op{}, s3err.NotImplemented
	}
	return op{}, s3err.MethodNotAllowed
}

func (q *request) resolveObject() (op, error) {
	r, o := q.r, arnObject(q.bucket, q.key)
	versioned := q.versionID() != ""
	pick := func(plain, version string) string {
		if versioned {
			return version
		}
		return plain
	}
	switch r.Method {
	case http.MethodGet:
		switch {
		case has(r, "uploadId"):
			return op{"s3:ListMultipartUploadParts", o, q.listParts}, nil
		case has(r, "acl"):
			return op{pick("s3:GetObjectAcl", "s3:GetObjectVersionAcl"), o, q.getACL}, nil
		case has(r, "tagging"):
			return op{pick("s3:GetObjectTagging", "s3:GetObjectVersionTagging"), o, q.getObjectTagging}, nil
		case has(r, "retention"):
			return op{"s3:GetObjectRetention", o, q.getObjectRetention}, nil
		case has(r, "legal-hold"):
			return op{"s3:GetObjectLegalHold", o, q.getObjectLegalHold}, nil
		case has(r, "attributes"), has(r, "torrent"):
			return op{}, s3err.NotImplemented
		}
		return op{pick("s3:GetObject", "s3:GetObjectVersion"), o, func() error { return q.getObject(false) }}, nil
	case http.MethodHead:
		return op{pick("s3:GetObject", "s3:GetObjectVersion"), o, func() error { return q.getObject(true) }}, nil
	case http.MethodPut:
		switch {
		case has(r, "uploadId") && has(r, "partNumber"):
			if r.Header.Get("X-Amz-Copy-Source") != "" {
				return op{"s3:PutObject", o, q.uploadPartCopy}, nil
			}
			return op{"s3:PutObject", o, q.uploadPart}, nil
		case has(r, "tagging"):
			return op{pick("s3:PutObjectTagging", "s3:PutObjectVersionTagging"), o, q.putObjectTagging}, nil
		case has(r, "retention"):
			return op{"s3:PutObjectRetention", o, q.putObjectRetention}, nil
		case has(r, "legal-hold"):
			return op{"s3:PutObjectLegalHold", o, q.putObjectLegalHold}, nil
		case has(r, "acl"):
			return op{}, s3err.NotImplemented
		case r.Header.Get("X-Amz-Copy-Source") != "":
			return op{"s3:PutObject", o, q.copyObject}, nil
		}
		return op{"s3:PutObject", o, q.putObject}, nil
	case http.MethodPost:
		switch {
		case has(r, "uploads"):
			return op{"s3:PutObject", o, q.createMultipartUpload}, nil
		case has(r, "uploadId"):
			return op{"s3:PutObject", o, q.completeMultipartUpload}, nil
		}
		return op{}, s3err.NotImplemented
	case http.MethodDelete:
		switch {
		case has(r, "uploadId"):
			return op{"s3:AbortMultipartUpload", o, q.abortMultipartUpload}, nil
		case has(r, "tagging"):
			return op{pick("s3:DeleteObjectTagging", "s3:DeleteObjectVersionTagging"), o, q.deleteObjectTagging}, nil
		}
		return op{pick("s3:DeleteObject", "s3:DeleteObjectVersion"), o, q.deleteObject}, nil
	}
	return op{}, s3err.MethodNotAllowed
}

// authorizeCopySource checks read access to the source of a copy.
func (q *request) authorizeCopySource(bucket, key, versionID string) error {
	action := "s3:GetObject"
	if versionID != "" {
		action = "s3:GetObjectVersion"
	}
	return q.authorizeIn(bucket, action, arnObject(bucket, key))
}

// getUnconfigured answers GET on bucket subresources that have no stored
// configuration yet.
func (q *request) getUnconfigured(sub string) error {
	if _, err := q.s.Layer.BucketInfo(q.ctx(), q.bucket); err != nil {
		return err
	}
	if e, ok := bucketGetNotFound[sub]; ok {
		return e
	}
	if sub == "notification" {
		return q.writeRaw(http.StatusOK, `<NotificationConfiguration xmlns="`+xmlns+`"></NotificationConfiguration>`)
	}
	return s3err.NotImplemented
}

// isAdminPath reports whether the request targets the admin API.
func isAdminPath(p string) bool { return strings.HasPrefix(p, "/pinion/admin/") }

// runHooks asks the write hooks whether the write may proceed.
func (q *request) runHooks(operation, key string, size int64, opts storage.PutOptions) error {
	if len(q.s.Hooks) == 0 {
		return nil
	}
	ip, _, _ := net.SplitHostPort(q.r.RemoteAddr)
	req := ext.WriteRequest{Operation: operation, Bucket: q.bucket, Key: key, Size: size, ContentType: opts.ContentType,
		Metadata: opts.UserMeta, Tags: opts.Tags, Principal: q.ident.Username, SourceIP: ip}
	for _, h := range q.s.Hooks {
		if !h.Applies(q.bucket, key) {
			continue
		}
		d, err := h.BeforeWrite(q.ctx(), req)
		if err != nil {
			q.s.Log.Warn("write hook failed", "hook", h.Name(), "bucket", q.bucket, "key", key, "err", err)
			if h.FailOpen() {
				continue
			}
			return s3err.AccessDenied.WithMessage("The write was rejected because the policy hook %s is unavailable.", h.Name()).
				WithHint("The hook is configured fail-closed; check its endpoint or set PINION_HOOK_FAIL=open.")
		}
		if !d.Allow {
			reason := d.Reason
			if reason == "" {
				reason = "no reason given"
			}
			return s3err.AccessDenied.WithMessage("The write was rejected by the policy hook %s: %s", h.Name(), reason).WithHint(reason)
		}
	}
	return nil
}
