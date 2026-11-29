// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/paps-jp/pinion/internal/auth"
	"github.com/paps-jp/pinion/internal/server"
)

type logSink struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logSink) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logSink) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestPluginsThroughS3(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found")
	}
	root := t.TempDir()
	wasmFile := filepath.Join(root, "guest.wasm")
	cmd := exec.Command(gobin, "build", "-buildmode=c-shared", "-o", wasmFile, ".")
	cmd.Dir = filepath.Join("..", "plugin", "testdata", "wasmguest")
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build guest: %v\n%s", err, b)
	}
	bin, _ := os.ReadFile(wasmFile)
	plugins := filepath.Join(root, "plugins")
	for name, manifest := range map[string]string{
		"guard":  "api: hook/v1\npermissions:\n  buckets: [uploads]\n",
		"upper":  "api: transform/v1\npermissions:\n  buckets: [uploads]\n",
		"events": "api: event-target/v1\n",
	} {
		dir := filepath.Join(plugins, name)
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "guest.wasm"), bin, 0o644)
		os.WriteFile(filepath.Join(dir, "pinion-plugin.yaml"), []byte("name: "+name+"\nversion: 1.0.0\nruntime: wasm\nentry: guest.wasm\non_error: fail-closed\n"+manifest), 0o644)
	}
	logs := &logSink{}
	inst, err := server.New(context.Background(), server.Config{
		Drives: testDrives(t), RootUser: testAK, RootPassword: testSK, Region: "us-east-1",
		Log: slog.New(slog.NewTextHandler(logs, nil)), PluginsDir: plugins, NotifyBackoff: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	inst.Start(ctx)
	defer inst.Close()
	ts := httptest.NewServer(inst.Handler)
	defer ts.Close()
	c := awsClient(t, ts.URL)
	for _, b := range []string{"uploads", "other"} {
		if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(b)}); err != nil {
			t.Fatal(err)
		}
	}
	// hook/v1 denies executables in "uploads" only.
	_, err = c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("uploads"), Key: aws.String("tool.exe"), Body: strings.NewReader("MZ")})
	if apiCode(err) != "AccessDenied" || !strings.Contains(err.Error(), "executables are not allowed") {
		t.Fatalf("hook: %v", err)
	}
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("other"), Key: aws.String("tool.exe"), Body: strings.NewReader("MZ")}); err != nil {
		t.Fatalf("hook outside its buckets: %v", err)
	}
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("uploads"), Key: aws.String("note.txt"), Body: strings.NewReader("hello plugins")}); err != nil {
		t.Fatal(err)
	}
	// transform/v1 on GET (query parameter, with a parameter).
	adm := rootAdmin(t, ts.URL)
	signedGet := func(path string) *http.Response {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		auth.SignRequest(req, testAK, testSK, "us-east-1", time.Now(), auth.UnsignedPayload)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	resp := signedGet("/uploads/note.txt?x-pinion-transform=upper&x-pinion-param-suffix=%21")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(body) != "HELLO PLUGINS!" || resp.Header.Get("X-Pinion-Transform") != "upper" {
		t.Fatalf("transform: %d %q", resp.StatusCode, body)
	}
	// Unknown transforms and transforms outside their buckets are refused.
	for _, q := range []string{"/uploads/note.txt?x-pinion-transform=nope", "/other/tool.exe?x-pinion-transform=upper"} {
		r := signedGet(q)
		r.Body.Close()
		if r.StatusCode != 400 {
			t.Fatalf("%s: %d", q, r.StatusCode)
		}
	}
	// event-target/v1: a bucket notification to the plugin.
	cfgXML := `<NotificationConfiguration><QueueConfiguration><Queue>arn:pinion:sqs::events:plugin</Queue><Event>s3:ObjectCreated:*</Event></QueueConfiguration></NotificationConfiguration>`
	if err := adm.PutNotification(ctx, "other", []byte(cfgXML)); err != nil {
		t.Fatalf("notification config: %v", err)
	}
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("other"), Key: aws.String("photo.jpg"), Body: strings.NewReader("jpg")}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(logs.String(), "event photo.jpg") {
		if time.Now().After(deadline) {
			t.Fatalf("the event plugin was not called:\n%s", logs.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Admin API: status and reload.
	var st struct {
		Plugins []struct{ Name, State string }
	}
	if err := adm.Admin(ctx, http.MethodGet, "/plugins", nil, nil, &st); err != nil || len(st.Plugins) != 3 {
		t.Fatalf("plugins status: %+v %v", st, err)
	}
	if err := adm.Admin(ctx, http.MethodPost, "/plugins/reload?name=guard", nil, nil, &st); err != nil {
		t.Fatalf("reload: %v", err)
	}
	// An event-target/v1 plugin added after the start is a notification
	// target once the plugins are reloaded, without a restart.
	late := filepath.Join(plugins, "late")
	os.MkdirAll(late, 0o755)
	os.WriteFile(filepath.Join(late, "guest.wasm"), bin, 0o644)
	os.WriteFile(filepath.Join(late, "pinion-plugin.yaml"), []byte("name: late\nversion: 1.0.0\nruntime: wasm\nentry: guest.wasm\napi: event-target/v1\n"), 0o644)
	lateXML := `<NotificationConfiguration><QueueConfiguration><Queue>arn:pinion:sqs::late:plugin</Queue><Event>s3:ObjectCreated:*</Event></QueueConfiguration></NotificationConfiguration>`
	if err := adm.PutNotification(ctx, "other", []byte(lateXML)); err == nil {
		t.Fatal("notification to a plugin not loaded yet was accepted")
	}
	if err := adm.Admin(ctx, http.MethodPost, "/plugins/reload", nil, nil, &st); err != nil {
		t.Fatalf("reload all: %v", err)
	}
	if err := adm.PutNotification(ctx, "other", []byte(lateXML)); err != nil {
		t.Fatalf("notification to a reloaded plugin: %v", err)
	}
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("other"), Key: aws.String("late.jpg"), Body: strings.NewReader("jpg")}); err != nil {
		t.Fatal(err)
	}
	for !strings.Contains(logs.String(), "event late.jpg") {
		if time.Now().After(deadline.Add(10 * time.Second)) {
			t.Fatalf("the plugin added later was not called:\n%s", logs.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestKMSPlugin(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found")
	}
	root := t.TempDir()
	exe := "kmsguest"
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	dir := filepath.Join(root, "plugins", "vault")
	os.MkdirAll(dir, 0o755)
	cmd := exec.Command(gobin, "build", "-o", filepath.Join(dir, exe), ".")
	cmd.Dir = filepath.Join("..", "plugin", "testdata", "grpcguest")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build guest: %v\n%s", err, b)
	}
	os.WriteFile(filepath.Join(dir, "pinion-plugin.yaml"), []byte("name: vault\nversion: 1.0.0\napi: kms/v1\nruntime: grpc\nentry: ./"+exe+"\non_error: fail-closed\n"), 0o644)
	drives := testDrives(t)
	start := func(withPlugin bool) (*httptest.Server, func()) {
		cfg := server.Config{Drives: drives, RootUser: testAK, RootPassword: testSK, Region: "us-east-1",
			Log: slog.New(slog.NewTextHandler(io.Discard, nil)), AllowInsecureSSEC: true}
		if withPlugin {
			cfg.PluginsDir, cfg.KMSPlugin = filepath.Join(root, "plugins"), "vault"
		}
		inst, err := server.New(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(inst.Handler)
		return ts, func() { ts.Close(); inst.Close() }
	}
	ts, stop := start(true)
	ctx := context.Background()
	c := awsClient(t, ts.URL)
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("vaulted")})
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("vaulted"), Key: aws.String("k"), Body: strings.NewReader("top secret"),
		ServerSideEncryption: types.ServerSideEncryptionAes256}); err != nil {
		t.Fatalf("put with the KMS plugin: %v", err)
	}
	out, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("vaulted"), Key: aws.String("k")})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(out.Body)
	if string(b) != "top secret" || out.ServerSideEncryption != types.ServerSideEncryptionAes256 {
		t.Fatalf("get: %q %v", b, out.ServerSideEncryption)
	}
	stop()
	// Without the plugin the object cannot be decrypted.
	ts, stop = start(false)
	defer stop()
	c = awsClient(t, ts.URL)
	if _, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("vaulted"), Key: aws.String("k")}); err == nil {
		t.Fatal("decrypted without the KMS plugin")
	}
}
