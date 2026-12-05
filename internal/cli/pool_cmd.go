// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/paps-jp/pinion/internal/search"
)

type poolDecomJSON struct {
	Started   time.Time `json:"started"`
	Finished  time.Time `json:"finished"`
	Pass      int       `json:"pass"`
	Moved     int64     `json:"moved"`
	Bytes     int64     `json:"bytes"`
	Failed    int64     `json:"failed"`
	LastError string    `json:"lastError"`
	Uploads   int       `json:"uploads"`
	Bucket    string    `json:"bucket"`
}

type poolJSON struct {
	Index        int            `json:"index"`
	State        string         `json:"state"`
	Present      bool           `json:"present"`
	Drives       int            `json:"drives"`
	SetSize      int            `json:"setSize"`
	Parity       int            `json:"parity"`
	First        string         `json:"first"`
	Objects      int64          `json:"objects"`
	Bytes        int64          `json:"bytes"`
	Decommission *poolDecomJSON `json:"decommission"`
	Tier         string         `json:"tier"`
}

// adminPool lists the pools and decommissions one:
//
//	pinion admin pool ls ALIAS
//	pinion admin pool add ALIAS ENDPOINT... (a running distributed deployment)
//	pinion admin pool decommission ALIAS INDEX
//	pinion admin pool cancel ALIAS INDEX
//	pinion admin pool tier ALIAS INDEX cold|standard
func (a *App) adminPool(args []string) error {
	if len(args) < 2 {
		return usagef("expected `pinion admin pool ls ALIAS | add ALIAS ENDPOINT... | decommission ALIAS INDEX | cancel ALIAS INDEX | tier ALIAS INDEX cold|standard`")
	}
	c, err := a.adminClient(args[1])
	if err != nil {
		return err
	}
	var out struct {
		Pools []poolJSON `json:"pools"`
	}
	switch args[0] {
	case "ls", "status", "list":
		if err := c.Admin(a.Ctx, http.MethodGet, "/pools", nil, nil, &out); err != nil {
			return err
		}
	case "add":
		if len(args) < 3 {
			return usagef("expected `pinion admin pool add ALIAS http(s)://node{5...8}:9000/data{1...4}` (the new nodes run first)")
		}
		fmt.Fprintln(a.Stderr, "Formatting the new pool and waiting for every node to open it...")
		if err := c.Admin(a.Ctx, http.MethodPost, "/pools", nil, map[string]any{"endpoints": args[2:]}, &out); err != nil {
			return err
		}
	case "decommission", "cancel":
		if len(args) != 3 {
			return usagef("expected `pinion admin pool %s ALIAS INDEX`", args[0])
		}
		n, err := strconv.Atoi(args[2])
		if err != nil || n < 0 {
			return usagef("INDEX must be a pool number (see `pinion admin pool ls`), not %q", args[2])
		}
		if err := c.Admin(a.Ctx, http.MethodPost, fmt.Sprintf("/pools/%d/%s", n, args[0]), nil, nil, &out); err != nil {
			return err
		}
	case "tier":
		if len(args) != 4 || (args[3] != "cold" && args[3] != "standard") {
			return usagef("expected `pinion admin pool tier ALIAS INDEX cold|standard`")
		}
		n, err := strconv.Atoi(args[2])
		if err != nil || n < 0 {
			return usagef("INDEX must be a pool number (see `pinion admin pool ls`), not %q", args[2])
		}
		if err := c.Admin(a.Ctx, http.MethodPost, fmt.Sprintf("/pools/%d/tier?tier=%s", n, args[3]), nil, nil, &out); err != nil {
			return err
		}
	default:
		return usagef("unknown pool subcommand %q", args[0])
	}
	if a.JSON {
		for _, p := range out.Pools {
			a.printJSON(a.Stdout, p)
		}
		return nil
	}
	for _, p := range out.Pools {
		where := p.First
		if !p.Present {
			where = "(drives removed)"
		}
		state := p.State
		if p.Tier == "cold" {
			state += " (cold)"
		}
		fmt.Fprintf(a.Stdout, "pool %d  %-16s %2d drives, sets of %d, EC:%d  %8s in %d objects  %s\n",
			p.Index, state, p.Drives, p.SetSize, p.Parity, search.FormatSize(p.Bytes), p.Objects, where)
		if d := p.Decommission; d != nil {
			line := fmt.Sprintf("        decommission: %d moved (%s), pass %d", d.Moved, search.FormatSize(d.Bytes), d.Pass+1)
			if d.Failed > 0 {
				line += fmt.Sprintf(", %d failed (last: %s)", d.Failed, d.LastError)
			}
			if d.Uploads > 0 {
				line += fmt.Sprintf(", waiting for %d open multipart uploads", d.Uploads)
			}
			if !d.Finished.IsZero() {
				line += ", finished " + d.Finished.Local().Format("2006-01-02 15:04") + ": the pool holds no data (a server started with a drive list: remove its drives from it at the next restart)"
			} else if d.Bucket != "" {
				line += ", at bucket " + d.Bucket
			}
			fmt.Fprintln(a.Stdout, line)
		}
	}
	return nil
}
