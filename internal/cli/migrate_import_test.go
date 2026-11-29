// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/minioformat/minioformattest"
	"github.com/paps-jp/pinion/internal/storage/overlay"
)

// TestMigrateImport imports the captured 4-drive MinIO deployment (two of its
// drives missing) into a Pinion dev server with the full version history,
// and compares every version with what MinIO served over S3.
func TestMigrateImport(t *testing.T) {
	capture := filepath.Join(minioformattest.Dir(t), "obs4")
	manifest := minioformattest.Manifest(t, capture)
	drives := minioformattest.Drives(t, capture)

	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir()}}
	url := startDevServer(t, env)
	env.vars["MC_HOST_t"] = strings.Replace(url, "http://", "http://"+devUser+":"+devPassword+"@", 1)

	// The plan sees the buckets and their settings.
	code, out, errs := run(t, env, append([]string{"migrate", "import", "--plan"}, append(drives[:2], "t")...)...)
	if code != 0 || !strings.Contains(out, "obsv") || !strings.Contains(out, "obslock") || !strings.Contains(errs, "2 missing") ||
		!strings.Contains(errs, "scanned  obs (1/3): 26 objects") || strings.Contains(out, "scanned") {
		t.Fatalf("plan: %d\n%s\n%s", code, out, errs)
	}
	t.Logf("plan output:\n%s", out)
	// Drives can be given with ellipses.
	pattern := filepath.Join(filepath.Dir(drives[0]), "d{1...2}")
	code, out, errs = run(t, env, "migrate", "import", pattern, "t", "--versions", "all")
	if code != 0 {
		t.Fatalf("import: %d\n%s\n%s", code, out, errs)
	}
	t.Logf("import output:\n%s\n%s", out, errs)
	if !strings.Contains(out, "failed 0") {
		t.Fatalf("import summary: %s", out)
	}

	c, err := client.New(url, devUser, devPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, bucket := range []string{"obs", "obsv", "obslock"} {
		// The target history has the same shape: same number of versions
		// per key, delete markers in the same places (new version IDs).
		got := map[string][]client.Version{}
		if err := c.ListVersions(ctx, bucket, "", func(v client.Version) error {
			got[v.Key] = append(got[v.Key], v)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		want := map[string][]minioformattest.Object{}
		for _, o := range manifest {
			if o.Bucket == bucket {
				want[o.Key] = append([]minioformattest.Object{o}, want[o.Key]...) // newest first
			}
		}
		for key, wv := range want {
			gv := got[key]
			if len(gv) != len(wv) {
				t.Errorf("%s/%s: %d versions, want %d", bucket, key, len(gv), len(wv))
				continue
			}
			for i, w := range wv {
				if i >= len(gv) {
					break
				}
				if gv[i].DeleteMarker != w.DeleteMarker {
					t.Errorf("%s/%s version %d: delete marker %v", bucket, key, i, gv[i].DeleteMarker)
					continue
				}
				if w.DeleteMarker {
					continue
				}
				rc, info, err := c.GetVersion(ctx, bucket, key, gv[i].VersionID)
				if err != nil {
					t.Errorf("%s/%s: %v", bucket, key, err)
					continue
				}
				h := sha256.New()
				io.Copy(h, rc)
				rc.Close()
				if hex.EncodeToString(h.Sum(nil)) != w.SHA256 || info.ContentType != w.ContentType {
					t.Errorf("%s/%s version %d: content or type differs (%s)", bucket, key, i, info.ContentType)
				}
				for k, v := range w.Metadata {
					if info.Metadata[strings.ToLower(k)] != v {
						t.Errorf("%s/%s: metadata %s = %q, want %q", bucket, key, k, info.Metadata[strings.ToLower(k)], v)
					}
				}
			}
		}
	}
	// Bucket settings and Object Lock come along.
	for _, c2 := range []struct{ bucket, sub, want string }{
		{"obs", "policy", "arn:aws:s3:::obs/dir/*"},
		{"obs", "tagging", "infra"},
		{"obslock", "object-lock", "<ObjectLockEnabled>Enabled</ObjectLockEnabled>"},
		{"obsv", "versioning", "<Status>Enabled</Status>"},
	} {
		body, found, err := c.BucketSubresource(ctx, c2.bucket, c2.sub)
		if err != nil || !found || !strings.Contains(string(body), c2.want) {
			t.Errorf("%s ?%s: %v %v %s", c2.bucket, c2.sub, found, err, body)
		}
	}
	if !strings.Contains(out, "config  obs: bucket policy: copied") || !strings.Contains(out, "bucket settings: ") {
		t.Errorf("config events missing: %s", out)
	}
	if v, err := c.Versioning(ctx, "obs"); err != nil || v != "" {
		t.Errorf("obs became versioned on the target: %q %v", v, err)
	}
	st, err := c.Stat(ctx, "obslock", "locked.txt")
	if err != nil || st.LockMode != "GOVERNANCE" || !strings.HasPrefix(st.RetainUntil, "2030-01-02T03:04:05") || !st.LegalHold {
		t.Errorf("locked.txt on the target: %+v %v", st, err)
	}
	if code, out, _ := run(t, env, "cat", "t/obs/日本語/キー 1.txt"); code != 0 || out != "japanese key\n" {
		t.Errorf("japanese key: %d %q", code, out)
	}
	// Running it again skips what is already there.
	code, out, _ = run(t, env, "migrate", "import", pattern, "t", "--buckets", "obs")
	if code != 0 || !strings.Contains(out, "copied 0") {
		t.Errorf("second import: %d %s", code, out)
	}
	// Usage errors.
	if code, _, _ := run(t, env, "migrate", "import", "t"); code != ExitUsage {
		t.Errorf("no drives: %d", code)
	}
	if code, _, _ := run(t, env, "migrate", "run", "--plan", "t", "t"); code != ExitUsage {
		t.Errorf("--plan with run: %d", code)
	}
}

func TestMinioCheck(t *testing.T) {
	capture := filepath.Join(minioformattest.Dir(t), "obs4")
	drives := minioformattest.Drives(t, capture)
	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir()}}
	code, out, errs := run(t, env, append([]string{"minio", "check", "--all"}, drives...)...)
	if code != 0 || !strings.Contains(out, "format xl, 1 set(s), 4 drive(s)") || !strings.Contains(out, "1.3:") ||
		!strings.Contains(out, "3 keys are below another key") {
		t.Fatalf("check: %d\n%s\n%s", code, out, errs)
	}
	code, out, _ = run(t, env, append([]string{"minio", "check", "--sample", "5", "--buckets", "obs", "-o", "json"}, drives[1:]...)...)
	lines := jsonLines(t, out)
	b := lines[0]["buckets"].([]any)[0].(map[string]any)
	if code != 0 || b["keys"].(float64) != 5 || b["read"].(float64) < 1 || b["failed"].(float64) != 0 {
		t.Fatalf("sample: %d %s", code, out)
	}
	// A damaged object without enough parity fails the check.
	parts, _ := filepath.Glob(filepath.Join(minioformattest.Drives(t, filepath.Join(minioformattest.Dir(t), "obs1"))[0], "obs", "large-3m", "*", "part.1"))
	if len(parts) == 1 {
		raw, _ := os.ReadFile(parts[0])
		raw[4000] ^= 1
		os.WriteFile(parts[0], raw, 0o644)
		code, out, _ = run(t, env, "minio", "check", "--all", filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(parts[0])))))
		if code == 0 || !strings.Contains(out, "FAILED large-3m") {
			t.Fatalf("damaged: %d %s", code, out)
		}
	}
}

// TestServerMinIOTakeover starts `pinion server --minio-takeover` on a
// captured MinIO deployment and reads one of its objects.
func TestServerMinIOTakeover(t *testing.T) {
	old := overlay.MinFreeRatio
	overlay.MinFreeRatio = 0 // do not depend on the test machine's free disk space
	t.Cleanup(func() { overlay.MinFreeRatio = old })
	capture := filepath.Join(minioformattest.Dir(t), "obs1")
	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir(), "PINION_MINIO_TAKEOVER": minioformattest.Drives(t, capture)[0]}}
	url := startDevServer(t, env)
	env.vars["MC_HOST_t"] = strings.Replace(url, "http://", "http://"+devUser+":"+devPassword+"@", 1)
	if code, out, errs := run(t, env, "cat", "t/obs/small.txt"); code != 0 || out != "hello minio\n" {
		t.Fatalf("cat: %d %q %s", code, out, errs)
	}
	if code, out, errs := run(t, env, "admin", "convert", "status", "t"); code != 0 || !strings.Contains(out, "Conversion of the MinIO data: stopped") {
		t.Fatalf("convert status: %d %s %s", code, out, errs)
	}
	if code, out, errs := run(t, env, "admin", "convert", "start", "t", "--workers", "2"); code != 0 || !strings.Contains(out, "workers") {
		t.Fatalf("convert start: %d %s %s", code, out, errs)
	}
	// The MinIO files go 30s after each key (tested to the end in
	// internal/storage/overlay): here the keys are copied up.
	for i := 0; i < 100; i++ {
		_, out, _ := run(t, env, "admin", "convert", "status", "t")
		if strings.Contains(out, "obs                  converted 26") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if code, out, _ := run(t, env, "admin", "convert", "status", "t"); code != 0 || !strings.Contains(out, "converted 26") {
		t.Fatalf("convert made no progress: %s", out)
	}
	if code, out, _ := run(t, env, "admin", "convert", "pause", "t"); code != 0 || !strings.Contains(out, "stopped") {
		t.Fatalf("convert pause: %d %s", code, out)
	}
	if code, out, _ := run(t, env, "cat", "t/obs/small.txt"); code != 0 || out != "hello minio\n" {
		t.Fatalf("cat after the conversion: %d %q", code, out)
	}
}
