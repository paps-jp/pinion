// SPDX-License-Identifier: MIT OR Apache-2.0

package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // image_width checks
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/yamlite"
)

// TestFile is pinion-plugin.test.yaml: example calls and their expected
// answers, checked by `pinion plugin test` next to the built-in checks.
type TestFile struct {
	Cases []TestCase `json:"cases"`
}

// TestCase is one example call.
type TestCase struct {
	Name  string `json:"name"`
	Write *struct {
		Operation   string            `json:"operation"`
		Bucket      string            `json:"bucket"`
		Key         string            `json:"key"`
		Size        int64             `json:"size"`
		ContentType string            `json:"content_type"`
		Metadata    map[string]string `json:"metadata"`
		Tags        map[string]string `json:"tags"`
		Principal   string            `json:"principal"`
	} `json:"write"`
	Transform *struct {
		Bucket      string            `json:"bucket"`
		Key         string            `json:"key"`
		ContentType string            `json:"content_type"`
		Body        string            `json:"body"`
		BodyFile    string            `json:"body_file"`
		Params      map[string]string `json:"params"`
		Metadata    map[string]string `json:"metadata"`
	} `json:"transform"`
	Events []struct {
		Name   string `json:"name"`
		Bucket string `json:"bucket"`
		Key    string `json:"key"`
		Size   int64  `json:"size"`
	} `json:"events"`
	Expect struct {
		Allow          *bool   `json:"allow"`
		ReasonContains string  `json:"reason_contains"`
		Body           *string `json:"body"`
		BodyContains   string  `json:"body_contains"`
		ContentType    string  `json:"content_type"`
		ErrorContains  string  `json:"error_contains"`
		ImageWidth     int     `json:"image_width"`
	} `json:"expect"`
}

// TestFileName is the conventional test file name.
const TestFileName = "pinion-plugin.test.yaml"

// Result is the outcome of one check.
type Result struct {
	Name     string        `json:"name"`
	Pass     bool          `json:"pass"`
	Message  string        `json:"message,omitempty"`
	Duration time.Duration `json:"durationNs"`
}

// RunBuild runs the manifest's build command in dir.
func RunBuild(ctx context.Context, dir string, man *Manifest, out io.Writer) error {
	if man.Build == nil || len(man.Build.Command) == 0 {
		return nil
	}
	args := append([]string(nil), man.Build.Command...)
	if runtime.GOOS == "windows" && man.Runtime == "grpc" && filepath.Base(args[0]) == "go" {
		// `go build -o NAME` must produce NAME.exe to be runnable.
		for i := 1; i+1 < len(args); i++ {
			if args[i] == "-o" && filepath.Ext(args[i+1]) == "" {
				args[i+1] += ".exe"
			}
		}
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = os.Environ()
	for k, v := range man.Build.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("build (%s): %w", strings.Join(man.Build.Command, " "), err)
	}
	return nil
}

// ExecutableName adds .exe on Windows to a file name without an
// extension, so manifests work on every platform.
func ExecutableName(name string) string {
	if runtime.GOOS == "windows" && filepath.Ext(name) == "" && strings.ContainsAny(name, `/\`) {
		return name + ".exe"
	}
	return name
}

// LoadTestFile reads dir/pinion-plugin.test.yaml (nil when absent).
func LoadTestFile(dir string) (*TestFile, error) {
	raw, err := os.ReadFile(filepath.Join(dir, TestFileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	v, err := yamlite.Unmarshal(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", TestFileName, err)
	}
	js, _ := json.Marshal(v)
	var tf TestFile
	dec := json.NewDecoder(bytes.NewReader(js))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&tf); err != nil {
		return nil, fmt.Errorf("%s: %w", TestFileName, err)
	}
	return &tf, nil
}

// Conformance loads the plugin in dir and runs the built-in checks of its
// extension point and the cases of its test file.
func Conformance(ctx context.Context, dir string, log *slog.Logger) ([]Result, error) {
	m := NewManager(filepath.Dir(dir), log)
	defer m.Close()
	data, err := os.MkdirTemp("", "pinion-plugin-data-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(data)
	m.DataDir = data
	start := time.Now()
	if err := m.LoadPlugin(dir); err != nil {
		return []Result{{Name: "loads", Message: err.Error(), Duration: time.Since(start)}}, nil
	}
	res := []Result{{Name: "loads", Pass: true, Duration: time.Since(start)}}
	man, err := Load(filepath.Join(dir, ManifestFile))
	if err != nil {
		return nil, err
	}
	p, _ := m.Get(man.Name)
	check := func(name string, f func() error) {
		t := time.Now()
		err := f()
		r := Result{Name: name, Pass: err == nil, Duration: time.Since(t)}
		if err != nil {
			r.Message = err.Error()
		}
		res = append(res, r)
	}
	write := func(req WriteRequest) (WriteResponse, error) {
		req.Config = man.Config
		out, err := p.Call(ctx, "BeforeWrite", req.Marshal())
		var r WriteResponse
		if err == nil {
			err = r.Unmarshal(out)
		}
		return r, err
	}
	switch man.API {
	case "hook/v1":
		ordinary := WriteRequest{Operation: "PutObject", Bucket: "conformance", Key: "conformance/check.txt", Size: 12, ContentType: "text/plain"}
		check("hook/v1: decides on an ordinary write", func() error { _, err := write(ordinary); return err })
		check("hook/v1: answers an empty request", func() error { _, err := write(WriteRequest{}); return err })
		check("hook/v1: handles concurrent calls", func() error {
			var wg sync.WaitGroup
			errs := make(chan error, 8)
			for i := 0; i < 8; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if _, err := write(ordinary); err != nil {
						errs <- err
					}
				}()
			}
			wg.Wait()
			close(errs)
			return <-errs
		})
	case "transform/v1":
		for name, body := range map[string]string{"transform/v1: handles a small text body": "hello, pinion", "transform/v1: handles an empty body": ""} {
			check(name, func() error {
				_, err := m.Transform(ctx, man.Name, TransformRequest{Bucket: "conformance", Key: "check.txt", ContentType: "text/plain", Body: []byte(body)})
				return err
			})
		}
	case "event-target/v1":
		check("event-target/v1: accepts a batch of events", func() error {
			req := EventRequest{Config: man.Config}
			for i := 0; i < 3; i++ {
				req.Events = append(req.Events, Event{Name: "s3:ObjectCreated:Put", Bucket: "conformance", Key: fmt.Sprintf("k%d", i), Size: int64(i), TimeUnixNano: time.Now().UnixNano()})
			}
			out, err := p.Call(ctx, "OnEvents", req.Marshal())
			if err != nil {
				return err
			}
			var r EventResponse
			if err := r.Unmarshal(out); err != nil {
				return err
			}
			if r.Error != "" {
				return errors.New(r.Error)
			}
			return nil
		})
	case "search/v1":
		ts := m.TextSearch()
		const bucket = "conformance"
		check("search/v1: indexes objects and a removal", func() error {
			return ts.Index(ctx, IndexRequest{BackfillBucket: bucket, BackfillAfter: "c.txt", BackfillDone: true, Items: []IndexItem{
				{Bucket: bucket, Key: "a.txt", ETag: "1", ContentType: "text/plain", Body: []byte("conformance invoice 請求書")},
				{Bucket: bucket, Key: "b.txt", ETag: "2", ContentType: "text/plain", Body: []byte("other words")},
				{Bucket: bucket, Key: "c.txt", ETag: "3", ContentType: "text/plain", Body: []byte("請求書 too")},
				{Bucket: bucket, Key: "c.txt", Removed: true},
				{Bucket: bucket, Key: "big.bin", Skipped: "too-large"},
			}})
		})
		check("search/v1: finds an object by its contents, in key order", func() error {
			for _, term := range []string{"請求書", "invoice"} {
				r, err := ts.Search(ctx, SearchTextRequest{Bucket: bucket, Term: term, Limit: 10})
				if err != nil {
					return err
				}
				if r.Error != "" {
					return fmt.Errorf("the term was refused: %s", r.Error)
				}
				if len(r.Candidates) != 1 || r.Candidates[0].Key != "a.txt" || r.Candidates[0].ETag != "1" {
					return fmt.Errorf("want only a.txt (ETag 1), got %+v", r.Candidates)
				}
			}
			r, err := ts.Search(ctx, SearchTextRequest{Bucket: bucket, Term: "請求書", Keys: []string{"b.txt", "a.txt"}})
			if err == nil && (len(r.Candidates) != 1 || r.Candidates[0].Key != "a.txt") {
				err = fmt.Errorf("keys: want a.txt, got %+v", r.Candidates)
			}
			return err
		})
		check("search/v1: lists the objects it did not index", func() error {
			r, err := ts.ListSkipped(ctx, ListSkippedRequest{Bucket: bucket})
			if err != nil {
				return err
			}
			if len(r.Objects) != 1 || r.Objects[0].Key != "big.bin" || r.Objects[0].Reason != "too-large" {
				return fmt.Errorf("want big.bin (too-large), got %+v", r.Objects)
			}
			return nil
		})
		check("search/v1: a refused term is not repeated in the error", func() error {
			const odd = "x"
			r, err := ts.Search(ctx, SearchTextRequest{Bucket: bucket, Term: odd})
			if err != nil {
				return err
			}
			if strings.Contains(r.Error, odd+" ") || strings.Contains(r.Error, `"`+odd) || strings.Contains(r.Error, "'"+odd) {
				return fmt.Errorf("the error repeats the term: %q", r.Error)
			}
			return nil
		})
		check("search/v1: counts documents (an optional RPC)", func() error {
			r, err := ts.Count(ctx, CountRequest{Bucket: bucket})
			if errors.Is(err, ErrNotProvided) {
				return nil // a plugin from before Count
			}
			if err != nil {
				return err
			}
			if r.Error != "" || len(r.Rows) != 1 || r.Rows[0].Count != 2 {
				return fmt.Errorf("want one row counting a.txt and b.txt, got %+v", r)
			}
			r, err = ts.Count(ctx, CountRequest{Bucket: bucket, Term: "請求書", Verify: true, By: []string{"group"}})
			if err == nil && (r.Error != "" || len(r.Rows) != 1 || r.Rows[0].Count != 1) {
				err = fmt.Errorf("the documents holding a term: want 1, got %+v", r)
			}
			return err
		})
		check("search/v1: reports the index and the backfill", func() error {
			sts, err := ts.IndexStatus(ctx, IndexStatusRequest{Bucket: bucket})
			if err != nil {
				return err
			}
			if len(sts) != 1 || sts[0].Bucket != bucket || !sts[0].BackfillDone || sts[0].BackfillAfter != "c.txt" {
				return fmt.Errorf("status: %+v", sts)
			}
			return nil
		})
		check("search/v1: drops an index", func() error {
			if err := ts.DropIndex(ctx, bucket); err != nil {
				return err
			}
			sts, err := ts.IndexStatus(ctx, IndexStatusRequest{Bucket: bucket})
			if err == nil && len(sts) != 0 && sts[0].BackfillDone {
				err = fmt.Errorf("still there after DropIndex: %+v", sts)
			}
			return err
		})
	case "kms/v1":
		k, _ := m.KMS(man.Name)
		var plain, sealed []byte
		check("kms/v1: generates a 32-byte key", func() error {
			var err error
			plain, sealed, err = k.GenerateKey(ctx, "", "bucket/key")
			if err == nil && len(plain) != 32 {
				err = fmt.Errorf("the key has %d bytes", len(plain))
			}
			return err
		})
		check("kms/v1: decrypts what it sealed", func() error {
			got, err := k.Decrypt(ctx, "", sealed, "bucket/key")
			if err == nil && !bytes.Equal(got, plain) {
				err = errors.New("Decrypt returned a different key")
			}
			return err
		})
		check("kms/v1: binds keys to their context", func() error {
			got, err := k.Decrypt(ctx, "", sealed, "other-bucket/key")
			if err == nil && bytes.Equal(got, plain) {
				return errors.New("a key sealed for one object opened for another (use the context as associated data)")
			}
			return nil
		})
	}
	tf, err := LoadTestFile(dir)
	if err != nil {
		res = append(res, Result{Name: TestFileName, Message: err.Error()})
		return res, nil
	}
	if tf == nil {
		return res, nil
	}
	for i, c := range tf.Cases {
		name := c.Name
		if name == "" {
			name = fmt.Sprintf("case %d", i+1)
		}
		check("case: "+name, func() error { return runCase(ctx, m, man, dir, c, write) })
	}
	return res, nil
}

func runCase(ctx context.Context, m *Manager, man *Manifest, dir string, c TestCase, write func(WriteRequest) (WriteResponse, error)) error {
	e := c.Expect
	switch {
	case c.Write != nil:
		w := c.Write
		op := w.Operation
		if op == "" {
			op = "PutObject"
		}
		r, err := write(WriteRequest{Operation: op, Bucket: w.Bucket, Key: w.Key, Size: w.Size, ContentType: w.ContentType,
			Metadata: w.Metadata, Tags: w.Tags, Principal: w.Principal})
		if err != nil {
			return err
		}
		if e.Allow != nil && r.Allow != *e.Allow {
			return fmt.Errorf("allow = %v, want %v (reason %q)", r.Allow, *e.Allow, r.Reason)
		}
		if e.ReasonContains != "" && !strings.Contains(r.Reason, e.ReasonContains) {
			return fmt.Errorf("reason %q does not contain %q", r.Reason, e.ReasonContains)
		}
	case c.Transform != nil:
		t := c.Transform
		body := []byte(t.Body)
		if t.BodyFile != "" {
			b, err := os.ReadFile(filepath.Join(dir, t.BodyFile))
			if err != nil {
				return err
			}
			body = b
		}
		r, err := m.Transform(ctx, man.Name, TransformRequest{Bucket: t.Bucket, Key: t.Key, ContentType: t.ContentType, Body: body,
			Params: t.Params, Metadata: t.Metadata})
		if err != nil {
			return err
		}
		if e.ErrorContains != "" {
			if !strings.Contains(r.Error, e.ErrorContains) {
				return fmt.Errorf("error %q does not contain %q", r.Error, e.ErrorContains)
			}
			return nil
		}
		if r.Error != "" {
			return fmt.Errorf("the transform failed: %s", r.Error)
		}
		if e.Body != nil && string(r.Body) != *e.Body {
			return fmt.Errorf("body = %q, want %q", r.Body, *e.Body)
		}
		if e.BodyContains != "" && !bytes.Contains(r.Body, []byte(e.BodyContains)) {
			return fmt.Errorf("body does not contain %q", e.BodyContains)
		}
		if e.ContentType != "" && r.ContentType != e.ContentType {
			return fmt.Errorf("content type = %q, want %q", r.ContentType, e.ContentType)
		}
		if e.ImageWidth > 0 {
			cfg, _, err := image.DecodeConfig(bytes.NewReader(r.Body))
			if err != nil {
				return fmt.Errorf("not an image: %v", err)
			}
			if cfg.Width != e.ImageWidth {
				return fmt.Errorf("image width = %d, want %d", cfg.Width, e.ImageWidth)
			}
		}
	case len(c.Events) > 0:
		p, _ := m.Get(man.Name)
		req := EventRequest{Config: man.Config}
		for _, ev := range c.Events {
			req.Events = append(req.Events, Event{Name: ev.Name, Bucket: ev.Bucket, Key: ev.Key, Size: ev.Size})
		}
		out, err := p.Call(ctx, "OnEvents", req.Marshal())
		if err != nil {
			return err
		}
		var r EventResponse
		if err := r.Unmarshal(out); err != nil {
			return err
		}
		if e.ErrorContains != "" {
			if !strings.Contains(r.Error, e.ErrorContains) {
				return fmt.Errorf("error %q does not contain %q", r.Error, e.ErrorContains)
			}
		} else if r.Error != "" {
			return errors.New(r.Error)
		}
	default:
		return errors.New("a case needs write, transform or events")
	}
	return nil
}
