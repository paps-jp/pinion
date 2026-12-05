// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/paps-jp/pinion/internal/admin"
	"github.com/paps-jp/pinion/internal/discover"
	"github.com/paps-jp/pinion/internal/version"
)

// The nodes of a cluster created with `pinion cluster init` list the new
// servers waiting on the network (`pinion join` without a token) and add
// them from the Console: the administrator enters the code each one shows,
// the node opens a pool (or witness) request and delivers its token to them
// (see internal/discover).

// NewServer is a waiting server as the admin API lists it.
type NewServer struct {
	discover.Seen
	// Compatible is false when it runs another version than this node.
	Compatible bool `json:"compatible"`
}

// discoverAdmin adapts the discovery to the admin API.
type discoverAdmin struct{ in *Instance }

func (a discoverAdmin) found() *discover.Listener { return a.in.cluster.found }

// List returns the new servers this node heard of.
func (a discoverAdmin) List(ctx context.Context) (any, error) {
	out := []NewServer{}
	for _, s := range a.found().List() {
		out = append(out, NewServer{Seen: s, Compatible: s.Version == version.Version})
	}
	return map[string]any{"servers": out, "version": version.Version}, nil
}

// Probe finds the new server at address.
func (a discoverAdmin) Probe(ctx context.Context, address string) (any, error) {
	b, err := discover.Probe(ctx, address)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errPoolInput, err)
	}
	a.found().Add(b, address, true)
	s, _ := a.found().Get(b.ID)
	return NewServer{Seen: s, Compatible: b.Version == version.Version}, nil
}

// Adopt adds the servers machines, as a new pool (as "pool") or as a witness
// (as "witness"): it checks every code, opens the request and delivers its
// token to each server, which then joins as with `pinion join TOKEN`.
func (a discoverAdmin) AdoptServers(ctx context.Context, machines []admin.AdoptRequest, as, by string) (any, error) {
	c := a.in.cluster
	if len(machines) == 0 {
		return nil, fmt.Errorf("%w: choose the servers to add", errPoolInput)
	}
	var found []discover.Seen
	for _, m := range machines {
		s, ok := a.found().Get(m.ID)
		if !ok {
			return nil, fmt.Errorf("%w: server %s is not listed any more; is it still waiting?", errPoolInput, m.ID)
		}
		if s.Version != version.Version {
			return nil, fmt.Errorf("%w: %s runs %s and this cluster %s; run the same version", errPoolInput, s.Name, s.Version, version.Version)
		}
		if discover.NormalizeCode(m.Code) != discover.Code(s.FP) {
			return nil, fmt.Errorf("%w: the code for %s does not match the one it shows", errPoolInput, s.Name)
		}
		found = append(found, s)
	}
	var st *PoolRequestStatus
	var err error
	switch as {
	case "witness":
		if len(found) != 1 {
			return nil, fmt.Errorf("%w: add one witness at a time", errPoolInput)
		}
		st, err = c.requestPool(ctx, 1, nil, by, true)
	case "pool", "":
		drives := found[0].Drives
		for _, s := range found {
			if len(s.Drives) == 0 {
				return nil, fmt.Errorf("%w: %s offers no drive; start it with --drives, or add it as a witness", errPoolInput, s.Name)
			}
			if !slices.Equal(s.Drives, drives) {
				return nil, fmt.Errorf("%w: the servers of a pool use the same drive paths (%s has %s, %s has %s)", errPoolInput,
					found[0].Name, strings.Join(drives, " "), s.Name, strings.Join(s.Drives, " "))
			}
		}
		st, err = c.requestPool(ctx, len(found), drives, by, false)
	default:
		return nil, fmt.Errorf("%w: add as \"pool\" or \"witness\"", errPoolInput)
	}
	if err != nil {
		return nil, err
	}
	for i, s := range found {
		if err := discover.Deliver(ctx, s.Beacon, machines[i].Code, st.Token); err != nil {
			_ = c.cancelPoolRequest(ctx)
			return nil, fmt.Errorf("%w: %v (the request is closed; add the servers again)", errPoolState, err)
		}
		a.found().Remove(s.ID)
	}
	c.log.Info("new servers added from the Console", "servers", len(found), "as", as, "by", by)
	return st, nil
}
