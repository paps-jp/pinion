// SPDX-License-Identifier: MIT OR Apache-2.0

package server_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/client"
)

type upgradeCheck struct {
	Ready  bool `json:"ready"`
	Checks []struct {
		Name, State, Detail string
	} `json:"checks"`
	Versions map[string]string `json:"versions"`
}

func (u upgradeCheck) state(name string) string {
	for _, c := range u.Checks {
		if c.Name == name {
			return c.State
		}
	}
	return ""
}

func getUpgradeCheck(t *testing.T, nd *testNode) upgradeCheck {
	t.Helper()
	adm, err := client.New(nd.url, rootUser, rootPass, "us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	var u upgradeCheck
	if err := adm.Admin(context.Background(), http.MethodGet, "/cluster/upgrade-check", nil, nil, &u); err != nil {
		t.Fatal(err)
	}
	return u
}

func TestUpgradeCheck(t *testing.T) {
	nodes := startCluster(t, 4, 2) // one set of 8 drives, EC:4: writes need 5
	var u upgradeCheck
	for deadline := time.Now().Add(20 * time.Second); ; {
		u = getUpgradeCheck(t, nodes[0])
		if u.Ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a healthy cluster of four is not ready: %+v", u)
		}
		time.Sleep(200 * time.Millisecond)
	}
	for _, name := range []string{"nodes", "versions", "metadata", "locks", "pools", "heal"} {
		if u.state(name) != "ok" {
			t.Fatalf("check %s: %+v", name, u)
		}
	}
	if len(u.Versions) != 4 {
		t.Fatalf("versions: %v", u.Versions)
	}
	// A node is down: stopping another would take two away.
	stopNode(nodes[3])
	for deadline := time.Now().Add(15 * time.Second); ; {
		u = getUpgradeCheck(t, nodes[0])
		if !u.Ready && u.state("nodes") == "fail" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a node down is not reported: %+v", u)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func TestUpgradeCheckTwoMachines(t *testing.T) {
	nodes := startCluster(t, 2, 2) // one set of 4 drives, EC:2: writes need 3
	var u upgradeCheck
	for deadline := time.Now().Add(20 * time.Second); ; {
		u = getUpgradeCheck(t, nodes[0])
		if u.state("nodes") == "ok" && u.state("metadata") != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("check: %+v", u)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if u.Ready || u.state("metadata") != "fail" || u.state("pools") != "fail" {
		t.Fatalf("two machines without a witness: %+v", u)
	}
}
