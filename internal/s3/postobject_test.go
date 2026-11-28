// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/paps-jp/pinion/internal/auth"
)

func postForm(t *testing.T, url string, fields [][2]string, filename, content string) *http.Response {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, f := range fields {
		w.WriteField(f[0], f[1])
	}
	fw, _ := w.CreateFormFile("file", filename)
	fw.Write([]byte(content))
	w.Close()
	req, _ := http.NewRequest(http.MethodPost, url, &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	cl := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func policyB64(t *testing.T, expires time.Time, conds ...any) string {
	b, err := json.Marshal(map[string]any{"expiration": expires.UTC().Format("2006-01-02T15:04:05Z"), "conditions": conds})
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func TestPostObject(t *testing.T) {
	ts := startServer(t)
	ctx := context.Background()
	c := awsClient(t, ts.URL)
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("forms")})
	url := ts.URL + "/forms"
	exp := time.Now().Add(time.Hour)

	// Signature Version 4, as boto3's generate_presigned_post builds it.
	now := time.Now().UTC()
	date := now.Format("20060102")
	cred := testAK + "/" + date + "/us-east-1/s3/aws4_request"
	amzDate := now.Format("20060102T150405Z")
	pol := policyB64(t, exp, map[string]string{"bucket": "forms"}, []any{"starts-with", "$key", "uploads/"},
		map[string]string{"x-amz-algorithm": "AWS4-HMAC-SHA256"}, map[string]string{"x-amz-credential": cred},
		map[string]string{"x-amz-date": amzDate}, []any{"content-length-range", 1, 100}, []any{"starts-with", "$Content-Type", "text/"},
		[]any{"starts-with", "$x-amz-meta-owner", ""})
	m := hmac.New(sha256.New, auth.SigningKey(testSK, date, "us-east-1", "s3"))
	m.Write([]byte(pol))
	v4 := [][2]string{{"key", "uploads/${filename}"}, {"policy", pol}, {"x-amz-algorithm", "AWS4-HMAC-SHA256"}, {"x-amz-credential", cred},
		{"x-amz-date", amzDate}, {"x-amz-signature", hex.EncodeToString(m.Sum(nil))}, {"Content-Type", "text/plain"}, {"x-amz-meta-owner", "alice"}}
	resp := postForm(t, url, v4, "hello.txt", "hello form")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent || resp.Header.Get("ETag") == "" {
		t.Fatalf("V4 post: %d", resp.StatusCode)
	}
	out, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("forms"), Key: aws.String("uploads/hello.txt")})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(out.Body)
	if string(b) != "hello form" || aws.ToString(out.ContentType) != "text/plain" || out.Metadata["owner"] != "alice" {
		t.Fatalf("stored object: %q %v %v", b, aws.ToString(out.ContentType), out.Metadata)
	}
	// Too large for content-length-range.
	resp = postForm(t, url, v4, "big.txt", strings.Repeat("x", 101))
	if resp.StatusCode != 400 || !strings.Contains(readAll(resp), "EntityTooLarge") {
		t.Fatalf("too large: %d", resp.StatusCode)
	}

	// Signature Version 2 with success_action_status=201 and a redirect.
	v2 := func(conds ...any) (string, string) {
		p := policyB64(t, exp, conds...)
		m := hmac.New(sha1.New, []byte(testSK))
		m.Write([]byte(p))
		return p, base64.StdEncoding.EncodeToString(m.Sum(nil))
	}
	p, sig := v2(map[string]string{"bucket": "forms"}, []any{"eq", "$key", "v2.txt"}, map[string]string{"success_action_status": "201"})
	resp = postForm(t, url, [][2]string{{"key", "v2.txt"}, {"AWSAccessKeyId", testAK}, {"policy", p}, {"signature", sig}, {"success_action_status", "201"}}, "x", "v2 body")
	if body := readAll(resp); resp.StatusCode != 201 || !strings.Contains(body, "<Key>v2.txt</Key>") {
		t.Fatalf("201: %d %s", resp.StatusCode, body)
	}
	p, sig = v2(map[string]string{"bucket": "forms"}, []any{"eq", "$key", "r.txt"}, []any{"eq", "$success_action_redirect", "https://app.example/done"})
	resp = postForm(t, url, [][2]string{{"key", "r.txt"}, {"AWSAccessKeyId", testAK}, {"policy", p}, {"signature", sig}, {"success_action_redirect", "https://app.example/done"}}, "x", "r")
	resp.Body.Close()
	if loc := resp.Header.Get("Location"); resp.StatusCode != 303 || !strings.HasPrefix(loc, "https://app.example/done?") || !strings.Contains(loc, "key=r.txt") {
		t.Fatalf("redirect: %d %s", resp.StatusCode, loc)
	}

	// Refusals.
	for name, tc := range map[string]struct {
		fields func() [][2]string
		status int
		code   string
	}{
		"extra field": {func() [][2]string {
			p, sig := v2(map[string]string{"bucket": "forms"}, []any{"starts-with", "$key", ""})
			return [][2]string{{"key", "a"}, {"AWSAccessKeyId", testAK}, {"policy", p}, {"signature", sig}, {"acl", "public-read"}}
		}, 403, "AccessDenied"},
		"ignored x-ignore field": {func() [][2]string {
			p, sig := v2(map[string]string{"bucket": "forms"}, []any{"starts-with", "$key", ""})
			return [][2]string{{"key", "a"}, {"AWSAccessKeyId", testAK}, {"policy", p}, {"signature", sig}, {"x-ignore-me", "1"}}
		}, 204, ""},
		"no bucket condition": {func() [][2]string {
			p, sig := v2([]any{"starts-with", "$key", ""})
			return [][2]string{{"key", "a"}, {"AWSAccessKeyId", testAK}, {"policy", p}, {"signature", sig}}
		}, 403, "AccessDenied"},
		"bad signature": {func() [][2]string {
			p, _ := v2(map[string]string{"bucket": "forms"}, []any{"starts-with", "$key", ""})
			return [][2]string{{"key", "a"}, {"AWSAccessKeyId", testAK}, {"policy", p}, {"signature", "AAAA"}}
		}, 403, "SignatureDoesNotMatch"},
		"expired": {func() [][2]string {
			b, _ := json.Marshal(map[string]any{"expiration": time.Now().Add(-time.Minute).UTC().Format("2006-01-02T15:04:05Z"), "conditions": []any{map[string]string{"bucket": "forms"}}})
			p := base64.StdEncoding.EncodeToString(b)
			m := hmac.New(sha1.New, []byte(testSK))
			m.Write([]byte(p))
			return [][2]string{{"key", "a"}, {"AWSAccessKeyId", testAK}, {"policy", p}, {"signature", base64.StdEncoding.EncodeToString(m.Sum(nil))}}
		}, 403, "AccessDenied"},
		"no key": {func() [][2]string {
			p, sig := v2(map[string]string{"bucket": "forms"})
			return [][2]string{{"AWSAccessKeyId", testAK}, {"policy", p}, {"signature", sig}}
		}, 400, "InvalidArgument"},
		"anonymous without policy": {func() [][2]string { return [][2]string{{"key", "anon.txt"}} }, 403, "AccessDenied"},
	} {
		resp := postForm(t, url, tc.fields(), "f", "data")
		body := readAll(resp)
		if resp.StatusCode != tc.status || (tc.code != "" && !strings.Contains(body, tc.code)) {
			t.Errorf("%s: %d %s", name, resp.StatusCode, body)
		}
	}
}

func readAll(r *http.Response) string {
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return string(b)
}

func TestBucketTagging(t *testing.T) {
	ts := startServer(t)
	ctx := context.Background()
	c := awsClient(t, ts.URL)
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("tagged")})
	if _, err := c.GetBucketTagging(ctx, &s3.GetBucketTaggingInput{Bucket: aws.String("tagged")}); apiCode(err) != "NoSuchTagSet" {
		t.Fatalf("empty: %v", err)
	}
	_, err := c.PutBucketTagging(ctx, &s3.PutBucketTaggingInput{Bucket: aws.String("tagged"), Tagging: &types.Tagging{TagSet: []types.Tag{
		{Key: aws.String("team"), Value: aws.String("infra")}, {Key: aws.String("cost"), Value: aws.String("42")}}}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.GetBucketTagging(ctx, &s3.GetBucketTaggingInput{Bucket: aws.String("tagged")})
	if err != nil || len(out.TagSet) != 2 || aws.ToString(out.TagSet[0].Key) != "cost" {
		t.Fatalf("get: %+v %v", out, err)
	}
	if _, err := c.DeleteBucketTagging(ctx, &s3.DeleteBucketTaggingInput{Bucket: aws.String("tagged")}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetBucketTagging(ctx, &s3.GetBucketTaggingInput{Bucket: aws.String("tagged")}); apiCode(err) != "NoSuchTagSet" {
		t.Fatalf("after delete: %v", err)
	}
}
