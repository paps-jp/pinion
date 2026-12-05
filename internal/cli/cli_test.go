// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type testEnv struct {
	vars map[string]string
}

func (e testEnv) getenv(k string) string { return e.vars[k] }

// startDevServer runs `pinion server --dev` in-process and returns its URL.
func startDevServer(t *testing.T, env testEnv, extra ...string) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	done := make(chan int, 1)
	args := append([]string{"server", "--dev", "--address", "127.0.0.1:0", "--output", "json", "--no-alias"}, extra...)
	go func() {
		done <- Main(args, Env{Stdout: pw, Stderr: io.Discard, Getenv: env.getenv, Ctx: ctx})
		pw.Close()
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("server did not shut down")
		}
	})
	line, err := bufio.NewReader(pr).ReadString('\n')
	if err != nil {
		t.Fatalf("server banner: %v", err)
	}
	go io.Copy(io.Discard, pr)
	var banner struct {
		Status, Endpoint, RootUser, RootPassword string
		ProtectionLevel                          int
	}
	if err := json.Unmarshal([]byte(line), &banner); err != nil || banner.Status != "ready" {
		t.Fatalf("banner %q: %v", line, err)
	}
	if banner.RootUser != devUser || banner.RootPassword != devPassword || banner.ProtectionLevel < 0 {
		t.Fatalf("banner: %+v", banner)
	}
	return banner.Endpoint
}

func run(t *testing.T, env testEnv, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := Main(args, Env{Stdout: &out, Stderr: &errb, Getenv: env.getenv, Ctx: context.Background()})
	return code, out.String(), errb.String()
}

func jsonLines(t *testing.T, s string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("not JSON: %q", l)
		}
		out = append(out, m)
	}
	return out
}

func TestCLIEndToEnd(t *testing.T) {
	seed := t.TempDir()
	os.MkdirAll(filepath.Join(seed, "fixtures", "nested"), 0o755)
	os.WriteFile(filepath.Join(seed, "fixtures", "nested", "a.json"), []byte(`{"a":1}`), 0o644)

	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir()}}
	url := startDevServer(t, env, "--buckets", "ci-artifacts,cache", "--seed", seed)
	env.vars["MC_HOST_t"] = strings.Replace(url, "http://", "http://"+devUser+":"+devPassword+"@", 1)

	// wait
	if code, out, errs := run(t, env, "wait", "--timeout", "5s", url, "--output", "json"); code != 0 || jsonLines(t, out)[0]["status"] != "ready" {
		t.Fatalf("wait: %d %s %s", code, out, errs)
	}
	// buckets from --buckets and --seed
	code, out, _ := run(t, env, "ls", "t", "-o", "json")
	var names []string
	for _, m := range jsonLines(t, out) {
		names = append(names, m["name"].(string))
	}
	if code != 0 || strings.Join(names, ",") != "cache,ci-artifacts,fixtures" {
		t.Fatalf("ls buckets: %d %v", code, names)
	}
	if code, out, _ := run(t, env, "cat", "t/fixtures/nested/a.json"); code != 0 || out != `{"a":1}` {
		t.Fatalf("seeded object: %d %q", code, out)
	}
	// mb / idempotent mb
	if code, _, errs := run(t, env, "mb", "t/photos"); code != 0 {
		t.Fatalf("mb: %s", errs)
	}
	if code, _, errs := run(t, env, "mb", "t/photos", "--output", "json"); code != 1 || !strings.Contains(errs, "BucketAlreadyOwnedByYou") || !strings.Contains(errs, "hint") {
		t.Fatalf("mb existing: %d %s", code, errs)
	}
	if code, _, _ := run(t, env, "mb", "--ignore-existing", "t/photos"); code != 0 {
		t.Fatal("mb --ignore-existing")
	}
	// cp: file, directory (recursive), download, remote copy
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "one.txt"), []byte("one"), 0o644)
	os.MkdirAll(filepath.Join(src, "tree", "sub"), 0o755)
	os.WriteFile(filepath.Join(src, "tree", "x.txt"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(src, "tree", "sub", "y.txt"), []byte("y"), 0o644)
	if code, _, errs := run(t, env, "cp", filepath.Join(src, "one.txt"), "t/photos/"); code != 0 {
		t.Fatalf("cp file: %s", errs)
	}
	if code, _, errs := run(t, env, "cp", "--recursive", filepath.Join(src, "tree"), "t/photos/tree"); code != 0 {
		t.Fatalf("cp -r: %s", errs)
	}
	if code, out, _ := run(t, env, "ls", "--recursive", "t/photos", "--output", "json"); code != 0 || len(jsonLines(t, out)) != 3 {
		t.Fatalf("ls -r: %s", out)
	}
	if code, out, _ := run(t, env, "ls", "t/photos/tree/"); code != 0 || !strings.Contains(out, "PRE") || !strings.Contains(out, "x.txt") {
		t.Fatalf("ls prefix: %s", out)
	}
	dst := t.TempDir()
	if code, _, errs := run(t, env, "cp", "-r", "t/photos/tree/", dst); code != 0 {
		t.Fatalf("download -r: %s", errs)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "sub", "y.txt")); string(b) != "y" {
		t.Fatalf("downloaded content %q", b)
	}
	if code, _, errs := run(t, env, "cp", "t/photos/one.txt", "t/ci-artifacts/copied.txt"); code != 0 {
		t.Fatalf("remote copy: %s", errs)
	}
	if code, out, _ := run(t, env, "stat", "t/ci-artifacts/copied.txt", "-o", "json"); code != 0 || jsonLines(t, out)[0]["size"].(float64) != 3 {
		t.Fatalf("stat: %s", out)
	}
	// rm safety: --recursive needs --force; --dry-run deletes nothing
	if code, _, _ := run(t, env, "rm", "--recursive", "t/photos/tree/"); code != ExitUsage {
		t.Fatalf("rm -r without --force: %d", code)
	}
	if code, out, _ := run(t, env, "rm", "--recursive", "--dry-run", "t/photos/", "-o", "json"); code != 0 || len(jsonLines(t, out)) != 3 {
		t.Fatalf("rm --dry-run: %s", out)
	}
	if code, _, errs := run(t, env, "rb", "t/photos"); code != 1 || !strings.Contains(errs, "BucketNotEmpty") {
		t.Fatalf("rb non-empty: %d %s", code, errs)
	}
	if code, _, errs := run(t, env, "rb", "--force", "t/photos"); code != 0 {
		t.Fatalf("rb --force: %s", errs)
	}
	if code, _, errs := run(t, env, "cat", "t/ci-artifacts/missing"); code != 1 || !strings.Contains(errs, "NoSuchKey") {
		t.Fatalf("cat missing: %d %s", code, errs)
	}
	// usage errors exit with 2
	if code, _, _ := run(t, env, "frobnicate"); code != ExitUsage {
		t.Fatalf("unknown command: %d", code)
	}
	if code, _, _ := run(t, env, "ls", "nosuchalias/b"); code != ExitUsage {
		t.Fatalf("unknown alias: %d", code)
	}
}

func TestAliasCommands(t *testing.T) {
	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir()}}
	if code, _, errs := run(t, env, "alias", "set", "prod", "http://s3.example.test:9000", "AK", "SECRETKEY"); code != 0 {
		t.Fatalf("alias set: %s", errs)
	}
	if code, out, _ := run(t, env, "alias", "ls", "-o", "json"); code != 0 || jsonLines(t, out)[0]["alias"] != "prod" {
		t.Fatalf("alias ls: %s", out)
	}
	st, err := os.Stat(filepath.Join(env.vars["PINION_CONFIG_DIR"], "config.json"))
	if err != nil || st.Size() == 0 {
		t.Fatalf("config not written: %v", err)
	}
	if code, _, errs := run(t, env, "alias", "set", "aws", "https://s3.ap-northeast-1.amazonaws.com", "AK", "SECRETKEY", "--region", "ap-northeast-1"); code != 0 {
		t.Fatalf("alias set --region: %s", errs)
	}
	raw, _ := os.ReadFile(filepath.Join(env.vars["PINION_CONFIG_DIR"], "config.json"))
	if !strings.Contains(string(raw), `"region": "ap-northeast-1"`) {
		t.Fatalf("region not saved: %s", raw)
	}
	if code, out, _ := run(t, env, "alias", "ls"); code != 0 || !strings.Contains(out, "region ap-northeast-1") {
		t.Fatalf("alias ls with a region: %s", out)
	}
	if code, _, _ := run(t, env, "alias", "set", "bad", "http://x.test", "AK", "SK", "--region", "Tokyo 1"); code != ExitUsage {
		t.Fatalf("invalid region: %d", code)
	}
	if code, _, _ := run(t, env, "alias", "rm", "prod"); code != 0 {
		t.Fatal("alias rm")
	}
}

func TestServerFlagParsing(t *testing.T) {
	fl := newFlags()
	addr := fl.String("address", ":9000")
	dev := fl.Bool("dev")
	pos, err := fl.Parse([]string{"/data1", "--address=:9100", "/data2", "--dev"})
	if err != nil || *addr != ":9100" || !*dev || strings.Join(pos, ",") != "/data1,/data2" {
		t.Fatalf("parse: %v %q %v %v", err, *addr, *dev, pos)
	}
	if _, err := fl.Parse([]string{"--nope"}); err == nil {
		t.Fatal("unknown flag accepted")
	}
}

func TestCLIVersioning(t *testing.T) {
	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir()}}
	url := startDevServer(t, env, "--buckets", "docs")
	env.vars["MC_HOST_t"] = strings.Replace(url, "http://", "http://"+devUser+":"+devPassword+"@", 1)
	if code, out, _ := run(t, env, "version", "info", "t/docs", "-o", "json"); code != 0 || jsonLines(t, out)[0]["versioning"] != "Unversioned" {
		t.Fatalf("info: %s", out)
	}
	if code, _, errs := run(t, env, "version", "enable", "t/docs"); code != 0 {
		t.Fatalf("enable: %s", errs)
	}
	f := filepath.Join(t.TempDir(), "a.txt")
	for _, s := range []string{"one", "two"} {
		os.WriteFile(f, []byte(s), 0o644)
		if code, _, errs := run(t, env, "cp", f, "t/docs/a.txt"); code != 0 {
			t.Fatal(errs)
		}
	}
	run(t, env, "rm", "t/docs/a.txt")
	code, out, _ := run(t, env, "ls", "--versions", "t/docs", "-o", "json")
	lines := jsonLines(t, out)
	if code != 0 || len(lines) != 3 || lines[0]["deleteMarker"] != true || lines[0]["isLatest"] != true {
		t.Fatalf("ls --versions: %s", out)
	}
	if code, _, _ := run(t, env, "version", "frobnicate", "t/docs"); code != ExitUsage {
		t.Fatal("bad subcommand accepted")
	}
}

func TestCLIAdmin(t *testing.T) {
	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir(), "BACKUP_PASS": "a long enough passphrase"}}
	url := startDevServer(t, env)
	env.vars["MC_HOST_t"] = strings.Replace(url, "http://", "http://"+devUser+":"+devPassword+"@", 1)
	code, out, errs := run(t, env, "admin", "user", "add", "t", "alice", "--policy", "readonly", "-o", "json")
	if code != 0 {
		t.Fatalf("user add: %s", errs)
	}
	u := jsonLines(t, out)[0]
	if u["accessKey"] != "alice" || len(u["secretKey"].(string)) < 20 {
		t.Fatalf("user add output: %s", out)
	}
	pol := filepath.Join(t.TempDir(), "p.json")
	os.WriteFile(pol, []byte(`{"Statement":[{"Effect":"Allow","Action":"s3:PutObject","Resource":"arn:aws:s3:::*"}]}`), 0o644)
	steps := [][]string{
		{"admin", "policy", "create", "t", "put-anything", pol},
		{"admin", "policy", "attach", "t", "put-anything", "--user", "alice"},
		{"admin", "group", "add", "t", "team", "--members", "alice", "--policy", "readonly"},
		{"admin", "svcacct", "add", "t", "--parent", "alice", "--name", "ci", "--expiry", "1h"},
		{"admin", "user", "disable", "t", "alice"},
		{"admin", "backup-config", "t", "--out", filepath.Join(t.TempDir(), "b.json"), "--passphrase-env", "BACKUP_PASS"},
	}
	for _, s := range steps {
		if code, _, errs := run(t, env, s...); code != 0 {
			t.Fatalf("%v: %s", s, errs)
		}
	}
	code, out, _ = run(t, env, "admin", "user", "info", "t", "alice", "-o", "json")
	info := jsonLines(t, out)[0]
	if code != 0 || info["status"] != "disabled" || len(info["policies"].([]any)) != 2 {
		t.Fatalf("user info: %s", out)
	}
	if code, out, _ := run(t, env, "admin", "svcacct", "ls", "t", "--parent", "alice", "-o", "json"); code != 0 || len(jsonLines(t, out)) != 1 {
		t.Fatalf("svcacct ls: %s", out)
	}
	if code, _, errs := run(t, env, "admin", "policy", "rm", "t", "put-anything"); code != 1 || !strings.Contains(errs, "PolicyInUse") {
		t.Fatalf("remove attached policy: %d %s", code, errs)
	}
	if code, _, _ := run(t, env, "admin", "backup-config", "t", "--out", "x"); code != ExitUsage {
		t.Fatal("backup without passphrase accepted")
	}
	if code, out, _ := run(t, env, "admin", "info", "t", "-o", "json"); code != 0 || jsonLines(t, out)[0]["users"].(float64) != 1 {
		t.Fatalf("admin info: %s", out)
	}
}

func TestCLITrashRestoreStatus(t *testing.T) {
	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir()}}
	url := startDevServer(t, env)
	env.vars["MC_HOST_t"] = strings.Replace(url, "http://", "http://"+devUser+":"+devPassword+"@", 1)
	dir := t.TempDir()
	put := func(key, content string) {
		t.Helper()
		f := filepath.Join(dir, "f")
		os.WriteFile(f, []byte(content), 0o644)
		if code, _, errs := run(t, env, "cp", f, "t/docs/"+key); code != 0 {
			t.Fatal(errs)
		}
	}
	cat := func(key string) (string, int) {
		code, out, _ := run(t, env, "cat", "t/docs/"+key)
		return out, code
	}
	if code, out, errs := run(t, env, "mb", "--trash", "7d", "t/docs"); code != 0 || !strings.Contains(out, "Trash enabled (7 days)") {
		t.Fatalf("mb --trash: %s %s", out, errs)
	}
	put("a.txt", "one")
	put("b.txt", "keep")
	time.Sleep(30 * time.Millisecond)
	when := time.Now().UTC().Format(time.RFC3339Nano)
	time.Sleep(30 * time.Millisecond)
	put("a.txt", "two")
	put("new.txt", "new")
	run(t, env, "rm", "t/docs/b.txt")

	code, out, _ := run(t, env, "restore", "t/docs", "--at", when, "--dry-run", "-o", "json")
	lines := jsonLines(t, out)
	if code != 0 || len(lines) != 4 || lines[3]["changed"].(float64) != 3 {
		t.Fatalf("restore --dry-run: %s", out)
	}
	if got, _ := cat("a.txt"); got != "two" {
		t.Fatalf("dry run changed data: %q", got)
	}
	if code, _, errs := run(t, env, "restore", "t/docs", "--at", when); code != 0 {
		t.Fatalf("restore: %s", errs)
	}
	if got, _ := cat("a.txt"); got != "one" {
		t.Fatalf("a.txt = %q", got)
	}
	if got, _ := cat("b.txt"); got != "keep" {
		t.Fatalf("b.txt = %q", got)
	}
	if _, code := cat("new.txt"); code == 0 {
		t.Fatal("new.txt should not exist at that time")
	}
	if code, out, _ := run(t, env, "trash", "info", "t/docs", "-o", "json"); code != 0 || jsonLines(t, out)[0]["trashDays"].(float64) != 7 {
		t.Fatalf("trash info: %s", out)
	}
	run(t, env, "mb", "t/plain")
	code, out, _ = run(t, env, "status", "t", "-o", "json")
	if code != 0 || !strings.Contains(out, `"trashDays":7`) || !strings.Contains(out, "pinion trash enable t/plain") {
		t.Fatalf("status: %s", out)
	}
	code, out, _ = run(t, env, "status", "t")
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "(keeps deleted/overwritten data recoverable)") != strings.Contains(line, "pinion trash enable") {
			t.Fatalf("status next steps: %s", out)
		}
	}
	if code, _, errs := run(t, env, "lifecycle", "run", "t"); code != 0 {
		t.Fatalf("lifecycle run: %s", errs)
	}
	if code, _, _ := run(t, env, "restore", "t/plain", "--ago", "1h"); code != 1 {
		t.Fatal("restore on an unversioned bucket must fail")
	}
}

func TestCLITLSDoctorApply(t *testing.T) {
	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir(), "CI_SECRET": "ci-secret-value-123"}}
	url := startDevServer(t, env, "--tls")
	if !strings.HasPrefix(url, "https://") {
		t.Fatalf("--tls endpoint: %s", url)
	}
	env.vars["MC_HOST_t"] = strings.Replace(url, "https://", "https://"+devUser+":"+devPassword+"@", 1)
	if code, _, errs := run(t, env, "ls", "t"); code == 0 {
		t.Fatalf("self-signed certificate accepted without trust: %s", errs)
	}
	if code, _, errs := run(t, env, "--insecure", "wait", "--timeout", "5s", url); code != 0 {
		t.Fatalf("wait --insecure: %s", errs)
	}
	ca := filepath.Join(env.vars["PINION_CONFIG_DIR"], "certs-dev", "public.crt")
	if code, _, errs := run(t, env, "wait", "--ca", ca, "--timeout", "5s", url); code != 0 {
		t.Fatalf("wait --ca: %s", errs)
	}
	// An alias's CA is trusted by wait (the image's health check waits on the
	// "local" alias).
	if code, _, errs := run(t, env, "alias", "set", "tl", url, devUser, devPassword, "--ca", ca); code != 0 {
		t.Fatalf("alias set: %s", errs)
	}
	if code, _, errs := run(t, env, "wait", "--timeout", "5s", "tl"); code != 0 {
		t.Fatalf("wait ALIAS with the alias's CA: %s", errs)
	}

	// doctor
	_, out, errs := run(t, env, "--insecure", "doctor", "t", "--data-dir", t.TempDir(), "-o", "json")
	status := map[string]string{}
	for _, c := range jsonLines(t, out) {
		status[c["check"].(string)] = c["status"].(string)
		// The free space of the machine running the tests is not under test.
		if c["status"] == "fail" && c["check"] != "disk-space" {
			t.Errorf("doctor check failed: %v (%s)", c, errs)
		}
	}
	for k, want := range map[string]string{"reachable": "ok", "auth": "ok", "tls": "ok", "clock": "ok", "protection": "warn", "data-dir": "ok", "iam": "warn"} {
		if status[k] != want {
			t.Errorf("doctor %s = %q, want %q (%s)", k, status[k], want, out)
		}
	}

	// apply / diff
	cfg := filepath.Join(t.TempDir(), "pinion.yaml")
	writeCfg := func(cors string) {
		os.WriteFile(cfg, []byte(`version: 1
policies:
  - name: ci-write
    document:
      Version: "2012-10-17"
      Statement:
        - Effect: Allow
          Action: ["s3:PutObject", "s3:GetObject"]
          Resource: ["arn:aws:s3:::artifacts/*"]
users:
  - accessKey: ci-bot
    secretKeyEnv: CI_SECRET
    policies: [ci-write]
groups:
  - name: readers
    members: [ci-bot]
    policies: [readonly]
buckets:
  - name: artifacts
    trash: 7d
    lifecycle:
      - id: ci-cleanup
        prefix: ci/
        expireDays: 14
  - name: site
    policy: public-read
    cors:
      - origins: [`+cors+`]
        methods: [GET]
`), 0o644)
	}
	writeCfg("https://app.example.test")
	code, out, errs := run(t, env, "--insecure", "diff", "-f", cfg, "t", "-o", "json")
	lines := jsonLines(t, out)
	if code != 0 || lines[len(lines)-1]["changes"].(float64) < 8 {
		t.Fatalf("diff: %s %s", out, errs)
	}
	if code, out, errs := run(t, env, "--insecure", "apply", "-f", cfg, "t"); code != 0 || !strings.Contains(out, "change(s) applied") {
		t.Fatalf("apply: %s %s", out, errs)
	}
	code, out, _ = run(t, env, "--insecure", "apply", "-f", cfg, "t", "-o", "json")
	lines = jsonLines(t, out)
	if code != 0 || lines[len(lines)-1]["changes"].(float64) != 0 {
		t.Fatalf("second apply is not a no-op: %s", out)
	}
	writeCfg("https://other.example.test")
	code, out, _ = run(t, env, "--insecure", "diff", "-f", cfg, "t", "-o", "json")
	lines = jsonLines(t, out)
	if code != 0 || len(lines) != 2 || lines[0]["type"] != "cors" {
		t.Fatalf("diff after edit: %s", out)
	}
	if code, out, _ := run(t, env, "--insecure", "trash", "info", "t/artifacts", "-o", "json"); code != 0 || jsonLines(t, out)[0]["trashDays"].(float64) != 7 {
		t.Fatalf("trash from apply: %s", out)
	}
	if code, out, _ := run(t, env, "--insecure", "admin", "user", "info", "t", "ci-bot", "-o", "json"); code != 0 || !strings.Contains(out, "ci-write") {
		t.Fatalf("user from apply: %s", out)
	}
	if code, _, errs := run(t, env, "--insecure", "apply", "-f", cfg+".missing", "t"); code == 0 {
		t.Fatalf("missing file accepted: %s", errs)
	}
}

func TestCLIEventsAndPlugins(t *testing.T) {
	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir(),
		"PINION_NOTIFY_WEBHOOK_ENABLE_CI": "on", "PINION_NOTIFY_WEBHOOK_ENDPOINT_CI": "http://127.0.0.1:1/never"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pr, pw := io.Pipe()
	go Main([]string{"server", "--dev", "--address", "127.0.0.1:0", "--output", "json", "--no-alias", "--buckets", "media"},
		Env{Stdout: pw, Stderr: io.Discard, Getenv: env.getenv, Ctx: ctx, Environ: func() []string {
			var out []string
			for k, v := range env.vars {
				out = append(out, k+"="+v)
			}
			return out
		}})
	line, _ := bufio.NewReader(pr).ReadString('\n')
	go io.Copy(io.Discard, pr)
	var banner struct{ Endpoint string }
	json.Unmarshal([]byte(line), &banner)
	env.vars["MC_HOST_t"] = strings.Replace(banner.Endpoint, "http://", "http://"+devUser+":"+devPassword+"@", 1)

	if code, _, errs := run(t, env, "events", "add", "t/media", "ci", "--event", "put", "--suffix", ".jpg", "--id", "jpgs"); code != 0 {
		t.Fatalf("events add: %s", errs)
	}
	if code, _, errs := run(t, env, "events", "add", "t/media", "nope"); code != 1 || !strings.Contains(errs, "does not exist") {
		t.Fatalf("unknown target: %d %s", code, errs)
	}
	code, out, _ := run(t, env, "events", "ls", "t/media", "-o", "json")
	if code != 0 || len(jsonLines(t, out)) != 1 || !strings.Contains(out, "arn:pinion:sqs::ci:webhook") {
		t.Fatalf("events ls: %s", out)
	}
	if code, out, _ := run(t, env, "events", "targets", "t", "-o", "json"); code != 0 || !strings.Contains(out, `"id":"ci"`) {
		t.Fatalf("events targets: %s", out)
	}
	if code, _, errs := run(t, env, "events", "rm", "t/media", "--id", "jpgs"); code != 0 {
		t.Fatalf("events rm: %s", errs)
	}

	// Plugin manifests.
	dir := t.TempDir()
	good := filepath.Join(dir, "pinion-plugin.yaml")
	os.WriteFile(good, []byte("name: thumbnail\nversion: 1.0.0\napi: transform/v1\nruntime: webhook\nentry: https://hooks.example.test/thumb\npermissions:\n  buckets: [\"images/*\"]\nlimits: {memory: 64MiB, timeout: 2s}\non_error: fail-open\n"), 0o644)
	if code, out, errs := run(t, env, "plugin", "validate", good); code != 0 || !strings.Contains(out, "is valid") {
		t.Fatalf("validate good: %s %s", out, errs)
	}
	bad := filepath.Join(dir, "bad.yaml")
	os.WriteFile(bad, []byte("name: X\nversion: one\napi: nope/v9\nruntime: wasm\nentry: plugin.wasm\nlimits: {timeout: soon}\n"), 0o644)
	code, out, _ = run(t, env, "plugin", "validate", bad, "-o", "json")
	if code != 1 || strings.Count(out, `"severity":"error"`) < 4 {
		t.Fatalf("validate bad: %d %s", code, out)
	}

	// CLI plugins: pinion-<name> on PATH.
	script, content := filepath.Join(dir, "pinion-hello"), "#!/bin/sh\necho \"hello from plugin $1 ($PINION_PLUGIN_API)\"\n"
	if runtime.GOOS == "windows" {
		script, content = filepath.Join(dir, "pinion-hello.cmd"), "@echo hello from plugin %1 (%PINION_PLUGIN_API%)\r\n"
	}
	os.WriteFile(script, []byte(content), 0o755)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	env.vars["PATH"] = os.Getenv("PATH")
	if code, out, errs := run(t, env, "hello", "world"); code != 0 || !strings.Contains(out, "hello from plugin world (cli/v1)") {
		t.Fatalf("external plugin: %d %q %s", code, out, errs)
	}
	if code, out, _ := run(t, env, "plugin", "list"); code != 0 || !strings.Contains(out, "pinion hello") {
		t.Fatalf("plugin list: %s", out)
	}
}

func mcpSession(t *testing.T, env testEnv, args []string, reqs ...string) []map[string]any {
	t.Helper()
	var out bytes.Buffer
	in := strings.NewReader(strings.Join(reqs, "\n") + "\n")
	code := Main(args, Env{Stdin: in, Stdout: &out, Stderr: io.Discard, Getenv: env.getenv, Ctx: context.Background()})
	if code != 0 {
		t.Fatalf("mcp exited %d", code)
	}
	return jsonLines(t, out.String())
}

func TestCLIMCP(t *testing.T) {
	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir()}}
	url := startDevServer(t, env, "--buckets", "notes")
	env.vars["MC_HOST_t"] = strings.Replace(url, "http://", "http://"+devUser+":"+devPassword+"@", 1)
	f := filepath.Join(t.TempDir(), "a.md")
	os.WriteFile(f, []byte("# 議事録\nhello"), 0o644)
	run(t, env, "cp", f, "t/notes/docs/a.md")

	res := mcpSession(t, env, []string{"mcp", "t"},
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_objects","arguments":{"bucket":"notes","prefix":"docs/"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_object_text","arguments":{"bucket":"notes","key":"docs/a.md"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"delete_object","arguments":{"bucket":"notes","key":"docs/a.md","confirm":true}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"get_object_text","arguments":{"bucket":"notes","key":"missing"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"nope"}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"presign_get","arguments":{"bucket":"notes","key":"docs/a.md","expiresSeconds":60}}}`,
	)
	if len(res) != 8 { // the notification gets no response
		t.Fatalf("responses: %d %v", len(res), res)
	}
	init := res[0]["result"].(map[string]any)
	if init["protocolVersion"] != "2025-06-18" || !strings.Contains(init["instructions"].(string), "Read-only") {
		t.Fatalf("initialize: %v", init)
	}
	var names []string
	for _, tl := range res[1]["result"].(map[string]any)["tools"].([]any) {
		m := tl.(map[string]any)
		names = append(names, m["name"].(string))
		if m["annotations"].(map[string]any)["readOnlyHint"] != true {
			t.Fatalf("read-only server lists a write tool: %v", m["name"])
		}
	}
	if strings.Contains(strings.Join(names, ","), "delete_object") || !strings.Contains(strings.Join(names, ","), "list_objects") {
		t.Fatalf("tools: %v", names)
	}
	text := func(r map[string]any) (string, bool) {
		rr := r["result"].(map[string]any)
		return rr["content"].([]any)[0].(map[string]any)["text"].(string), rr["isError"].(bool)
	}
	if s, isErr := text(res[2]); isErr || !strings.Contains(s, "docs/a.md") {
		t.Fatalf("list_objects: %s", s)
	}
	if s, isErr := text(res[3]); isErr || s != "# 議事録\nhello" {
		t.Fatalf("get_object_text: %q", s)
	}
	if res[4]["error"] == nil {
		t.Fatalf("delete on a read-only server must fail: %v", res[4])
	}
	if s, isErr := text(res[5]); !isErr || !strings.Contains(s, "NoSuchKey") {
		t.Fatalf("missing object: %q", s)
	}
	if res[6]["error"].(map[string]any)["code"].(float64) != -32601 {
		t.Fatalf("unknown method: %v", res[6])
	}
	if s, isErr := text(res[7]); isErr || !strings.Contains(s, "X-Amz-Signature=") {
		t.Fatalf("presign: %q", s)
	}

	// With --allow-write, an agent's writes wait for a person's approval.
	code, out, errs := run(t, env, "admin", "user", "add", "t", "agent", "--policy", "readwrite", "-o", "json")
	if code != 0 {
		t.Fatalf("user add: %s", errs)
	}
	agent := jsonLines(t, out)[0]
	env.vars["MC_HOST_ag"] = strings.Replace(url, "http://", "http://agent:"+agent["secretKey"].(string)+"@", 1)
	res = mcpSession(t, env, []string{"mcp", "ag", "--allow-write", "--session", "run-42"},
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delete_object","arguments":{"bucket":"notes","key":"docs/a.md"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"put_object_text","arguments":{"bucket":"notes","key":"agent/out.txt","text":"done"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"delete_object","arguments":{"bucket":"notes","key":"missing.txt"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"search_objects","arguments":{"query":"key^docs/ size<1KB"}}}`,
	)
	approvalID := func(r map[string]any) string {
		s, isErr := text(r)
		if isErr || !strings.HasPrefix(s, "Approval required (apr-") {
			t.Fatalf("expected an approval request: %q", s)
		}
		return r["result"].(map[string]any)["structuredContent"].(map[string]any)["id"].(string)
	}
	delID, putID := approvalID(res[0]), approvalID(res[1])
	if s, isErr := text(res[2]); !isErr || !strings.Contains(s, "InvalidPlan") {
		t.Fatalf("plan of a missing object: %q", s)
	}
	if s, isErr := text(res[3]); isErr || !strings.Contains(s, "docs/a.md") {
		t.Fatalf("search_objects: %q", s)
	}
	if code, _, _ := run(t, env, "cat", "t/notes/docs/a.md"); code != 0 {
		t.Fatal("deleted before approval")
	}
	code, out, _ = run(t, env, "mcp", "approvals", "t", "--status", "pending")
	if code != 0 || !strings.Contains(out, delID) || !strings.Contains(out, putID) || !strings.Contains(out, "agent") {
		t.Fatalf("approvals: %s", out)
	}
	// The agent cannot approve its own requests.
	if code, _, errs := run(t, env, "mcp", "approve", "ag", putID); code == 0 || !strings.Contains(errs, "AccessDenied") {
		t.Fatalf("agent approved itself: %d %s", code, errs)
	}
	if code, out, errs := run(t, env, "mcp", "approve", "t", putID); code != 0 || !strings.Contains(out, "done") {
		t.Fatalf("approve: %s %s", out, errs)
	}
	if code, out, _ := run(t, env, "cat", "t/notes/agent/out.txt"); code != 0 || out != "done" {
		t.Fatalf("approved write: %q", out)
	}
	if code, out, _ := run(t, env, "mcp", "reject", "t", delID); code != 0 || !strings.Contains(out, "rejected") {
		t.Fatalf("reject: %s", out)
	}
	if code, _, errs := run(t, env, "mcp", "approve", "t", delID); code == 0 || !strings.Contains(errs, "ApprovalDecided") {
		t.Fatalf("approve after reject: %s", errs)
	}
	if code, _, _ := run(t, env, "cat", "t/notes/docs/a.md"); code != 0 {
		t.Fatal("rejected delete ran")
	}
	res = mcpSession(t, env, []string{"mcp", "ag", "--allow-write"},
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"approval_status","arguments":{"id":"`+putID+`"}}}`)
	if s, _ := text(res[0]); !strings.Contains(s, `"status": "done"`) || !strings.Contains(s, "run-42") {
		t.Fatalf("approval_status: %s", s)
	}
	// --no-approval runs writes directly, on development servers only.
	res = mcpSession(t, env, []string{"mcp", "ag", "--allow-write", "--no-approval"},
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delete_object","arguments":{"bucket":"notes","key":"docs/a.md"}}}`)
	if s, isErr := text(res[0]); isErr || !strings.HasPrefix(s, "Deleted") {
		t.Fatalf("direct delete: %q", s)
	}
	// pinion search
	if code, out, errs := run(t, env, "search", "t/notes", "key^agent/"); code != 0 || !strings.Contains(out, "notes/agent/out.txt") || strings.Contains(out, "docs/") {
		t.Fatalf("search: %s %s", out, errs)
	}
	if code, _, errs := run(t, env, "search", "t", "size>>1"); code == 0 || !strings.Contains(errs, "InvalidQuery") {
		t.Fatalf("bad query: %s", errs)
	}
}

func TestCLIHealVerifyChaos(t *testing.T) {
	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir()}}
	base := t.TempDir()
	var drives []string
	for i := 1; i <= 4; i++ {
		drives = append(drives, filepath.Join(base, "disk"+string(rune('0'+i))))
	}
	url := startDevServer(t, env, drives...)
	env.vars["MC_HOST_t"] = strings.Replace(url, "http://", "http://"+devUser+":"+devPassword+"@", 1)
	src := filepath.Join(t.TempDir(), "f.bin")
	os.WriteFile(src, bytes.Repeat([]byte("pinion heal "), 200000), 0o644)
	for _, s := range [][]string{{"mb", "t/data"}, {"cp", src, "t/data/a.bin"}, {"cp", src, "t/data/b.bin"}} {
		if code, _, errs := run(t, env, s...); code != 0 {
			t.Fatalf("%v: %s", s, errs)
		}
	}
	// Kill a drive: data is still served; revive it.
	if code, out, errs := run(t, env, "chaos", "kill-drive", "t", "node1/d1"); code != 0 || !strings.Contains(out, "offline") {
		t.Fatalf("kill: %s %s", out, errs)
	}
	if code, out, _ := run(t, env, "cat", "t/data/a.bin"); code != 0 || len(out) != 12*200000 {
		t.Fatalf("cat with a dead drive: %d %d", code, len(out))
	}
	code, out, _ := run(t, env, "chaos", "status", "t", "-o", "json")
	if code != 0 || !strings.Contains(out, `"mode":"offline"`) {
		t.Fatalf("status: %s", out)
	}
	run(t, env, "chaos", "revive", "t", "d1")
	// Corrupt a drive: verify reports it (exit 1), heal repairs it.
	if code, out, errs := run(t, env, "chaos", "corrupt", "t", "d2", "--count", "5", "-o", "json"); code != 0 || jsonLines(t, out)[0]["corruptedFiles"].(float64) != 2 {
		t.Fatalf("corrupt: %s %s", out, errs)
	}
	code, out, errs := run(t, env, "verify", "t/data", "-o", "json")
	if code != ExitError || !strings.Contains(errs, "damaged") {
		t.Fatalf("verify damaged: %d %s %s", code, out, errs)
	}
	if j := jsonLines(t, out)[0]; j["counts"].(map[string]any)["damaged"].(float64) != 2 {
		t.Fatalf("verify counts: %s", out)
	}
	if code, out, errs := run(t, env, "admin", "heal", "t", "--deep"); code != 0 || !strings.Contains(out, "healed=2") {
		t.Fatalf("heal: %s %s", out, errs)
	}
	if code, out, errs := run(t, env, "verify", "t"); code != 0 || !strings.Contains(out, "intact") {
		t.Fatalf("verify after heal: %s %s", out, errs)
	}
	if code, out, _ := run(t, env, "admin", "info", "t", "-o", "json"); code != 0 || !strings.Contains(out, `"driveStatus"`) {
		t.Fatalf("info: %s", out)
	}
}

func TestCLIVerifySingleDrive(t *testing.T) {
	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir()}}
	dir := t.TempDir()
	url := startDevServer(t, env, dir)
	env.vars["MC_HOST_t"] = strings.Replace(url, "http://", "http://"+devUser+":"+devPassword+"@", 1)
	src := filepath.Join(t.TempDir(), "f.txt")
	os.WriteFile(src, []byte("hello verify"), 0o644)
	run(t, env, "mb", "t/vbk")
	run(t, env, "cp", src, "t/vbk/f.txt")
	if code, out, errs := run(t, env, "verify", "t"); code != 0 {
		t.Fatalf("verify: %s %s", out, errs)
	}
	// The small object is stored inline in meta.json: damage its data
	// ("hello verify" in base64 becomes "hello VERIFY").
	damaged := 0
	filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.Name() == "meta.json" {
			raw, _ := os.ReadFile(p)
			if bad := strings.Replace(string(raw), "aGVsbG8gdmVyaWZ5", "aGVsbG8gVkVSSUZZ", 1); bad != string(raw) {
				os.WriteFile(p, []byte(bad), 0o644)
				damaged++
			}
		}
		return nil
	})
	if damaged != 1 {
		t.Fatalf("inline data found in %d meta.json files", damaged)
	}
	if code, out, errs := run(t, env, "verify", "t"); code != ExitError || !strings.Contains(errs, "damaged") {
		t.Fatalf("verify bitrot on a single drive: %d %s %s", code, out, errs)
	}
	if code, _, errs := run(t, env, "chaos", "kill-drive", "t", "d1"); code != ExitError || !strings.Contains(errs, "ChaosDisabled") {
		t.Fatalf("chaos on a single drive: %d %s", code, errs)
	}
}

func TestCLIDevCluster(t *testing.T) {
	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir()}}
	ctx, cancel := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	done := make(chan int, 1)
	go func() {
		done <- Main([]string{"dev", "--nodes", "3", "--drives", "2", "--address", "127.0.0.1:0", "--console-address", "off", "--no-alias", "-o", "json"},
			Env{Stdout: pw, Stderr: io.Discard, Getenv: env.getenv, Ctx: ctx})
		pw.Close()
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Error("dev cluster did not stop")
		}
	}()
	line, err := bufio.NewReader(pr).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	go io.Copy(io.Discard, pr)
	var banner struct {
		Status   string
		Endpoint string
		Nodes    []string
	}
	if err := json.Unmarshal([]byte(line), &banner); err != nil || banner.Status != "ready" || len(banner.Nodes) != 3 {
		t.Fatalf("banner %q: %v", line, err)
	}
	env.vars["MC_HOST_d"] = strings.Replace(banner.Endpoint, "http://", "http://"+devUser+":"+devPassword+"@", 1)
	env.vars["MC_HOST_d3"] = strings.Replace(banner.Nodes[2], "http://", "http://"+devUser+":"+devPassword+"@", 1)
	src := filepath.Join(t.TempDir(), "x.txt")
	os.WriteFile(src, []byte("dev cluster"), 0o644)
	for _, s := range [][]string{{"mb", "d/devb"}, {"cp", src, "d3/devb/x.txt"}, {"chaos", "kill-drive", "d", "node3/d1"}} {
		if code, _, errs := run(t, env, s...); code != 0 {
			t.Fatalf("%v: %s", s, errs)
		}
	}
	if code, out, errs := run(t, env, "cat", "d/devb/x.txt"); code != 0 || out != "dev cluster" {
		t.Fatalf("cat: %q %s", out, errs)
	}
	if code, out, errs := run(t, env, "cluster", "status", "d", "-o", "json"); code != 0 || !strings.Contains(out, `"leader"`) {
		t.Fatalf("cluster status: %s %s", out, errs)
	}
}

func TestCLIObjectLock(t *testing.T) {
	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir()}}
	url := startDevServer(t, env)
	env.vars["MC_HOST_t"] = strings.Replace(url, "http://", "http://"+devUser+":"+devPassword+"@", 1)
	src := filepath.Join(t.TempDir(), "r.txt")
	os.WriteFile(src, []byte("record"), 0o644)
	if code, out, errs := run(t, env, "mb", "t/records", "--lock", "compliance:1d"); code != 0 || !strings.Contains(out, "COMPLIANCE 1d") {
		t.Fatalf("mb --lock: %s %s", out, errs)
	}
	if code, _, errs := run(t, env, "cp", src, "t/records/r.txt"); code != 0 {
		t.Fatal(errs)
	}
	code, out, errs := run(t, env, "retention", "info", "t/records/r.txt", "-o", "json")
	if code != 0 || jsonLines(t, out)[0]["mode"] != "COMPLIANCE" {
		t.Fatalf("retention info: %s %s", out, errs)
	}
	if code, _, errs := run(t, env, "retention", "clear", "t/records/r.txt", "--bypass"); code != ExitError || !strings.Contains(errs, "AccessDenied") {
		t.Fatalf("clear compliance retention: %d %s", code, errs)
	}
	if code, _, errs := run(t, env, "legalhold", "on", "t/records/r.txt"); code != 0 {
		t.Fatal(errs)
	}
	if code, out, _ := run(t, env, "retention", "info", "t/records/r.txt"); code != 0 || !strings.Contains(out, "legal hold ON") {
		t.Fatalf("retention info with legal hold: %s", out)
	}
	if code, out, _ := run(t, env, "lock", "info", "t/records"); code != 0 || !strings.Contains(out, "COMPLIANCE 1d") {
		t.Fatalf("lock info: %s", out)
	}
	if code, out, _ := run(t, env, "status", "t"); code != 0 || !strings.Contains(out, "COMPLIANCE 1d") {
		t.Fatalf("status: %s", out)
	}
	if code, _, errs := run(t, env, "mb", "t/bad", "--lock", "forever:1d"); code != ExitUsage {
		t.Fatalf("bad lock spec: %d %s", code, errs)
	}
}

func TestCLIEncryption(t *testing.T) {
	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir(),
		"MINIO_KMS_SECRET_KEY": "cli-key:MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="}}
	url := startDevServer(t, env)
	env.vars["MC_HOST_t"] = strings.Replace(url, "http://", "http://"+devUser+":"+devPassword+"@", 1)
	if code, out, errs := run(t, env, "admin", "kms", "status", "t"); code != 0 || !strings.Contains(out, "default key cli-key") {
		t.Fatalf("kms status: %s %s", out, errs)
	}
	src := filepath.Join(t.TempDir(), "s.txt")
	os.WriteFile(src, []byte("encrypted at rest"), 0o644)
	for _, s := range [][]string{
		{"admin", "kms", "key", "create", "t", "team-a"},
		{"mb", "t/enc"},
		{"encrypt", "set", "t/enc", "kms:team-a"},
		{"cp", src, "t/enc/s.txt"},
	} {
		if code, _, errs := run(t, env, s...); code != 0 {
			t.Fatalf("%v: %s", s, errs)
		}
	}
	if code, out, _ := run(t, env, "encrypt", "info", "t/enc"); code != 0 || !strings.Contains(out, "SSE-KMS (key team-a)") {
		t.Fatalf("encrypt info: %s", out)
	}
	if code, out, _ := run(t, env, "cat", "t/enc/s.txt"); code != 0 || out != "encrypted at rest" {
		t.Fatalf("cat: %q", out)
	}
	if code, _, errs := run(t, env, "encrypt", "set", "t/enc", "kms:nope"); code != ExitError || !strings.Contains(errs, "InvalidArgument") {
		t.Fatalf("unknown key: %s", errs)
	}
}

func TestCLIReplication(t *testing.T) {
	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir()}}
	srcURL := startDevServer(t, env)
	dstURL := startDevServer(t, env)
	env.vars["MC_HOST_src"] = strings.Replace(srcURL, "http://", "http://"+devUser+":"+devPassword+"@", 1)
	env.vars["MC_HOST_dst"] = strings.Replace(dstURL, "http://", "http://"+devUser+":"+devPassword+"@", 1)
	f := filepath.Join(t.TempDir(), "r.txt")
	os.WriteFile(f, []byte("to the other site"), 0o644)
	for _, s := range [][]string{{"mb", "src/prod"}, {"mb", "dst/drsite"}, {"replicate", "add", "src/prod", "--to", "dst/drsite", "--delete-markers"}, {"cp", f, "src/prod/r.txt"}} {
		if code, _, errs := run(t, env, s...); code != 0 {
			t.Fatalf("%v: %s", s, errs)
		}
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		code, out, _ := run(t, env, "cat", "dst/drsite/r.txt")
		if code == 0 && out == "to the other site" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("object not replicated")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if code, out, errs := run(t, env, "replicate", "status", "src"); code != 0 || !strings.Contains(out, "dst-drsite") {
		t.Fatalf("status: %s %s", out, errs)
	}
	if code, out, errs := run(t, env, "verify", "--replica", "src/prod"); code != 0 || !strings.Contains(out, "matches its replica") {
		t.Fatalf("verify --replica: %s %s", out, errs)
	}
	if code, out, _ := run(t, env, "replicate", "ls", "src/prod"); code != 0 || !strings.Contains(out, "target dst-drsite bucket drsite") {
		t.Fatalf("ls: %s", out)
	}

	// resync: the options reach the server, and a short one answers with
	// what it queued.
	if code, out, errs := run(t, env, "replicate", "resync", "src/prod", "--status", "pending,failed", "--prefix", "r", "--since", "1h"); code != 0 ||
		!strings.Contains(out, "0 version(s) of `src/prod` queued") {
		t.Fatalf("resync of what is not sent yet: %d %s %s", code, out, errs)
	}
	if code, out, errs := run(t, env, "replicate", "resync", "src/prod", "--all", "--since", "2000-01-01"); code != 0 ||
		!strings.Contains(out, "1 version(s) of `src/prod` queued") {
		t.Fatalf("resync --all: %d %s %s", code, out, errs)
	}
	if code, out, errs := run(t, env, "replicate", "resync", "src/prod", "--all", "--prefix", "elsewhere/", "-o", "json"); code != 0 {
		t.Fatalf("resync -o json: %d %s %s", code, out, errs)
	} else if l := jsonLines(t, out); l[0]["bucket"] != "prod" || l[0]["state"] != "finished" || l[0]["queued"].(float64) != 0 || l[0]["prefix"] != "elsewhere/" {
		t.Fatalf("resync -o json: %s", out)
	}
	if code, out, errs := run(t, env, "replicate", "status", "src"); code != 0 || !strings.Contains(out, "resync of prod: finished, 0 key(s) looked at, 0 version(s) queued") {
		t.Fatalf("status after a resync: %s %s", out, errs)
	}
	for _, bad := range [][]string{{"--status", "sent"}, {"--since", "soon"}, {"--since", "-3h"}} {
		if code, _, errs := run(t, env, append([]string{"replicate", "resync", "src/prod"}, bad...)...); code != ExitUsage {
			t.Fatalf("resync %v: %d %s, want a usage error", bad, code, errs)
		}
	}
	if code, _, errs := run(t, env, "replicate", "resync", "src/prod", "--all", "--status", "failed"); code != ExitError || !strings.Contains(errs, "cannot be used together") {
		t.Fatalf("resync --all --status: %d %s", code, errs)
	}
	if code, _, errs := run(t, env, "replicate", "resync", "src/prod", "--stop"); code != ExitError || !strings.Contains(errs, "no resync of bucket prod is running") {
		t.Fatalf("resync --stop without a resync: %d %s", code, errs)
	}
	if code, _, errs := run(t, env, "replicate", "resync", "src"); code != ExitUsage {
		t.Fatalf("resync without a bucket: %d %s", code, errs)
	}
}

func TestSinceTime(t *testing.T) {
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"2026-01-31T08:00:00+09:00": time.Date(2026, 1, 30, 23, 0, 0, 0, time.UTC),
		"2026-01-31":                time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC),
		"72h":                       time.Date(2026, 3, 7, 12, 0, 0, 0, time.UTC),
		"90m":                       time.Date(2026, 3, 10, 10, 30, 0, 0, time.UTC),
	} {
		if got, err := sinceTime(in, now); err != nil || !got.Equal(want) {
			t.Errorf("sinceTime(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "soon", "-3h", "0s", "3 days", "2026-13-01"} {
		if got, err := sinceTime(in, now); err == nil {
			t.Errorf("sinceTime(%q) = %v, want an error", in, got)
		}
	}
}

func TestCLIQuota(t *testing.T) {
	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir()}}
	url := startDevServer(t, env)
	env.vars["MC_HOST_t"] = strings.Replace(url, "http://", "http://"+devUser+":"+devPassword+"@", 1)
	dir := t.TempDir()
	f := filepath.Join(dir, "f")
	os.WriteFile(f, make([]byte, 600), 0o644)
	if code, _, errs := run(t, env, "mb", "t/quota"); code != 0 {
		t.Fatal(errs)
	}
	if code, out, errs := run(t, env, "quota", "set", "t/quota", "--size", "1KiB"); code != 0 || !strings.Contains(out, "quota 1.0KiB") {
		t.Fatalf("quota set: %d %s %s", code, out, errs)
	}
	if code, _, errs := run(t, env, "cp", f, "t/quota/a"); code != 0 {
		t.Fatal(errs)
	}
	code, _, errs := run(t, env, "cp", f, "t/quota/b")
	if code != 1 || !strings.Contains(errs, "BucketQuotaExceeded") {
		t.Fatalf("over quota: %d %s", code, errs)
	}
	code, out, _ := run(t, env, "quota", "info", "t/quota", "-o", "json")
	if l := jsonLines(t, out); code != 0 || l[0]["size"].(float64) != 1024 || l[0]["used"].(float64) != 600 {
		t.Fatalf("quota info: %s", out)
	}
	// pinion apply plans and removes the quota.
	yaml := filepath.Join(dir, "pinion.yaml")
	os.WriteFile(yaml, []byte("version: 1\nbuckets:\n  - name: quota\n    quota: none\n"), 0o644)
	if code, out, errs := run(t, env, "diff", "-f", yaml, "t"); !strings.Contains(out, "1.0KiB -> none") {
		t.Fatalf("diff: %d %s %s", code, out, errs)
	}
	if code, _, errs := run(t, env, "apply", "-f", yaml, "t"); code != 0 {
		t.Fatalf("apply: %s", errs)
	}
	if code, _, errs := run(t, env, "cp", f, "t/quota/b"); code != 0 {
		t.Fatalf("after removing the quota: %s", errs)
	}
	if code, _, _ := run(t, env, "quota", "set", "t/quota", "--size", "0"); code != 2 {
		t.Fatalf("zero size: exit %d", code)
	}
}
