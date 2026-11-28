// SPDX-License-Identifier: MIT OR Apache-2.0

// Package server assembles a Pinion server from its configuration.
package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/admin"
	"github.com/paps-jp/pinion/internal/auth"
	"github.com/paps-jp/pinion/internal/ext"
	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/lifecycle"
	"github.com/paps-jp/pinion/internal/metrics"
	"github.com/paps-jp/pinion/internal/notify"
	"github.com/paps-jp/pinion/internal/s3"
	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/disk" // registers the "disk" backend
	"github.com/paps-jp/pinion/internal/storage/drive"
	"github.com/paps-jp/pinion/internal/storage/erasure"
	"github.com/paps-jp/pinion/internal/topology"
	"github.com/paps-jp/pinion/internal/version"
)

// Config is the resolved server configuration.
type Config struct {
	Drives []string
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
	// RootPasswordOld re-encrypts IAM data after a root password change.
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
	Hooks    []ext.WriteHook
	Fsync    bool
	EventLog bool
	Log      *slog.Logger
}

// Instance is an assembled server.
type Instance struct {
	Layer    *storage.ClusterLayer
	Handler  *s3.Server
	IAM      *iam.Store
	Scanner  *lifecycle.Scanner
	Notifier *notify.Notifier
	// Drive is the first drive (the data directory of a single-drive
	// server); Drives lists all of them.
	Drive   string
	Drives  []string
	Started time.Time
	// Erasure is set when the server runs an erasure-coded pool.
	Erasure *ErasureInfo
	sets    []*erasure.Set
	chaos   []*drive.Chaos
	heal    time.Duration
}

// ErasureInfo describes an erasure-coded pool.
type ErasureInfo struct {
	Sets    int `json:"sets"`
	SetSize int `json:"setSize"`
	Parity  int `json:"parity"`
	// FreshDrives were empty at startup (replaced disks) and need healing.
	FreshDrives []string `json:"freshDrives,omitempty"`
}

// ProtectionLevel describes how well the deployment protects data
// (docs/design-study.md §7.4).
type ProtectionLevel struct {
	Level   int
	Summary string
}

// Protection returns the protection level of the topology.
func (in *Instance) Protection() ProtectionLevel {
	if in.Erasure == nil {
		return ProtectionLevel{0, "single drive, no redundancy: a disk failure loses data. Back up important buckets."}
	}
	e := in.Erasure
	return ProtectionLevel{1, fmt.Sprintf("erasure coded (EC:%d): each set of %d drives survives %d drive failures", e.Parity, e.SetSize, e.Parity)}
}

// HealStats sums the healing counters of every erasure set.
func (in *Instance) HealStats() erasure.HealStats {
	var t erasure.HealStats
	for _, s := range in.sets {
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
	for _, s := range in.sets {
		out = append(out, s.DriveStatus(ctx)...)
	}
	return out
}

// New builds a server instance.
func New(ctx context.Context, cfg Config) (*Instance, error) {
	lay, err := openLayout(ctx, cfg)
	if err != nil {
		return nil, err
	}
	layer, root := lay.layer, lay.roots[0]
	mirrors := []string{}
	for _, r := range lay.roots[1:] {
		mirrors = append(mirrors, filepath.Join(r, ".pinion.sys", "config", "iam.json"))
	}
	var events ext.EventSink = ext.NopSink{}
	if cfg.EventLog {
		events = ext.LogSink{Logger: cfg.Log}
	}
	store, err := iam.Open(iam.Options{
		Path:          filepath.Join(root, ".pinion.sys", "config", "iam.json"),
		Mirrors:       mirrors,
		RootAccessKey: cfg.RootUser, RootSecretKey: cfg.RootPassword, OldRootSecret: cfg.RootPasswordOld,
	})
	if err != nil {
		return nil, fmt.Errorf("load IAM data: %w", err)
	}
	h := &s3.Server{
		Layer:   layer,
		Auth:    &auth.Verifier{Creds: store},
		Region:  cfg.Region,
		Domains: cfg.Domains,
		Log:     cfg.Log,
		Events:  events,
		IAM:     store,

		CORSAllowAll:     cfg.CORSAllowAll,
		TrashDefaultDays: cfg.TrashDefaultDays,
		Metrics:          metrics.NewS3(),
		MetricsAuth:      cfg.MetricsAuth,
		MetricsToken:     cfg.MetricsToken,
	}
	scanner := &lifecycle.Scanner{Layer: layer, Log: cfg.Log, Interval: cfg.ScannerInterval}
	in := &Instance{Layer: layer, Handler: h, IAM: store, Scanner: scanner, Drive: root, Drives: lay.roots,
		Started: time.Now(), Erasure: lay.erasure, sets: lay.sets, chaos: lay.chaos, heal: cfg.HealInterval}
	h.ExtraMetrics = in.writeMetrics
	h.Hooks = cfg.Hooks
	if len(cfg.NotifyTargets) > 0 {
		n, err := notify.New(notify.Options{Dir: filepath.Join(root, ".pinion.sys", "events"), Targets: cfg.NotifyTargets,
			Layer: layer, Region: cfg.Region, Log: cfg.Log, BackoffBase: cfg.NotifyBackoff, MaxAttempts: cfg.NotifyMaxAttempts})
		if err != nil {
			return nil, err
		}
		in.Notifier = n
		h.Events = ext.MultiSink{h.Events, n}
		h.NotifyTargets = n.Known
	}
	scanner.Events = h.Events
	adm := &admin.Handler{Layer: layer, IAM: store, Log: cfg.Log, Lifecycle: scanner, Info: func(ctx context.Context) map[string]any {
		return in.Info(ctx, cfg.Region)
	}}
	if in.Notifier != nil {
		adm.Notify = in.Notifier
	}
	if cfg.Chaos && len(lay.chaos) > 0 {
		adm.Chaos = chaosControl{in}
	}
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
	layer   *storage.ClusterLayer
	roots   []string // local drive directories
	erasure *ErasureInfo
	sets    []*erasure.Set
	chaos   []*drive.Chaos
}

func openLayout(ctx context.Context, cfg Config) (*layout, error) {
	if len(cfg.Drives) == 0 {
		return nil, errors.New("no data directory given")
	}
	var roots []string
	for _, d := range cfg.Drives {
		if strings.HasPrefix(d, "http://") || strings.HasPrefix(d, "https://") {
			return nil, errors.New("distributed (multi-node) mode is not available yet; give local directories")
		}
		root, err := filepath.Abs(d)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(root, 0o755); err != nil {
			return nil, fmt.Errorf("create data directory: %w", err)
		}
		roots = append(roots, root)
	}
	if len(roots) == 1 {
		root := roots[0]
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
		set, err := factory(topo.Pools[0].Sets[0], ext.BackendOptions{DeploymentID: depID, Fsync: cfg.Fsync})
		if err != nil {
			return nil, err
		}
		return &layout{layer: storage.NewClusterLayer(topo, []storage.SetBackend{set}), roots: roots}, nil
	}
	setSize, err := erasure.SetSize(len(roots))
	if err != nil {
		return nil, err
	}
	parity := cfg.Parity
	if parity == 0 {
		parity = erasure.DefaultParity(setSize)
	}
	drives := make([]drive.Drive, len(roots))
	var chaos []*drive.Chaos
	for i, r := range roots {
		d, err := drive.NewLocal(r, cfg.Fsync)
		if err != nil {
			return nil, err
		}
		drives[i] = d
		if cfg.Chaos {
			c := drive.NewChaos(d)
			chaos = append(chaos, c)
			drives[i] = c
		}
	}
	pf, err := erasure.LoadPool(ctx, drives, setSize, parity)
	if err != nil {
		return nil, err
	}
	if cfg.Parity == 0 {
		parity = pf.Layout.Parity
	}
	if parity < 1 || parity > setSize/2 {
		return nil, fmt.Errorf("parity EC:%d is invalid for sets of %d drives (1 to %d)", parity, setSize, setSize/2)
	}
	topo := topology.NewErasure(roots, setSize, parity, pf.DeploymentID)
	info := &ErasureInfo{Sets: len(roots) / setSize, SetSize: setSize, Parity: parity}
	for _, i := range pf.Fresh {
		info.FreshDrives = append(info.FreshDrives, roots[i])
	}
	if cfg.Log != nil {
		for _, i := range pf.Offline {
			cfg.Log.Warn("drive offline at startup", "drive", roots[i])
		}
	}
	var backends []storage.SetBackend
	var sets []*erasure.Set
	for si := 0; si < info.Sets; si++ {
		s, err := erasure.Open(ctx, si, drives[si*setSize:(si+1)*setSize], erasure.Options{Parity: parity, Log: cfg.Log})
		if err != nil {
			return nil, fmt.Errorf("open erasure set %d: %w", si+1, err)
		}
		sets = append(sets, s)
		backends = append(backends, s)
	}
	return &layout{layer: storage.NewClusterLayer(topo, backends), roots: roots, erasure: info, sets: sets, chaos: chaos}, nil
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
		"drives": in.Drives, "buckets": len(bs), "users": len(in.IAM.ListUsers()),
		"protectionLevel": prot.Level, "protection": prot.Summary,
	}
	if in.Erasure != nil {
		m["erasure"] = in.Erasure
		m["driveStatus"] = in.DriveStatus(ctx)
		m["heal"] = in.HealStats()
	}
	return m
}

// ShutdownTimeout bounds graceful shutdown.
const ShutdownTimeout = 10 * time.Second

// writeMetrics adds server-level gauges to the Prometheus output.
func (in *Instance) writeMetrics(ctx context.Context, w *metrics.Writer) {
	w.Gauge("pinion_build_info", "Build information.", 1, "version", version.Version, "commit", version.Commit)
	w.Gauge("pinion_protection_level", "Data protection level 0-4 (docs/design-study.md 7.4).", float64(in.Protection().Level))
	w.Gauge("pinion_iam_users", "Number of IAM users.", float64(len(in.IAM.ListUsers())))
	online := map[string]bool{}
	for _, ds := range in.DriveStatus(ctx) {
		online[ds.Endpoint] = ds.Online
	}
	for _, d := range in.Drives {
		if total, free, err := metrics.DiskUsage(d); err == nil {
			w.Gauge("pinion_drive_total_bytes", "Drive capacity.", float64(total), "drive", d)
			w.Gauge("pinion_drive_free_bytes", "Free bytes on the drive.", float64(free), "drive", d)
			w.Gauge("minio_node_drive_total_bytes", "Drive capacity (MinIO-compatible name).", float64(total), "drive", d)
			w.Gauge("minio_node_drive_free_bytes", "Free bytes (MinIO-compatible name).", float64(free), "drive", d)
		}
		if in.Erasure != nil {
			up := 0.0
			if online[d] {
				up = 1
			}
			w.Gauge("pinion_drive_online", "1 when the drive is online.", up, "drive", d)
		}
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
	t := in.Scanner.Totals()
	w.Counter("pinion_lifecycle_expired_objects_total", "Current versions expired by lifecycle rules.", float64(t.ExpiredObjects))
	w.Counter("pinion_lifecycle_expired_noncurrent_total", "Non-current versions purged.", float64(t.ExpiredNoncurrent))
	w.Counter("pinion_lifecycle_delete_markers_removed_total", "Expired delete markers removed.", float64(t.RemovedDeleteMarkers))
	w.Counter("pinion_lifecycle_aborted_uploads_total", "Incomplete multipart uploads aborted.", float64(t.AbortedUploads))
	w.Counter("pinion_lifecycle_errors_total", "Lifecycle scan errors.", float64(t.Errors))
}

// Start runs the background workers (lifecycle scanner, notification
// delivery) until ctx is done.
func (in *Instance) Start(ctx context.Context) {
	go in.Scanner.Run(ctx)
	fresh := map[string]bool{}
	if in.Erasure != nil {
		for _, d := range in.Erasure.FreshDrives {
			fresh[d] = true
		}
	}
	for _, s := range in.sets {
		full := false
		for _, d := range s.Drives() {
			if fresh[d.String()] {
				full = true
			}
		}
		s.StartHealing(ctx, in.heal, full)
	}
	if in.Notifier != nil {
		in.Notifier.Start(ctx)
	}
}
