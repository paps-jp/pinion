// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/minio/minio-go/v7"
	mcreds "github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/paps-jp/pinion/internal/oidc"
	"github.com/paps-jp/pinion/internal/oidc/oidctest"
	"github.com/paps-jp/pinion/internal/server"
)

func startSTSServer(t *testing.T, idp *oidctest.IdP) *httptest.Server {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := server.Config{Drives: testDrives(t), RootUser: testAK, RootPassword: testSK, Region: "us-east-1", Log: log}
	if idp != nil {
		cfg.OIDC = oidc.New(oidc.Config{ConfigURL: idp.ConfigURL(), ClientID: idp.ClientID})
	}
	inst, err := server.New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(inst.Handler)
	t.Cleanup(ts.Close)
	return ts
}

func minioWith(t *testing.T, url string, c *mcreds.Credentials) *minio.Client {
	t.Helper()
	mc, err := minio.New(strings.TrimPrefix(url, "http://"), &minio.Options{Creds: c, Region: "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	return mc
}

func TestSTSAssumeRole(t *testing.T) {
	ts := startSTSServer(t, nil)
	ctx := context.Background()
	adm := rootAdmin(t, ts.URL)
	root := awsClient(t, ts.URL)
	root.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("data")})
	root.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("data"), Key: aws.String("a.txt"), Body: strings.NewReader("hello")})
	alice := addUser(t, adm, "alice", "readwrite")

	// minio-go's AssumeRole client (form body, X-Amz-Content-Sha256 set).
	creds, err := mcreds.NewSTSAssumeRole(ts.URL, mcreds.STSAssumeRoleOptions{AccessKey: alice.AccessKey, SecretKey: alice.SecretKey,
		DurationSeconds: 900})
	if err != nil {
		t.Fatal(err)
	}
	v, err := creds.GetWithContext(nil)
	if err != nil {
		t.Fatalf("assume role: %v", err)
	}
	if !strings.HasPrefix(v.AccessKeyID, "PTS") || v.SessionToken == "" || v.Expiration.Before(time.Now().Add(14*time.Minute)) {
		t.Fatalf("temporary credentials: %+v", v)
	}
	mc := minioWith(t, ts.URL, creds)
	if _, err := mc.PutObject(ctx, "data", "b.txt", strings.NewReader("hi"), 2, minio.PutObjectOptions{}); err != nil {
		t.Fatalf("put with session: %v", err)
	}
	o, err := mc.GetObject(ctx, "data", "a.txt", minio.GetObjectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(o); string(b) != "hello" {
		t.Fatalf("get with session: %q", b)
	}
	// The AWS SDK with the same credentials (session token header).
	ac := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(ts.URL), UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider(v.AccessKeyID, v.SecretAccessKey, v.SessionToken)})
	if _, err := ac.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("data"), Key: aws.String("b.txt")}); err != nil {
		t.Fatalf("aws sdk with session: %v", err)
	}
	// Presigned URLs carry the token in the query.
	u, err := mc.PresignedGetObject(ctx, "data", "a.txt", time.Minute, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := http.Get(u.String()); err != nil || resp.StatusCode != 200 {
		t.Fatalf("presigned with session: %v %v", err, resp)
	}

	// Without, or with a forged, session token the key is useless.
	noTok := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(ts.URL), UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider(v.AccessKeyID, v.SecretAccessKey, "")})
	if _, err := noTok.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String("data")}); err == nil {
		t.Fatal("temporary key accepted without its token")
	}
	forged := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(ts.URL), UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider(v.AccessKeyID, v.SecretAccessKey, v.SessionToken[:len(v.SessionToken)-4]+"AAAA")})
	if _, err := forged.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("data")}); apiCode(err) != "InvalidToken" {
		t.Fatalf("forged token: %v", err)
	}
	// A stray token sent with a long-term key is ignored (it grants nothing).
	stray := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(ts.URL), UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider(alice.AccessKey, alice.SecretKey, "stale-token")})
	if _, err := stray.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("data")}); err != nil {
		t.Fatalf("stray token with a long-term key: %v", err)
	}

	// An inline session policy narrows the parent's rights.
	pol := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:GetObject"],"Resource":["arn:aws:s3:::data/*"]}]}`
	rc, _ := mcreds.NewSTSAssumeRole(ts.URL, mcreds.STSAssumeRoleOptions{AccessKey: alice.AccessKey, SecretKey: alice.SecretKey, Policy: pol})
	rmc := minioWith(t, ts.URL, rc)
	if _, err := rmc.StatObject(ctx, "data", "a.txt", minio.StatObjectOptions{}); err != nil {
		t.Fatalf("session policy allows get: %v", err)
	}
	if _, err := rmc.PutObject(ctx, "data", "c.txt", strings.NewReader("x"), 1, minio.PutObjectOptions{}); minio.ToErrorResponse(err).Code != "AccessDenied" {
		t.Fatalf("session policy should deny put: %v", err)
	}

	// Temporary credentials cannot assume roles themselves.
	chain, _ := mcreds.NewSTSAssumeRole(ts.URL, mcreds.STSAssumeRoleOptions{AccessKey: v.AccessKeyID, SecretKey: v.SecretAccessKey, SessionToken: v.SessionToken})
	if _, err := chain.GetWithContext(nil); err == nil {
		t.Fatal("role chaining accepted")
	}
	// Disabling the parent revokes its sessions.
	if err := adm.Admin(ctx, http.MethodPatch, "/users/alice", nil, map[string]any{"status": "disabled"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := mc.StatObject(ctx, "data", "a.txt", minio.StatObjectOptions{}); err == nil {
		t.Fatal("session of a disabled user still works")
	}
	// A bad DurationSeconds is rejected.
	bad, _ := mcreds.NewSTSAssumeRole(ts.URL, mcreds.STSAssumeRoleOptions{AccessKey: testAK, SecretKey: testSK, DurationSeconds: 60})
	if _, err := bad.GetWithContext(nil); err == nil || !strings.Contains(err.Error(), "DurationSeconds") {
		t.Fatalf("short duration: %v", err)
	}
}

// TestSTSAWSStyleSigning signs AssumeRole like the AWS SDKs do: service
// "sts" and no x-amz-content-sha256 header. Requests signed for STS are
// refused by the S3 API.
func TestSTSAWSStyleSigning(t *testing.T) {
	ts := startSTSServer(t, nil)
	body := "Action=AssumeRole&Version=2011-06-15&RoleArn=arn%3Aaws%3Aiam%3A%3A123%3Arole%2Fx&RoleSessionName=ci"
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	sum := sha256.Sum256([]byte(body))
	err := v4.NewSigner().SignHTTP(context.Background(), aws.Credentials{AccessKeyID: testAK, SecretAccessKey: testSK},
		req, hex.EncodeToString(sum[:]), "sts", "us-east-1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Del("X-Amz-Content-Sha256")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, raw)
	}
	var out struct {
		Result struct {
			Credentials struct{ AccessKeyId, SecretAccessKey, SessionToken, Expiration string }
			User        struct{ Arn string } `xml:"AssumedRoleUser"`
		} `xml:"AssumeRoleResult"`
	}
	if err := xml.Unmarshal(raw, &out); err != nil || out.Result.Credentials.SessionToken == "" || !strings.HasSuffix(out.Result.User.Arn, "/ci") {
		t.Fatalf("response %v: %s", err, raw)
	}
	if !bytes.Contains(raw, []byte(`xmlns="https://sts.amazonaws.com/doc/2011-06-15/"`)) {
		t.Fatalf("namespace missing: %s", raw)
	}
	// An S3 request signed for the sts service is refused.
	s3req, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	empty := sha256.Sum256(nil)
	_ = v4.NewSigner().SignHTTP(context.Background(), aws.Credentials{AccessKeyID: testAK, SecretAccessKey: testSK},
		s3req, hex.EncodeToString(empty[:]), "sts", "us-east-1", time.Now())
	s3req.Header.Set("X-Amz-Content-Sha256", hex.EncodeToString(empty[:]))
	_ = v4.NewSigner().SignHTTP(context.Background(), aws.Credentials{AccessKeyID: testAK, SecretAccessKey: testSK},
		s3req, hex.EncodeToString(empty[:]), "sts", "us-east-1", time.Now())
	r2, err := http.DefaultClient.Do(s3req)
	if err != nil {
		t.Fatal(err)
	}
	r2.Body.Close()
	if r2.StatusCode != http.StatusBadRequest {
		t.Fatalf("S3 request signed for sts: status %d", r2.StatusCode)
	}
	// Unknown actions and unsigned AssumeRole are errors in the STS format.
	r3, _ := http.PostForm(ts.URL+"/", url.Values{"Action": {"GetFederationToken"}})
	b3, _ := io.ReadAll(r3.Body)
	r3.Body.Close()
	if r3.StatusCode != 400 || !bytes.Contains(b3, []byte("<ErrorResponse")) || !bytes.Contains(b3, []byte("InvalidAction")) {
		t.Fatalf("unknown action: %d %s", r3.StatusCode, b3)
	}
	r4, _ := http.PostForm(ts.URL+"/", url.Values{"Action": {"AssumeRole"}})
	r4.Body.Close()
	if r4.StatusCode != http.StatusForbidden {
		t.Fatalf("unsigned AssumeRole: %d", r4.StatusCode)
	}
}

func TestSTSWebIdentity(t *testing.T) {
	idp := oidctest.New("pinion-app")
	defer idp.Close()
	ts := startSTSServer(t, idp)
	ctx := context.Background()
	root := awsClient(t, ts.URL)
	root.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("data")})
	root.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("data"), Key: aws.String("home/alice/a.txt"), Body: strings.NewReader("a")})
	root.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("data"), Key: aws.String("home/bob/b.txt"), Body: strings.NewReader("b")})
	adm := rootAdmin(t, ts.URL)
	// A policy keyed on the session name (the preferred_username claim).
	pol := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:GetObject","s3:PutObject"],"Resource":["arn:aws:s3:::data/home/${aws:username}/*"]}]}`
	if err := adm.Admin(ctx, http.MethodPut, "/policies/home", nil, []byte(pol), nil); err != nil {
		t.Fatal(err)
	}

	tok := idp.Sign("RS256", idp.Claims("u-123", map[string]any{"preferred_username": "alice", "policy": "home,unknown-policy"}))
	creds, err := mcreds.NewSTSWebIdentity(ts.URL, func() (*mcreds.WebIdentityToken, error) {
		return &mcreds.WebIdentityToken{Token: tok, Expiry: 3600}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := creds.GetWithContext(nil)
	if err != nil {
		t.Fatalf("web identity: %v", err)
	}
	if !strings.HasPrefix(v.AccessKeyID, "PTS") || v.SessionToken == "" {
		t.Fatalf("credentials: %+v", v)
	}
	mc := minioWith(t, ts.URL, creds)
	if _, err := mc.StatObject(ctx, "data", "home/alice/a.txt", minio.StatObjectOptions{}); err != nil {
		t.Fatalf("own prefix: %v", err)
	}
	if _, err := mc.StatObject(ctx, "data", "home/bob/b.txt", minio.StatObjectOptions{}); minio.ToErrorResponse(err).Code != "AccessDenied" {
		t.Fatalf("other prefix: %v", err)
	}

	// Rejected tokens.
	for name, bad := range map[string]string{
		"expired":   idp.Sign("RS256", idp.Claims("u", map[string]any{"policy": "home", "exp": time.Now().Add(-time.Hour).Unix()})),
		"audience":  idp.Sign("ES256", idp.Claims("u", map[string]any{"policy": "home", "aud": "other-app"})),
		"signature": tok[:len(tok)-6] + "AAAAAA",
	} {
		resp, err := http.PostForm(ts.URL+"/", url.Values{"Action": {"AssumeRoleWithWebIdentity"}, "Version": {"2011-06-15"}, "WebIdentityToken": {bad}})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 400 || !bytes.Contains(b, []byte("InvalidIdentityToken")) {
			t.Errorf("%s: %d %s", name, resp.StatusCode, b)
		}
	}
	// A valid token without a known policy grants nothing.
	none := idp.Sign("EdDSA", idp.Claims("u", map[string]any{"policy": "nope"}))
	resp, _ := http.PostForm(ts.URL+"/", url.Values{"Action": {"AssumeRoleWithWebIdentity"}, "WebIdentityToken": {none}})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("no policy: %d", resp.StatusCode)
	}
	// Without a configured provider, web identity is not available.
	plain := startSTSServer(t, nil)
	resp, _ = http.PostForm(plain.URL+"/", url.Values{"Action": {"AssumeRoleWithWebIdentity"}, "WebIdentityToken": {tok}})
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("no provider: %d", resp.StatusCode)
	}
}
