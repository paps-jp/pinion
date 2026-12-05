// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/paps-jp/pinion/internal/notify"
	"github.com/paps-jp/pinion/internal/plugin"
)

var eventShortcuts = map[string]string{
	"put": "s3:ObjectCreated:*", "delete": "s3:ObjectRemoved:*", "tag": "s3:ObjectTagging:*", "lifecycle": "s3:LifecycleExpiration:*",
	"transition": "s3:LifecycleTransition",
}

func expandEvents(list string) []string {
	var out []string
	for _, e := range splitList(list) {
		if full, ok := eventShortcuts[strings.ToLower(e)]; ok {
			e = full
		}
		out = append(out, e)
	}
	return out
}

func targetARN(s string) string {
	if strings.HasPrefix(s, "arn:") {
		return s
	}
	return notify.TargetARN(s)
}

func (a *App) notification(t target) (*notify.Configuration, error) {
	body, found, err := t.c.BucketSubresource(a.Ctx, t.Bucket, "notification")
	if err != nil {
		return nil, err
	}
	c := &notify.Configuration{}
	if found && len(body) > 0 {
		if err := xml.Unmarshal(body, c); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func (a *App) putNotification(t target, c *notify.Configuration) error {
	c.XMLName = xml.Name{Local: "NotificationConfiguration"}
	c.Xmlns = ""
	raw, _ := xml.Marshal(c)
	return t.c.PutNotification(a.Ctx, t.Bucket, raw)
}

func runEvents(a *App, args []string) error {
	fl := newFlags()
	events := fl.String("event", "put,delete")
	prefix := fl.String("prefix", "")
	suffix := fl.String("suffix", "")
	id := fl.String("id", "")
	since := fl.String("since", "")
	tgt := fl.String("target", "")
	all := fl.Bool("all")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) < 2 {
		return usagef("expected `pinion events add|ls|rm ALIAS/BUCKET ...` or `pinion events targets|replay|retry ALIAS`")
	}
	t, err := a.parseTarget(pos[1], true)
	if err != nil {
		return err
	}
	switch pos[0] {
	case "targets", "replay", "retry":
		return a.eventsAdmin(t, pos[0], *since, *tgt)
	}
	if t.Bucket == "" || t.Key != "" {
		return usagef("expected ALIAS/BUCKET, got %q", t)
	}
	c, err := a.notification(t)
	if err != nil {
		return err
	}
	switch pos[0] {
	case "add":
		if len(pos) != 3 {
			return usagef("expected `pinion events add ALIAS/BUCKET TARGET_ID|ARN [--event put,delete] [--prefix P] [--suffix S]`")
		}
		rule := notify.TargetRule{ID: *id, Queue: targetARN(pos[2]), Events: expandEvents(*events)}
		if rule.ID == "" {
			rule.ID = fmt.Sprintf("pinion-%d", time.Now().UnixNano()%1e9)
		}
		if *prefix != "" || *suffix != "" {
			rule.Filter = &struct {
				Rules []notify.FilterRule `xml:"S3Key>FilterRule"`
			}{}
			if *prefix != "" {
				rule.Filter.Rules = append(rule.Filter.Rules, notify.FilterRule{Name: "prefix", Value: *prefix})
			}
			if *suffix != "" {
				rule.Filter.Rules = append(rule.Filter.Rules, notify.FilterRule{Name: "suffix", Value: *suffix})
			}
		}
		c.Queues = append(c.Queues, rule)
		if err := a.putNotification(t, c); err != nil {
			return err
		}
		a.emit(map[string]any{"status": "ok", "bucket": t.String(), "id": rule.ID, "arn": rule.Queue, "events": rule.Events},
			fmt.Sprintf("Notifications for `%s` (%s) -> %s [id %s]", t, strings.Join(rule.Events, ","), rule.Queue, rule.ID))
	case "ls":
		for _, r := range c.Rules() {
			var filters []string
			if r.Filter != nil {
				for _, f := range r.Filter.Rules {
					filters = append(filters, f.Name+"="+f.Value)
				}
			}
			a.emit(map[string]any{"id": r.ID, "arn": r.ARN(), "events": r.Events, "filters": filters},
				fmt.Sprintf("%-20s %-36s %s %s", r.ID, r.ARN(), strings.Join(r.Events, ","), strings.Join(filters, " ")))
		}
	case "rm":
		if *id == "" && !*all {
			return usagef("give --id ID or --all")
		}
		keep := &notify.Configuration{}
		removed := 0
		for _, r := range c.Rules() {
			if *all || r.ID == *id {
				removed++
				continue
			}
			keep.Queues = append(keep.Queues, notify.TargetRule{ID: r.ID, Queue: r.ARN(), Events: r.Events, Filter: r.Filter})
		}
		if removed == 0 {
			return fmt.Errorf("no notification rule with id %q", *id)
		}
		if err := a.putNotification(t, keep); err != nil {
			return err
		}
		a.emit(map[string]any{"status": "ok", "removed": removed}, fmt.Sprintf("Removed %d notification rule(s) from `%s`.", removed, t))
	default:
		return usagef("unknown events subcommand %q", pos[0])
	}
	return nil
}

func (a *App) eventsAdmin(t target, sub, since, tgt string) error {
	q := url.Values{}
	if tgt != "" {
		q.Set("target", tgt)
	}
	switch sub {
	case "targets":
		var out struct{ Targets []notify.TargetStatus }
		if err := t.c.Admin(a.Ctx, http.MethodGet, "/notify/targets", nil, nil, &out); err != nil {
			return err
		}
		for _, s := range out.Targets {
			txt := fmt.Sprintf("%-10s %-36s queued %d, dead-letter %d, delivered %d, failures %d", s.ID, s.ARN, s.Queued, s.DeadLetter, s.Delivered, s.Failures)
			if s.LastError != "" {
				txt += "  last error: " + s.LastError
			}
			a.emit(s, txt)
		}
		return nil
	case "replay":
		if since == "" {
			return usagef("--since 1h or --since TIME is required")
		}
		when, err := parseWhen(since)
		if err != nil {
			d, derr := time.ParseDuration(since)
			if derr != nil {
				return usagef("%v", err)
			}
			when = time.Now().Add(-d)
		}
		q.Set("since", when.UTC().Format(time.RFC3339))
	}
	var out struct{ Requeued int }
	path := "/notify/" + sub + "?" + q.Encode()
	if err := t.c.Admin(a.Ctx, http.MethodPost, path, nil, nil, &out); err != nil {
		return err
	}
	a.emit(map[string]any{"status": "ok", "requeued": out.Requeued}, fmt.Sprintf("%d event(s) queued for delivery again.", out.Requeued))
	return nil
}

// ---------------------------------------------------------------- plugins

// runExternal runs `pinion-<name>` from PATH (git/kubectl style CLI plugins).
func (a *App) runExternal(name string, args []string) (int, bool) {
	path, err := exec.LookPath("pinion-" + name)
	if err != nil {
		// Plugins shipped with Pinion sit next to the executable.
		exe, xerr := os.Executable()
		if xerr != nil {
			return 0, false
		}
		if r, err := filepath.EvalSymlinks(exe); err == nil {
			exe = r
		}
		cand := filepath.Join(filepath.Dir(exe), "pinion-"+name)
		if runtime.GOOS == "windows" {
			cand += ".exe"
		}
		if st, err := os.Stat(cand); err != nil || st.IsDir() {
			return 0, false
		}
		path = cand
	}
	cmd := exec.CommandContext(a.Ctx, path, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = a.Stdin, a.Stdout, a.Stderr
	output := "text"
	if a.JSON {
		output = "json"
	}
	cmd.Env = append(a.Environ(), "PINION_PLUGIN_API=cli/v1", "PINION_CONFIG_DIR="+a.configDir(), "PINION_OUTPUT="+output)
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), true
		}
		a.reportError(err)
		return ExitError, true
	}
	return ExitOK, true
}

func runPlugin(a *App, args []string) error {
	if len(args) == 0 {
		return usagef("expected `pinion %s`", pluginUsage)
	}
	switch args[0] {
	case "list":
		seen := map[string]bool{}
		for _, dir := range filepath.SplitList(a.Getenv("PATH")) {
			ents, _ := os.ReadDir(dir)
			for _, e := range ents {
				n := e.Name()
				if runtime.GOOS == "windows" {
					n = strings.TrimSuffix(strings.TrimSuffix(n, ".exe"), ".cmd")
				}
				if !strings.HasPrefix(n, "pinion-") || e.IsDir() || seen[n] {
					continue
				}
				seen[n] = true
				a.emit(map[string]any{"type": "cli", "command": strings.TrimPrefix(n, "pinion-"), "path": filepath.Join(dir, e.Name())},
					fmt.Sprintf("cli      pinion %-16s %s", strings.TrimPrefix(n, "pinion-"), filepath.Join(dir, e.Name())))
			}
		}
		if len(seen) == 0 && !a.JSON {
			fmt.Fprintln(a.Stdout, "No CLI plugins found (executables named pinion-<command> on PATH).")
		}
		return nil
	case "validate":
		if len(args) != 2 {
			return usagef("expected `pinion plugin validate pinion-plugin.yaml`")
		}
		m, err := plugin.Load(args[1])
		if err != nil {
			return err
		}
		ps := m.Validate()
		errs := 0
		for _, p := range ps {
			if p.Severity == "error" {
				errs++
			}
			a.emit(p, fmt.Sprintf("%-8s %-22s %s", p.Severity, p.Field, p.Message))
		}
		if errs > 0 {
			return fmt.Errorf("%d error(s) in %s", errs, args[1])
		}
		a.emit(map[string]any{"status": "ok", "name": m.Name, "api": m.API, "runtime": m.Runtime},
			fmt.Sprintf("%s %s (%s, %s) is valid.", m.Name, m.Version, m.API, m.Runtime))
		return nil
	case "test":
		return runPluginTest(a, args[1:])
	case "dev":
		return runPluginDev(a, args[1:])
	case "new":
		return runPluginNew(a, args[1:])
	case "status", "reload":
		if len(args) < 2 || (args[0] == "status" && len(args) != 2) || len(args) > 3 {
			return usagef("expected `pinion plugin status ALIAS` or `pinion plugin reload ALIAS [NAME]`")
		}
		c, err := a.aliasClient(args[1])
		if err != nil {
			return err
		}
		var out struct {
			Plugins []plugin.Status `json:"plugins"`
		}
		if args[0] == "status" {
			err = c.Admin(a.Ctx, http.MethodGet, "/plugins", nil, nil, &out)
		} else {
			path := "/plugins/reload"
			if len(args) == 3 {
				path += "?name=" + url.QueryEscape(args[2])
			}
			err = c.Admin(a.Ctx, http.MethodPost, path, nil, nil, &out)
		}
		if err != nil {
			return err
		}
		if a.JSON {
			for _, s := range out.Plugins {
				a.printJSON(a.Stdout, s)
			}
			return nil
		}
		if len(out.Plugins) == 0 {
			fmt.Fprintln(a.Stdout, "No plugins are loaded.")
			return nil
		}
		tw := tabwriter.NewWriter(a.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tVERSION\tAPI\tRUNTIME\tSTATE\tCALLS\tFAILURES\tLAST ERROR")
		for _, s := range out.Plugins {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\t%d\t%s\n", s.Name, s.Version, s.API, s.Runtime, s.State, s.Calls, s.Failures, s.LastError)
		}
		return tw.Flush()
	case "apis":
		apis := plugin.APIs()
		keys := make([]string, 0, len(apis))
		for k := range apis {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			a.emit(map[string]any{"api": k, "description": apis[k]}, fmt.Sprintf("%-16s %s", k, apis[k]))
		}
		return nil
	}
	return usagef("unknown plugin subcommand %q", args[0])
}

const pluginUsage = `plugin new NAME --type hook|transform|sink|kms --lang go|rust|ts [--sdk DIR] | plugin test|dev [DIR] | plugin status|reload ALIAS [NAME] | plugin list | plugin validate FILE | plugin apis`
