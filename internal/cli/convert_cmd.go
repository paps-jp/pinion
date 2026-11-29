// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// convertStatus is the server's view of a MinIO takeover conversion.
type convertStatus struct {
	Enabled bool `json:"enabled"`
	Options struct {
		Rate    float64 `json:"rate"`
		Workers int     `json:"workers"`
	} `json:"options"`
	Buckets map[string]struct {
		After     string   `json:"after"`
		Pass      int      `json:"pass"`
		Done      bool     `json:"done"`
		Converted int64    `json:"converted"`
		Bytes     int64    `json:"bytes"`
		Removed   int64    `json:"removed"`
		Failed    int64    `json:"failed"`
		Failures  []string `json:"failures"`
	} `json:"buckets"`
	Started   time.Time `json:"started"`
	Running   bool      `json:"running"`
	Paused    string    `json:"paused"`
	KeysPerS  float64   `json:"keysPerSecond"`
	LastError string    `json:"lastError"`
}

// pinion admin convert status|start|pause ALIAS [--rate N] [--workers N]
func (a *App) adminConvert(args []string) error {
	if len(args) < 2 {
		return usagef("usage: pinion admin convert status|start|pause ALIAS [--rate N] [--workers N]")
	}
	sub := args[0]
	fl := newFlags()
	rate := fl.String("rate", "")
	workers := fl.String("workers", "")
	pos, err := fl.Parse(args[1:])
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("expected one ALIAS")
	}
	c, err := a.adminClient(pos[0])
	if err != nil {
		return err
	}
	var st convertStatus
	switch sub {
	case "status":
		err = c.Admin(a.Ctx, http.MethodGet, "/convert", nil, nil, &st)
	case "start":
		q := url.Values{"action": {"start"}}
		if *rate != "" {
			q.Set("rate", *rate)
		}
		if *workers != "" {
			q.Set("workers", *workers)
		}
		err = c.Admin(a.Ctx, http.MethodPost, "/convert?"+q.Encode(), nil, nil, &st)
	case "pause":
		err = c.Admin(a.Ctx, http.MethodPost, "/convert?action=pause", nil, nil, &st)
	default:
		return usagef("unknown convert subcommand %q (status, start or pause)", sub)
	}
	if err != nil {
		return err
	}
	if a.JSON {
		a.printJSON(a.Stdout, st)
		return nil
	}
	w := a.Stdout
	state := "stopped"
	switch {
	case st.Running && st.Paused != "":
		state = "waiting: " + st.Paused
	case st.Running:
		state = "running"
	case st.Enabled:
		state = "enabled (starts with the server)"
	}
	rateText := "no limit"
	if st.Options.Rate > 0 {
		rateText = fmt.Sprintf("%g keys/s", st.Options.Rate)
	}
	fmt.Fprintf(w, "Conversion of the MinIO data: %s (limit %s, %d workers, now %.0f keys/s)\n", state, rateText, st.Options.Workers, st.KeysPerS)
	if !st.Started.IsZero() {
		fmt.Fprintf(w, "started %s\n", st.Started.Local().Format("2006-01-02 15:04"))
	}
	names := make([]string, 0, len(st.Buckets))
	for n := range st.Buckets {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		b := st.Buckets[n]
		where := fmt.Sprintf("pass %d at %q", b.Pass, b.After)
		if b.Done {
			where = "done"
		}
		fmt.Fprintf(w, "  %-20s converted %s (%s), MinIO files removed %s, failed %d, %s\n", n, thousands(b.Converted), humanSize(b.Bytes),
			thousands(b.Removed), b.Failed, where)
		for _, f := range b.Failures {
			fmt.Fprintf(w, "    failed: %s\n", f)
		}
	}
	if st.LastError != "" {
		fmt.Fprintf(w, "last error: %s\n", strings.TrimSpace(st.LastError))
	}
	return nil
}
