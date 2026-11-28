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
	"github.com/paps-jp/pinion/internal/s3"
	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/disk" // registers the "disk" backend
	"github.com/paps-jp/pinion/internal/topology"
	"github.com/paps-jp/pinion/internal/version"
)

// Config is the resolved server configuration.
type Config struct {
	Drives       []string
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
	Fsync        bool
	EventLog     bool
	Log          *slog.Logger
}

// Instance is an assembled server.
type Instance struct {
	Layer   *storage.ClusterLayer
	Handler *s3.Server
	IAM     *iam.Store
	Scanner *lifecycle.Scanner
	Drive   string
	Started time.Time
}

// ProtectionLevel describes how well the deployment protects data
// (docs/design-study.md §7.4).
type ProtectionLevel struct {
	Level   int
	Summary string
}

// Protection returns the protection level of the topology.
func (in *Instance) Protection() ProtectionLevel {
	t := in.Layer.Topology()
	drives := 0
	for _, p := range t.Pools {
		for _, s := range p.Sets {
			drives += len(s.Drives)
		}
	}
	if drives <= 1 {
		return ProtectionLevel{0, "single drive, no redundancy: a disk failure loses data. Back up important buckets."}
	}
	return ProtectionLevel{1, "multiple drives"}
}

// New builds a server instance.
func New(ctx context.Context, cfg Config) (*Instance, error) {
	if len(cfg.Drives) == 0 {
		return nil, errors.New("no data directory given")
	}
	if len(cfg.Drives) > 1 {
		return nil, fmt.Errorf("%d drives were given, but this release supports a single drive; "+
			"erasure coding across drives and nodes is planned for P2 (the data model is already cluster-ready)", len(cfg.Drives))
	}
	if strings.HasPrefix(cfg.Drives[0], "http://") || strings.HasPrefix(cfg.Drives[0], "https://") {
		return nil, errors.New("distributed (multi-node) mode is planned for P2; give a local directory")
	}
	root, err := filepath.Abs(cfg.Drives[0])
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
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
	layer := storage.NewClusterLayer(topo, []storage.SetBackend{set})
	var events ext.EventSink = ext.NopSink{}
	if cfg.EventLog {
		events = ext.LogSink{Logger: cfg.Log}
	}
	store, err := iam.Open(iam.Options{
		Path:          filepath.Join(root, ".pinion.sys", "config", "iam.json"),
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
	}
	scanner := &lifecycle.Scanner{Layer: layer, Log: cfg.Log, Interval: cfg.ScannerInterval}
	in := &Instance{Layer: layer, Handler: h, IAM: store, Scanner: scanner, Drive: root, Started: time.Now()}
	h.Admin = &admin.Handler{Layer: layer, IAM: store, Log: cfg.Log, Lifecycle: scanner, Info: func(ctx context.Context) map[string]any {
		return in.Info(ctx, cfg.Region)
	}}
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
	return map[string]any{
		"version": version.Version, "commit": version.Commit, "deploymentId": in.Layer.Topology().DeploymentID,
		"formatVersion": topology.FormatVersion, "region": region, "uptimeSeconds": int64(time.Since(in.Started).Seconds()),
		"drives": []string{in.Drive}, "buckets": len(bs), "users": len(in.IAM.ListUsers()),
		"protectionLevel": prot.Level, "protection": prot.Summary,
	}
}

// ShutdownTimeout bounds graceful shutdown.
const ShutdownTimeout = 10 * time.Second
