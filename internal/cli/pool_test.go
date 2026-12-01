// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// runPoolServer starts `pinion server --dev` on the given drive arguments and
// returns its URL, the banner text and a stop function.
func runPoolServer(t *testing.T, env testEnv, drives ...string) (string, string, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	var errb strings.Builder
	done := make(chan int, 1)
	args := append([]string{"server", "--dev", "--address", "127.0.0.1:0", "--output", "json", "--no-alias", "--console-address", "off"}, drives...)
	go func() {
		done <- Main(args, Env{Stdout: pw, Stderr: &syncWriter{w: &errb}, Getenv: env.getenv, Ctx: ctx})
		pw.Close()
	}()
	line, err := bufio.NewReader(pr).ReadString('\n')
	if err != nil {
		cancel()
		<-done
		t.Fatalf("server did not start: %v\n%s", err, errb.String())
	}
	go io.Copy(io.Discard, pr)
	var banner struct {
		Status, Endpoint string
		Erasure          struct {
			Pools []struct {
				Index  int
				Drives int
				State  string
			}
		}
	}
	if err := json.Unmarshal([]byte(line), &banner); err != nil || banner.Status != "ready" {
		cancel()
		<-done
		t.Fatalf("banner %q: %v", line, err)
	}
	stop := func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Errorf("server did not shut down:\n%s", errb.String())
		}
	}
	return banner.Endpoint, line, stop
}

type syncWriter struct{ w *strings.Builder }

func (s *syncWriter) Write(p []byte) (int, error) { return s.w.Write(p) }

func TestCLIPoolExpansionAndDecommission(t *testing.T) {
	base := t.TempDir()
	p0, p1 := filepath.Join(base, "a{1...4}"), filepath.Join(base, "b{1...4}")
	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir()}}
	alias := func(url string) {
		env.vars["MC_HOST_t"] = strings.Replace(url, "http://", "http://"+devUser+":"+devPassword+"@", 1)
	}
	dir := t.TempDir()
	put := func(key, body string) {
		t.Helper()
		f := filepath.Join(dir, "f")
		os.WriteFile(f, []byte(body), 0o644)
		if code, _, errs := run(t, env, "cp", f, "t/data/"+key); code != 0 {
			t.Fatalf("cp %s: %s", key, errs)
		}
	}
	check := func(n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			k := "k" + string(rune('a'+i))
			if code, out, errs := run(t, env, "cat", "t/data/"+k); code != 0 || out != "body-"+k {
				t.Fatalf("cat %s: %d %q %s", k, code, out, errs)
			}
		}
	}

	// One pool of 4 drives.
	url, _, stop := runPoolServer(t, env, p0)
	alias(url)
	if code, _, errs := run(t, env, "mb", "--trash", "7d", "t/data"); code != 0 {
		t.Fatal(errs)
	}
	for i := 0; i < 10; i++ {
		k := "k" + string(rune('a'+i))
		put(k, "body-"+k)
	}
	if code, _, errs := run(t, env, "admin", "user", "add", "t", "keeper", "keeper-secret-1"); code != 0 {
		t.Fatal(errs)
	}
	stop()

	// Grow by a second pool.
	url, banner, stop := runPoolServer(t, env, p0, p1)
	alias(url)
	if !strings.Contains(banner, `"pools"`) {
		t.Fatalf("banner without pools: %s", banner)
	}
	check(10)
	for i := 10; i < 20; i++ {
		k := "k" + string(rune('a'+i))
		put(k, "body-"+k)
	}
	code, out, errs := run(t, env, "admin", "pool", "ls", "t", "-o", "json")
	pools := jsonLines(t, out)
	if code != 0 || len(pools) != 2 || pools[0]["state"] != "active" || pools[1]["state"] != "active" {
		t.Fatalf("pool ls: %d %s %s", code, out, errs)
	}
	// The last active pool cannot be decommissioned; pool 0 can.
	if code, _, errs := run(t, env, "admin", "pool", "decommission", "t", "7"); code != 1 || !strings.Contains(errs, "NoSuchPool") {
		t.Fatalf("missing pool: %d %s", code, errs)
	}
	if code, _, errs := run(t, env, "admin", "pool", "decommission", "t", "0"); code != 0 {
		t.Fatal(errs)
	}
	if code, _, errs := run(t, env, "admin", "pool", "decommission", "t", "1"); code != 1 || !strings.Contains(errs, "PoolState") {
		t.Fatalf("last pool: %d %s", code, errs)
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		_, out, _ := run(t, env, "admin", "pool", "ls", "t", "-o", "json")
		p := jsonLines(t, out)
		if p[0]["state"] == "decommissioned" {
			if p[0]["objects"].(float64) != 0 {
				t.Fatalf("decommissioned pool still has objects: %s", out)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("decommission did not finish: %s", out)
		}
		time.Sleep(200 * time.Millisecond)
	}
	check(20)
	put("kz", "body-kz")
	stop()

	// Without the decommissioned pool's drives: every object and the IAM
	// user are still there.
	url, _, stop = runPoolServer(t, env, p1)
	alias(url)
	check(20)
	if code, out, errs := run(t, env, "cat", "t/data/kz"); code != 0 || out != "body-kz" {
		t.Fatalf("cat kz: %s %s", out, errs)
	}
	if code, out, errs := run(t, env, "admin", "user", "ls", "t"); code != 0 || !strings.Contains(out, "keeper") {
		t.Fatalf("IAM user lost: %s %s", out, errs)
	}
	// Leaving out an active pool is refused.
	stop()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var eb strings.Builder
	code = Main([]string{"server", "--dev", "--address", "127.0.0.1:0", "--no-alias", "--console-address", "off", filepath.Join(base, "b{1...2}")},
		Env{Stdout: io.Discard, Stderr: &syncWriter{w: &eb}, Getenv: env.getenv, Ctx: ctx})
	if code == 0 || !strings.Contains(eb.String(), "drives") {
		t.Fatalf("partial pool: %d %s", code, eb.String())
	}
	_, _, stop = runPoolServer(t, env, p1)
	stop()
}

// A decommission interrupted by a restart resumes from its checkpoint.
func TestCLIPoolDecommissionResumes(t *testing.T) {
	base := t.TempDir()
	p0, p1 := filepath.Join(base, "a{1...4}"), filepath.Join(base, "b{1...4}")
	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir()}}
	alias := func(url string) {
		env.vars["MC_HOST_t"] = strings.Replace(url, "http://", "http://"+devUser+":"+devPassword+"@", 1)
	}
	src := t.TempDir()
	for i := 0; i < 300; i++ {
		os.WriteFile(filepath.Join(src, "f"+strconv.Itoa(i)), []byte("data "+strconv.Itoa(i)), 0o644)
	}
	url, _, stop := runPoolServer(t, env, p0)
	alias(url)
	run(t, env, "mb", "t/data")
	if code, _, errs := run(t, env, "cp", "--recursive", src+string(os.PathSeparator), "t/data/"); code != 0 {
		t.Fatal(errs)
	}
	stop()
	url, _, stop = runPoolServer(t, env, p0, p1)
	alias(url)
	if code, _, errs := run(t, env, "admin", "pool", "decommission", "t", "0"); code != 0 {
		t.Fatal(errs)
	}
	stop() // most likely mid-way
	url, _, stop = runPoolServer(t, env, p0, p1)
	defer func() { stop() }()
	alias(url)
	deadline := time.Now().Add(60 * time.Second)
	for {
		_, out, _ := run(t, env, "admin", "pool", "ls", "t", "-o", "json")
		if p := jsonLines(t, out); p[0]["state"] == "decommissioned" {
			break
		} else if p[0]["state"] != "decommissioning" || time.Now().After(deadline) {
			t.Fatalf("after the restart: %s", out)
		}
		time.Sleep(200 * time.Millisecond)
	}
	code, out, _ := run(t, env, "ls", "--recursive", "t/data", "-o", "json")
	if n := len(jsonLines(t, out)); code != 0 || n != 300 {
		t.Fatalf("%d objects after the decommission", n)
	}
	for _, i := range []int{0, 150, 299} {
		if code, out, _ := run(t, env, "cat", "t/data/f"+strconv.Itoa(i)); code != 0 || out != "data "+strconv.Itoa(i) {
			t.Fatalf("f%d: %q", i, out)
		}
	}
}
