// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/client"
)

// TestMigrateRetryUntilDone: the target refuses writes for a while; with
// --retry-until-done the run resumes on its own and finishes.
func TestMigrateRetryUntilDone(t *testing.T) {
	defer func(w time.Duration) { retryFirstWait = w }(retryFirstWait)
	retryFirstWait = 20 * time.Millisecond

	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir()}}
	srcURL := startDevServer(t, env, "--buckets", "src")
	dstURL := startDevServer(t, env)
	ctx := context.Background()
	src, _ := client.New(srcURL, devUser, devPassword, "")
	for i := 0; i < 30; i++ {
		k := fmt.Sprintf("p%d/obj-%02d", i%3, i)
		src.PutObject(ctx, "src", k, strings.NewReader(k), int64(len(k)), client.PutOptions{})
	}

	// A proxy in front of the target that fails the first 60 object writes.
	u, _ := url.Parse(dstURL)
	rp := httputil.NewSingleHostReverseProxy(u)
	var refused atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && strings.Count(r.URL.Path, "/") > 1 && refused.Load() < 60 {
			refused.Add(1)
			http.Error(w, "<Error><Code>ServiceUnavailable</Code><Message>try later</Message></Error>", http.StatusServiceUnavailable)
			return
		}
		rp.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	env.vars["MC_HOST_src"] = strings.Replace(srcURL, "http://", "http://"+devUser+":"+devPassword+"@", 1)
	env.vars["MC_HOST_dst"] = strings.Replace(proxy.URL, "http://", "http://"+devUser+":"+devPassword+"@", 1)

	code, out, errs := run(t, env, "migrate", "run", "src", "dst", "--parallel", "3", "--workers", "2", "--retry-until-done")
	if code != 0 || !strings.Contains(errs, "attempt 1 stopped") || !strings.Contains(errs, "resuming in") {
		t.Fatalf("retry run: %d\n%s\n%s", code, out, errs)
	}
	dst, _ := client.New(dstURL, devUser, devPassword, "")
	n := 0
	dst.List(ctx, "src", "", "", func(pg client.ListPage) error { n += len(pg.Objects); return nil })
	if n != 30 || refused.Load() != 60 {
		t.Fatalf("target has %d objects (refused %d writes)", n, refused.Load())
	}

	// Wrong credentials are not retried.
	env.vars["MC_HOST_bad"] = strings.Replace(dstURL, "http://", "http://"+devUser+":wrong-secret@", 1)
	code, _, errs = run(t, env, "migrate", "run", "src", "bad", "--retry-until-done")
	if code == 0 || !strings.Contains(errs, "not retrying") {
		t.Fatalf("bad credentials: %d %s", code, errs)
	}
}
