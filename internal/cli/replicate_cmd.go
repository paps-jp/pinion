// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/replication"
)

const replicateUsage = `replicate add ALIAS/BUCKET --to ALIAS2/BUCKET2 [--id NAME] [--prefix P] [--delete-markers]
       pinion replicate ls ALIAS[/BUCKET] | rm ALIAS/BUCKET | status ALIAS
       pinion replicate resync ALIAS/BUCKET [--all] [--prefix P] [--since TIME|DURATION] [--status pending,failed] [--stop]
       pinion replicate target rm ALIAS ID`

// runReplicate manages one-way replication to another S3 server.
func runReplicate(a *App, args []string) error {
	fl := newFlags()
	to := fl.String("to", "")
	id := fl.String("id", "")
	prefix := fl.String("prefix", "")
	markers := fl.Bool("delete-markers")
	all := fl.Bool("all")
	since := fl.String("since", "")
	status := fl.String("status", "")
	stop := fl.Bool("stop")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) < 2 {
		return usagef("expected a subcommand and ALIAS[/BUCKET]")
	}
	switch pos[0] {
	case "add":
		return a.replicateAdd(pos[1], *to, *id, *prefix, *markers)
	case "ls", "list":
		t, err := a.parseTarget(pos[1], true)
		if err != nil {
			return err
		}
		if t.Bucket == "" {
			return a.replicateStatus(pos[1])
		}
		raw, err := t.c.GetReplication(a.Ctx, t.Bucket)
		if err != nil {
			return err
		}
		if raw == nil {
			a.emit(map[string]any{"bucket": t.String(), "rules": []any{}}, fmt.Sprintf("`%s` is not replicated.", t))
			return nil
		}
		c, err := replication.Parse(raw, nil)
		if err != nil {
			return err
		}
		for _, r := range c.Rules {
			tid, bkt, _ := replication.ParseARN(r.Destination.Bucket)
			a.emit(map[string]any{"bucket": t.String(), "rule": r.ID, "status": r.Status, "target": tid, "destBucket": bkt,
				"deleteMarkers": r.ReplicatesDeleteMarkers()},
				fmt.Sprintf("%s  rule %s (%s) -> target %s bucket %s, delete markers %v", t, r.ID, r.Status, tid, bkt, r.ReplicatesDeleteMarkers()))
		}
		return nil
	case "status":
		return a.replicateStatus(pos[1])
	case "rm", "remove":
		t, err := a.parseTarget(pos[1], true)
		if err != nil {
			return err
		}
		if err := t.c.DeleteReplication(a.Ctx, t.Bucket); err != nil {
			return err
		}
		a.emit(map[string]any{"bucket": t.String(), "removed": true}, fmt.Sprintf("Replication of `%s` removed (the target stays registered).", t))
		return nil
	case "resync":
		t, err := a.parseTarget(pos[1], true)
		if err != nil {
			return err
		}
		if t.Bucket == "" || t.Key != "" {
			return usagef("expected ALIAS/BUCKET")
		}
		q := "/replication/resync?bucket=" + url.QueryEscape(t.Bucket)
		var out replication.ResyncStatus
		if *stop {
			if err := t.c.Admin(a.Ctx, http.MethodDelete, q, nil, nil, &out); err != nil {
				return err
			}
			a.emit(out, fmt.Sprintf("Resync of `%s` stopped: %d key(s) looked at, %d version(s) queued (they stay queued).", t, out.Scanned, out.Queued))
			return nil
		}
		if *all {
			q += "&all=1"
		}
		if *prefix != "" {
			q += "&prefix=" + url.QueryEscape(*prefix)
		}
		if *since != "" {
			at, err := sinceTime(*since, time.Now())
			if err != nil {
				return err
			}
			q += "&since=" + url.QueryEscape(at.UTC().Format(time.RFC3339))
		}
		if *status != "" {
			if _, err := replication.ParseStatuses(*status); err != nil {
				return usagef("--status: %v", err)
			}
			q += "&status=" + url.QueryEscape(*status)
		}
		if err := t.c.Admin(a.Ctx, http.MethodPost, q, nil, nil, &out); err != nil {
			return err
		}
		msg := fmt.Sprintf("%d version(s) of `%s` queued for replication.", out.Queued, t)
		switch out.State {
		case replication.ResyncRunning:
			msg = fmt.Sprintf("The resync of `%s` runs in the background: %d key(s) looked at, %d version(s) queued so far.\nFollow it with: pinion replicate status %s",
				t, out.Scanned, out.Queued, t.Alias)
		case replication.ResyncFailed:
			msg = fmt.Sprintf("The resync of `%s` failed after %d version(s) were queued: %s", t, out.Queued, out.Error)
		}
		a.emit(out, msg)
		return nil
	case "target":
		if len(pos) != 4 || pos[1] != "rm" {
			return usagef("expected replicate target rm ALIAS ID")
		}
		c, err := a.adminClient(pos[2])
		if err != nil {
			return err
		}
		if err := c.Admin(a.Ctx, http.MethodDelete, "/replication/targets/"+url.PathEscape(pos[3]), nil, nil, nil); err != nil {
			return err
		}
		a.emit(map[string]any{"removed": pos[3]}, "Removed replication target "+pos[3]+".")
		return nil
	}
	return usagef("unknown replicate subcommand %q", pos[0])
}

func (a *App) replicateAdd(src, to, id, prefix string, markers bool) error {
	if to == "" {
		return usagef("missing --to ALIAS2/BUCKET2")
	}
	s, err := a.parseTarget(src, true)
	if err != nil {
		return err
	}
	if s.Bucket == "" || s.Key != "" {
		return usagef("expected ALIAS/BUCKET")
	}
	dname, dbucket, _ := strings.Cut(to, "/")
	dal, ok, err := a.lookupAlias(dname)
	if err != nil {
		return err
	}
	if !ok || dbucket == "" {
		return usagef("--to must be ALIAS/BUCKET of a configured alias (`pinion alias set`)")
	}
	if id == "" {
		id = strings.ToLower(dname + "-" + dbucket)
	}
	if !replication.ValidID(id) {
		return usagef("--id %q: use lowercase letters, digits and dashes", id)
	}
	t := replication.Target{ID: id, Endpoint: dal.URL, Bucket: dbucket, Region: dal.Region,
		AccessKey: dal.AccessKey, SecretKey: dal.SecretKey, Insecure: dal.Insecure || a.Insecure}
	if dal.CAFile != "" {
		raw, err := os.ReadFile(dal.CAFile)
		if err != nil {
			return err
		}
		t.CA = string(raw)
	}
	if s.c.Endpoint.Scheme != "https" {
		fmt.Fprintln(a.Stderr, "warning: the source server is reached over plain HTTP; the destination credentials travel unencrypted")
	}
	if err := s.c.Admin(a.Ctx, http.MethodPost, "/replication/targets", nil, t, nil); err != nil {
		return err
	}
	// Replication needs versioning on the source (an S3 rule).
	v, err := s.c.Versioning(a.Ctx, s.Bucket)
	if err != nil {
		return err
	}
	if v != "Enabled" {
		if err := s.c.SetVersioning(a.Ctx, s.Bucket, "Enabled"); err != nil {
			return err
		}
	}
	rule := replication.Rule{ID: "to-" + id, Status: "Enabled", Priority: 1, Filter: &replication.Filter{Prefix: prefix}}
	rule.Destination.Bucket = t.ARN()
	status := "Disabled"
	if markers {
		status = "Enabled"
	}
	rule.DeleteMarkerReplication = &replication.Status{Status: status}
	cfg := &replication.Config{Rules: []replication.Rule{rule}}
	if raw, err := s.c.GetReplication(a.Ctx, s.Bucket); err == nil && raw != nil {
		if cur, err := replication.Parse(raw, nil); err == nil {
			for _, r := range cur.Rules {
				if r.ID != rule.ID {
					cfg.Rules = append(cfg.Rules, r)
				}
			}
		}
	}
	if err := s.c.PutReplication(a.Ctx, s.Bucket, cfg.Marshal()); err != nil {
		return err
	}
	a.emit(map[string]any{"bucket": s.String(), "target": id, "arn": t.ARN()},
		fmt.Sprintf("New versions of `%s` are replicated to %s/%s (target %s).\nCopy what is already there with: pinion replicate resync %s",
			s, dname, dbucket, id, s))
	return nil
}

func (a *App) replicateStatus(alias string) error {
	name, _, _ := strings.Cut(alias, "/")
	c, err := a.adminClient(name)
	if err != nil {
		return err
	}
	var out struct {
		Targets []replication.TargetStatus `json:"targets"`
		Resyncs []replication.ResyncStatus `json:"resyncs,omitempty"`
	}
	if err := c.Admin(a.Ctx, http.MethodGet, "/replication/status", nil, nil, &out); err != nil {
		return err
	}
	if a.JSON {
		a.printJSON(a.Stdout, out)
		return nil
	}
	if len(out.Targets) == 0 {
		fmt.Fprintln(a.Stdout, "No replication targets. Add one with: pinion replicate add ALIAS/BUCKET --to ALIAS2/BUCKET2")
		return nil
	}
	fmt.Fprintf(a.Stdout, "%-22s %-36s %-8s %-10s %-8s %s\n", "TARGET", "DESTINATION", "QUEUED", "COMPLETED", "FAILED", "LAG")
	for _, t := range out.Targets {
		lag := time.Duration(t.OldestSeconds * float64(time.Second)).Round(time.Second)
		fmt.Fprintf(a.Stdout, "%-22s %-36s %-8d %-10d %-8d %s\n", t.ID, t.Endpoint+"/"+t.Bucket, t.Queued, t.Completed, t.Failed, lag)
		if t.AvgSendMs > 0 {
			fmt.Fprintf(a.Stdout, "  %d senders; per version: open %.0f ms, send %.0f ms, mark %.0f ms\n", t.Workers, t.AvgOpenMs, t.AvgSendMs, t.AvgMarkMs)
		}
		if t.Deferred > 0 {
			fmt.Fprintf(a.Stdout, "  %d version(s) left PENDING while the queue was full; copy them with: pinion replicate resync %s/BUCKET\n", t.Deferred, name)
		}
		if t.Retrying > 0 {
			fmt.Fprintf(a.Stdout, "  %d queued version(s) are set aside after a failure and tried again\n", t.Retrying)
		}
		if t.LastError != "" {
			fmt.Fprintf(a.Stdout, "  last error: %s\n", t.LastError)
		}
	}
	for _, rs := range out.Resyncs {
		line := fmt.Sprintf("resync of %s: %s, %d key(s) looked at, %d version(s) queued", rs.Bucket, rs.State, rs.Scanned, rs.Queued)
		if rs.State == replication.ResyncRunning && rs.After != "" {
			line += ", at " + rs.After
		}
		if rs.Error != "" {
			line += ": " + rs.Error
		}
		fmt.Fprintln(a.Stdout, line)
	}
	return nil
}

// sinceTime reads the value of --since: an RFC 3339 time, a date
// (2006-01-02, midnight UTC) or how long ago ("72h", "30m").
func sinceTime(v string, now time.Time) (time.Time, error) {
	if at, err := time.Parse(time.RFC3339, v); err == nil {
		return at, nil
	}
	if at, err := time.Parse(time.DateOnly, v); err == nil {
		return at, nil
	}
	if d, err := time.ParseDuration(v); err == nil && d > 0 {
		return now.Add(-d), nil
	}
	return time.Time{}, usagef("--since %q: expected a time (2026-01-31T00:00:00Z), a date (2026-01-31) or how long ago (72h)", v)
}
