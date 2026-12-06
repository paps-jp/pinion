// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"fmt"
	"net/http"
	"slices"
)

// clusterUpgradeCheck: pinion cluster upgrade-check ALIAS. It tells whether
// the nodes can be stopped one at a time now (to upgrade them), and fails
// when they cannot.
func (a *App) clusterUpgradeCheck(alias string) error {
	c, err := a.adminClient(alias)
	if err != nil {
		return err
	}
	var st struct {
		Ready  bool `json:"ready"`
		Checks []struct {
			Name   string `json:"name"`
			State  string `json:"state"`
			Detail string `json:"detail"`
		} `json:"checks"`
		Versions map[string]string `json:"versions"`
	}
	if err := c.Admin(a.Ctx, http.MethodGet, "/cluster/upgrade-check", nil, nil, &st); err != nil {
		return err
	}
	if a.JSON {
		a.printJSON(a.Stdout, st)
	} else {
		failed := 0
		for _, ch := range st.Checks {
			mark := map[string]string{"ok": "ok  ", "warn": "WARN", "fail": "FAIL"}[ch.State]
			fmt.Fprintf(a.Stdout, "%s  %-9s %s\n", mark, ch.Name, ch.Detail)
			if ch.State == "fail" {
				failed++
			}
		}
		var nodes []string
		for n := range st.Versions {
			nodes = append(nodes, n)
		}
		slices.Sort(nodes)
		fmt.Fprintln(a.Stdout)
		for _, n := range nodes {
			v := st.Versions[n]
			if v == "" {
				v = "-"
			}
			fmt.Fprintf(a.Stdout, "%-34s %s\n", n, v)
		}
		if st.Ready {
			fmt.Fprintln(a.Stdout, "\nReady: stop, upgrade and start the nodes one at a time; run this check again before each one.")
		}
	}
	if !st.Ready {
		return fmt.Errorf("not ready to stop a node: fix the checks marked FAIL first")
	}
	return nil
}
