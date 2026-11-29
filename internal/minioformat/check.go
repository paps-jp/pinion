// SPDX-License-Identifier: MIT OR Apache-2.0

package minioformat

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// CheckOptions controls Check.
type CheckOptions struct {
	Buckets []string // default: every bucket
	Prefix  string
	// Sample is the number of keys checked per bucket, spread over the
	// bucket's top-level prefixes (0 = every key).
	Sample int
	// NoRead only reads the metadata (no object data).
	NoRead bool
}

// BucketCheck is the result for one bucket.
type BucketCheck struct {
	Name          string         `json:"name"`
	Keys          int64          `json:"keys"`
	Versions      int64          `json:"versions"`
	DeleteMarkers int64          `json:"deleteMarkers"`
	Bytes         int64          `json:"bytes"`
	Inline        int64          `json:"inline"`
	Multipart     int64          `json:"multipart"`
	Read          int64          `json:"read"`      // versions read and checked against their ETag
	ReadBytes     int64          `json:"readBytes"` // bytes read
	Encrypted     int64          `json:"encrypted"`
	Compressed    int64          `json:"compressed"`
	Hidden        int64          `json:"hidden"` // keys below another key (not listed by MinIO)
	Failed        int64          `json:"failed"`
	MetaVersions  map[string]int `json:"metaVersions"` // xl.meta format versions seen
	Errors        []string       `json:"errors,omitempty"`
}

// CheckReport is the result of Check.
type CheckReport struct {
	DeploymentID string        `json:"deploymentId"`
	Format       string        `json:"format"`
	Sets         int           `json:"sets"`
	Drives       int           `json:"drives"`
	Buckets      []BucketCheck `json:"buckets"`
	// IAM counts the entries under .minio.sys/config/iam by kind (users,
	// policies, ...); the names and contents are not read.
	IAM        map[string]int `json:"iam,omitempty"`
	DurationMs int64          `json:"durationMs"`
}

const maxCheckErrors = 20

// Check reads a sample of a deployment (or all of it) and reports what an
// import or takeover would meet: the formats, the objects that cannot be
// read (encrypted, compressed, damaged) and every ETag mismatch. It only
// reads.
func (d *Deployment) Check(ctx context.Context, o CheckOptions, progress func(BucketCheck)) (*CheckReport, error) {
	start := time.Now()
	rep := &CheckReport{DeploymentID: d.ID, Sets: len(d.Sets)}
	for _, s := range d.Sets {
		rep.Drives += len(s.Drives)
	}
	if f, err := ReadFormat(d.drives()[0]); err == nil {
		rep.Format = f.Format
	}
	rep.IAM = d.iamCounts()
	buckets := o.Buckets
	if len(buckets) == 0 {
		var err error
		if buckets, err = d.Buckets(); err != nil {
			return nil, err
		}
	}
	for _, b := range buckets {
		bc := BucketCheck{Name: b, MetaVersions: map[string]int{}}
		last := time.Now()
		visit := func(key string) bool {
			if ctx.Err() != nil {
				return false
			}
			d.checkKey(b, key, o.NoRead, &bc)
			if progress != nil && time.Since(last) > 5*time.Second {
				last = time.Now()
				progress(bc)
			}
			return true
		}
		if o.Sample <= 0 {
			if err := d.WalkKeys(b, o.Prefix, "", visit); err != nil {
				return nil, err
			}
		} else {
			// Spread the sample over the top-level prefixes.
			tops := d.topLevel(b, o.Prefix)
			per := max(1, (o.Sample+len(tops)-1)/max(len(tops), 1))
			for _, p := range tops {
				if bc.Keys >= int64(o.Sample) || ctx.Err() != nil {
					break
				}
				n := 0
				if err := d.WalkKeys(b, p, "", func(k string) bool {
					if n >= per || bc.Keys >= int64(o.Sample) {
						return false
					}
					n++
					return visit(k)
				}); err != nil {
					return nil, err
				}
			}
		}
		if progress != nil {
			progress(bc)
		}
		rep.Buckets = append(rep.Buckets, bc)
	}
	rep.DurationMs = time.Since(start).Milliseconds()
	return rep, ctx.Err()
}

func (bc *BucketCheck) fail(format string, args ...any) {
	bc.Failed++
	if len(bc.Errors) < maxCheckErrors {
		bc.Errors = append(bc.Errors, fmt.Sprintf(format, args...))
	}
}

func (d *Deployment) checkKey(bucket, key string, noRead bool, bc *BucketCheck) {
	bc.Keys++
	if d.belowAnotherKey(bucket, key) {
		bc.Hidden++
	}
	for _, drive := range d.drives() {
		b, err := os.ReadFile(filepath.Join(drive, bucket, filepath.FromSlash(key), "xl.meta"))
		if err != nil || len(b) < 8 {
			continue
		}
		if m, err := ParseXLMeta(b); err == nil {
			bc.MetaVersions[fmt.Sprintf("%d.%d", m.Major, m.Minor)]++
		} else {
			bc.MetaVersions["unreadable"]++
		}
		break
	}
	vs, err := d.Versions(bucket, key)
	if err != nil {
		bc.fail("%s: %v", key, err)
		return
	}
	for i := range vs {
		v := &vs[i]
		bc.Versions++
		if v.Type == TypeDelete {
			bc.DeleteMarkers++
			continue
		}
		bc.Bytes += v.Size
		if v.IsInline() {
			bc.Inline++
		}
		if strings.Contains(v.ETag(), "-") {
			bc.Multipart++
		}
		switch {
		case v.Encrypted():
			bc.Encrypted++
			continue
		case v.Compressed():
			bc.Compressed++
			continue
		}
		if noRead {
			continue
		}
		r, _, err := d.OpenVersion(bucket, key, v.ID)
		if err != nil {
			bc.fail("%s (version %s): open: %v", key, v.ID, err)
			continue
		}
		n, err := io.Copy(io.Discard, r)
		r.Close()
		bc.ReadBytes += n
		if err == nil && n != v.Size {
			err = fmt.Errorf("read %d of %d bytes", n, v.Size)
		}
		if err != nil {
			bc.fail("%s (version %s): %v", key, v.ID, err)
			continue
		}
		bc.Read++
	}
}

// belowAnotherKey reports whether a parent path of key is itself a key.
func (d *Deployment) belowAnotherKey(bucket, key string) bool {
	for i := strings.Index(key, "/"); i >= 0; {
		if d.isObject(bucket, key[:i]) {
			return true
		}
		j := strings.Index(key[i+1:], "/")
		if j < 0 {
			break
		}
		i += j + 1
	}
	return false
}

// topLevel returns the bucket's top-level names (as prefixes ending with
// "/", and the plain names for keys at the top) under prefix, sorted.
func (d *Deployment) topLevel(bucket, prefix string) []string {
	dir := ""
	if i := strings.LastIndex(prefix, "/"); i >= 0 {
		dir = prefix[:i]
	}
	names := map[string]bool{}
	for _, drive := range d.drives() {
		ents, err := os.ReadDir(filepath.Join(drive, bucket, filepath.FromSlash(dir)))
		if err != nil {
			continue
		}
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			p := e.Name()
			if dir != "" {
				p = dir + "/" + p
			}
			if strings.HasPrefix(p, prefix) || strings.HasPrefix(prefix, p) {
				names[p] = true
			}
		}
	}
	out := make([]string, 0, len(names))
	for n := range names {
		out = append(out, n)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return []string{prefix}
	}
	return out
}

// iamCounts counts the entries of each kind under .minio.sys/config/iam
// (users, groups, policies, service accounts, policy mappings).
func (d *Deployment) iamCounts() map[string]int {
	out := map[string]int{}
	for _, drive := range d.drives() {
		root := filepath.Join(drive, ".minio.sys", "config", "iam")
		ents, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if !e.IsDir() || e.Name() == "format.json" {
				continue
			}
			n := 0
			filepath.WalkDir(filepath.Join(root, e.Name()), func(p string, de os.DirEntry, err error) error {
				if err == nil && !de.IsDir() && de.Name() == "xl.meta" {
					n++
				}
				return nil
			})
			out[e.Name()] = n
		}
		break
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
