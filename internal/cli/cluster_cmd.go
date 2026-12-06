// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/paps-jp/pinion/internal/clusterdir"
	"github.com/paps-jp/pinion/internal/topology"
)

const clusterUsage = `cluster init --advertise https://HOST:PORT ENDPOINT... [--cluster-dir DIR]
       pinion cluster init --advertise https://HOST:PORT DIR...   (this server's drives become node 1)
       pinion cluster join TOKEN --advertise https://HOST:PORT [--cluster-dir DIR]
       pinion cluster token [--cluster-dir DIR] | status ALIAS | upgrade-check ALIAS | remove ALIAS NODE_URL
       pinion cluster add ALIAS --nodes N [--drives /data{1...4}] | add ALIAS --witness | add ALIAS --status | add ALIAS --cancel
       pinion cluster relayout ALIAS [--dry-run] [--rate 100MB] [--clean-trash] | relayout ALIAS --status [--rate R] | --cancel
       pinion cluster discover ALIAS [--address HOST] | adopt ALIAS ID:CODE... [--witness]`

// runCluster creates and inspects multi-node clusters.
func runCluster(a *App, args []string) error {
	fl := newFlags()
	advertise := fl.String("advertise", "")
	dirFlag := fl.String("cluster-dir", a.env("PINION_CLUSTER_DIR"))
	nodesFlag := fl.String("nodes", "")
	drivesFlag := fl.String("drives", "")
	statusFlag := fl.Bool("status")
	cancelFlag := fl.Bool("cancel")
	dryRunFlag := fl.Bool("dry-run")
	cleanTrashFlag := fl.Bool("clean-trash")
	rateFlag := fl.String("rate", "")
	witnessFlag := fl.Bool("witness")
	addressFlag := fl.String("address", "")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return usagef("missing cluster subcommand")
	}
	d := a.clusterDir(*dirFlag)
	switch pos[0] {
	case "init":
		if *advertise == "" || len(pos) < 2 {
			return usagef("expected --advertise https://HOST:PORT and the pool endpoints (e.g. https://node{1...4}:9000/data{1...4})")
		}
		pool, err := topology.ExpandEllipses(pos[1:])
		if err != nil {
			return usagef("%v", err)
		}
		if !strings.Contains(pool[0], "://") {
			// Local paths: the drives of this server become node 1.
			return a.clusterConvert(d, *advertise, pool)
		}
		tok, err := clusterdir.Init(d, *advertise, pool)
		if err != nil {
			return err
		}
		c, _ := d.Load()
		nodes := poolNodes(pool)
		a.emit(map[string]any{"clusterId": c.ClusterID, "dir": d.Path, "token": tok, "nodes": nodes},
			fmt.Sprintf("Cluster %s created in %s (%d nodes, %d drives).\n\n"+
				"1. Start this node:            pinion server\n"+
				"2. On every other node, run:   pinion cluster join %s --advertise https://THAT-NODE:PORT\n"+
				"   then:                       pinion server\n\n"+
				"The pool is formatted once all %d nodes are up. The token is secret; `pinion cluster token` issues a new one.",
				c.ClusterID, d.Path, len(nodes), len(pool), tok, len(nodes)))
		return nil
	case "token":
		tok, err := d.NewToken()
		if err != nil {
			return err
		}
		a.emit(map[string]any{"token": tok}, tok)
		return nil
	case "join":
		if len(pos) != 2 || *advertise == "" {
			return usagef("expected TOKEN and --advertise https://HOST:PORT")
		}
		c, err := clusterdir.Join(a.Ctx, d, pos[1], *advertise)
		if err != nil {
			return err
		}
		a.emit(map[string]any{"clusterId": c.ClusterID, "dir": d.Path, "self": c.Self},
			fmt.Sprintf("Joined cluster %s as %s. Start the node with: pinion server", c.ClusterID, c.Self))
		return nil
	case "add":
		if len(pos) != 2 {
			return usagef("expected `pinion cluster add ALIAS --nodes N [--drives /data{1...4}]`")
		}
		n := 0
		if *nodesFlag != "" {
			if _, err := fmt.Sscanf(*nodesFlag, "%d", &n); err != nil || n < 1 {
				return usagef("--nodes must be a number of machines, not %q", *nodesFlag)
			}
		}
		return a.clusterAdd(pos[1], n, *drivesFlag, *statusFlag, *cancelFlag, *witnessFlag)
	case "discover":
		if len(pos) != 2 {
			return usagef("expected `pinion cluster discover ALIAS [--address HOST]`")
		}
		return a.clusterDiscover(pos[1], *addressFlag)
	case "adopt":
		if len(pos) < 3 {
			return usagef("expected `pinion cluster adopt ALIAS ID:CODE... [--witness]`")
		}
		return a.clusterAdopt(pos[1], pos[2:], *witnessFlag)
	case "relayout":
		if len(pos) != 2 {
			return usagef("expected `pinion cluster relayout ALIAS [--dry-run] [--rate 100MB] [--clean-trash] | --status | --cancel`")
		}
		return a.clusterRelayout(pos[1], *dryRunFlag, *statusFlag, *cancelFlag, *cleanTrashFlag, *rateFlag)
	case "upgrade-check":
		if len(pos) != 2 {
			return usagef("expected `pinion cluster upgrade-check ALIAS`")
		}
		return a.clusterUpgradeCheck(pos[1])
	case "status":
		if len(pos) != 2 {
			return usagef("expected ALIAS")
		}
		c, err := a.adminClient(pos[1])
		if err != nil {
			return err
		}
		var st struct {
			Self  string `json:"self"`
			Nodes []struct {
				URL     string `json:"url"`
				Online  bool   `json:"online"`
				Self    bool   `json:"self"`
				Raft    string `json:"raft"`
				Version string `json:"version,omitempty"`
			} `json:"nodes"`
			Metadata  map[string]any             `json:"metadata"`
			Members   map[string]json.RawMessage `json:"members"`
			LockNodes [][]string                 `json:"lockNodes"`
			Witnesses []string                   `json:"witnesses"`
		}
		if err := c.Admin(a.Ctx, http.MethodGet, "/cluster", nil, nil, &st); err != nil {
			return err
		}
		if a.JSON {
			a.printJSON(a.Stdout, st)
			return nil
		}
		fmt.Fprintf(a.Stdout, "%-34s %-8s %-9s %-16s\n", "NODE", "ONLINE", "METADATA", "VERSION")
		versions := map[string]bool{}
		for _, n := range st.Nodes {
			mark := ""
			if n.Self {
				mark = "  (answering)"
			}
			role := n.Raft
			if role == "" {
				role = "-"
			}
			ver := n.Version
			if ver == "" {
				ver = "-"
			}
			versions[ver] = true
			fmt.Fprintf(a.Stdout, "%-34s %-8v %-9s %-16s%s\n", n.URL, n.Online, role, ver, mark)
		}
		for _, w := range st.Witnesses {
			fmt.Fprintf(a.Stdout, "%-34s %-8s %-9s %-16s  (witness: votes and locks, no data)\n", w, "-", "voter", "-")
		}
		if len(versions) > 1 {
			fmt.Fprintln(a.Stdout, "\nThe nodes run different versions (or one was not heard from): new objects use only the formats every node reads until all run the same version.")
		}
		fmt.Fprintf(a.Stdout, "\nmetadata log: leader %v, term %v, commit %v\n", st.Metadata["leader"], st.Metadata["term"], st.Metadata["commit"])
		for i, g := range st.LockNodes {
			label := "lock service:"
			if i > 0 {
				label = "  moving to: "
			}
			fmt.Fprintf(a.Stdout, "%s %s\n", label, strings.Join(g, " "))
		}
		return nil
	case "remove", "leave":
		if len(pos) != 3 {
			return usagef("expected ALIAS NODE_URL")
		}
		c, err := a.adminClient(pos[1])
		if err != nil {
			return err
		}
		if err := c.Admin(a.Ctx, http.MethodPost, "/cluster/remove?node="+url.QueryEscape(pos[2]), nil, nil, nil); err != nil {
			return err
		}
		a.emit(map[string]any{"removed": pos[2]}, "Removed "+pos[2]+" from the cluster metadata.")
		return nil
	}
	return usagef("unknown cluster subcommand %q", pos[0])
}

func poolNodes(pool []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range pool {
		if b, err := clusterdir.NodeBase(e); err == nil && !seen[b] {
			seen[b] = true
			out = append(out, b)
		}
	}
	sort.Strings(out)
	return out
}
