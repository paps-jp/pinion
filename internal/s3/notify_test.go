// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/paps-jp/pinion/internal/ext"
	"github.com/paps-jp/pinion/internal/hooks"
	"github.com/paps-jp/pinion/internal/notify"
	"github.com/paps-jp/pinion/internal/server"
)

type receiver struct {
	mu     sync.Mutex
	msgs   []notify.Message
	auth   []string
	failOK atomic.Bool // when false, answer 500
	ts     *httptest.Server
}

func newReceiver(t *testing.T) *receiver {
	r := &receiver{}
	r.failOK.Store(true)
	r.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !r.failOK.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		var m notify.Message
		json.NewDecoder(req.Body).Decode(&m)
		r.mu.Lock()
		r.msgs = append(r.msgs, m)
		r.auth = append(r.auth, req.Header.Get("Authorization"))
		r.mu.Unlock()
	}))
	t.Cleanup(r.ts.Close)
	return r
}

func (r *receiver) wait(t *testing.T, n int) []notify.Message {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		if len(r.msgs) >= n {
			out := append([]notify.Message{}, r.msgs...)
			r.mu.Unlock()
			return out
		}
		r.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	t.Fatalf("expected %d deliveries, got %d", n, len(r.msgs))
	return nil
}

func notifyServer(t *testing.T, recvURL string, hookList ...ext.WriteHook) (*httptest.Server, *server.Instance) {
	t.Helper()
	inst, err := server.New(context.Background(), server.Config{Drives: []string{t.TempDir()}, RootUser: testAK, RootPassword: testSK,
		Region: "us-east-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		NotifyTargets: []notify.Target{{ID: "ci", Endpoint: recvURL, AuthToken: "tok"}},
		NotifyBackoff: 10 * time.Millisecond, NotifyMaxAttempts: 3, Hooks: hookList})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	inst.Start(ctx)
	ts := httptest.NewServer(inst.Handler)
	t.Cleanup(ts.Close)
	return ts, inst
}

func TestBucketNotifications(t *testing.T) {
	recv := newReceiver(t)
	ts, _ := notifyServer(t, recv.ts.URL)
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	b := aws.String("events")
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: b})
	_, err := c.PutBucketNotificationConfiguration(ctx, &s3.PutBucketNotificationConfigurationInput{Bucket: b,
		NotificationConfiguration: &types.NotificationConfiguration{QueueConfigurations: []types.QueueConfiguration{{
			Id: aws.String("unknown"), QueueArn: aws.String("arn:pinion:sqs::nope:webhook"), Events: []types.Event{"s3:ObjectCreated:*"}}}}})
	if apiCode(err) != "InvalidArgument" {
		t.Fatalf("unknown target: %v", err)
	}
	_, err = c.PutBucketNotificationConfiguration(ctx, &s3.PutBucketNotificationConfigurationInput{Bucket: b,
		NotificationConfiguration: &types.NotificationConfiguration{QueueConfigurations: []types.QueueConfiguration{{
			Id: aws.String("incoming"), QueueArn: aws.String("arn:pinion:sqs::ci:webhook"),
			Events: []types.Event{"s3:ObjectCreated:*", "s3:ObjectRemoved:*", "s3:LifecycleExpiration:*"},
			Filter: &types.NotificationConfigurationFilter{Key: &types.S3KeyFilter{FilterRules: []types.FilterRule{{Name: "prefix", Value: aws.String("in/")}}}},
		}}}})
	if err != nil {
		t.Fatalf("put notification: %v", err)
	}
	got, err := c.GetBucketNotificationConfiguration(ctx, &s3.GetBucketNotificationConfigurationInput{Bucket: b})
	if err != nil || len(got.QueueConfigurations) != 1 {
		t.Fatalf("get notification: %v %+v", err, got)
	}
	c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("in/photo 1.jpg"), Body: strings.NewReader("12345")})
	c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("out/ignored"), Body: strings.NewReader("x")})
	c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: aws.String("in/photo 1.jpg")})
	msgs := recv.wait(t, 2)
	r0 := msgs[0].Records[0]
	if msgs[0].EventName != "s3:ObjectCreated:Put" || msgs[0].Key != "events/in/photo 1.jpg" || r0.EventName != "ObjectCreated:Put" ||
		r0.S3.Object.Key != "in/photo+1.jpg" || r0.S3.Object.Size != 5 || r0.S3.ConfigurationID != "incoming" || r0.S3.Bucket.Name != "events" {
		t.Fatalf("payload: %+v", msgs[0])
	}
	if msgs[1].EventName != "s3:ObjectRemoved:Delete" {
		t.Fatalf("second event: %+v", msgs[1])
	}
	if recv.auth[0] != "Bearer tok" {
		t.Fatalf("auth header %q", recv.auth[0])
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(recv.wait(t, 2)); n != 2 {
		t.Fatalf("filtered event was delivered: %d", n)
	}

	// Failures: retried, then dead-lettered, then retried from the DLQ.
	recv.failOK.Store(false)
	c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("in/late.txt"), Body: strings.NewReader("x")})
	adm := rootAdmin(t, ts.URL)
	var st struct{ Targets []notify.TargetStatus }
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		adm.Admin(ctx, http.MethodGet, "/notify/targets", nil, nil, &st)
		if len(st.Targets) == 1 && st.Targets[0].DeadLetter == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st.Targets[0].DeadLetter != 1 || st.Targets[0].Failures < 3 {
		t.Fatalf("dead letter: %+v", st.Targets)
	}
	recv.failOK.Store(true)
	var out struct{ Requeued int }
	if err := adm.Admin(ctx, http.MethodPost, "/notify/retry?target=ci", nil, nil, &out); err != nil || out.Requeued != 1 {
		t.Fatalf("retry: %v %+v", err, out)
	}
	if msgs := recv.wait(t, 3); msgs[2].Key != "events/in/late.txt" {
		t.Fatalf("retried event: %+v", msgs[2])
	}
	// Replay re-sends everything logged in the window.
	since := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	if err := adm.Admin(ctx, http.MethodPost, "/notify/replay?since="+since, nil, nil, &out); err != nil || out.Requeued != 3 {
		t.Fatalf("replay: %v %+v", err, out)
	}
	recv.wait(t, 6)

	// Lifecycle expirations emit events too.
	c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("in/old.txt"), Body: strings.NewReader("x")})
	recv.wait(t, 7)
	c.PutBucketLifecycleConfiguration(ctx, &s3.PutBucketLifecycleConfigurationInput{Bucket: b,
		LifecycleConfiguration: &types.BucketLifecycleConfiguration{Rules: []types.LifecycleRule{{ID: aws.String("x"), Status: types.ExpirationStatusEnabled,
			Filter: &types.LifecycleRuleFilter{Prefix: aws.String("in/")}, Expiration: &types.LifecycleExpiration{Days: aws.Int32(1)}}}}})
	runLifecycle(t, ts.URL, 72*time.Hour)
	msgs = recv.wait(t, 8)
	if msgs[7].EventName != "s3:LifecycleExpiration:Delete" {
		t.Fatalf("lifecycle event: %+v", msgs[7])
	}
}

func TestWriteHooks(t *testing.T) {
	var calls atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req ext.WriteRequest
		json.NewDecoder(r.Body).Decode(&req)
		if strings.Contains(req.Key, "secret") {
			json.NewEncoder(w).Encode(ext.WriteDecision{Allow: false, Reason: "keys containing 'secret' are not allowed here"})
			return
		}
		json.NewEncoder(w).Encode(ext.WriteDecision{Allow: true})
	}))
	defer hook.Close()
	recv := newReceiver(t)
	ts, _ := notifyServer(t, recv.ts.URL, &hooks.Webhook{ID: "names", Endpoint: hook.URL, Buckets: []string{"guard*"}})
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("guarded")})
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("free")})
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("guarded"), Key: aws.String("ok.txt"), Body: strings.NewReader("x")}); err != nil {
		t.Fatalf("allowed write: %v", err)
	}
	_, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("guarded"), Key: aws.String("my-secret.txt"), Body: strings.NewReader("x")})
	if apiCode(err) != "AccessDenied" || !strings.Contains(err.Error(), "secret") {
		t.Fatalf("rejected write: %v", err)
	}
	if _, err := c.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String("guarded"), Key: aws.String("secret.bin")}); apiCode(err) != "AccessDenied" {
		t.Fatalf("multipart create: %v", err)
	}
	before := calls.Load()
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("free"), Key: aws.String("secret.txt"), Body: strings.NewReader("x")}); err != nil {
		t.Fatalf("hook must not apply to other buckets: %v", err)
	}
	if calls.Load() != before {
		t.Fatal("hook was called for a bucket outside its scope")
	}
	// Fail-closed when the hook is down; fail-open lets writes through.
	down := &hooks.Webhook{ID: "down", Endpoint: "http://127.0.0.1:1/hook", Timeout: 200 * time.Millisecond}
	ts2, _ := notifyServer(t, recv.ts.URL, down)
	c2 := awsClient(t, ts2.URL)
	c2.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("any")})
	if _, err := c2.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("any"), Key: aws.String("k"), Body: strings.NewReader("x")}); apiCode(err) != "AccessDenied" {
		t.Fatalf("fail-closed: %v", err)
	}
	down.Open = true
	if _, err := c2.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("any"), Key: aws.String("k"), Body: strings.NewReader("x")}); err != nil {
		t.Fatalf("fail-open: %v", err)
	}
}

func TestDeleteObjectsEventNames(t *testing.T) {
	recv := newReceiver(t)
	ts, _ := notifyServer(t, recv.ts.URL)
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	b := aws.String("multi")
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: b})
	if _, err := c.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{Bucket: b,
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled}}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutBucketNotificationConfiguration(ctx, &s3.PutBucketNotificationConfigurationInput{Bucket: b,
		NotificationConfiguration: &types.NotificationConfiguration{QueueConfigurations: []types.QueueConfiguration{{
			Id: aws.String("rm"), QueueArn: aws.String("arn:pinion:sqs::ci:webhook"), Events: []types.Event{"s3:ObjectRemoved:*"}}}}}); err != nil {
		t.Fatal(err)
	}
	put, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("a"), Body: strings.NewReader("x")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: b, Delete: &types.Delete{Objects: []types.ObjectIdentifier{{Key: aws.String("a")}}}}); err != nil {
		t.Fatal(err)
	}
	msgs := recv.wait(t, 1)
	if msgs[0].EventName != "s3:ObjectRemoved:DeleteMarkerCreated" {
		t.Fatalf("delete without a version: %s", msgs[0].EventName)
	}
	if _, err := c.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: b, Delete: &types.Delete{Objects: []types.ObjectIdentifier{{Key: aws.String("a"), VersionId: put.VersionId}}}}); err != nil {
		t.Fatal(err)
	}
	msgs = recv.wait(t, 2)
	if msgs[1].EventName != "s3:ObjectRemoved:Delete" {
		t.Fatalf("delete of a version: %s", msgs[1].EventName)
	}
}
