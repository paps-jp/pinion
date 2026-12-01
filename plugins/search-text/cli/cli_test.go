// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeAdmin answers the text-index endpoints of the admin API.
type fakeAdmin struct {
	mu      sync.Mutex
	enabled bool
	calls   []string
}

func (f *fakeAdmin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.RequestURI())
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=ak/") {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	switch {
	case r.Method == http.MethodPut && r.URL.Path == "/pinion/admin/v1/text-index/docs":
		dry := r.URL.Query().Get("dryRun") == "true"
		if !dry {
			f.enabled = true
		}
		json.NewEncoder(w).Encode(map[string]any{"bucket": "docs", "enabled": f.enabled, "dryRun": dry,
			"estimate": map[string]any{"objects": 1200, "bytes": 5 << 20, "indexableObjects": 1000, "indexableBytes": 4 << 20, "estimatedIndexBytes": 2 << 20, "estimatedSeconds": 3}})
	case r.Method == http.MethodGet && r.URL.Path == "/pinion/admin/v1/text-index":
		json.NewEncoder(w).Encode(map[string]any{"buckets": []any{map[string]any{"bucket": "docs", "enabled": f.enabled, "objects": 990,
			"skipped": 10, "skipReasons": map[string]int{"binary": 10}, "backfillDone": false, "diskBytes": 1 << 20}}})
	case r.Method == http.MethodDelete && r.URL.Path == "/pinion/admin/v1/text-index/docs":
		f.enabled = false
		json.NewEncoder(w).Encode(map[string]any{"bucket": "docs", "enabled": false})
	default:
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "NotFound", "message": "no", "hint": "check"}})
	}
}

func run(t *testing.T, srv *httptest.Server, env map[string]string, args ...string) (int, string, string) {
	t.Helper()
	var out, errw strings.Builder
	a := &App{Ctx: context.Background(), Stdin: strings.NewReader("y\n"), Stdout: &out, Stderr: &errw,
		Getenv: func(k string) string {
			if k == "PINION_HOST_t" {
				return strings.Replace(srv.URL, "http://", "http://ak:sk@", 1)
			}
			if k == "PINION_CONFIG_DIR" {
				return t.TempDir()
			}
			return env[k]
		}}
	code := a.Run(args)
	return code, out.String(), errw.String()
}

func TestCLI(t *testing.T) {
	f := &fakeAdmin{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	// Without a terminal, enabling needs --yes; nothing is enabled.
	if code, _, _ := run(t, srv, nil, "enable", "t/docs"); code != ExitUsage || f.enabled {
		t.Fatalf("enable without --yes: %d, enabled %v", code, f.enabled)
	}
	code, out, errw := run(t, srv, nil, "enable", "t/docs", "--yes")
	if code != ExitOK || !f.enabled || !strings.Contains(out, "1200 objects") || !strings.Contains(out, "Text search enabled") {
		t.Fatalf("enable: %d %q %q", code, out, errw)
	}
	code, out, _ = run(t, srv, nil, "status", "t")
	if code != ExitOK || !strings.Contains(out, "indexing") || !strings.Contains(out, "binary 10") {
		t.Fatalf("status: %d %q", code, out)
	}
	code, out, _ = run(t, srv, map[string]string{"PINION_OUTPUT": "json"}, "status", "t")
	var st map[string]any
	if code != ExitOK || json.Unmarshal([]byte(out), &st) != nil || st["bucket"] != "docs" {
		t.Fatalf("status json: %d %q", code, out)
	}
	if code, _, _ = run(t, srv, nil, "disable", "t/docs"); code != ExitOK || f.enabled {
		t.Fatalf("disable: %d", code)
	}
	if code, _, errw = run(t, srv, nil, "disable", "t/other"); code != ExitError || !strings.Contains(errw, "NotFound") {
		t.Fatalf("error: %d %q", code, errw)
	}
	if code, _, errw = run(t, srv, nil, "status", "nope"); code != ExitError || !strings.Contains(errw, "unknown alias") {
		t.Fatalf("unknown alias: %d %q", code, errw)
	}
	if code, _, _ = run(t, srv, nil, "frobnicate", "t"); code != ExitUsage {
		t.Fatalf("unknown command: %d", code)
	}
}
