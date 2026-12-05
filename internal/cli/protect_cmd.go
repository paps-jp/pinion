// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/lifecycle"
	"github.com/paps-jp/pinion/internal/search"
)

// ---------------------------------------------------------------- trash

// setTrash enables (days > 0) or disables (days == 0) the trash preset:
// versioning plus rules that purge overwritten/deleted data after days.
func (a *App) setTrash(t target, days int) error {
	var rules []lifecycle.Rule
	if raw, err := t.c.GetLifecycle(a.Ctx, t.Bucket); err != nil {
		return err
	} else if raw != nil {
		lc, err := lifecycle.Parse(raw)
		if err != nil {
			return err
		}
		for _, r := range lc.Rules {
			if r.ID != lifecycle.TrashRuleID && r.ID != lifecycle.TrashMarkerRuleID {
				rules = append(rules, r)
			}
		}
	}
	if days > 0 {
		if err := t.c.SetVersioning(a.Ctx, t.Bucket, "Enabled"); err != nil {
			return err
		}
		rules = append(rules, lifecycle.TrashRules(days)...)
	}
	if len(rules) == 0 {
		return t.c.DeleteLifecycle(a.Ctx, t.Bucket)
	}
	lc := &lifecycle.Configuration{Rules: rules}
	return t.c.PutLifecycle(a.Ctx, t.Bucket, lc.Marshal())
}

func (a *App) trashDays(t target) (int, error) {
	raw, err := t.c.GetLifecycle(a.Ctx, t.Bucket)
	if err != nil || raw == nil {
		return 0, err
	}
	lc, err := lifecycle.Parse(raw)
	if err != nil {
		return 0, err
	}
	return lc.TrashDays(), nil
}

func runTrash(a *App, args []string) error {
	fl := newFlags()
	days := fl.String("days", "7d")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return usagef("expected `pinion trash enable|disable|info ALIAS/BUCKET`")
	}
	t, err := a.parseTarget(pos[1], true)
	if err != nil {
		return err
	}
	if t.Bucket == "" || t.Key != "" {
		return usagef("expected ALIAS/BUCKET, got %q", t)
	}
	switch pos[0] {
	case "enable":
		n, err := parseDays(*days)
		if err != nil {
			return usagef("--days: %v", err)
		}
		if err := a.setTrash(t, n); err != nil {
			return err
		}
		a.emit(map[string]any{"status": "ok", "bucket": t.String(), "trashDays": n},
			fmt.Sprintf("Trash enabled on `%s`: deleted and overwritten data is kept for %d days (restore with `pinion restore`).", t, n))
	case "disable":
		if err := a.setTrash(t, 0); err != nil {
			return err
		}
		a.emit(map[string]any{"status": "ok", "bucket": t.String(), "trashDays": 0},
			fmt.Sprintf("Trash disabled on `%s` (versioning stays enabled; old versions are no longer purged automatically).", t))
	case "info":
		n, err := a.trashDays(t)
		if err != nil {
			return err
		}
		txt := fmt.Sprintf("`%s`: trash off", t)
		if n > 0 {
			txt = fmt.Sprintf("`%s`: trash on, %d days", t, n)
		}
		a.emit(map[string]any{"bucket": t.String(), "trashDays": n}, txt)
	default:
		return usagef("unknown trash subcommand %q", pos[0])
	}
	return nil
}

// ---------------------------------------------------------------- restore

func parseWhen(v string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, v); err == nil {
			return t, nil
		}
	}
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, v, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized time %q (use RFC 3339 or local time such as 2026-11-28T09:00)", v)
}

// runRestore rewinds keys to the state they had at a point in time, using
// object versions: the version that was current then is copied back as the
// newest version; keys that did not exist then get a delete marker.
func runRestore(a *App, args []string) error {
	fl := newFlags()
	at := fl.String("at", "")
	ago := fl.String("ago", "")
	dryRun := fl.Bool("dry-run")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || (*at == "") == (*ago == "") {
		return usagef("expected `pinion restore ALIAS/BUCKET[/PREFIX] --at TIME | --ago DURATION [--dry-run]`")
	}
	var when time.Time
	if *at != "" {
		if when, err = parseWhen(*at); err != nil {
			return usagef("%v", err)
		}
	} else {
		d, err := time.ParseDuration(*ago)
		if err != nil {
			return usagef("--ago: %v", err)
		}
		when = time.Now().Add(-d)
	}
	t, err := a.parseTarget(pos[0], true)
	if err != nil {
		return err
	}
	if t.Bucket == "" {
		return usagef("expected ALIAS/BUCKET[/PREFIX]")
	}
	if st, err := t.c.Versioning(a.Ctx, t.Bucket); err != nil {
		return err
	} else if st == "" {
		return fmt.Errorf("bucket `%s/%s` is not versioned, so there is nothing to restore from; enable the trash first (`pinion trash enable`)", t.Alias, t.Bucket)
	}
	hist := map[string][]client.Version{}
	var keys []string
	err = t.c.ListVersions(a.Ctx, t.Bucket, t.Key, func(v client.Version) error {
		if _, ok := hist[v.Key]; !ok {
			keys = append(keys, v.Key)
		}
		hist[v.Key] = append(hist[v.Key], v) // newest first
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(keys)
	changed, unchanged := 0, 0
	for _, k := range keys {
		vs := hist[k]
		latest := vs[0]
		var then *client.Version
		for i := range vs {
			if mt, err := time.Parse(time.RFC3339, vs[i].LastModified); err == nil && !mt.After(when) {
				then = &vs[i]
				break
			}
		}
		action := ""
		switch {
		case then == nil || then.DeleteMarker:
			if !latest.DeleteMarker {
				action = "delete" // did not exist at that time
			}
		case then.VersionID != latest.VersionID:
			action = "restore"
		}
		if action == "" {
			unchanged++
			continue
		}
		changed++
		ref := t.Alias + "/" + t.Bucket + "/" + k
		if *dryRun {
			txt := fmt.Sprintf("would delete  %s (created after %s)", ref, when.Format(time.RFC3339))
			if action == "restore" {
				txt = fmt.Sprintf("would restore %s to version %s (%s)", ref, then.VersionID, then.LastModified)
			}
			a.emit(map[string]any{"status": "dry-run", "action": action, "key": k, "versionId": versionOf(then)}, txt)
			continue
		}
		if action == "restore" {
			err = t.c.CopyVersion(a.Ctx, t.Bucket, k, then.VersionID, t.Bucket, k)
		} else {
			err = t.c.Delete(a.Ctx, t.Bucket, k)
		}
		if err != nil {
			return fmt.Errorf("%s %s: %w", action, ref, err)
		}
		a.emit(map[string]any{"status": "ok", "action": action, "key": k, "versionId": versionOf(then)},
			fmt.Sprintf("%-8s %s", action+"d", ref))
	}
	a.emit(map[string]any{"type": "summary", "at": when.UTC().Format(time.RFC3339), "changed": changed, "unchanged": unchanged, "dryRun": *dryRun},
		fmt.Sprintf("\n%d keys %s to %s, %d already matched.", changed, map[bool]string{true: "would be restored", false: "restored"}[*dryRun],
			when.Format(time.RFC3339), unchanged))
	return nil
}

func versionOf(v *client.Version) string {
	if v == nil {
		return ""
	}
	return v.VersionID
}

// ---------------------------------------------------------------- lifecycle

func runLifecycle(a *App, args []string) error {
	fl := newFlags()
	at := fl.String("at", "")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) < 2 {
		return usagef("expected `pinion lifecycle get|set|rm ALIAS/BUCKET [FILE]` or `pinion lifecycle run ALIAS [--at TIME]`")
	}
	t, err := a.parseTarget(pos[1], true)
	if err != nil {
		return err
	}
	switch pos[0] {
	case "run":
		path := "/lifecycle/run"
		if *at != "" {
			when, err := parseWhen(*at)
			if err != nil {
				return usagef("%v", err)
			}
			path += "?at=" + when.UTC().Format(time.RFC3339)
		}
		var st map[string]any
		if err := t.c.Admin(a.Ctx, http.MethodPost, path, nil, nil, &st); err != nil {
			return err
		}
		msg := fmt.Sprintf("Lifecycle scan: %v buckets, %v expired objects, %v old versions purged, %v delete markers removed, %v uploads aborted.",
			st["buckets"], st["expiredObjects"], st["expiredNoncurrent"], st["removedDeleteMarkers"], st["abortedUploads"])
		if n, _ := st["transitioned"].(float64); n > 0 {
			b, _ := st["transitionedBytes"].(float64)
			msg += fmt.Sprintf(" %v keys moved to another storage class (%s).", n, search.FormatSize(int64(b)))
		}
		a.emit(st, msg)
		return nil
	case "get", "set", "rm":
		if t.Bucket == "" {
			return usagef("expected ALIAS/BUCKET")
		}
	default:
		return usagef("unknown lifecycle subcommand %q", pos[0])
	}
	switch pos[0] {
	case "get":
		raw, err := t.c.GetLifecycle(a.Ctx, t.Bucket)
		if err != nil {
			return err
		}
		if raw == nil {
			return fmt.Errorf("bucket `%s` has no lifecycle configuration", t)
		}
		a.emit(map[string]any{"bucket": t.String(), "lifecycle": string(raw)}, string(raw))
	case "set":
		if len(pos) != 3 {
			return usagef("expected `pinion lifecycle set ALIAS/BUCKET FILE.xml`")
		}
		raw, err := os.ReadFile(pos[2])
		if err != nil {
			return err
		}
		if _, err := lifecycle.Parse(raw); err != nil {
			return fmt.Errorf("invalid lifecycle configuration: %w", err)
		}
		if err := t.c.PutLifecycle(a.Ctx, t.Bucket, raw); err != nil {
			return err
		}
		a.emit(map[string]any{"status": "ok", "bucket": t.String()}, fmt.Sprintf("Lifecycle configuration of `%s` updated.", t))
	case "rm":
		if err := t.c.DeleteLifecycle(a.Ctx, t.Bucket); err != nil {
			return err
		}
		a.emit(map[string]any{"status": "ok", "bucket": t.String()}, fmt.Sprintf("Lifecycle configuration of `%s` removed.", t))
	}
	return nil
}

// ---------------------------------------------------------------- status

// runStatus shows the protection level of a server and of each bucket,
// with the next steps to improve it (docs/design-study.md §7.4).
func runStatus(a *App, args []string) error {
	if len(args) != 1 {
		return usagef("expected `pinion status ALIAS`")
	}
	t, err := a.parseTarget(args[0], true)
	if err != nil {
		return err
	}
	var info map[string]any
	if err := t.c.Admin(a.Ctx, http.MethodGet, "/info", nil, nil, &info); err != nil {
		return err
	}
	bs, err := t.c.ListBuckets(a.Ctx)
	if err != nil {
		return err
	}
	type bucketStatus struct {
		Name       string   `json:"name"`
		Versioning string   `json:"versioning"`
		TrashDays  int      `json:"trashDays"`
		Lock       string   `json:"lock"`
		Public     bool     `json:"public"`
		Next       []string `json:"next"`
	}
	var rows []bucketStatus
	for _, b := range bs {
		bt := target{Alias: t.Alias, Bucket: b.Name, c: t.c}
		v, _ := t.c.Versioning(a.Ctx, b.Name)
		days, _ := a.trashDays(bt)
		row := bucketStatus{Name: b.Name, Versioning: v, TrashDays: days, Lock: "off"}
		if lc, err := t.c.GetLockConfig(a.Ctx, b.Name); err == nil {
			row.Lock = describeLock(lc)
		}
		if body, found, err := t.c.BucketSubresource(a.Ctx, b.Name, "policyStatus"); err == nil && found {
			row.Public = strings.Contains(string(body), "<IsPublic>true</IsPublic>")
		}
		if days == 0 {
			row.Next = append(row.Next, fmt.Sprintf("pinion trash enable %s/%s --days 7d   (keeps deleted/overwritten data recoverable)", t.Alias, b.Name))
		}
		if row.Lock == "off" && v == "Enabled" {
			row.Next = append(row.Next, fmt.Sprintf("pinion lock set %s/%s governance:30d   (versions cannot be deleted for 30 days: ransomware protection)", t.Alias, b.Name))
		}
		rows = append(rows, row)
	}
	level, _ := info["protectionLevel"].(float64)
	next := []string{}
	if level == 0 {
		next = append(next, "run the server on 4 or more drives for erasure coding (pinion server /data{1...4}), or keep an offsite copy: pinion migrate run "+t.Alias+" OTHER --versions all")
	}
	next = append(next, "back up IAM and bucket settings: pinion admin backup-config "+t.Alias+" --out backup.json --passphrase-env BACKUP_PASS")
	if a.JSON {
		a.printJSON(a.Stdout, map[string]any{"protectionLevel": level, "protection": info["protection"], "buckets": rows, "next": next})
		return nil
	}
	fmt.Fprintf(a.Stdout, "Server %s: protection level %v - %v\n\n", t.Alias, level, info["protection"])
	fmt.Fprintf(a.Stdout, "%-28s %-12s %-10s %-22s %-7s\n", "BUCKET", "VERSIONING", "TRASH", "LOCK", "PUBLIC")
	for _, r := range rows {
		trash := "off"
		if r.TrashDays > 0 {
			trash = fmt.Sprintf("%dd", r.TrashDays)
		}
		v := r.Versioning
		if v == "" {
			v = "off"
		}
		fmt.Fprintf(a.Stdout, "%-28s %-12s %-10s %-22s %-7v\n", r.Name, v, trash, r.Lock, r.Public)
	}
	fmt.Fprintln(a.Stdout, "\nNext steps:")
	for _, r := range rows {
		for _, n := range r.Next {
			fmt.Fprintf(a.Stdout, "  - %s\n", n)
		}
	}
	for _, n := range next {
		fmt.Fprintf(a.Stdout, "  - %s\n", n)
	}
	return nil
}
