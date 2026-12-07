// SPDX-License-Identifier: MIT OR Apache-2.0

// Package server assembles a Pinion server from its configuration.
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/paps-jp/pinion/internal/admin"
	"github.com/paps-jp/pinion/internal/approval"
	"github.com/paps-jp/pinion/internal/auth"
	"github.com/paps-jp/pinion/internal/clusterdir"
	"github.com/paps-jp/pinion/internal/discover"
	"github.com/paps-jp/pinion/internal/ext"
	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/kms"
	"github.com/paps-jp/pinion/internal/lifecycle"
	"github.com/paps-jp/pinion/internal/metrics"
	"github.com/paps-jp/pinion/internal/minioformat"
	"github.com/paps-jp/pinion/internal/notify"
	"github.com/paps-jp/pinion/internal/oidc"
	"github.com/paps-jp/pinion/internal/otel"
	"github.com/paps-jp/pinion/internal/plugin"
	"github.com/paps-jp/pinion/internal/raft"
	"github.com/paps-jp/pinion/internal/replication"
	"github.com/paps-jp/pinion/internal/rpc"
	"github.com/paps-jp/pinion/internal/s3"
	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/disk" // registers the "disk" backend
	"github.com/paps-jp/pinion/internal/storage/drive"
	"github.com/paps-jp/pinion/internal/storage/erasure"
	"github.com/paps-jp/pinion/internal/storage/overlay"
	"github.com/paps-jp/pinion/internal/textindex"
	"github.com/paps-jp/pinion/internal/topology"
	"github.com/paps-jp/pinion/internal/version"
)

// Config is the resolved server configuration.
type Config struct {
	// Drives are local directories, or http(s)://host:port/path endpoints
	// of a distributed pool (the same list, in the same order, on every node).
	Drives []string
	// DriveGroups are the sizes of the arguments that gave Drives (an
	// argument with an ellipsis is one group, consecutive plain arguments
	// another). Drives beyond the existing pools that form a group of their
	// own become a new pool. Empty: one group.
	DriveGroups []int
	// Backend, when set, serves the objects instead of Drives; Drives[0] is
	// then only the directory for the server's own state. Used to serve a
	// read-only MinIO deployment to `pinion migrate import`.
	Backend storage.SetBackend
	// MinIOTakeover lists the drives of a stopped MinIO deployment to serve
	// in place (internal/storage/overlay): its objects are read where they
	// are and every change goes to the single Pinion drive (Drives[0]).
	MinIOTakeover []string
	// Address is the S3 listen address (host:port) of this node; it
	// identifies the node's own endpoints in a distributed pool.
	Address string
	// ServerName is the name this server gives itself on the Topology page
	// and to the servers it pairs with for backups ("": the host name). A
	// container's host name is the id the runtime gave it.
	ServerName string
	// ServerURL is the S3 endpoint other machines reach this server by; the
	// Topology page shows it ("": the listen addresses). A container sees
	// only its inner addresses, not the ones the runtime publishes.
	ServerURL string
	// TLSCert is the certificate the S3 port presents (DER; nil: plain
	// HTTP). A backup pairing states its fingerprint, which the sending
	// server pins.
	TLSCert []byte
	// PairingPort is the UDP port this server answers on for its receiving
	// code (0: pairing.Port, negative: it does not answer).
	PairingPort int
	// NoLANDiscovery: this server does not answer who is on the network (the
	// Topology map of other servers); it still answers for its receiving code.
	NoLANDiscovery bool
	// BackupEvery is how often the backup links are completed (new buckets,
	// failed setups; 0: 30 s).
	BackupEvery time.Duration
	// Gate serves the internal RPC while the server starts (required for a
	// distributed pool; see NewGate).
	Gate *Gate
	// RPCTLS configures TLS for calls to other nodes (https endpoints).
	RPCTLS *tls.Config
	// ClusterDir is set for clusters created with `pinion cluster init/join`:
	// the node certificates come from there, nodes must present them for
	// the internal RPC (mutual TLS), and Bootstrap is the initial metadata
	// membership (empty for joined nodes).
	ClusterDir string
	Bootstrap  []string
	// Standby are this node's drive endpoints while it waits to be added to
	// the deployment of Drives as part of a new pool (`pinion join`).
	Standby []string
	// Converted is set on the first node of a cluster made from the drives
	// of a server that ran alone (`pinion cluster init DIR...`): the
	// configuration that server kept in files on its drives (users, KMS key
	// names, replication targets, approvals) goes into the cluster metadata.
	Converted bool
	// Witness is this node's URL when it is a witness (NewWitness): a node
	// with no drive that votes in the metadata group and holds locks.
	Witness string
	// KMSSecretKey enables SSE-S3 and SSE-KMS ("name:base64 of 32 bytes",
	// PINION_KMS_SECRET_KEY / MINIO_KMS_SECRET_KEY).
	KMSSecretKey string
	// AllowInsecureSSEC accepts SSE-C over plain HTTP (development).
	AllowInsecureSSEC bool
	// ReplicationBackoff is the first replication retry delay (tests).
	ReplicationBackoff time.Duration
	// ReplicationWorkers is the number of senders per replication target
	// (0: replication.DefaultShards).
	ReplicationWorkers int
	// ReplicationQueueLimit is the most replications kept queued per target
	// (0: replication.DefaultQueueLimit).
	ReplicationQueueLimit int
	// Telemetry exports OpenTelemetry traces, metrics and logs (optional).
	Telemetry *otel.Telemetry
	// OIDC enables AssumeRoleWithWebIdentity (optional).
	OIDC *oidc.Provider
	// PluginsDir holds the WASM and gRPC plugins to load (one directory
	// per plugin with a pinion-plugin.yaml; PINION_PLUGINS_DIR).
	PluginsDir string
	// BundledPluginsDir holds the plugins shipped with Pinion (the
	// plugins directory next to the executable; "" loads none). A plugin
	// of the same name in PluginsDir replaces the bundled one.
	BundledPluginsDir string
	// KMSPlugin names a kms/v1 plugin that issues the keys of new SSE-S3
	// and SSE-KMS objects (PINION_KMS_PLUGIN).
	KMSPlugin string
	// Dev marks a development server (pinion server --dev, pinion dev):
	// reported by /info so `pinion mcp --no-approval` can run.
	Dev bool
	// Parity is the erasure parity for new objects (0 = default for the
	// set size, or the parity the pool was formatted with).
	Parity int
	// Chaos wraps every drive of an erasure pool for fault injection
	// (`pinion chaos`); enabled by --dev or PINION_CHAOS=1.
	Chaos bool
	// HealInterval is the period of the background integrity scan of
	// erasure pools (0 disables it; partial writes are healed regardless).
	HealInterval time.Duration
	RootUser     string
	RootPassword string
	// RootPasswordOld re-encrypts the IAM data, the replication targets and
	// the approval requests after a root password change.
	RootPasswordOld string
	Region          string
	Domains         []string
	Buckets         []string
	SeedDir         string
	// ScannerInterval is the lifecycle scan period (default 1h).
	ScannerInterval time.Duration
	// TrashDefaultDays enables the trash preset on every new bucket.
	TrashDefaultDays int
	// CORSAllowAll answers every cross-origin request (development).
	CORSAllowAll bool
	// Metrics endpoint authentication: "public", "bearer" (with token) or
	// "" (signed requests).
	MetricsAuth  string
	MetricsToken string
	// NotifyTargets are webhook destinations for bucket notifications.
	NotifyTargets []notify.Target
	// NotifyBackoff is the first retry delay (tests use small values).
	NotifyBackoff time.Duration
	// NotifyMaxAttempts before an event goes to the dead-letter queue.
	NotifyMaxAttempts int
	// Hooks run before writes.
	Hooks []ext.WriteHook
	Fsync bool
	// InlineMax is the largest object stored inside meta.json instead of a
	// data file (0: the default for the set size, negative: off).
	InlineMax int64
	// BitrotSHA256 makes erasure sets write new shard files with the SHA-256
	// block hash older builds read, instead of CRC-32C
	// (PINION_BITROT_HASH=sha256).
	BitrotSHA256 bool
	// NoMetaLog turns off the meta log of the single-drive backend
	// (PINION_META_LOG=off): each meta.json is then synced on its own.
	NoMetaLog bool
	// Pack keeps the metadata of new small keys of the single-drive backend
	// in its key index's log (PINION_PACK=on): no directory or meta.json per
	// key. The drive becomes format v5 for good.
	Pack     bool
	EventLog bool
	Log      *slog.Logger
}

// Instance is an assembled server.
type Instance struct {
	Layer   *storage.ClusterLayer
	Handler *s3.Server
	// Approvals gates the MCP write tools of AI agents.
	Approvals *approval.Manager
	// Plugins are the WASM and gRPC plugins (nil without PluginsDir and
	// bundled plugins).
	Plugins *plugin.Manager
	// Text feeds object contents to the text search plugin (nil without
	// plugins).
	Text     *textindex.Feeder
	IAM      *iam.Store
	Scanner  *lifecycle.Scanner
	Notifier *notify.Notifier
	// Replication copies new versions to other S3 servers.
	Replication *replication.Replicator
	// Drive is the first drive (the data directory of a single-drive
	// server); Drives lists all of them.
	Drive   string
	Drives  []string
	Started time.Time
	// Erasure is set when the server runs an erasure-coded pool.
	Erasure *ErasureInfo
	// Takeover is set when a MinIO deployment is served in place.
	Takeover *overlay.Set
	sets     []*erasure.Set
	chaos    []*drive.Chaos
	heal     time.Duration
	// Distributed pool state (nil on a single node).
	cluster  *cluster
	backup   *backupService
	textDuty *textDuty // in a cluster with text search
	dev      bool
	iamRepl  *iamReplicator
	chaosCtl *chaosControl
	// localDrives maps pool-wide drive indexes owned by this node to the
	// index in chaos.
	localDrives map[int]int
	kms         *kms.KMS
	// pools manages a deployment of several pools (nil: one pool).
	pools *poolManager
	// topoMu guards sets, Drives, Erasure, pools and poolDrives, which grow
	// when a pool is added to a running distributed deployment.
	topoMu sync.RWMutex
	// poolDrives are the drives of every pool, in the order of Drives.
	poolDrives []drive.Drive
	roots      []string // local drive directories
	cfg        Config
	runCtx     context.Context // set by Start
	healEvery  time.Duration
	addMu      sync.Mutex // one pool addition at a time
	reloadMu   sync.Mutex // serializes reloadPools
	stopBG     context.CancelFunc

	// consoleAddr is the listen address of the web console (nil: not told).
	consoleAddr atomic.Pointer[string]
}

// setList returns the erasure sets of every pool.
func (in *Instance) setList() []*erasure.Set {
	in.topoMu.RLock()
	defer in.topoMu.RUnlock()
	return in.sets
}

// driveList returns every drive (directories or URLs).
func (in *Instance) driveList() []string {
	in.topoMu.RLock()
	defer in.topoMu.RUnlock()
	return in.Drives
}

// erasureInfo describes the erasure-coded pools (nil for a single drive).
func (in *Instance) erasureInfo() *ErasureInfo {
	in.topoMu.RLock()
	defer in.topoMu.RUnlock()
	return in.Erasure
}

// poolMgr returns the pool manager (nil: one pool).
func (in *Instance) poolMgr() *poolManager {
	in.topoMu.RLock()
	defer in.topoMu.RUnlock()
	return in.pools
}

// ErasureInfo describes an erasure-coded pool.
type ErasureInfo struct {
	Sets    int `json:"sets"`
	SetSize int `json:"setSize"`
	Parity  int `json:"parity"`
	// FreshDrives were empty at startup (replaced disks) and need healing.
	FreshDrives []string `json:"freshDrives,omitempty"`
	// Pools lists the pools of a deployment with several (Sets counts the
	// sets of all of them; SetSize and Parity are those of the first).
	Pools []PoolInfo `json:"pools,omitempty"`
}

// ProtectionLevel describes how well the deployment protects data
// (docs/design-study.md §7.4).
type ProtectionLevel struct {
	Level   int
	Summary string
}

// weakestPool is the set size and parity of the pool that protects data the
// least (the lowest parity) among those that hold data, and, with several
// such pools, a note naming them for the protection summary.
func weakestPool(e *ErasureInfo) (setSize, parity int, note string) {
	setSize, parity = e.SetSize, e.Parity
	live := 0
	for _, pl := range e.Pools {
		if pl.State == erasure.PoolDecommissioned {
			continue
		}
		if live == 0 || pl.Parity < parity || (pl.Parity == parity && pl.SetSize > setSize) {
			setSize, parity = pl.SetSize, pl.Parity
		}
		live++
	}
	if live > 1 {
		note = fmt.Sprintf(" in %d pools, the weakest", live)
	}
	return setSize, parity, note
}

// Protection returns the protection level of the topology.
func (in *Instance) Protection() ProtectionLevel {
	// Hardware level: 0 single drive, 1 erasure coding on one node, 2 erasure
	// coding across nodes.
	var p ProtectionLevel
	switch {
	case in.erasureInfo() == nil:
		p = ProtectionLevel{0, "single drive, no redundancy: a disk failure loses data"}
	case in.cluster != nil && len(in.cluster.view().nodes) > 1:
		size, parity, pools := weakestPool(in.erasureInfo())
		p = ProtectionLevel{2, fmt.Sprintf("erasure coded across %d nodes%s (EC:%d): each set of %d drives survives %d drive or node failures",
			len(in.cluster.view().nodes), pools, parity, size, parity)}
	default:
		size, parity, pools := weakestPool(in.erasureInfo())
		p = ProtectionLevel{1, fmt.Sprintf("erasure coded%s (EC:%d): each set of %d drives survives %d drive failures", pools, parity, size, parity)}
	}
	// Data level (every bucket): trash + replication -> 3, + Object Lock -> 4.
	ctx := context.Background()
	bs, err := in.Layer.ListBuckets(ctx)
	if err != nil || len(bs) == 0 {
		return p
	}
	trash, repl, lock := true, true, true
	for _, b := range bs {
		cfg, err := in.Layer.GetBucketConfig(ctx, b.Name)
		if err != nil {
			return p
		}
		if lc, err := lifecycle.Parse(cfg.Lifecycle); len(cfg.Lifecycle) == 0 || err != nil || lc.TrashDays() == 0 || cfg.Versioning != storage.VersioningEnabled {
			trash = false
		}
		if len(cfg.Replication) == 0 {
			repl = false
		}
		if !strings.Contains(string(cfg.ObjectLock), "<ObjectLockEnabled>Enabled</ObjectLockEnabled>") {
			lock = false
		}
	}
	switch {
	case p.Level >= 1 && trash && repl && lock:
		return ProtectionLevel{4, p.Summary + "; every bucket has the trash, offsite replication and Object Lock (3-2-1 rule)"}
	case p.Level >= 1 && trash && repl:
		return ProtectionLevel{3, p.Summary + "; every bucket has the trash and offsite replication"}
	case trash && repl:
		p.Summary += "; every bucket has the trash and offsite replication (add drives for level 3)"
	}
	return p
}

// HealStats sums the healing counters of every erasure set.
func (in *Instance) HealStats() erasure.HealStats {
	var t erasure.HealStats
	for _, s := range in.setList() {
		h := s.HealStats()
		t.Queued += h.Queued
		t.Checked += h.Checked
		t.Healed += h.Healed
		t.Failed += h.Failed
		t.Removed += h.Removed
		if h.LastRun.After(t.LastRun) {
			t.LastRun = h.LastRun
		}
	}
	return t
}

// DriveStatus reports the health of every drive of an erasure pool (nil for
// a single drive).
func (in *Instance) DriveStatus(ctx context.Context) []erasure.DriveStatus {
	var out []erasure.DriveStatus
	for _, s := range in.setList() {
		out = append(out, s.DriveStatus(ctx)...)
	}
	return out
}

// New builds a server instance.
func New(ctx context.Context, cfg Config) (_ *Instance, err error) {
	var cl *cluster
	if IsDistributed(cfg.Drives) {
		if cfg.Gate == nil || cfg.Address == "" {
			return nil, errors.New("a distributed pool needs the listen address and the RPC gate (internal error)")
		}
		if cfg.ClusterDir != "" {
			// cluster.json may still list pools decommissioned while this
			// node was down or before it read the last change.
			cfg.Drives, cfg.DriveGroups = dropDecommissioned(cfg.Drives, cfg.DriveGroups)
		}
		if cl, err = newCluster(cfg, cfg.Gate); err != nil {
			return nil, err
		}
		cl.converted.Store(cfg.Converted)
		defer func() {
			if err != nil {
				cl.close() // release the metadata log when startup fails
			}
		}()
		boot := staticConfig(cl.bootNodes(cfg))
		cl.static = cfg.ClusterDir == ""
		if cfg.ClusterDir != "" {
			boot = raft.Config{Voters: cfg.Bootstrap}
		}
		if err := cl.startRaft(cl.metaDir(), boot, cfg.Fsync); err != nil {
			return nil, err
		}
		if cfg.ClusterDir != "" {
			cfg.Gate.SetJoin(cl.joinHandler(clusterdir.Dir{Path: cfg.ClusterDir}))
		}
	}
	lay, err := openLayout(ctx, cfg, cl)
	if err != nil {
		return nil, err
	}
	if cl != nil {
		cl.setSets(ctx, lay.sets)
		cl.saveTopology() // cluster.json: the pools this node runs with
	}
	layer, root := lay.layer, lay.roots[0]
	if cl != nil && cl.stateRoot != "" {
		// The node's own state (IAM cache, replication and event queues)
		// stays with its metadata log when its pools change.
		root = cl.stateRoot
	}
	mirrors := []string{}
	for _, r := range lay.roots[1:] {
		mirrors = append(mirrors, filepath.Join(r, ".pinion.sys", "config", "iam.json"))
	}
	var events ext.EventSink = ext.NopSink{}
	if cfg.EventLog {
		events = ext.LogSink{Logger: cfg.Log}
	}
	var iamRepl *iamReplicator
	if cl != nil && cl.raft != nil {
		iamRepl = newIAMReplicator(cl, cl.meta.committedRev("iam"))
	}
	store, err := iam.Open(iam.Options{
		Path:          filepath.Join(root, ".pinion.sys", "config", "iam.json"),
		Mirrors:       mirrors,
		RootAccessKey: cfg.RootUser, RootSecretKey: cfg.RootPassword, OldRootSecret: cfg.RootPasswordOld,
		OnSave: func(sealed []byte, rev int64) {
			// Replicated by the cluster's IAM worker (asynchronously: the
			// store lock is held here and the log applies to the store).
			if r := iamRepl; r != nil {
				r.save(sealed, rev)
			}
		},
	})
	if err != nil {
		return nil, fmt.Errorf("load IAM data: %w", err)
	}
	if lay.takeover != nil {
		importMinIOUsers(store, lay.takeover.Lower(), cfg.Log)
		importMinIOServiceAccounts(store, lay.takeover.Lower(), cfg.Log)
	}
	var keys *kms.KMS
	if cfg.KMSSecretKey != "" {
		var reg kms.Registry
		if cl != nil {
			reg = raftKeyRegistry{cl}
		} else {
			var paths []string
			for _, r := range lay.roots {
				paths = append(paths, filepath.Join(r, ".pinion.sys", "config", "kms.json"))
			}
			reg = &fileKeyRegistry{paths: paths}
		}
		if keys, err = kms.Parse(cfg.KMSSecretKey, reg); err != nil {
			return nil, err
		}
	}
	h := &s3.Server{
		KMS:               keys,
		AllowInsecureSSEC: cfg.AllowInsecureSSEC,
		Layer:             layer,
		Auth:              &auth.Verifier{Creds: store},
		Region:            cfg.Region,
		Domains:           cfg.Domains,
		Log:               cfg.Log,
		Events:            events,
		IAM:               store,

		CORSAllowAll:     cfg.CORSAllowAll,
		TrashDefaultDays: cfg.TrashDefaultDays,
		Metrics:          metrics.NewS3(),
		MetricsAuth:      cfg.MetricsAuth,
		MetricsToken:     cfg.MetricsToken,
	}
	rootKey := rootSealer{secret: cfg.RootPassword, old: cfg.RootPasswordOld}
	var tstore replication.TargetStore
	if cl != nil {
		tstore = raftTargetStore{c: cl, key: rootKey, reseal: &resealer{log: cfg.Log}}
	} else {
		var paths []string
		for _, r := range lay.roots {
			paths = append(paths, filepath.Join(r, ".pinion.sys", "config", "replication.json"))
		}
		tstore = &fileTargetStore{paths: paths, key: rootKey, log: cfg.Log}
	}
	if cfg.RootPasswordOld != "" {
		_, _ = tstore.Targets() // re-encrypts targets sealed with the old root password
	}
	ropts := replication.Options{Layer: layer, Targets: tstore, Open: h.OpenPlain, Log: cfg.Log,
		Dir: filepath.Join(root, ".pinion.sys", "replication"), Backoff: cfg.ReplicationBackoff,
		Shards: cfg.ReplicationWorkers, QueueLimit: cfg.ReplicationQueueLimit}
	if lay.takeover != nil {
		// A resync looks only at the keys Pinion holds. Listing the MinIO
		// keys would walk the whole deployment, and marking one of them
		// copies it into the Pinion set.
		ropts.ListContext = overlay.UpperOnly
	}
	repl := replication.New(ropts)
	h.Replication = repl
	h.Telemetry = cfg.Telemetry
	if cfg.OIDC != nil {
		h.OIDC = cfg.OIDC
	}
	if cfg.Telemetry != nil {
		cfg.Telemetry.Metrics = h.RenderMetrics
		rpc.Telemetry = cfg.Telemetry
	}
	h.Events = ext.MultiSink{h.Events, repl}
	scanner := &lifecycle.Scanner{Layer: layer, Log: cfg.Log, Interval: cfg.ScannerInterval}
	if lay.takeover != nil {
		// The MinIO objects are expired when they are converted; scanning
		// them every hour would walk the whole deployment.
		scanner.Context = overlay.UpperOnly
	}
	in := &Instance{iamRepl: iamRepl, dev: cfg.Dev, Layer: layer, Handler: h, IAM: store, Scanner: scanner, Drive: root, Drives: lay.endpoints, Replication: repl,
		Started: time.Now(), Erasure: lay.erasure, sets: lay.sets, chaos: lay.chaos, heal: cfg.HealInterval, Takeover: lay.takeover,
		cluster: cl, localDrives: lay.localDrives, pools: lay.pools, poolDrives: lay.drives, roots: lay.roots, cfg: cfg}
	if cl != nil {
		cl.attach(in)
	}
	h.ExtraMetrics = in.writeMetrics
	h.Hooks = cfg.Hooks
	notifyTargets := cfg.NotifyTargets
	if cfg.PluginsDir != "" || cfg.BundledPluginsDir != "" {
		pm := plugin.NewManager(cfg.PluginsDir, cfg.Log)
		pm.Bundled = cfg.BundledPluginsDir
		pm.DataDir = filepath.Join(root, ".pinion.sys", "plugin-data")
		if err := pm.Load(); err != nil {
			return nil, fmt.Errorf("plugins: %w", err)
		}
		in.Plugins = pm
		h.Plugins = pm
		h.Hooks = append(h.Hooks, pm.Hook())
		notifyTargets = append(notifyTargets, pm.EventTargets()...)
		local := func() textindex.Plugin {
			if ts := pm.TextSearch(); ts != nil {
				return ts
			}
			return nil
		}
		in.Text = &textindex.Feeder{Layer: layer, Log: cfg.Log, Plugin: local}
		if cl != nil { // one node, the metadata leader, holds the index
			in.textDuty = &textDuty{c: cl, local: local}
			in.Text.Plugin, in.Text.Duty, in.Text.DutyNode = in.textDuty.plugin, in.textDuty.holds, in.textDuty.node
		}
		if keys != nil {
			in.Text.KMS = keys
		}
		in.Text.ExternalKMS = cfg.KMSPlugin != ""
		notifyTargets = append(notifyTargets, in.Text.Target())
		if cfg.KMSPlugin != "" {
			k, err := pm.KMS(cfg.KMSPlugin)
			if err != nil {
				return nil, fmt.Errorf("PINION_KMS_PLUGIN: %w", err)
			}
			h.KMSPlugin = k
		}
	} else if cfg.KMSPlugin != "" {
		return nil, errors.New("PINION_KMS_PLUGIN needs PINION_PLUGINS_DIR")
	}
	// With a plugins directory, the notifier exists even without targets:
	// event-target/v1 plugins loaded later (pinion plugin reload, plugin
	// dev) are added to it.
	if len(notifyTargets) > 0 || in.Plugins != nil {
		n, err := notify.New(notify.Options{Dir: filepath.Join(root, ".pinion.sys", "events"), Targets: notifyTargets,
			Layer: layer, Region: cfg.Region, Log: cfg.Log, BackoffBase: cfg.NotifyBackoff, MaxAttempts: cfg.NotifyMaxAttempts})
		if err != nil {
			return nil, err
		}
		in.Notifier = n
		h.Events = ext.MultiSink{h.Events, n}
		h.NotifyTargets = n.Known
		if pm := in.Plugins; pm != nil {
			pm.Loaded = func(man *plugin.Manifest) {
				if man.API != "event-target/v1" {
					return
				}
				if err := n.AddTarget(pm.EventTarget(man.Name)); err != nil {
					cfg.Log.Warn("plugin not registered as a notification target", "plugin", man.Name, "err", err)
				}
			}
		}
	}
	scanner.Events = h.Events
	adm := &admin.Handler{Layer: layer, IAM: store, Log: cfg.Log, Lifecycle: scanner, Info: func(ctx context.Context) map[string]any {
		return in.Info(ctx, cfg.Region)
	}}
	if lay.takeover != nil {
		adm.Convert = takeoverConvert{lay.takeover}
	}
	if in.Notifier != nil {
		adm.Notify = in.Notifier
	}
	if cfg.Chaos && len(lay.chaos) > 0 {
		in.chaosCtl = &chaosControl{in}
		adm.Chaos = in.chaosCtl
	}
	if cl != nil {
		adm.Cluster = clusterAdmin{cl}
		adm.PoolRequests = poolRequestAdmin{cl}
		if cl.dir != nil {
			cl.found = discover.NewListener()
		}
	}
	adm.KMS = kmsAdmin{keys}
	if lay.pools != nil {
		adm.Pools = poolsAdmin{m: lay.pools, in: in}
		if cl != nil {
			adm.Relayout = relayoutAdmin{in}
		}
	}
	if cl != nil && cl.found != nil {
		adm.Discover = discoverAdmin{in}
	}
	var apb approval.Backend
	if cl != nil {
		apb = raftApprovals{cl}
	} else {
		var dirs []string
		for _, r := range lay.roots {
			dirs = append(dirs, filepath.Join(r, ".pinion.sys", "config", "approvals"))
		}
		apb = fileApprovals{dirs: dirs}
	}
	if cfg.RootPasswordOld != "" {
		rb := &resealingApprovals{Backend: apb, key: rootKey, log: cfg.Log}
		if cl != nil {
			rb.reseal = &resealer{log: cfg.Log}
		}
		_, _ = rb.Load() // re-encrypts requests sealed with the old root password
		apb = rb
	}
	in.Approvals = in.newApprovals(cfg, apb)
	adm.Approvals = in.Approvals
	adm.PlanApproval = in.planApproval(cfg.Region)
	if in.Plugins != nil {
		adm.Plugins = in.Plugins
		adm.Text = in.Text
	}
	if iamRepl != nil {
		adm.IAMSync = iamRepl.wait
	}
	h.MCP = in.mcpHTTP(cfg.Region)
	h.Dev = cfg.Dev
	adm.Replication = repl
	in.backup = newBackupService(in, cl, rootKey, lay.roots)
	h.Pairing = in.backup
	h.ReplicaSeen = in.backup.replicaSeen
	adm.Backups = in.backup
	adm.Topology = topologyAdmin{in}
	in.kms = keys
	h.Admin = adm
	for _, b := range cfg.Buckets {
		if err := in.ensureBucket(ctx, b); err != nil {
			return nil, err
		}
	}
	if cfg.SeedDir != "" {
		if err := in.seed(ctx, cfg.SeedDir); err != nil {
			return nil, fmt.Errorf("seed %s: %w", cfg.SeedDir, err)
		}
	}
	return in, nil
}

// layout is the opened storage.
type layout struct {
	layer     *storage.ClusterLayer
	roots     []string // local drive directories
	endpoints []string // every drive of the pool (directories or URLs)
	erasure   *ErasureInfo
	sets      []*erasure.Set
	chaos     []*drive.Chaos
	// localDrives maps pool indexes of local drives to their chaos index.
	localDrives map[int]int
	// takeover is set when a MinIO deployment is served in place.
	takeover *overlay.Set
	// pools manages a deployment of several pools (nil: one pool).
	pools *poolManager
	// drives are the drives of every pool, in endpoint order (erasure).
	drives []drive.Drive
}

func openLayout(ctx context.Context, cfg Config, cl *cluster) (*layout, error) {
	if len(cfg.Drives) == 0 {
		return nil, errors.New("no data directory given")
	}
	if len(cfg.MinIOTakeover) > 0 && (len(cfg.Drives) != 1 || cl != nil || cfg.Backend != nil) {
		return nil, errors.New("a MinIO takeover needs a single Pinion data directory (one drive, not a cluster)")
	}
	lay := &layout{localDrives: map[int]int{}}
	var drives []drive.Drive
	if cl != nil {
		var err error
		drives, lay.roots, lay.chaos, err = cl.drives(cfg)
		if err != nil {
			return nil, err
		}
		lay.endpoints = append(lay.endpoints, cfg.Drives...)
		k := 0
		for i, e := range cl.view().eps {
			if e.node == cl.self {
				lay.localDrives[i] = k
				k++
			}
		}
	} else if cfg.Backend != nil {
		// An external object store (pinion migrate import): Drives[0] only
		// holds the server's own state (IAM, config).
		root, err := filepath.Abs(cfg.Drives[0])
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(root, 0o755); err != nil {
			return nil, fmt.Errorf("create state directory: %w", err)
		}
		lay.roots, lay.endpoints = []string{root}, []string{root}
		topo := topology.NewSingleDrive(root, topology.NewID())
		lay.layer = storage.NewClusterLayer(topo, []storage.SetBackend{cfg.Backend})
		return lay, nil
	} else {
		for _, d := range cfg.Drives {
			root, err := filepath.Abs(d)
			if err != nil {
				return nil, err
			}
			if err := os.MkdirAll(root, 0o755); err != nil {
				return nil, fmt.Errorf("create data directory: %w", err)
			}
			lay.roots = append(lay.roots, root)
		}
		lay.endpoints = lay.roots
		if len(lay.roots) == 1 {
			root := lay.roots[0]
			f, ok, err := disk.ReadFormat(root)
			if err != nil {
				return nil, err
			}
			depID := topology.NewID()
			if ok {
				depID = f.DeploymentID
			}
			topo := topology.NewSingleDrive(root, depID)
			factory, err := ext.Backend("disk")
			if err != nil {
				return nil, err
			}
			set, err := factory(topo.Pools[0].Sets[0], ext.BackendOptions{DeploymentID: depID, Fsync: cfg.Fsync, InlineMax: cfg.InlineMax, NoMetaLog: cfg.NoMetaLog, Pack: cfg.Pack})
			if err != nil {
				return nil, err
			}
			if len(cfg.MinIOTakeover) > 0 {
				ds, ok := set.(*disk.Set)
				if !ok {
					return nil, errors.New("a MinIO takeover needs the disk backend")
				}
				dep, err := minioformat.Open(cfg.MinIOTakeover)
				if err != nil {
					return nil, fmt.Errorf("open the MinIO drives: %w", err)
				}
				// MinIO is stopped and Pinion only removes from its drives,
				// so the sorted listings of large directories can be kept
				// (8M names, a few hundred MB at most).
				dep.CacheDirs(8 << 20)
				ov, err := overlay.New(ctx, ds, dep)
				if err != nil {
					return nil, fmt.Errorf("MinIO takeover: %w", err)
				}
				lay.takeover = ov
				set = ov
			}
			lay.layer = storage.NewClusterLayer(topo, []storage.SetBackend{set})
			return lay, nil
		}
		for i, r := range lay.roots {
			d, err := drive.NewLocal(r, cfg.Fsync)
			if err != nil {
				return nil, err
			}
			drives = append(drives, d)
			if cfg.Chaos {
				c := drive.NewChaos(d)
				lay.chaos = append(lay.chaos, c)
				drives[i] = c
			}
			lay.localDrives[i] = i
		}
	}
	if cl != nil {
		if len(cl.standby) > 0 {
			// A node of a new pool: serve its drives and wait until the
			// pool is formatted with them.
			if _, err := cl.serveStandby(cfg.Fsync); err != nil {
				return nil, err
			}
			if err := cl.waitToBeAdded(ctx, drives); err != nil {
				return nil, err
			}
		}
		// Pools added while this node was down are listed in pools.json.
		var err error
		if drives, cfg.DriveGroups, err = cl.extendFromRegistry(ctx, cfg, drives); err != nil {
			return nil, err
		}
		lay.endpoints = cl.view().list
		if len(cl.standby) > 0 {
			lay.roots = cl.localRoots()
		}
	}
	lay.drives = drives
	{
		var runs []poolRun
		var reg *erasure.Registry
		var err error
		if cl == nil {
			runs, reg, err = planPools(ctx, cfg, drives)
		} else {
			runs, reg, err = cl.planPools(ctx, cfg, drives)
		}
		if err != nil {
			return nil, err
		}
		if runs != nil {
			if err := openPools(ctx, cfg, lay, drives, runs, reg, cl); err != nil {
				return nil, err
			}
			return lay, nil
		}
	}
	setSize, err := erasure.SetSize(len(drives))
	if err != nil {
		return nil, err
	}
	parity := cfg.Parity
	if parity == 0 {
		parity = erasure.DefaultParity(setSize)
	}
	var pf *erasure.PoolFormat
	if cl != nil {
		pf, err = cl.loadPool(ctx, drives, setSize, parity)
	} else {
		pf, err = erasure.LoadPool(ctx, drives, setSize, parity)
	}
	if err != nil {
		return nil, err
	}
	if cfg.Parity == 0 {
		parity = pf.Layout.Parity
	}
	if parity < 1 || parity > setSize/2 {
		return nil, fmt.Errorf("parity EC:%d is invalid for sets of %d drives (1 to %d)", parity, setSize, setSize/2)
	}
	topo := topology.NewErasure(lay.endpoints, setSize, parity, pf.DeploymentID)
	info := &ErasureInfo{Sets: len(drives) / setSize, SetSize: setSize, Parity: parity}
	for _, i := range pf.Fresh {
		if _, local := lay.localDrives[i]; local {
			info.FreshDrives = append(info.FreshDrives, lay.endpoints[i])
		}
	}
	if cfg.Log != nil {
		for _, i := range pf.Offline {
			cfg.Log.Warn("drive offline at startup", "drive", lay.endpoints[i])
		}
	}
	var backends []storage.SetBackend
	for si := 0; si < info.Sets; si++ {
		o := erasure.Options{Parity: parity, Log: cfg.Log, InlineMax: cfg.InlineMax, SHA256: cfg.BitrotSHA256}
		if cl != nil {
			set, name := si, setName(0, si)
			o.Distributed = true
			o.Locker = cl.locker
			o.MetaVersion = cl.metaVersion
			o.Name = name
			o.OnChange = func(bucket, key string) { cl.notify(set, name, bucket, key) }
		}
		s, err := erasure.Open(ctx, si, drives[si*setSize:(si+1)*setSize], o)
		if err != nil {
			return nil, fmt.Errorf("open erasure set %d: %w", si+1, err)
		}
		lay.sets = append(lay.sets, s)
		backends = append(backends, s)
	}
	lay.erasure = info
	lay.layer = storage.NewClusterLayer(topo, backends)
	if cl != nil {
		// A pool can be added to a running distributed deployment: its pool
		// manager starts with an in-memory registry of this pool (pools.json
		// is written when a pool is added).
		reg := &erasure.Registry{DeploymentID: pf.DeploymentID, Pools: []erasure.PoolEntry{{Index: 0, Anchor: pf.Layout.Sets[0][0],
			Drives: len(drives), SetSize: setSize, Parity: parity, State: erasure.PoolActive, Endpoints: lay.endpoints}}}
		lay.layer.SetLocker(cl.locker)
		lay.pools = &poolManager{reg: reg, drives: drives, layer: lay.layer, log: cfg.Log, roots: lay.roots,
			runs: []poolRun{{start: 0, n: len(drives), entry: &reg.Pools[0]}}, cancel: map[int]context.CancelFunc{}, distributed: true, cl: cl}
		if lay.pools.log == nil {
			lay.pools.log = slog.New(slog.DiscardHandler)
		}
	}
	return lay, nil
}

func (in *Instance) ensureBucket(ctx context.Context, b string) error {
	if err := s3.ValidBucketName(b); err != nil {
		return fmt.Errorf("bucket %q: %w", b, err)
	}
	if err := in.Layer.MakeBucket(ctx, b); err != nil && !errors.Is(err, storage.ErrBucketExists) {
		return err
	}
	return nil
}

// seed uploads a directory tree: each top-level directory becomes a bucket
// and every file below it an object.
func (in *Instance) seed(ctx context.Context, dir string) error {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		bucket := e.Name()
		if err := in.ensureBucket(ctx, bucket); err != nil {
			return err
		}
		base := filepath.Join(dir, bucket)
		err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(base, p)
			if err != nil {
				return err
			}
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			defer f.Close()
			_, err = in.Layer.PutObject(ctx, bucket, filepath.ToSlash(rel), f, storage.PutOptions{
				ContentType: mime.TypeByExtension(filepath.Ext(p)),
			})
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Info describes the server for the admin API and `pinion admin info`.
func (in *Instance) Info(ctx context.Context, region string) map[string]any {
	bs, _ := in.Layer.ListBuckets(ctx)
	prot := in.Protection()
	m := map[string]any{
		"version": version.Version, "commit": version.Commit, "deploymentId": in.Layer.Topology().DeploymentID,
		"formatVersion": topology.FormatVersion, "region": region, "uptimeSeconds": int64(time.Since(in.Started).Seconds()),
		"drives": in.driveList(), "buckets": len(bs), "users": len(in.IAM.ListUsers()),
		"protectionLevel": prot.Level, "protection": prot.Summary,
	}
	if in.dev {
		m["dev"] = true
	}
	// The names other machines may reach this one by (the Console
	// suggests them when it is opened as localhost).
	if h, err := os.Hostname(); err == nil {
		m["hostname"] = h
	}
	m["addresses"] = discover.Addresses()
	if in.erasureInfo() != nil {
		m["erasure"] = in.erasureInfo()
		m["driveStatus"] = in.DriveStatus(ctx)
		m["heal"] = in.HealStats()
	}
	if in.cluster != nil {
		m["nodes"] = in.cluster.status()
	}
	if in.pools != nil {
		m["pools"] = in.pools.Status(ctx)
	}
	m["kms"] = kmsAdmin{in.kms}.Status()
	return m
}

// ShutdownTimeout bounds graceful shutdown.
const ShutdownTimeout = 10 * time.Second

// writeMetrics adds server-level gauges to the Prometheus output.
func (in *Instance) writeMetrics(ctx context.Context, w *metrics.Writer) {
	w.Gauge("pinion_build_info", "Build information.", 1, "version", version.Version, "commit", version.Commit)
	w.Gauge("pinion_protection_level", "Data protection level 0-4 (docs/design-study.md 7.4).", float64(in.Protection().Level))
	w.Gauge("pinion_iam_users", "Number of IAM users.", float64(len(in.IAM.ListUsers())))
	if in.erasureInfo() == nil {
		d := in.Drive
		if total, free, err := metrics.DiskUsage(d); err == nil {
			w.Gauge("pinion_drive_total_bytes", "Drive capacity.", float64(total), "drive", d)
			w.Gauge("pinion_drive_free_bytes", "Free bytes on the drive.", float64(free), "drive", d)
			w.Gauge("minio_node_drive_total_bytes", "Drive capacity (MinIO-compatible name).", float64(total), "drive", d)
			w.Gauge("minio_node_drive_free_bytes", "Free bytes (MinIO-compatible name).", float64(free), "drive", d)
		}
	}
	for i, ds := range in.DriveStatus(ctx) {
		d := in.driveList()[i]
		up := 0.0
		if ds.Online {
			up = 1
			w.Gauge("pinion_drive_total_bytes", "Drive capacity.", float64(ds.Total), "drive", d)
			w.Gauge("pinion_drive_free_bytes", "Free bytes on the drive.", float64(ds.Free), "drive", d)
			w.Gauge("minio_node_drive_total_bytes", "Drive capacity (MinIO-compatible name).", float64(ds.Total), "drive", d)
			w.Gauge("minio_node_drive_free_bytes", "Free bytes (MinIO-compatible name).", float64(ds.Free), "drive", d)
		}
		w.Gauge("pinion_drive_online", "1 when the drive is online.", up, "drive", d)
	}
	bs, _ := in.Layer.ListBuckets(ctx)
	w.Gauge("pinion_buckets", "Number of buckets.", float64(len(bs)))
	for _, b := range bs {
		o, n, err := in.Layer.BucketUsage(b.Name)
		if err != nil {
			continue
		}
		w.Gauge("pinion_bucket_objects", "Current objects in the bucket.", float64(o), "bucket", b.Name)
		w.Gauge("pinion_bucket_usage_bytes", "Bytes of current objects in the bucket.", float64(n), "bucket", b.Name)
		w.Gauge("minio_bucket_usage_object_total", "Objects in the bucket (MinIO-compatible name).", float64(o), "bucket", b.Name)
		w.Gauge("minio_bucket_usage_total_bytes", "Bucket size (MinIO-compatible name).", float64(n), "bucket", b.Name)
	}
	for _, rs := range in.Replication.Status() {
		w.Gauge("pinion_replication_queued", "Versions waiting to be replicated.", float64(rs.Queued), "target", rs.ID)
		w.Gauge("pinion_replication_lag_seconds", "Age of the oldest queued replication.", rs.OldestSeconds, "target", rs.ID)
		w.Counter("pinion_replication_completed_total", "Versions replicated.", float64(rs.Completed), "target", rs.ID)
		w.Counter("pinion_replication_failed_total", "Failed replication attempts.", float64(rs.Failed), "target", rs.ID)
		w.Gauge("pinion_replication_retrying", "Queued versions set aside after a failure.", float64(rs.Retrying), "target", rs.ID)
	}
	t := in.Scanner.Totals()
	w.Counter("pinion_lifecycle_expired_objects_total", "Current versions expired by lifecycle rules.", float64(t.ExpiredObjects))
	w.Counter("pinion_lifecycle_expired_noncurrent_total", "Non-current versions purged.", float64(t.ExpiredNoncurrent))
	w.Counter("pinion_lifecycle_delete_markers_removed_total", "Expired delete markers removed.", float64(t.RemovedDeleteMarkers))
	w.Counter("pinion_lifecycle_aborted_uploads_total", "Incomplete multipart uploads aborted.", float64(t.AbortedUploads))
	w.Counter("pinion_lifecycle_errors_total", "Lifecycle scan errors.", float64(t.Errors))
}

// Close stops the metadata log (distributed pools) and releases files.
func (in *Instance) Close() {
	in.topoMu.Lock()
	stop := in.stopBG
	in.topoMu.Unlock()
	if stop != nil {
		stop() // the background workers of a node closed in a running process
	}
	if in.cluster != nil {
		in.cluster.close()
	}
	if in.Plugins != nil {
		in.Plugins.Close()
	}
	if in.Layer != nil {
		in.Layer.Close()
	}
}

// Start runs the background workers (lifecycle scanner, notification
// delivery) until ctx is done.
func (in *Instance) Start(ctx context.Context) {
	ctx, stop := context.WithCancel(ctx)
	in.topoMu.Lock()
	in.stopBG = stop
	in.topoMu.Unlock()
	if in.iamRepl != nil {
		go in.iamRepl.run(ctx)
	}
	if in.Takeover != nil {
		in.Takeover.Start(ctx) // resumes a conversion in progress
	}
	go in.Scanner.Run(ctx)
	if in.backup != nil {
		every := in.cfg.BackupEvery
		if every <= 0 {
			every = 30 * time.Second
		}
		go in.backup.run(ctx, every)
		if in.backup.discovery() {
			in.backup.respond(ctx)
		}
	}
	fresh := map[string]bool{}
	if in.erasureInfo() != nil {
		for _, d := range in.erasureInfo().FreshDrives {
			fresh[d] = true
		}
	}
	interval := in.heal
	if in.cluster != nil {
		if in.cluster.self != 0 {
			interval = 0 // the first node runs the periodic scan
		}
		go in.cluster.watch(ctx, in)
		go in.cluster.promote(ctx)
		if in.cluster.dir != nil {
			go in.cluster.publishCA(ctx)
			go in.cluster.formPools(ctx, in)
		}
		if in.cluster.raft != nil && in.poolMgr() != nil {
			go in.leadRelayout(ctx)
		}
		if in.cluster.found != nil {
			go in.cluster.found.Run(ctx, in.log()) // new servers waiting on the network
		}
		if in.cluster.converted.Load() {
			go in.importServerState(ctx)
		}
	}
	in.topoMu.Lock()
	in.runCtx, in.healEvery = ctx, interval // for the sets of pools added later
	in.topoMu.Unlock()
	at := 0
	for _, s := range in.setList() {
		full := false
		for range s.Drives() {
			if at < len(in.driveList()) && fresh[in.driveList()[at]] {
				full = true
			}
			at++
		}
		s.StartHealing(ctx, interval, full)
	}
	if in.pools != nil {
		in.pools.start(ctx)
	}
	if in.Notifier != nil {
		in.Notifier.Start(ctx)
	}
	if in.Text != nil {
		in.Text.Start(ctx, time.Minute)
		if in.textDuty != nil {
			go in.textDuty.watch(ctx, in.Text)
		}
	}
	in.Replication.Start(ctx)
	if in.Handler.Telemetry != nil {
		go in.Handler.Telemetry.Run(ctx)
	}
}

// importMinIOUsers creates the IAM users of a MinIO deployment taken over in
// place, with the same keys, status and attached policies, so applications
// keep their credentials. Users that already exist on Pinion are left alone
// (the import runs at every start). A policy Pinion does not have is left
// out and logged.
func importMinIOUsers(store *iam.Store, dep *minioformat.Deployment, log *slog.Logger) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	users, skipped, err := dep.IAMUsers()
	if err != nil {
		log.Warn("MinIO takeover: could not read the MinIO IAM users", "err", err)
		return
	}
	for _, name := range skipped {
		log.Warn("MinIO takeover: MinIO user not imported (its identity cannot be read; recreate it)", "user", name)
	}
	for _, u := range users {
		if _, err := store.GetUser(u.AccessKey); err == nil {
			continue
		}
		if _, err := store.AddUser(u.AccessKey, u.SecretKey, u.Policies); err != nil {
			if _, err2 := store.AddUser(u.AccessKey, u.SecretKey, nil); err2 != nil {
				log.Warn("MinIO takeover: MinIO user not imported", "user", u.AccessKey, "err", err2)
				continue
			}
			log.Warn("MinIO takeover: MinIO user imported without its policies (create them on Pinion and attach them)",
				"user", u.AccessKey, "policies", u.Policies, "err", err)
		} else {
			log.Info("MinIO takeover: imported MinIO user", "user", u.AccessKey, "policies", u.Policies)
		}
		if !u.Enabled {
			off := iam.StatusDisabled
			store.UpdateUser(u.AccessKey, iam.UserUpdate{Status: &off})
		}
	}
}

// importMinIOServiceAccounts creates the service accounts of a MinIO
// deployment taken over in place, with the same keys, parent, embedded
// policy, expiry and status, so applications using them keep working. It
// runs after importMinIOUsers (a parent may be an imported user) and leaves
// accounts that already exist on Pinion alone. An account whose policy
// cannot be read or whose parent is missing is not imported (it would
// otherwise get broader rights than on MinIO).
func importMinIOServiceAccounts(store *iam.Store, dep *minioformat.Deployment, log *slog.Logger) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	accounts, skipped, err := dep.IAMServiceAccounts()
	if err != nil {
		log.Warn("MinIO takeover: could not read the MinIO service accounts", "err", err)
		return
	}
	importServiceAccounts(store, accounts, skipped, log)
}

func importServiceAccounts(store *iam.Store, accounts []minioformat.IAMServiceAccount, skipped []string, log *slog.Logger) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	for _, name := range skipped {
		log.Warn("MinIO takeover: MinIO service account not imported (its identity or policy cannot be read; recreate it)", "account", name)
	}
	for _, a := range accounts {
		if _, err := store.GetServiceAccount(a.AccessKey); err == nil {
			continue
		}
		if a.Expiration != nil && !a.Expiration.After(time.Now()) {
			log.Info("MinIO takeover: expired MinIO service account not imported", "account", a.AccessKey)
			continue
		}
		if _, err := store.AddServiceAccount(iam.ServiceAccount{AccessKey: a.AccessKey, SecretKey: a.SecretKey,
			Parent: a.Parent, Name: a.Name, Policy: a.Policy, Expiration: a.Expiration}); err != nil {
			log.Warn("MinIO takeover: MinIO service account not imported", "account", a.AccessKey, "parent", a.Parent, "err", err)
			continue
		}
		if !a.Enabled {
			if _, err := store.SetServiceAccountStatus(a.AccessKey, iam.StatusDisabled); err != nil {
				store.RemoveServiceAccount(a.AccessKey) // never leave it usable
				log.Warn("MinIO takeover: disabled MinIO service account not imported", "account", a.AccessKey, "err", err)
				continue
			}
		}
		log.Info("MinIO takeover: imported MinIO service account", "account", a.AccessKey, "parent", a.Parent,
			"embeddedPolicy", len(a.Policy) > 0, "enabled", a.Enabled)
	}
}

// takeoverConvert adapts the MinIO takeover's conversion to the admin API.
type takeoverConvert struct{ s *overlay.Set }

func (t takeoverConvert) Status() any { return t.s.ConvertStatus() }
func (t takeoverConvert) Start(rate float64, workers int) error {
	return t.s.StartConvert(overlay.ConvertOptions{Rate: rate, Workers: workers})
}
func (t takeoverConvert) Pause() error { return t.s.PauseConvert() }
