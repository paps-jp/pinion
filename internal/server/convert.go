// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"fmt"
	"path/filepath"
	"time"
)

// A server that ran alone keeps part of its configuration in files on its
// drives (.pinion.sys/config): the users, the names of the KMS keys, the
// replication targets and the approval requests. A cluster keeps them in its
// metadata log instead. When `pinion cluster init DIR...` makes such a server
// the first node of a cluster, that node puts them into the metadata on its
// first start; bucket settings and objects stay on the drives, which the
// cluster opens as they are.

// metaImported records that the configuration of the server the cluster was
// made from is in the metadata.
const metaImported = "cluster/imported"

// importServerState moves the server's configuration into the metadata once,
// retrying until it is done. Until then the node opens no request for new
// nodes, so that they do not start with the metadata of an empty cluster.
func (in *Instance) importServerState(ctx context.Context) {
	c := in.cluster
	backoff := time.Second
	for {
		err := in.importServerStateOnce(ctx)
		if err == nil {
			c.converted.Store(false)
			return
		}
		if ctx.Err() != nil {
			return
		}
		c.log.Warn("moving the server's configuration into the cluster metadata; retrying", "err", err, "in", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, 30*time.Second)
	}
}

func (in *Instance) importServerStateOnce(ctx context.Context) error {
	c := in.cluster
	// A barrier: once this entry is applied here, so is everything committed
	// before it, and metaImported tells whether an earlier start did the
	// work (files may hold state the cluster changed since).
	if err := c.setMeta(ctx, "cluster/import-barrier", []byte(time.Now().UTC().Format(time.RFC3339))); err != nil {
		return err
	}
	if _, ok := c.meta.get(metaImported); ok {
		return nil
	}
	var users, keys, targets, approvals int

	// Users, groups, policies and access keys: the state the store loaded
	// from the drives, proposed by the IAM worker on top of an empty log.
	if c.meta.committedRev("iam") == 0 && in.iamRepl != nil {
		sealed, rev, err := in.IAM.Sealed()
		if err != nil {
			return fmt.Errorf("IAM: %w", err)
		}
		if rev > 0 {
			in.iamRepl.save(sealed, rev)
			if err := in.iamRepl.wait(ctx); err != nil {
				return fmt.Errorf("IAM: %w", err)
			}
			users = len(in.IAM.ListUsers())
		}
	}

	var kmsPaths, targetPaths, approvalDirs []string
	for _, r := range in.roots {
		kmsPaths = append(kmsPaths, filepath.Join(r, ".pinion.sys", "config", "kms.json"))
		targetPaths = append(targetPaths, filepath.Join(r, ".pinion.sys", "config", "replication.json"))
		approvalDirs = append(approvalDirs, filepath.Join(r, ".pinion.sys", "config", "approvals"))
	}

	// KMS key names (the key material comes from PINION_KMS_SECRET_KEY).
	have := map[string]bool{}
	for _, k := range (raftKeyRegistry{c}).Keys() {
		have[k] = true
	}
	for _, k := range (&fileKeyRegistry{paths: kmsPaths}).Keys() {
		if have[k] {
			continue
		}
		if err := (raftKeyRegistry{c}).AddKey(k); err != nil {
			return fmt.Errorf("KMS key %s: %w", k, err)
		}
		keys++
	}

	// Replication targets, sealed with the root password like in the files.
	key := rootSealer{secret: in.cfg.RootPassword, old: in.cfg.RootPasswordOld}
	rs := raftTargetStore{c: c, key: key, reseal: &resealer{log: c.log}}
	if cur, err := rs.Targets(); err != nil {
		return fmt.Errorf("replication targets: %w", err)
	} else if len(cur) == 0 {
		ts, err := (&fileTargetStore{paths: targetPaths, key: key, log: c.log}).Targets()
		if err != nil {
			return fmt.Errorf("replication targets: %w", err)
		}
		if len(ts) > 0 {
			if err := rs.SaveTargets(ts); err != nil {
				return fmt.Errorf("replication targets: %w", err)
			}
			targets = len(ts)
		}
	}

	// Approval requests (sealed).
	ra := raftApprovals{c}
	cur, _ := ra.Load()
	files, _ := fileApprovals{dirs: approvalDirs}.Load()
	for id, val := range files {
		if _, ok := cur[id]; ok {
			continue
		}
		if err := ra.Put(id, val); err != nil {
			return fmt.Errorf("approval %s: %w", id, err)
		}
		approvals++
	}

	if err := c.setMeta(ctx, metaImported, []byte(time.Now().UTC().Format(time.RFC3339))); err != nil {
		return err
	}
	c.log.Info("the server's configuration is in the cluster metadata; new nodes can join",
		"users", users, "kmsKeys", keys, "replicationTargets", targets, "approvals", approvals)
	return nil
}
