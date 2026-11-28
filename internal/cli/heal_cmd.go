// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/client"
)

type healItem struct {
	Bucket string   `json:"bucket"`
	Key    string   `json:"key"`
	State  string   `json:"state"`
	Drives []string `json:"drives"`
	Detail string   `json:"detail"`
}

type healJob struct {
	ID       string           `json:"id"`
	Kind     string           `json:"kind"`
	Running  bool             `json:"running"`
	Started  time.Time        `json:"started"`
	Finished time.Time        `json:"finished"`
	Checked  int64            `json:"checked"`
	Counts   map[string]int64 `json:"counts"`
	Items    []healItem       `json:"items"`
	Error    string           `json:"error"`
}

// runHealJob starts a heal or verify job and waits for it.
func (a *App) runHealJob(kind string, args []string) (*healJob, error) {
	fl := newFlags()
	dry := fl.Bool("dry-run")
	deep := fl.Bool("deep")
	noDeep := fl.Bool("no-deep")
	noWait := fl.Bool("no-wait")
	status := fl.Bool("status")
	replica := fl.Bool("replica")
	pos, err := fl.Parse(args)
	if err != nil {
		return nil, err
	}
	if len(pos) != 1 {
		return nil, usagef("expected ALIAS[/BUCKET[/PREFIX]]")
	}
	t, err := a.parseTarget(pos[0], true)
	if err != nil {
		return nil, err
	}
	c := t.c
	var j healJob
	if *status {
		if err := c.Admin(a.Ctx, http.MethodGet, "/heal", nil, nil, &j); err != nil {
			return nil, err
		}
		return &j, nil
	}
	q := url.Values{}
	if t.Bucket != "" {
		q.Set("bucket", t.Bucket)
	}
	if t.Key != "" {
		q.Set("prefix", t.Key)
	}
	if *dry {
		q.Set("dryRun", "1")
	}
	if *deep {
		q.Set("deep", "1")
	}
	if *noDeep {
		q.Set("deep", "0")
	}
	path := "/" + kind
	if *replica {
		if kind != "verify" || t.Bucket == "" {
			return nil, usagef("--replica needs `pinion verify --replica ALIAS/BUCKET`")
		}
		path = "/replication/verify"
		q = url.Values{"bucket": {t.Bucket}}
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	if err := c.Admin(a.Ctx, http.MethodPost, path, nil, nil, &j); err != nil {
		return nil, err
	}
	if *noWait {
		return &j, nil
	}
	return a.waitJob(c, j)
}

func (a *App) waitJob(c *client.Client, j healJob) (*healJob, error) {
	last := int64(-1)
	for j.Running {
		select {
		case <-a.Ctx.Done():
			return nil, a.Ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
		if err := c.Admin(a.Ctx, http.MethodGet, "/heal", nil, nil, &j); err != nil {
			return nil, err
		}
		if !a.JSON && j.Checked/1000 != last/1000 && j.Checked >= 1000 {
			fmt.Fprintf(a.Stderr, "  ... %d objects checked\n", j.Checked)
		}
		last = j.Checked
	}
	return &j, nil
}

func (a *App) printJob(j *healJob) {
	states := make([]string, 0, len(j.Counts))
	for s := range j.Counts {
		states = append(states, s)
	}
	sort.Strings(states)
	var parts []string
	for _, s := range states {
		parts = append(parts, fmt.Sprintf("%s=%d", s, j.Counts[s]))
	}
	state := "finished"
	if j.Running {
		state = "running"
	}
	fmt.Fprintf(a.Stdout, "%s %s: %d objects checked (%s)\n", j.Kind, state, j.Checked, strings.Join(parts, ", "))
	for _, it := range j.Items {
		name := it.Bucket
		if it.Key != "" {
			name += "/" + it.Key
		}
		fmt.Fprintf(a.Stdout, "  %-8s %s", it.State, name)
		if it.Detail != "" {
			fmt.Fprintf(a.Stdout, "  - %s", it.Detail)
		}
		fmt.Fprintln(a.Stdout)
	}
	if j.Error != "" {
		fmt.Fprintf(a.Stdout, "  error: %s\n", j.Error)
	}
}

// adminHeal: pinion admin heal ALIAS[/BUCKET[/PREFIX]] [--dry-run] [--deep] [--no-wait] [--status]
func (a *App) adminHeal(args []string) error {
	j, err := a.runHealJob("heal", args)
	if err != nil {
		return err
	}
	if a.JSON {
		a.printJSON(a.Stdout, j)
	} else {
		a.printJob(j)
	}
	if !j.Running && j.Counts["failed"] > 0 {
		return fmt.Errorf("%d object(s) could not be healed (not enough healthy drives)", j.Counts["failed"])
	}
	return nil
}

// runVerify: pinion verify ALIAS[/BUCKET[/PREFIX]] [--no-deep]
func runVerify(a *App, args []string) error {
	j, err := a.runHealJob("verify", args)
	if err != nil {
		return err
	}
	if a.JSON {
		a.printJSON(a.Stdout, j)
	} else {
		a.printJob(j)
	}
	bad := j.Counts["damaged"] + j.Counts["failed"]
	if j.Kind == "replica-verify" {
		bad += j.Counts["missing"]
		if !j.Running && bad > 0 {
			return fmt.Errorf("%d object(s) are missing or different on the replica; run `pinion replicate resync` and check `pinion replicate status`", bad)
		}
	} else if !j.Running && bad > 0 {
		return fmt.Errorf("verify found %d damaged object(s); repair them with `pinion admin heal` (erasure pools) or restore them from a copy", bad)
	}
	if !a.JSON && !j.Running {
		if j.Kind == "replica-verify" {
			fmt.Fprintln(a.Stdout, "Every checked object matches its replica.")
		} else {
			fmt.Fprintln(a.Stdout, "All checked data is intact.")
		}
	}
	return nil
}

const chaosUsage = `chaos kill-drive|slow-drive|corrupt|revive ALIAS DRIVE [--delay 500ms] [--count 10] | chaos status ALIAS`

// runChaos injects drive faults into a server started with --dev or
// PINION_CHAOS=1.
func runChaos(a *App, args []string) error {
	fl := newFlags()
	delay := fl.String("delay", "")
	countStr := fl.String("count", "")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) < 2 {
		return usagef("expected ACTION ALIAS [DRIVE]")
	}
	c, err := a.adminClient(pos[1])
	if err != nil {
		return err
	}
	if pos[0] == "status" {
		var out struct {
			Drives []map[string]any `json:"drives"`
		}
		if err := c.Admin(a.Ctx, http.MethodGet, "/chaos", nil, nil, &out); err != nil {
			return err
		}
		if a.JSON {
			a.printJSON(a.Stdout, out)
			return nil
		}
		fmt.Fprintf(a.Stdout, "%-10s %-8s %-8s %s\n", "DRIVE", "MODE", "ONLINE", "ENDPOINT")
		for _, d := range out.Drives {
			mode := d["mode"]
			if mode == nil {
				mode = "-" // owned by another node
			}
			fmt.Fprintf(a.Stdout, "%-10v %-8v %-8v %v\n", d["drive"], mode, d["online"], d["endpoint"])
		}
		return nil
	}
	if len(pos) != 3 {
		return usagef("expected ACTION ALIAS DRIVE")
	}
	count := 0
	if *countStr != "" {
		if count, err = strconv.Atoi(*countStr); err != nil || count < 1 {
			return usagef("--count must be a positive number")
		}
	}
	req := map[string]any{"action": pos[0], "drive": pos[2], "delay": *delay, "count": count}
	var res map[string]any
	if err := c.Admin(a.Ctx, http.MethodPost, "/chaos", nil, req, &res); err != nil {
		return err
	}
	txt := fmt.Sprintf("%s %v (%v): mode %v", pos[0], res["drive"], res["endpoint"], res["mode"])
	if n, ok := res["corruptedFiles"]; ok {
		txt += fmt.Sprintf(", %v shard file(s) corrupted; run `pinion verify %s` to see the damage", n, pos[1])
	}
	a.emit(res, txt)
	return nil
}
