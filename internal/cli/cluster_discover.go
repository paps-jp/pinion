// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"fmt"
	"net/http"
	"strings"
)

type newServerJSON struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	URL        string   `json:"url"`
	Drives     []string `json:"drives"`
	Version    string   `json:"version"`
	Compatible bool     `json:"compatible"`
}

// clusterDiscover lists the new servers waiting on the network (`pinion
// join` without a token), or finds one by address:
//
//	pinion cluster discover ALIAS [--address HOST]
func (a *App) clusterDiscover(alias, address string) error {
	c, err := a.adminClient(alias)
	if err != nil {
		return err
	}
	if address != "" {
		var s newServerJSON
		if err := c.Admin(a.Ctx, http.MethodPost, "/cluster/discover/probe", nil, map[string]any{"address": address}, &s); err != nil {
			return err
		}
	}
	var out struct {
		Servers []newServerJSON `json:"servers"`
	}
	if err := c.Admin(a.Ctx, http.MethodGet, "/cluster/discover", nil, nil, &out); err != nil {
		return err
	}
	if a.JSON {
		for _, s := range out.Servers {
			a.printJSON(a.Stdout, s)
		}
		return nil
	}
	if len(out.Servers) == 0 {
		fmt.Fprintln(a.Stdout, "No new server is waiting. Run `pinion join` (no token) on it; on another network, use --address HOST.")
		return nil
	}
	fmt.Fprintf(a.Stdout, "%-18s %-16s %-28s %-8s %s\n", "ID", "NAME", "ADDRESS", "DRIVES", "VERSION")
	for _, s := range out.Servers {
		v := s.Version
		if !s.Compatible {
			v += " (another version)"
		}
		fmt.Fprintf(a.Stdout, "%-18s %-16s %-28s %-8d %s\n", s.ID, s.Name, strings.TrimPrefix(s.URL, "https://"), len(s.Drives), v)
	}
	fmt.Fprintf(a.Stdout, "\nAdd them with `pinion cluster adopt %s ID:CODE...` (the code each server shows; --witness for a witness).\n", alias)
	return nil
}

// clusterAdopt adds waiting servers with the codes they show:
//
//	pinion cluster adopt ALIAS ID:CODE... [--witness]
func (a *App) clusterAdopt(alias string, pairs []string, witness bool) error {
	c, err := a.adminClient(alias)
	if err != nil {
		return err
	}
	var machines []map[string]string
	for _, p := range pairs {
		id, code, ok := strings.Cut(p, ":")
		if !ok || id == "" || code == "" {
			return usagef("give each server as ID:CODE (see `pinion cluster discover %s`), not %q", alias, p)
		}
		machines = append(machines, map[string]string{"id": id, "code": code})
	}
	as := "pool"
	if witness {
		as = "witness"
	}
	var out struct {
		Request struct {
			Nodes  int      `json:"nodes"`
			Drives []string `json:"drives"`
		} `json:"request"`
	}
	if err := c.Admin(a.Ctx, http.MethodPost, "/cluster/discover/adopt", nil, map[string]any{"machines": machines, "as": as}, &out); err != nil {
		return err
	}
	if witness {
		a.emit(map[string]any{"adopted": len(machines), "as": as}, "The witness is joining. `pinion cluster status "+alias+"` shows it once it runs.")
		return nil
	}
	a.emit(map[string]any{"adopted": len(machines), "as": as},
		fmt.Sprintf("%d server(s) are joining as a new pool of %d drives each. `pinion cluster add %s --status` shows the progress.",
			len(machines), len(out.Request.Drives), alias))
	return nil
}
