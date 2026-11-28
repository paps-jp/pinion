// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/paps-jp/pinion/internal/apply"
	"github.com/paps-jp/pinion/internal/metrics"
)

// ---------------------------------------------------------------- apply / diff

func runApply(a *App, args []string) error { return a.applyCmd(args, false) }
func runDiff(a *App, args []string) error  { return a.applyCmd(args, true) }

func (a *App) applyCmd(args []string, planOnly bool) error {
	fl := newFlags()
	file := fl.String("file", "", "f")
	plan := fl.Bool("plan")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || *file == "" {
		return usagef("expected -f pinion.yaml ALIAS")
	}
	planOnly = planOnly || *plan
	t, err := a.parseTarget(pos[0], true)
	if err != nil {
		return err
	}
	f, err := apply.Load(*file)
	if err != nil {
		return err
	}
	acts, err := apply.Plan(a.Ctx, t.c, f, a.Getenv)
	if err != nil {
		return err
	}
	show := func(act *apply.Action, verb string) {
		sign := map[string]string{"create": "+", "update": "~", "delete": "-"}[act.Kind]
		txt := fmt.Sprintf("%s %-13s %-24s %s", sign, act.Type, act.Target, act.Detail)
		if act.Secret != "" {
			txt += fmt.Sprintf("\n    generated secret key: %s   (shown once; store it now)", act.Secret)
		}
		a.emit(map[string]any{"status": verb, "kind": act.Kind, "type": act.Type, "target": act.Target, "detail": act.Detail, "secret": act.Secret}, txt)
	}
	if planOnly || len(acts) == 0 {
		for _, act := range acts {
			show(act, "planned")
		}
		a.emit(map[string]any{"type": "summary", "changes": len(acts), "applied": false},
			fmt.Sprintf("\n%d change(s) planned%s.", len(acts), map[bool]string{true: "; run `pinion apply` to apply them", false: ""}[len(acts) > 0 && planOnly]))
		return nil
	}
	err = apply.Apply(a.Ctx, acts, func(act *apply.Action, err error) {
		if err == nil {
			show(act, "applied")
		}
	})
	if err != nil {
		return err
	}
	a.emit(map[string]any{"type": "summary", "changes": len(acts), "applied": true}, fmt.Sprintf("\n%d change(s) applied.", len(acts)))
	return nil
}

// ---------------------------------------------------------------- doctor

type check struct {
	Name    string `json:"check"`
	Status  string `json:"status"` // ok | warn | fail | skip
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

func runDoctor(a *App, args []string) error {
	fl := newFlags()
	dataDir := fl.String("data-dir", "")
	port := fl.String("port", "")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	var checks []check
	add := func(c check) { checks = append(checks, c) }
	if len(pos) > 1 {
		return usagef("expected `pinion doctor [ALIAS] [--data-dir DIR] [--port 9000]`")
	}
	if len(pos) == 1 {
		a.remoteChecks(pos[0], add)
	}
	dir := *dataDir
	if dir == "" && len(pos) == 0 {
		dir = filepath.Join(a.configDir(), "data")
	}
	if dir != "" {
		a.localChecks(dir, add)
	}
	if *port != "" {
		ln, err := net.Listen("tcp", ":"+*port)
		if err != nil {
			add(check{"port", "warn", fmt.Sprintf("port %s is already in use", *port), "Another process (perhaps a running server) listens there; pick another --address."})
		} else {
			ln.Close()
			add(check{"port", "ok", fmt.Sprintf("port %s is free", *port), ""})
		}
	}
	a.configChecks(add)
	fails := 0
	for _, c := range checks {
		if c.Status == "fail" {
			fails++
		}
		mark := map[string]string{"ok": "✔", "warn": "!", "fail": "✘", "skip": "-"}[c.Status]
		txt := fmt.Sprintf("%s %-12s %s", mark, c.Name, c.Message)
		if c.Hint != "" && c.Status != "ok" {
			txt += "\n    hint: " + c.Hint
		}
		a.emit(c, txt)
	}
	if fails > 0 {
		return fmt.Errorf("%d check(s) failed", fails)
	}
	return nil
}

func (a *App) remoteChecks(alias string, add func(check)) {
	t, err := a.parseTarget(alias, true)
	if err != nil {
		add(check{"alias", "fail", err.Error(), ""})
		return
	}
	ctx, cancel := context.WithTimeout(a.Ctx, 15*time.Second)
	defer cancel()
	base := t.c.Endpoint.String()
	get := func(path string) (*http.Response, error) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		return t.c.HTTP.Do(req)
	}
	resp, err := get("/minio/health/live")
	if err != nil {
		add(check{"reachable", "fail", fmt.Sprintf("%s is not reachable: %v", base, err),
			"Check that the server runs, the URL and port in the alias, and firewalls. For self-signed TLS use --insecure or the alias caFile."})
		return
	}
	resp.Body.Close()
	add(check{"reachable", "ok", base + " answers", ""})
	// Clock skew from the Date header.
	if d, err := http.ParseTime(resp.Header.Get("Date")); err == nil {
		skew := time.Since(d)
		if skew < 0 {
			skew = -skew
		}
		switch {
		case skew > 15*time.Minute:
			add(check{"clock", "fail", fmt.Sprintf("clocks differ by %s", skew.Round(time.Second)), "Signed requests are rejected beyond 15 minutes; enable NTP on both machines."})
		case skew > time.Minute:
			add(check{"clock", "warn", fmt.Sprintf("clocks differ by %s", skew.Round(time.Second)), "Enable NTP time sync."})
		default:
			add(check{"clock", "ok", "client and server clocks agree", ""})
		}
	}
	// TLS.
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		left := time.Until(resp.TLS.PeerCertificates[0].NotAfter)
		days := int(left.Hours() / 24)
		switch {
		case left < 14*24*time.Hour:
			add(check{"tls", "fail", fmt.Sprintf("the certificate expires in %d days", days), "Renew the certificate in --certs-dir and restart."})
		case left < 30*24*time.Hour:
			add(check{"tls", "warn", fmt.Sprintf("the certificate expires in %d days", days), "Plan the renewal."})
		default:
			add(check{"tls", "ok", fmt.Sprintf("TLS %s, certificate valid for %d days", tlsVersion(resp.TLS.Version), days), ""})
		}
	} else if h := t.c.Endpoint.Hostname(); h != "127.0.0.1" && h != "localhost" && h != "::1" {
		add(check{"tls", "warn", "the connection is not encrypted", "Serve TLS (--certs-dir) when clients connect over a network."})
	}
	if r, err := get("/minio/health/ready"); err == nil {
		r.Body.Close()
		if r.StatusCode == http.StatusOK {
			add(check{"ready", "ok", "the server is ready", ""})
		} else {
			add(check{"ready", "fail", fmt.Sprintf("the server is not ready (HTTP %d)", r.StatusCode), "Check the server log."})
		}
	}
	bs, err := t.c.ListBuckets(ctx)
	if err != nil {
		add(check{"auth", "fail", "signed request failed: " + err.Error(), "Check the access key and secret of the alias (`pinion alias ls`)."})
		return
	}
	add(check{"auth", "ok", fmt.Sprintf("signed in as %s (%d buckets visible)", t.c.AccessKey, len(bs)), ""})
	var info map[string]any
	if err := t.c.Admin(ctx, http.MethodGet, "/info", nil, nil, &info); err == nil {
		lvl, _ := info["protectionLevel"].(float64)
		if lvl == 0 {
			add(check{"protection", "warn", fmt.Sprintf("protection level 0: %v", info["protection"]),
				"Keep a copy elsewhere (`pinion migrate run`), enable the trash and back up the configuration (`pinion status` lists the steps)."})
		} else {
			add(check{"protection", "ok", fmt.Sprintf("protection level %v", lvl), ""})
		}
		if users, _ := info["users"].(float64); users == 0 {
			add(check{"iam", "warn", "no IAM users: every client uses the root key", "Create scoped users for apps and CI (`pinion admin user add`)."})
		}
	} else {
		add(check{"protection", "skip", "admin information needs admin rights", ""})
	}
	missing := 0
	for _, b := range bs {
		if days, err := a.trashDays(target{Alias: t.Alias, Bucket: b.Name, c: t.c}); err == nil && days == 0 {
			missing++
		}
	}
	if missing > 0 {
		add(check{"trash", "warn", fmt.Sprintf("%d of %d buckets have no trash", missing, len(bs)), "`pinion trash enable ALIAS/BUCKET --days 7d` keeps deleted data recoverable."})
	} else if len(bs) > 0 {
		add(check{"trash", "ok", "every bucket has the trash enabled", ""})
	}
}

func tlsVersion(v uint16) string {
	return map[uint16]string{0x0303: "1.2", 0x0304: "1.3"}[v]
}

func (a *App) localChecks(dir string, add func(check)) {
	st, err := os.Stat(dir)
	if err != nil {
		add(check{"data-dir", "skip", fmt.Sprintf("%s does not exist (yet)", dir), ""})
		return
	}
	if !st.IsDir() {
		add(check{"data-dir", "fail", dir + " is not a directory", ""})
		return
	}
	f, err := os.CreateTemp(dir, ".pinion-doctor-")
	if err != nil {
		add(check{"data-dir", "fail", fmt.Sprintf("%s is not writable: %v", dir, err), "Fix the permissions for the user that runs the server."})
		return
	}
	name := f.Name()
	_, werr := f.Write(make([]byte, 64<<10))
	serr := f.Sync()
	f.Close()
	os.Remove(name)
	if werr != nil || serr != nil {
		add(check{"data-dir", "fail", fmt.Sprintf("write test failed: %v %v", werr, serr), ""})
		return
	}
	add(check{"data-dir", "ok", dir + " is writable (write + fsync)", ""})
	total, free, err := metrics.DiskUsage(dir)
	if err != nil || total == 0 {
		return
	}
	pct := float64(free) / float64(total) * 100
	msg := fmt.Sprintf("%s free of %s (%.0f%%)", humanSize(int64(free)), humanSize(int64(total)), pct)
	switch {
	case pct < 2:
		add(check{"disk-space", "fail", msg, "Free space or add capacity before writes fail."})
	case pct < 10:
		add(check{"disk-space", "warn", msg, "Plan more capacity; lifecycle rules can expire old data."})
	default:
		add(check{"disk-space", "ok", msg, ""})
	}
}

func (a *App) configChecks(add func(check)) {
	if runtime.GOOS == "windows" {
		return
	}
	for _, name := range []string{"credentials.json", "config.json"} {
		p := filepath.Join(a.configDir(), name)
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		if st.Mode().Perm()&0o077 != 0 {
			add(check{"permissions", "warn", fmt.Sprintf("%s is readable by other users (%v)", p, st.Mode().Perm()), "chmod 600 " + p})
		} else {
			add(check{"permissions", "ok", p + " is private", ""})
		}
	}
}
