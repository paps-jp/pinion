// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"github.com/paps-jp/pinion/internal/storage/objmeta"
	"github.com/paps-jp/pinion/internal/version"
)

// build is what a node reports about its build in its ping answer. While
// the nodes of a deployment are upgraded one at a time, they run different
// builds; a node writes only what every node reads.
type build struct {
	known   bool   // the node answered a ping since this node started
	version string // its version ("" before builds reported it)
	meta    int    // the newest meta.json version it reads (0: not reported)
	format  int    // the newest format.json version it reads (0: not reported)
}

// readsMeta is the newest meta.json version the node reads. Builds that do
// not report it (v1.0.0-rc.18 and older) read version 2 at least (rc.11 and
// older no more); a node not heard from since this one started may be one
// of them.
func (b build) readsMeta() int {
	if !b.known || b.meta == 0 {
		return objmeta.MetaVersionPlain
	}
	return b.meta
}

// setBuild records what node i reported (c.mu held) and logs when nodes
// that answered read fewer formats than this one, and when that ends.
func (c *cluster) setBuild(i int, b build) {
	old := c.builds[i]
	c.builds[i] = b
	if old.known && old.version != b.version {
		c.log.Info("node runs another version", "node", c.view().nodes[i], "was", old.version, "now", b.version)
	}
	var older []string
	nodes := c.view().nodes
	for j, b := range c.builds {
		if j != c.self && j < len(nodes) && b.known && b.readsMeta() < objmeta.MetaVersion {
			older = append(older, nodes[j])
		}
	}
	switch {
	case len(older) > 0 && !c.olderNodes:
		c.olderNodes = true
		c.log.Warn("nodes run an older version: new objects are written without the formats they cannot read (inline data, CRC-32C block hashes) until every node runs this version",
			"version", version.Version, "nodes", older)
	case len(older) == 0 && c.olderNodes:
		c.olderNodes = false
		c.log.Info("every node reads the formats of this version again", "version", version.Version)
	}
}

// metaVersion is the newest meta.json version every node of the deployment
// reads (erasure.Options.MetaVersion).
func (c *cluster) metaVersion() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.metaVersionLocked()
}

func (c *cluster) metaVersionLocked() int {
	v := objmeta.MetaVersion
	for i, b := range c.builds {
		if i != c.self && i < len(c.view().nodes) {
			v = min(v, b.readsMeta())
		}
	}
	return v
}

// nodeVersion is the version node i reported ("" if unknown).
func (c *cluster) nodeVersion(i int) string {
	if i == c.self {
		return version.Version
	}
	if i < len(c.builds) {
		return c.builds[i].version
	}
	return ""
}
