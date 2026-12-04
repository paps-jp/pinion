// SPDX-License-Identifier: MIT OR Apache-2.0

package disk

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/topology"
)

// Format is persisted in <root>/.pinion.sys/format.json. It records which
// deployment, pool, set and slot the drive belongs to, so drives can be
// re-identified if they are moved between mount points.
type Format struct {
	Format       string    `json:"format"` // always "pinion"
	Version      int       `json:"version"`
	DeploymentID string    `json:"deploymentId"`
	DriveID      string    `json:"driveId"`
	Pool         int       `json:"pool"`
	Set          int       `json:"set"`
	Drive        int       `json:"drive"`
	Created      time.Time `json:"created"`
	// Erasure is set on drives of an erasure-coded pool (format v3); the
	// single-drive backend refuses them.
	Erasure json.RawMessage `json:"erasure,omitempty"`
}

// formatVersion is the format written by the single-drive backend: v3 adds
// the on-disk key index of every bucket (buckets/bkt-NAME/index,
// internal/storage/kindex), built once when a v2 drive is opened. Older
// builds refuse v3, so they cannot change objects without updating the
// index. Erasure pools use their own v3 (internal/storage/erasure).
const formatVersion = 3

// formatVersionLog marks a drive whose key index WALs may hold metadata
// changes not yet in meta.json (the meta log, internal/storage/kindex). A
// server with the meta log sets it while it runs and goes back to v3 after
// a clean stop, so a build without the replay refuses the drive only
// after a crash.
const formatVersionLog = 4

// formatVersionPack marks a drive whose key indexes are pack indexes: the
// metadata of small keys lives in the indexes' logs instead of meta.json
// files (Options.Pack, internal/storage/kindex/pack.go). It is set before
// the indexes are converted and stays: a build that does not know it would
// not see those keys.
const formatVersionPack = 5

// ErrMinIOData is returned when a drive contains MinIO data.
var ErrMinIOData = errors.New("this directory contains MinIO data (.minio.sys): start Pinion on an empty data directory and " +
	"serve the MinIO data in place with --minio-takeover DIR, or copy it with `pinion migrate import`")

// ReadFormat reads the format file of a drive, if any.
func ReadFormat(root string) (Format, bool, error) {
	raw, err := os.ReadFile(filepath.Join(root, sysDirName, "format.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return Format{}, false, nil
	}
	if err != nil {
		return Format{}, false, err
	}
	var f Format
	if err := json.Unmarshal(raw, &f); err != nil {
		return Format{}, false, fmt.Errorf("corrupt format file: %w", err)
	}
	return f, true, nil
}

func loadOrInitFormat(root string, drive topology.Drive, deploymentID string) (Format, error) {
	f, ok, err := ReadFormat(root)
	if err != nil {
		return Format{}, err
	}
	if ok {
		if f.Format != "pinion" {
			return Format{}, fmt.Errorf("%w: unknown format %q", storage.ErrUnsupportedFormat, f.Format)
		}
		if len(f.Erasure) > 0 && string(f.Erasure) != "null" {
			return Format{}, fmt.Errorf("%w: drive %s is part of an erasure-coded pool; start the server with all drives of the pool",
				storage.ErrUnsupportedFormat, root)
		}
		if f.Version > formatVersionPack {
			return Format{}, fmt.Errorf("%w: drive %s was written by a newer Pinion (format v%d, this build supports v%d); upgrade Pinion",
				storage.ErrUnsupportedFormat, root, f.Version, formatVersionPack)
		}
		if deploymentID != "" && f.DeploymentID != deploymentID {
			return Format{}, fmt.Errorf("drive %s belongs to deployment %s, expected %s", root, f.DeploymentID, deploymentID)
		}
		if f.Version < formatVersion {
			// One-way upgrade: v1 (P0) object metadata is still readable and
			// is rewritten as v2 on the next change.
			f.Version = formatVersion
			if err := writeFormat(root, f); err != nil {
				return Format{}, err
			}
		}
		return f, nil
	}
	if _, err := os.Stat(filepath.Join(root, ".minio.sys")); err == nil {
		return Format{}, ErrMinIOData
	}
	if deploymentID == "" {
		deploymentID = topology.NewID()
	}
	f = Format{
		Format: "pinion", Version: formatVersion, DeploymentID: deploymentID,
		DriveID: topology.NewID(), Pool: drive.Pool, Set: drive.Set, Drive: drive.Index,
		Created: time.Now().UTC(),
	}
	if err := writeFormat(root, f); err != nil {
		return Format{}, err
	}
	return f, nil
}

func writeFormat(root string, f Format) error {
	if err := os.MkdirAll(filepath.Join(root, sysDirName), 0o755); err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(f, "", "  ")
	tmp := filepath.Join(root, sysDirName, "format.json.tmp")
	fh, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = fh.Write(raw)
	if err == nil {
		err = fh.Sync()
	}
	if cerr := fh.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := renameRetry(tmp, filepath.Join(root, sysDirName, "format.json")); err != nil {
		return err
	}
	// The version guards the meta log: it must be on disk before the log
	// is used.
	return syncDirs(filepath.Join(root, sysDirName))
}

// setFormatVersion records the format version of the drive.
func (s *Set) setFormatVersion(v int) error {
	if s.format.Version == v {
		return nil
	}
	f := s.format
	f.Version = v
	if err := writeFormat(s.root, f); err != nil {
		return err
	}
	s.format = f
	return nil
}
