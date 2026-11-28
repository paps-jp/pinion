// SPDX-License-Identifier: MIT OR Apache-2.0

// Package topology defines Pinion's cluster data model.
//
//	Cluster
//	 └ Pool       (unit of expansion)
//	    └ Set     (group of drives; erasure-coded when it has >1 drive)
//	       └ Drive
//
// A single-node, single-drive server is simply a cluster with one pool, one
// set and one drive. The same code paths and the same on-disk format are used
// for every size, so a deployment can grow without data migration.
package topology

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"regexp"
	"strconv"
	"strings"
)

// FormatVersion is the newest on-disk format version this build reads.
// Single-drive deployments write v2; erasure-coded pools write v3. Readers
// must refuse formats newer than this value.
const FormatVersion = 3

// Drive is one storage location.
type Drive struct {
	Pool, Set, Index int
	// Endpoint is a local path (single node) or a URL (future distributed mode).
	Endpoint string
	// ID is a stable identifier persisted in the drive's format file.
	ID string
}

// Set is a group of drives that store each object together.
type Set struct {
	Index  int
	Drives []Drive
	// DataShards/ParityShards describe erasure coding. A 1-drive set has
	// DataShards=1, ParityShards=0 (no redundancy).
	DataShards, ParityShards int
}

// Pool is the unit of expansion.
type Pool struct {
	Index int
	Sets  []Set
}

// Cluster is the full topology.
type Cluster struct {
	DeploymentID string
	Pools        []Pool
}

// NewSingleDrive builds the topology for one local drive.
func NewSingleDrive(path, deploymentID string) *Cluster {
	return &Cluster{
		DeploymentID: deploymentID,
		Pools: []Pool{{Index: 0, Sets: []Set{{
			Index:      0,
			Drives:     []Drive{{Endpoint: path}},
			DataShards: 1,
		}}}},
	}
}

// NewErasure builds the topology of one pool of local or remote drives
// split into sets of setSize drives with the given parity.
func NewErasure(endpoints []string, setSize, parity int, deploymentID string) *Cluster {
	p := Pool{Index: 0}
	for s := 0; s*setSize < len(endpoints); s++ {
		set := Set{Index: s, DataShards: setSize - parity, ParityShards: parity}
		for i := 0; i < setSize; i++ {
			set.Drives = append(set.Drives, Drive{Pool: 0, Set: s, Index: i, Endpoint: endpoints[s*setSize+i]})
		}
		p.Sets = append(p.Sets, set)
	}
	return &Cluster{DeploymentID: deploymentID, Pools: []Pool{p}}
}

// SetCount returns the total number of sets across pools.
func (c *Cluster) SetCount() int {
	n := 0
	for _, p := range c.Pools {
		n += len(p.Sets)
	}
	return n
}

// Locate returns the (pool, set) that owns bucket/key. Placement is
// deterministic and needs no central metadata server.
//
// P0 has exactly one pool; weighted placement across pools and background
// rebalancing are planned for P3.
func (c *Cluster) Locate(bucket, key string) (pool, set int) {
	p := c.Pools[0]
	if len(p.Sets) == 1 {
		return 0, 0
	}
	h := fnv.New64a()
	h.Write([]byte(c.DeploymentID))
	h.Write([]byte{0})
	h.Write([]byte(bucket))
	h.Write([]byte{0})
	h.Write([]byte(key))
	return 0, int(h.Sum64() % uint64(len(p.Sets)))
}

// NewID returns a random 128-bit hex identifier.
func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

var ellipsisRe = regexp.MustCompile(`\{(\d+)\.\.\.(\d+)\}`)

// ExpandEllipses expands MinIO-style arguments such as /data{1...4} or
// http://node{1...4}/data{1...2}. Arguments without ellipses are returned
// unchanged.
func ExpandEllipses(args []string) ([]string, error) {
	var out []string
	for _, a := range args {
		exp, err := expandOne(a)
		if err != nil {
			return nil, err
		}
		out = append(out, exp...)
	}
	return out, nil
}

func expandOne(s string) ([]string, error) {
	loc := ellipsisRe.FindStringSubmatchIndex(s)
	if loc == nil {
		return []string{s}, nil
	}
	startStr, endStr := s[loc[2]:loc[3]], s[loc[4]:loc[5]]
	start, _ := strconv.Atoi(startStr)
	end, _ := strconv.Atoi(endStr)
	if end < start {
		return nil, fmt.Errorf("invalid ellipsis range %q", s[loc[0]:loc[1]])
	}
	width := 0
	if strings.HasPrefix(startStr, "0") && len(startStr) > 1 {
		width = len(startStr)
	}
	prefix, rest := s[:loc[0]], s[loc[1]:]
	tails, err := expandOne(rest)
	if err != nil {
		return nil, err
	}
	var out []string
	for i := start; i <= end; i++ {
		n := strconv.Itoa(i)
		for len(n) < width {
			n = "0" + n
		}
		for _, t := range tails {
			out = append(out, prefix+n+t)
		}
	}
	return out, nil
}
