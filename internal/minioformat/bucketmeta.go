// SPDX-License-Identifier: MIT OR Apache-2.0

package minioformat

import (
	"encoding/binary"
	"fmt"
	"io"
	"time"
)

// BucketMetadata is a bucket's .minio.sys/buckets/BUCKET/.metadata.bin.
// The configuration documents are kept as stored: S3 XML (or JSON for the
// policy, quota and targets), empty when not set.
type BucketMetadata struct {
	Name    string
	Created time.Time
	// LockEnabled reports whether Object Lock was enabled at creation.
	LockEnabled bool
	// Configs maps the stored field name (PolicyConfigJSON,
	// LifecycleConfigXML, VersioningConfigXML, TaggingConfigXML, ...) to
	// the document.
	Configs map[string][]byte
}

// BucketMetadata reads the metadata of a bucket.
func (d *Deployment) BucketMetadata(bucket string) (*BucketMetadata, error) {
	r, _, err := d.OpenVersion(".minio.sys", "buckets/"+bucket+"/.metadata.bin", "")
	if err != nil {
		return nil, err
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return ParseBucketMetadata(b)
}

// ParseBucketMetadata parses the content of .metadata.bin: a 2-byte format
// and 2-byte version (little endian, both 1 as observed), then a
// MessagePack map.
func ParseBucketMetadata(b []byte) (*BucketMetadata, error) {
	if len(b) < 4 {
		return nil, fmt.Errorf("%w: bucket metadata too short", ErrNotXLMeta)
	}
	if f, v := binary.LittleEndian.Uint16(b), binary.LittleEndian.Uint16(b[2:]); f != 1 || v != 1 {
		return nil, fmt.Errorf("%w: bucket metadata format %d version %d", ErrUnsupported, f, v)
	}
	m, _, err := Decode(b[4:])
	if err != nil || m.Kind != Map {
		return nil, fmt.Errorf("%w: bucket metadata map", ErrNotXLMeta)
	}
	out := &BucketMetadata{Configs: map[string][]byte{}}
	for i, k := range m.Keys {
		v := m.Vals[i]
		switch {
		case k.S == "Name":
			out.Name = v.S
		case k.S == "Created":
			out.Created, _ = extTime(v)
		case k.S == "LockEnabled":
			out.LockEnabled = v.B
		case v.Kind == Bin:
			if len(v.Raw) > 0 {
				out.Configs[k.S] = v.Raw
			}
		}
	}
	return out, nil
}

// extTime decodes the extension type 5 timestamps found in bucket metadata:
// 8 bytes of seconds and 4 bytes of nanoseconds, big endian.
func extTime(v Value) (time.Time, bool) {
	if v.Kind != Ext || v.ExtType != 5 || len(v.Raw) != 12 {
		return time.Time{}, false
	}
	sec := int64(binary.BigEndian.Uint64(v.Raw))
	nsec := int64(binary.BigEndian.Uint32(v.Raw[8:]))
	return time.Unix(sec, nsec).UTC(), true
}
