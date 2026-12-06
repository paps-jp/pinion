// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/paps-jp/pinion/internal/search"
)

type relayoutPlan struct {
	Nodes []struct {
		URL    string `json:"url"`
		Drives int    `json:"drives"`
		Total  int64  `json:"total"`
		Free   int64  `json:"free"`
		Used   int64  `json:"used"`
		Need   int64  `json:"need"`
		Writes int64  `json:"writes"`
	} `json:"nodes"`
	Drives     int      `json:"drives"`
	SetSize    int      `json:"setSize"`
	Sets       int      `json:"sets"`
	Parity     int      `json:"parity"`
	Pools      []int    `json:"pools"`
	Bytes      int64    `json:"bytes"`
	Used       int64    `json:"used"`
	Need       int64    `json:"need"`
	Free       int64    `json:"free"`
	Efficiency float64  `json:"efficiency"`
	Witnesses  int      `json:"witnesses"`
	Survives   string   `json:"survives"`
	AtRisk     int64    `json:"atRisk"`
	Exposed    []int    `json:"exposed"`
	Problems   []string `json:"problems"`
}

type relayoutStatus struct {
	Plan     relayoutPlan `json:"plan"`
	Relayout *struct {
		Phase      string `json:"phase"`
		Pool       int    `json:"pool"`
		Pools      []int  `json:"pools"`
		Rate       int64  `json:"rate"`
		Moved      int64  `json:"moved"`
		MovedBytes int64  `json:"movedBytes"`
		Failed     int64  `json:"failed"`
		Error      string `json:"error"`
	} `json:"relayout"`
}

// clusterRelayout lays the pools out again over every machine
// (`pinion cluster relayout ALIAS [--dry-run] [--rate 100MB] [--clean-trash]
// | --status | --cancel`).
func (a *App) clusterRelayout(alias string, dryRun, status, cancel, cleanTrash bool, rate string) error {
	c, err := a.adminClient(alias)
	if err != nil {
		return err
	}
	var bps int64
	if rate != "" {
		n, err := search.ParseSize(strings.TrimSuffix(strings.TrimSuffix(rate, "/s"), "ps"))
		if err != nil || n < 0 {
			return usagef("--rate: give bytes per second, for example 100MB")
		}
		bps = int64(n)
	}
	var st relayoutStatus
	switch {
	case cancel:
		if err := c.Admin(a.Ctx, http.MethodDelete, "/cluster/relayout", nil, nil, &st); err != nil {
			return err
		}
	case dryRun || status:
		if err := c.Admin(a.Ctx, http.MethodGet, "/cluster/relayout", nil, nil, &st); err != nil {
			return err
		}
		if status && rate != "" && st.Relayout != nil {
			if err := c.Admin(a.Ctx, http.MethodPatch, "/cluster/relayout", nil, map[string]any{"rate": bps}, &st); err != nil {
				return err
			}
		}
	default:
		if err := c.Admin(a.Ctx, http.MethodGet, "/cluster/relayout", nil, nil, &st); err != nil {
			return err
		}
		if len(st.Plan.Problems) == 0 {
			if err := c.Admin(a.Ctx, http.MethodPost, "/cluster/relayout", nil, map[string]any{"rate": bps, "cleanTrash": cleanTrash}, &st); err != nil {
				return err
			}
		}
	}
	if a.JSON {
		a.printJSON(a.Stdout, st)
		return nil
	}
	p := st.Plan
	w := a.Stdout
	if r := st.Relayout; r != nil && (status || cancel || !dryRun) && (r.Phase != "done" || status) {
		fmt.Fprintf(w, "Re-layout: %s", r.Phase)
		if r.Pool >= 0 {
			fmt.Fprintf(w, " (new pool %d)", r.Pool)
		}
		fmt.Fprintf(w, "; moved %d objects, %s", r.Moved, humanSize(r.MovedBytes))
		if r.Failed > 0 {
			fmt.Fprintf(w, ", %d failed", r.Failed)
		}
		if r.Rate > 0 {
			fmt.Fprintf(w, ", at most %s/s", humanSize(r.Rate))
		}
		fmt.Fprintln(w)
		if r.Error != "" {
			fmt.Fprintf(w, "Last error (retried): %s\n", r.Error)
		}
		if status || cancel {
			return nil
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "Data on one machine only (lost with it): %s\n", humanSize(p.AtRisk))
	if len(p.Exposed) > 0 {
		fmt.Fprintf(w, "Pools one machine stopping makes unreadable: %v (new data goes to them too)\n", p.Exposed)
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "New pool: %d drives over %d machines, %d set(s) of %d, EC:%d (%.0f%% of the space holds data)\n",
		p.Drives, len(p.Nodes), p.Sets, p.SetSize, p.Parity, p.Efficiency*100)
	switch p.Survives {
	case "service":
		fmt.Fprintln(w, "  A machine that stops: reads and writes go on; it catches up when it is back.")
	default:
		fmt.Fprintln(w, "  A machine that stops: no data is lost and reads go on; writes wait until it is back.")
		if p.Witnesses > 0 {
			fmt.Fprintln(w, "  (The witness keeps settings and operations going; a third machine keeps writes going too.)")
		} else {
			fmt.Fprintln(w, "  (A witness, `pinion cluster add ALIAS --witness`, keeps settings and operations going;")
			fmt.Fprintln(w, "  a third machine keeps writes going too.)")
		}
	}
	fmt.Fprintf(w, "  Data: %s, taking %s now and %s after (pools %v move).\n\n", humanSize(p.Bytes), humanSize(p.Used), humanSize(p.Need), p.Pools)
	fmt.Fprintf(w, "%-34s %7s %12s %12s %12s\n", "MACHINE", "DRIVES", "FREE", "NEEDS", "WRITES")
	for _, n := range p.Nodes {
		per := int64(0)
		if n.Drives > 0 {
			per = n.Writes / int64(n.Drives)
		}
		fmt.Fprintf(w, "%-34s %7d %12s %12s %12s (%s per drive)\n", n.URL, n.Drives, humanSize(n.Free), humanSize(n.Need), humanSize(n.Writes), humanSize(per))
	}
	if len(p.Problems) > 0 {
		fmt.Fprintln(w, "\nNot possible now:")
		for _, pr := range p.Problems {
			fmt.Fprintf(w, "  - %s\n", pr)
		}
		return fmt.Errorf("the re-layout cannot start")
	}
	if dryRun {
		fmt.Fprintln(w, "\nStart it with `pinion cluster relayout "+alias+"` (add --rate 100MB to spare the drives, --clean-trash to expire the trash first).")
		return nil
	}
	fmt.Fprintln(w, "\nStarted: the old pools drain into the new one while S3 keeps serving. `--status` shows the progress, `--cancel` stops it.")
	return nil
}
