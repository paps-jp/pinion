// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"log/slog"
	"testing"

	"github.com/paps-jp/pinion/internal/storage/objmeta"
)

func TestMetaVersionIsTheClusterMinimum(t *testing.T) {
	c := &cluster{self: 0, log: slog.New(slog.DiscardHandler), builds: make([]build, 3)}
	c.pv.Store(&peerView{nodes: []string{"https://a:9000", "https://b:9000", "https://c:9000"}})
	current := build{known: true, version: "v1", meta: objmeta.MetaVersion, format: 4}

	// Peers not heard from yet may run an old build.
	if got := c.metaVersion(); got != objmeta.MetaVersionPlain {
		t.Fatalf("nothing known: %d", got)
	}
	c.mu.Lock()
	c.setBuild(1, current)
	c.setBuild(2, current)
	c.mu.Unlock()
	if got := c.metaVersion(); got != objmeta.MetaVersion || c.olderNodes {
		t.Fatalf("every node current: %d %v", got, c.olderNodes)
	}
	// A node restarted with a build that does not report formats.
	c.mu.Lock()
	c.setBuild(2, build{known: true})
	c.mu.Unlock()
	if got := c.metaVersion(); got != objmeta.MetaVersionPlain || !c.olderNodes {
		t.Fatalf("an old build: %d %v", got, c.olderNodes)
	}
	// One that reads inline data but not the newer hashes.
	c.mu.Lock()
	c.setBuild(2, build{known: true, version: "v0", meta: objmeta.MetaVersionInline})
	c.mu.Unlock()
	if got := c.metaVersion(); got != objmeta.MetaVersionInline {
		t.Fatalf("a build reading v3: %d", got)
	}
	// Upgraded: what it reported stays while it is offline.
	c.mu.Lock()
	c.setBuild(2, current)
	c.mu.Unlock()
	if got := c.metaVersion(); got != objmeta.MetaVersion || c.olderNodes {
		t.Fatalf("upgraded: %d %v", got, c.olderNodes)
	}
	if c.nodeVersion(2) != "v1" || c.nodeVersion(0) == "" {
		t.Fatalf("versions: %q %q", c.nodeVersion(2), c.nodeVersion(0))
	}
}
