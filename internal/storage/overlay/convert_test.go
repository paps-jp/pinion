// SPDX-License-Identifier: MIT OR Apache-2.0

package overlay_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/overlay"
)

// minioKeys lists the xl.meta files left in the MinIO buckets.
func minioKeys(t *testing.T, drives []string) []string {
	var out []string
	for _, d := range drives {
		filepath.WalkDir(d, func(p string, de fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			rel, _ := filepath.Rel(d, p)
			if de.IsDir() && rel == ".minio.sys" {
				return fs.SkipDir
			}
			if !de.IsDir() && de.Name() == "xl.meta" {
				out = append(out, filepath.ToSlash(rel))
			}
			return nil
		})
	}
	return out
}

func waitConverted(t *testing.T, s *overlay.Set) overlay.ConvertStatus {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		st := s.ConvertStatus()
		if !st.Running && st.LastError != "" {
			t.Fatalf("conversion stopped: %s", st.LastError)
		}
		done := len(st.Buckets) > 0
		for _, b := range st.Buckets {
			done = done && b.Done
		}
		if done && !st.Running {
			return st
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("conversion did not finish: %+v", s.ConvertStatus())
	return overlay.ConvertStatus{}
}

// TestConvert changes a few MinIO objects, converts the whole deployment,
// and checks that MinIO's directories are empty while every version reads
// back unchanged (after a restart too).
func TestConvert(t *testing.T) {
	defer overlay.SetRemoveDelayForTest(10 * time.Millisecond)()
	ctx := context.Background()
	e, manifest := newEnv(t, "obs4")
	c := e.c
	// Changes made before the conversion.
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("obs"), Key: aws.String("small.txt"), Body: strings.NewReader("changed\n")}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("obs"), Key: aws.String("empty")}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutObjectTagging(ctx, &s3.PutObjectTaggingInput{Bucket: aws.String("obs"), Key: aws.String("large-3m"),
		Tagging: &types.Tagging{TagSet: []types.Tag{{Key: aws.String("k"), Value: aws.String("v")}}}}); err != nil {
		t.Fatal(err)
	}
	ov := e.inst.Takeover
	if err := ov.StartConvert(overlay.ConvertOptions{Workers: 3}); err != nil {
		t.Fatal(err)
	}
	st := waitConverted(t, ov)
	if left := minioKeys(t, e.lower); len(left) > 0 {
		t.Fatalf("MinIO keys left after the conversion: %v", left)
	}
	var converted int64
	for _, b := range st.Buckets {
		converted += b.Converted
		if b.Failed > 0 {
			t.Errorf("failures: %v", b.Examples)
		}
	}
	if converted == 0 {
		t.Fatalf("nothing converted: %+v", st)
	}

	check := func(stage string) {
		t.Helper()
		for _, o := range manifest {
			if o.DeleteMarker || (o.Bucket == "obs" && (o.Key == "small.txt" || o.Key == "empty")) {
				continue
			}
			vid := o.VersionID
			if vid == "" {
				vid = "null"
			}
			b, out := get(t, e.c, o.Bucket, o.Key, vid)
			sum := sha256.Sum256(b)
			if hex.EncodeToString(sum[:]) != o.SHA256 || aws.ToString(out.ETag) != o.ETag {
				t.Errorf("%s: %s/%s %s: content or ETag differs", stage, o.Bucket, o.Key, vid)
			}
			lm, _ := time.Parse("2006-01-02T15:04:05.000000000Z", o.LastModified)
			if d := out.LastModified.Sub(lm); d > time.Second || d < -time.Second {
				t.Errorf("%s: %s/%s: last modified %s, want %s", stage, o.Bucket, o.Key, out.LastModified, lm)
			}
		}
		if b, _ := get(t, e.c, "obs", "small.txt", ""); string(b) != "changed\n" {
			t.Errorf("%s: small.txt %q", stage, b)
		}
		if _, err := e.c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("obs"), Key: aws.String("empty")}); err == nil {
			t.Errorf("%s: deleted key is back", stage)
		}
		tg, err := e.c.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: aws.String("obs"), Key: aws.String("large-3m")})
		if err != nil || len(tg.TagSet) != 1 {
			t.Errorf("%s: tags %v %v", stage, tg, err)
		}
		vs, err := e.c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: aws.String("obsv")})
		if err != nil || len(vs.Versions) != 4 || len(vs.DeleteMarkers) != 2 {
			t.Errorf("%s: obsv versions %d markers %d: %v", stage, len(vs.Versions), len(vs.DeleteMarkers), err)
		}
	}
	check("converted")
	// A deep scrub finds nothing wrong with the converted data (multipart
	// parts included).
	if err := ov.Heal(ctx, storage.HealOptions{Deep: true, DryRun: true}, func(it storage.HealItem) {
		if it.State != storage.HealOK {
			t.Errorf("heal %s/%s: %s %s", it.Bucket, it.Key, it.State, it.Detail)
		}
	}); err != nil {
		t.Fatal(err)
	}
	e.closeFn()
	e.start()
	check("restarted")
	if st := e.inst.Takeover.ConvertStatus(); st.Running {
		t.Errorf("a finished conversion runs again: %+v", st)
	}
}

// TestConvertResume pauses a conversion part way and resumes it after a
// restart.
func TestConvertResume(t *testing.T) {
	defer overlay.SetRemoveDelayForTest(10 * time.Millisecond)()
	e, _ := newEnv(t, "obs1")
	ov := e.inst.Takeover
	if err := ov.StartConvert(overlay.ConvertOptions{Workers: 1, Rate: 20}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if err := ov.PauseConvert(); err != nil {
		t.Fatal(err)
	}
	if left := minioKeys(t, e.lower); len(left) == 0 {
		t.Fatal("the slow conversion finished before the pause")
	}
	e.closeFn()
	e.start()
	if err := e.inst.Takeover.StartConvert(overlay.ConvertOptions{Workers: 2}); err != nil {
		t.Fatal(err)
	}
	waitConverted(t, e.inst.Takeover)
	if left := minioKeys(t, e.lower); len(left) > 0 {
		t.Fatalf("left: %v", left)
	}
	b, _ := get(t, e.c, "obs", "small.txt", "")
	if string(b) != "hello minio\n" {
		t.Fatalf("small.txt %q", b)
	}
}

// TestConvertPauseBeforeRemoval pauses while the last keys of a bucket wait
// for their delayed removal: the resumed conversion must still delete
// their MinIO files before it calls the bucket done.
func TestConvertPauseBeforeRemoval(t *testing.T) {
	restore := overlay.SetRemoveDelayForTest(time.Hour)
	defer restore()
	e, _ := newEnv(t, "obs1")
	ov := e.inst.Takeover
	if err := ov.StartConvert(overlay.ConvertOptions{Workers: 2}); err != nil {
		t.Fatal(err)
	}
	// Wait until the first bucket's keys are all copied and its pass waits
	// for the removals (the rate display drops to 0 after 10 idle seconds).
	deadline := time.Now().Add(time.Minute)
	for {
		st := ov.ConvertStatus()
		var conv int64
		for _, b := range st.Buckets {
			conv += b.Converted
		}
		if conv > 0 && st.KeysPerS == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no progress: %+v", st)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := ov.PauseConvert(); err != nil {
		t.Fatal(err)
	}
	if left := minioKeys(t, e.lower); len(left) == 0 {
		t.Fatal("removals ran before the pause")
	}
	overlay.SetRemoveDelayForTest(10 * time.Millisecond)
	if err := ov.StartConvert(overlay.ConvertOptions{Workers: 2}); err != nil {
		t.Fatal(err)
	}
	waitConverted(t, ov)
	if left := minioKeys(t, e.lower); len(left) > 0 {
		t.Fatalf("MinIO files left behind: %v", left)
	}
}

// TestConvertReadOnly: the conversion refuses read-only MinIO data.
func TestConvertReadOnly(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs a non-root Unix user to make a directory read-only")
	}
	e, _ := newEnv(t, "obs1")
	os.Chmod(e.lower[0], 0o555)
	defer os.Chmod(e.lower[0], 0o755)
	if err := e.inst.Takeover.StartConvert(overlay.ConvertOptions{}); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("started on read-only data: %v", err)
	}
}
