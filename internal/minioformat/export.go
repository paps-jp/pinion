// SPDX-License-Identifier: MIT OR Apache-2.0

package minioformat

import (
	"encoding/json"
	"io"
	"time"

	"github.com/paps-jp/pinion/internal/storage/objmeta"
)

// ObjMeta converts a version to Pinion's metadata model (for copying it into
// a Pinion set). Parts carry the part numbers and sizes; their files are
// assigned by the importer. It fails for encrypted and compressed versions,
// which the reader cannot decode.
func (v *Version) ObjMeta() (objmeta.Version, error) {
	ov := objmeta.Version{VersionID: v.ID, ModTime: v.ModTime}
	if v.Type == TypeDelete {
		ov.DeleteMarker = true
		return ov, nil
	}
	if v.Encrypted() || v.Compressed() {
		return ov, ErrUnsupported
	}
	info := v.Info("", "", false)
	ov.Size, ov.ETag, ov.ContentType = info.Size, info.ETag, info.ContentType
	ov.UserMeta, ov.SysMeta, ov.Tags = info.UserMeta, info.SysMeta, info.Tags
	ov.Retention, ov.LegalHold = info.Retention, info.LegalHold
	ov.Multipart = info.Multipart
	for _, p := range v.Parts {
		pr := objmeta.PartRef{N: p.Number, Size: p.ActualSize}
		if !ov.Multipart {
			pr.ETag = ov.ETag
		}
		ov.Parts = append(ov.Parts, pr)
	}
	if len(ov.Parts) == 0 { // an empty object
		ov.Parts = []objmeta.PartRef{{N: 1, Size: 0, ETag: ov.ETag}}
	}
	return ov, nil
}

// BucketUsage is MinIO's own count of a bucket's objects.
type BucketUsage struct {
	Objects int64 `json:"objectsCount"`
	Size    int64 `json:"size"`
}

// Usage returns the bucket usage MinIO last recorded (its data usage scan
// in .minio.sys/buckets/.usage.json) and when it was recorded.
func (d *Deployment) Usage() (map[string]BucketUsage, time.Time, error) {
	r, _, err := d.OpenVersion(".minio.sys", "buckets/.usage.json", "")
	if err != nil {
		return nil, time.Time{}, err
	}
	defer r.Close()
	raw, err := io.ReadAll(io.LimitReader(r, 64<<20))
	if err != nil {
		return nil, time.Time{}, err
	}
	var u struct {
		LastUpdate time.Time              `json:"lastUpdate"`
		Buckets    map[string]BucketUsage `json:"bucketsUsageInfo"`
	}
	if err := json.Unmarshal(raw, &u); err != nil {
		return nil, time.Time{}, err
	}
	return u.Buckets, u.LastUpdate, nil
}
