// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	minio "github.com/minio/minio-go/v7"
)

func TestObjectLock(t *testing.T) {
	ts := startServer(t)
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	b := aws.String("vault")

	if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: b, ObjectLockEnabledForBucket: aws.Bool(true)}); err != nil {
		t.Fatal(err)
	}
	v, err := c.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: b})
	if err != nil || v.Status != types.BucketVersioningStatusEnabled {
		t.Fatalf("versioning on a lock bucket: %v %v", v, err)
	}
	if _, err := c.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{Bucket: b,
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusSuspended}}); apiCode(err) != "InvalidBucketState" {
		t.Fatalf("suspend versioning on a lock bucket: %v", err)
	}
	if _, err := c.PutObjectLockConfiguration(ctx, &s3.PutObjectLockConfigurationInput{Bucket: b,
		ObjectLockConfiguration: &types.ObjectLockConfiguration{ObjectLockEnabled: types.ObjectLockEnabledEnabled,
			Rule: &types.ObjectLockRule{DefaultRetention: &types.DefaultRetention{Mode: types.ObjectLockRetentionModeGovernance, Days: aws.Int32(1)}}}}); err != nil {
		t.Fatal(err)
	}
	lc, err := c.GetObjectLockConfiguration(ctx, &s3.GetObjectLockConfigurationInput{Bucket: b})
	if err != nil || lc.ObjectLockConfiguration.Rule.DefaultRetention.Mode != types.ObjectLockRetentionModeGovernance {
		t.Fatalf("get lock configuration: %v", err)
	}

	// The default retention applies to new objects.
	put, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("backup.tar"), Body: strings.NewReader("data")})
	if err != nil {
		t.Fatal(err)
	}
	head, err := c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: b, Key: aws.String("backup.tar")})
	if err != nil || head.ObjectLockMode != types.ObjectLockModeGovernance || head.ObjectLockRetainUntilDate.Before(time.Now().Add(23*time.Hour)) {
		t.Fatalf("head: %v %v %v", head.ObjectLockMode, head.ObjectLockRetainUntilDate, err)
	}
	// The version cannot be deleted, a delete marker can be added.
	if _, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: aws.String("backup.tar"), VersionId: put.VersionId}); apiCode(err) != "AccessDenied" {
		t.Fatalf("delete a locked version: %v", err)
	}
	if dm, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: aws.String("backup.tar")}); err != nil || !aws.ToBool(dm.DeleteMarker) {
		t.Fatalf("delete marker on a locked object: %v", err)
	}
	// Retention can be extended but not shortened without bypass.
	if _, err := c.PutObjectRetention(ctx, &s3.PutObjectRetentionInput{Bucket: b, Key: aws.String("backup.tar"), VersionId: put.VersionId,
		Retention: &types.ObjectLockRetention{Mode: types.ObjectLockRetentionModeGovernance, RetainUntilDate: aws.Time(time.Now().Add(time.Hour))}}); apiCode(err) != "AccessDenied" {
		t.Fatalf("shorten governance retention without bypass: %v", err)
	}
	if _, err := c.PutObjectRetention(ctx, &s3.PutObjectRetentionInput{Bucket: b, Key: aws.String("backup.tar"), VersionId: put.VersionId,
		Retention: &types.ObjectLockRetention{Mode: types.ObjectLockRetentionModeGovernance, RetainUntilDate: aws.Time(time.Now().Add(48 * time.Hour))}}); err != nil {
		t.Fatalf("extend retention: %v", err)
	}
	// GOVERNANCE yields to bypass (the root user has the permission).
	if _, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: aws.String("backup.tar"), VersionId: put.VersionId,
		BypassGovernanceRetention: aws.Bool(true)}); err != nil {
		t.Fatalf("delete with governance bypass: %v", err)
	}

	// COMPLIANCE: nobody can delete or shorten it, not even root.
	until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	cput, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("ledger"), Body: strings.NewReader("x"),
		ObjectLockMode: types.ObjectLockModeCompliance, ObjectLockRetainUntilDate: aws.Time(until)})
	if err != nil {
		t.Fatal(err)
	}
	ret, err := c.GetObjectRetention(ctx, &s3.GetObjectRetentionInput{Bucket: b, Key: aws.String("ledger")})
	if err != nil || ret.Retention.Mode != types.ObjectLockRetentionModeCompliance || !ret.Retention.RetainUntilDate.Equal(until) {
		t.Fatalf("get retention: %+v %v", ret, err)
	}
	if _, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: aws.String("ledger"), VersionId: cput.VersionId,
		BypassGovernanceRetention: aws.Bool(true)}); apiCode(err) != "AccessDenied" {
		t.Fatalf("delete compliance with bypass: %v", err)
	}
	if _, err := c.PutObjectRetention(ctx, &s3.PutObjectRetentionInput{Bucket: b, Key: aws.String("ledger"), VersionId: cput.VersionId,
		BypassGovernanceRetention: aws.Bool(true),
		Retention:                 &types.ObjectLockRetention{Mode: types.ObjectLockRetentionModeGovernance, RetainUntilDate: aws.Time(until.Add(time.Hour))}}); apiCode(err) != "AccessDenied" {
		t.Fatalf("compliance -> governance: %v", err)
	}
	// Lifecycle rules do not delete locked versions.
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("ledger"), Body: strings.NewReader("y")}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutBucketLifecycleConfiguration(ctx, &s3.PutBucketLifecycleConfigurationInput{Bucket: b,
		LifecycleConfiguration: &types.BucketLifecycleConfiguration{Rules: []types.LifecycleRule{{
			ID: aws.String("purge"), Status: types.ExpirationStatusEnabled, Filter: &types.LifecycleRuleFilter{Prefix: aws.String("")},
			NoncurrentVersionExpiration: &types.NoncurrentVersionExpiration{NoncurrentDays: aws.Int32(1)}}}}}); err != nil {
		t.Fatal(err)
	}
	st := runLifecycle(t, ts.URL, 72*time.Hour)
	if st["locked"].(float64) < 1 {
		t.Fatalf("lifecycle stats: %v", st)
	}
	if _, err := c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: b, Key: aws.String("ledger"), VersionId: cput.VersionId}); err != nil {
		t.Fatalf("lifecycle deleted a locked version: %v", err)
	}

	// Legal hold blocks deletion even without retention (no default rule).
	if _, err := c.PutObjectLockConfiguration(ctx, &s3.PutObjectLockConfigurationInput{Bucket: b,
		ObjectLockConfiguration: &types.ObjectLockConfiguration{ObjectLockEnabled: types.ObjectLockEnabledEnabled}}); err != nil {
		t.Fatal(err)
	}
	hput, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("evidence"), Body: strings.NewReader("z"),
		ObjectLockLegalHoldStatus: types.ObjectLockLegalHoldStatusOn})
	if err != nil {
		t.Fatal(err)
	}
	lh, err := c.GetObjectLegalHold(ctx, &s3.GetObjectLegalHoldInput{Bucket: b, Key: aws.String("evidence")})
	if err != nil || lh.LegalHold.Status != types.ObjectLockLegalHoldStatusOn {
		t.Fatalf("legal hold: %v", err)
	}
	if _, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: aws.String("evidence"), VersionId: hput.VersionId,
		BypassGovernanceRetention: aws.Bool(true)}); apiCode(err) != "AccessDenied" {
		t.Fatalf("delete under legal hold: %v", err)
	}
	if _, err := c.PutObjectLegalHold(ctx, &s3.PutObjectLegalHoldInput{Bucket: b, Key: aws.String("evidence"), VersionId: hput.VersionId,
		LegalHold: &types.ObjectLockLegalHold{Status: types.ObjectLockLegalHoldStatusOff}}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: aws.String("evidence"), VersionId: hput.VersionId}); err != nil {
		t.Fatalf("delete after the legal hold was removed: %v", err)
	}

	// A bucket without Object Lock refuses lock headers.
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("plain")})
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("plain"), Key: aws.String("k"), Body: strings.NewReader("x"),
		ObjectLockMode: types.ObjectLockModeGovernance, ObjectLockRetainUntilDate: aws.Time(time.Now().Add(time.Hour))}); apiCode(err) != "InvalidRequest" {
		t.Fatalf("lock headers on a plain bucket: %v", err)
	}

	// A user without s3:BypassGovernanceRetention cannot bypass.
	adm := rootAdmin(t, ts.URL)
	pol := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:DeleteObject","s3:DeleteObjectVersion","s3:GetObject"],"Resource":"arn:aws:s3:::vault/*"}]}`
	if err := adm.Admin(ctx, http.MethodPut, "/policies/delete-only", nil, []byte(pol), nil); err != nil {
		t.Fatal(err)
	}
	if err := adm.Admin(ctx, http.MethodPost, "/users", nil, map[string]any{"accessKey": "operator", "secretKey": "operator-secret-1", "policies": []string{"delete-only"}}, nil); err != nil {
		t.Fatal(err)
	}
	gput, _ := c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("g"), Body: strings.NewReader("g"),
		ObjectLockMode: types.ObjectLockModeGovernance, ObjectLockRetainUntilDate: aws.Time(time.Now().Add(time.Hour))})
	op := userClient(ts.URL, "operator", "operator-secret-1")
	if _, err := op.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: aws.String("g"), VersionId: gput.VersionId,
		BypassGovernanceRetention: aws.Bool(true)}); apiCode(err) != "AccessDenied" {
		t.Fatalf("bypass without permission: %v", err)
	}

	// minio-go sets and reads retention too.
	mc := minioClient(t, ts.URL)
	mode := minio.Governance
	ru := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	info, err := mc.PutObject(ctx, "vault", "mc.txt", bytes.NewReader([]byte("mc")), 2, minio.PutObjectOptions{Mode: mode, RetainUntilDate: ru})
	if err != nil {
		t.Fatal(err)
	}
	m, until2, err := mc.GetObjectRetention(ctx, "vault", "mc.txt", info.VersionID)
	if err != nil || m == nil || *m != minio.Governance || !until2.Equal(ru) {
		t.Fatalf("minio-go retention: %v %v %v", m, until2, err)
	}
}
