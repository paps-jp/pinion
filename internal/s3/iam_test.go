// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/server"
)

func rootAdmin(t *testing.T, url string) *client.Client {
	c, err := client.New(url, testAK, testSK, "")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func userClient(url, ak, sk string) *s3.Client {
	return s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(url), UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider(ak, sk, "")})
}

type adminUser struct {
	AccessKey, SecretKey string
	Policies             []string
}

func addUser(t *testing.T, adm *client.Client, ak string, policies ...string) adminUser {
	t.Helper()
	var u adminUser
	if err := adm.Admin(context.Background(), http.MethodPost, "/users", nil,
		map[string]any{"accessKey": ak, "policies": policies}, &u); err != nil {
		t.Fatalf("add user %s: %v", ak, err)
	}
	return u
}

func TestIAMUsersAndPolicies(t *testing.T) {
	ts := startServer(t)
	ctx := context.Background()
	adm := rootAdmin(t, ts.URL)
	root := awsClient(t, ts.URL)
	root.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("data")})
	root.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("data"), Key: aws.String("shared.txt"), Body: strings.NewReader("hi")})

	alice := addUser(t, adm, "alice", "readonly")
	ac := userClient(ts.URL, alice.AccessKey, alice.SecretKey)
	if _, err := ac.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("data"), Key: aws.String("shared.txt")}); err != nil {
		t.Fatalf("readonly get: %v", err)
	}
	_, err := ac.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("data"), Key: aws.String("x"), Body: strings.NewReader("x")})
	if apiCode(err) != "AccessDenied" {
		t.Fatalf("readonly put: %v", err)
	}
	if _, err := ac.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("alice-bucket")}); apiCode(err) != "AccessDenied" {
		t.Fatalf("readonly create bucket: %v", err)
	}

	// A custom policy with a per-user prefix (policy variable).
	pol := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:PutObject"],"Resource":["arn:aws:s3:::data/home/${aws:username}/*"]}]}`
	if err := adm.Admin(ctx, http.MethodPut, "/policies/home-write", nil, []byte(pol), nil); err != nil {
		t.Fatal(err)
	}
	if err := adm.Admin(ctx, http.MethodPatch, "/users/alice", nil, map[string]any{"policies": []string{"readonly", "home-write"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ac.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("data"), Key: aws.String("home/alice/a.txt"), Body: strings.NewReader("a")}); err != nil {
		t.Fatalf("own prefix: %v", err)
	}
	if _, err := ac.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("data"), Key: aws.String("home/bob/a.txt"), Body: strings.NewReader("a")}); apiCode(err) != "AccessDenied" {
		t.Fatalf("other prefix: %v", err)
	}

	// Groups.
	bob := addUser(t, adm, "bob")
	bc := userClient(ts.URL, bob.AccessKey, bob.SecretKey)
	if _, err := bc.ListBuckets(ctx, &s3.ListBucketsInput{}); apiCode(err) != "AccessDenied" {
		t.Fatalf("user without policies: %v", err)
	}
	if err := adm.Admin(ctx, http.MethodPost, "/groups", nil, map[string]any{"name": "writers", "members": []string{"bob"}, "policies": []string{"readwrite"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := bc.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("data"), Key: aws.String("bob.txt"), Body: strings.NewReader("b")}); err != nil {
		t.Fatalf("group policy: %v", err)
	}

	// Disabled users cannot sign in.
	if err := adm.Admin(ctx, http.MethodPatch, "/users/bob", nil, map[string]any{"status": "disabled"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := bc.ListBuckets(ctx, &s3.ListBucketsInput{}); apiCode(err) != "InvalidAccessKeyId" {
		t.Fatalf("disabled user: %v", err)
	}

	// Service account: inline policy narrows the parent, and it expires.
	var sa struct{ AccessKey, SecretKey string }
	exp := time.Now().Add(1500 * time.Millisecond).UTC()
	err = adm.Admin(ctx, http.MethodPost, "/service-accounts", nil, map[string]any{"parent": "alice", "expiration": exp,
		"policy": map[string]any{"Statement": []map[string]any{{"Effect": "Allow", "Action": []string{"s3:GetObject"}, "Resource": []string{"arn:aws:s3:::data/*"}}}}}, &sa)
	if err != nil {
		t.Fatal(err)
	}
	sc := userClient(ts.URL, sa.AccessKey, sa.SecretKey)
	if _, err := sc.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("data"), Key: aws.String("shared.txt")}); err != nil {
		t.Fatalf("service account get: %v", err)
	}
	if _, err := sc.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("data"), Key: aws.String("home/alice/s.txt"), Body: strings.NewReader("s")}); apiCode(err) != "AccessDenied" {
		t.Fatalf("service account must not exceed its inline policy: %v", err)
	}
	time.Sleep(time.Until(exp) + 200*time.Millisecond)
	if _, err := sc.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("data"), Key: aws.String("shared.txt")}); apiCode(err) != "InvalidAccessKeyId" {
		t.Fatalf("expired service account: %v", err)
	}

	// Admin API authorization: alice is not an admin, but may manage her own keys.
	aliceAdm, _ := client.New(ts.URL, alice.AccessKey, alice.SecretKey, "")
	if err := aliceAdm.Admin(ctx, http.MethodGet, "/users", nil, nil, nil); !client.IsCode(err, "AccessDenied") {
		t.Fatalf("non-admin listing users: %v", err)
	}
	if err := aliceAdm.Admin(ctx, http.MethodPost, "/service-accounts", nil, map[string]any{"name": "ci"}, nil); err != nil {
		t.Fatalf("self service account: %v", err)
	}
	if err := aliceAdm.Admin(ctx, http.MethodPost, "/service-accounts", nil, map[string]any{"parent": "bob"}, nil); !client.IsCode(err, "AccessDenied") {
		t.Fatalf("service account for another user: %v", err)
	}
	var spec map[string]any
	if err := adm.Admin(ctx, http.MethodGet, "/openapi.json", nil, nil, &spec); err != nil || spec["openapi"] != "3.1.0" {
		t.Fatalf("openapi: %v %v", err, spec["openapi"])
	}
}

func TestBucketPolicyAndAnonymousAccess(t *testing.T) {
	ts := startServer(t)
	ctx := context.Background()
	root := awsClient(t, ts.URL)
	b := aws.String("pub")
	root.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: b})
	root.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("site/index.html"), Body: strings.NewReader("<h1>hi</h1>")})
	root.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("private/secret.txt"), Body: strings.NewReader("no")})

	get := func(path string) int {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := get("/pub/site/index.html"); code != http.StatusForbidden {
		t.Fatalf("anonymous before policy: %d", code)
	}
	if _, err := root.GetBucketPolicy(ctx, &s3.GetBucketPolicyInput{Bucket: b}); apiCode(err) != "NoSuchBucketPolicy" {
		t.Fatalf("no policy: %v", err)
	}
	policy := `{"Version":"2012-10-17","Statement":[
		{"Effect":"Allow","Principal":"*","Action":["s3:GetObject"],"Resource":["arn:aws:s3:::pub/site/*"]},
		{"Effect":"Deny","Principal":{"AWS":["carol"]},"Action":["s3:GetObject"],"Resource":["arn:aws:s3:::pub/*"]}]}`
	if _, err := root.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{Bucket: b, Policy: aws.String(policy)}); err != nil {
		t.Fatalf("put policy: %v", err)
	}
	if code := get("/pub/site/index.html"); code != http.StatusOK {
		t.Fatalf("anonymous public read: %d", code)
	}
	if code := get("/pub/private/secret.txt"); code != http.StatusForbidden {
		t.Fatalf("anonymous private read: %d", code)
	}
	if code := get("/pub?list-type=2"); code != http.StatusForbidden {
		t.Fatalf("anonymous list: %d", code)
	}
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/pub/site/hack.html", strings.NewReader("x"))
	resp, _ := http.DefaultClient.Do(req)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("anonymous put: %d", resp.StatusCode)
	}
	resp.Body.Close()
	st, err := root.GetBucketPolicyStatus(ctx, &s3.GetBucketPolicyStatusInput{Bucket: b})
	if err != nil || !aws.ToBool(st.PolicyStatus.IsPublic) {
		t.Fatalf("policy status: %v %+v", err, st)
	}
	// An explicit Deny in the bucket policy beats the user's own Allow.
	carol := addUser(t, rootAdmin(t, ts.URL), "carol", "readwrite")
	cc := userClient(ts.URL, carol.AccessKey, carol.SecretKey)
	if _, err := cc.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: aws.String("site/index.html")}); apiCode(err) != "AccessDenied" {
		t.Fatalf("bucket policy deny: %v", err)
	}
	// Policies may only reference their own bucket.
	bad := `{"Statement":[{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::other/*"}]}`
	if _, err := root.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{Bucket: b, Policy: aws.String(bad)}); apiCode(err) != "MalformedPolicy" {
		t.Fatalf("foreign resource: %v", err)
	}
	if _, err := root.DeleteBucketPolicy(ctx, &s3.DeleteBucketPolicyInput{Bucket: b}); err != nil {
		t.Fatal(err)
	}
	if code := get("/pub/site/index.html"); code != http.StatusForbidden {
		t.Fatalf("anonymous after delete: %d", code)
	}
}

func TestConfigBackupRestoreAndPersistence(t *testing.T) {
	dir := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := server.Config{Drives: []string{dir}, RootUser: testAK, RootPassword: testSK, Region: "us-east-1", Log: log}
	inst, err := server.New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(inst.Handler)
	ctx := context.Background()
	adm := rootAdmin(t, ts.URL)
	addUser(t, adm, "dave", "readonly")
	root := awsClient(t, ts.URL)
	root.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("cfg")})
	root.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{Bucket: aws.String("cfg"),
		Policy: aws.String(`{"Statement":[{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::cfg/*"}]}`)})

	pass := http.Header{"X-Pinion-Passphrase": {"correct horse battery staple"}}
	var blob []byte
	if err := adm.Admin(ctx, http.MethodGet, "/config/backup", pass, nil, &blob); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(blob), "dave") {
		t.Fatal("backup is not encrypted")
	}
	if err := adm.Admin(ctx, http.MethodGet, "/config/backup", http.Header{"X-Pinion-Passphrase": {"short"}}, nil, nil); !client.IsCode(err, "InvalidRequest") {
		t.Fatalf("short passphrase: %v", err)
	}
	adm.Admin(ctx, http.MethodDelete, "/users/dave", nil, nil, nil)
	root.DeleteBucketPolicy(ctx, &s3.DeleteBucketPolicyInput{Bucket: aws.String("cfg")})
	if err := adm.Admin(ctx, http.MethodPost, "/config/restore", http.Header{"X-Pinion-Passphrase": {"wrong passphrase!!"}}, blob, nil); !client.IsCode(err, "InvalidPassphrase") {
		t.Fatalf("wrong passphrase: %v", err)
	}
	if err := adm.Admin(ctx, http.MethodPost, "/config/restore", pass, blob, nil); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if err := adm.Admin(ctx, http.MethodGet, "/users/dave", nil, nil, nil); err != nil {
		t.Fatalf("user after restore: %v", err)
	}
	if _, err := root.GetBucketPolicy(ctx, &s3.GetBucketPolicyInput{Bucket: aws.String("cfg")}); err != nil {
		t.Fatalf("bucket policy after restore: %v", err)
	}
	ts.Close()

	// IAM data survives a restart.
	inst2, err := server.New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts2 := httptest.NewServer(inst2.Handler)
	defer ts2.Close()
	if err := rootAdmin(t, ts2.URL).Admin(ctx, http.MethodGet, "/users/dave", nil, nil, nil); err != nil {
		t.Fatalf("user after restart: %v", err)
	}
	// A changed root password needs the old one once.
	cfg.RootPassword = "a-new-root-password"
	if _, err := server.New(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "PINION_ROOT_PASSWORD_OLD") {
		t.Fatalf("changed root password: %v", err)
	}
	cfg.RootPasswordOld = testSK
	if _, err := server.New(context.Background(), cfg); err != nil {
		t.Fatalf("re-encrypt with old password: %v", err)
	}
}
