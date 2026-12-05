// SPDX-License-Identifier: MIT OR Apache-2.0

package s3

import (
	"encoding/base64"
	"encoding/xml"
	"errors"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/paps-jp/pinion/internal/auth"
	"github.com/paps-jp/pinion/internal/s3err"
	"github.com/paps-jp/pinion/internal/storage"
)

var pinionOwner = owner{ID: "02d6176db174dc93cb1b899f7c6078f08654445fe8cf1b6ce98d8855f66bdbf4", DisplayName: "pinion"}

// reservedBuckets collide with the health endpoints.
var reservedBuckets = map[string]bool{"minio": true, "pinion": true}

func validBucketName(b string) error {
	if len(b) < 3 || len(b) > 63 {
		return s3err.InvalidBucketName.WithMessage("The bucket name %q must be between 3 and 63 characters long.", b)
	}
	if reservedBuckets[b] {
		return s3err.InvalidBucketName.WithMessage("The bucket name %q is reserved.", b).
			WithHint("The names 'minio' and 'pinion' are reserved for health and admin endpoints; choose another name.")
	}
	for i := 0; i < len(b); i++ {
		c := b[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '-') {
			return s3err.InvalidBucketName.WithMessage("The bucket name %q contains an invalid character %q.", b, string(c))
		}
	}
	first, last := b[0], b[len(b)-1]
	if first == '.' || first == '-' || last == '.' || last == '-' {
		return s3err.InvalidBucketName.WithMessage("The bucket name %q must start and end with a letter or digit.", b)
	}
	if strings.Contains(b, "..") || strings.Contains(b, ".-") || strings.Contains(b, "-.") {
		return s3err.InvalidBucketName.WithMessage("The bucket name %q contains adjacent periods or dashes.", b)
	}
	if net.ParseIP(b) != nil {
		return s3err.InvalidBucketName.WithMessage("The bucket name %q must not be formatted as an IP address.", b)
	}
	return nil
}

func validKey(k string) error {
	if len(k) > storage.MaxKeyLength {
		return s3err.KeyTooLong
	}
	if !utf8.ValidString(k) {
		return s3err.InvalidArgument.WithMessage("Object key must be valid UTF-8.")
	}
	return nil
}

func (q *request) listBuckets() error {
	bs, err := q.s.Layer.ListBuckets(q.ctx())
	if err != nil {
		return err
	}
	res := listAllMyBucketsResult{Xmlns: xmlns, Owner: pinionOwner, Buckets: []bucketXML{}}
	for _, b := range bs {
		res.Buckets = append(res.Buckets, bucketXML{Name: b.Name, CreationDate: isoTime(b.Created), BucketRegion: q.s.Region})
	}
	return q.writeXML(http.StatusOK, res)
}

func (q *request) createBucket() error {
	if err := validBucketName(q.bucket); err != nil {
		return err
	}
	withLock := strings.EqualFold(q.r.Header.Get("X-Amz-Bucket-Object-Lock-Enabled"), "true")
	// The optional CreateBucketConfiguration body only carries the region.
	body, err := io.ReadAll(io.LimitReader(q.auth.Body, 64<<10))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(body))) > 0 {
		var cfg struct {
			LocationConstraint string `xml:"LocationConstraint"`
		}
		if err := xml.Unmarshal(body, &cfg); err != nil {
			return s3err.MalformedXML
		}
	}
	if err := q.s.Layer.MakeBucket(q.ctx(), q.bucket); err != nil {
		return err
	}
	if withLock {
		if err := q.enableObjectLock(); err != nil {
			return err
		}
	}
	if err := q.applyTrashDefault(); err != nil {
		return err
	}
	q.w.Header().Set("Location", "/"+q.bucket)
	q.w.WriteHeader(http.StatusOK)
	return nil
}

func (q *request) headBucket() error {
	if _, err := q.s.Layer.BucketInfo(q.ctx(), q.bucket); err != nil {
		return err
	}
	q.w.Header().Set("X-Amz-Bucket-Region", q.s.Region)
	q.w.WriteHeader(http.StatusOK)
	return nil
}

func (q *request) deleteBucket() error {
	if err := q.s.Layer.DeleteBucket(q.ctx(), q.bucket); err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusNoContent)
	return nil
}

func (q *request) getBucketLocation() error {
	if _, err := q.s.Layer.BucketInfo(q.ctx(), q.bucket); err != nil {
		return err
	}
	loc := q.s.Region
	if loc == "us-east-1" {
		loc = ""
	}
	return q.writeXML(http.StatusOK, locationConstraint{Xmlns: xmlns, Value: loc})
}

func (q *request) getBucketVersioning() error {
	cfg, err := q.s.Layer.GetBucketConfig(q.ctx(), q.bucket)
	if err != nil {
		return err
	}
	return q.writeXML(http.StatusOK, versioningConfiguration{Xmlns: xmlns, Status: cfg.Versioning})
}

func (q *request) putBucketVersioning() error {
	var req versioningConfiguration
	if err := readXMLBody(q.auth.Body, &req); err != nil {
		return err
	}
	if req.MFADelete != "" && req.MFADelete != "Disabled" {
		return s3err.NotImplemented.WithMessage("MFA Delete is not supported.")
	}
	if req.Status != storage.VersioningEnabled && req.Status != storage.VersioningSuspended {
		return s3err.MalformedXML.WithMessage("The versioning Status must be Enabled or Suspended.").
			WithHint("A bucket cannot return to the unversioned state once versioning was enabled; use Suspended.")
	}
	err := q.s.Layer.UpdateBucketConfig(q.ctx(), q.bucket, func(c *storage.BucketConfig) error {
		if len(c.ObjectLock) > 0 && req.Status != storage.VersioningEnabled {
			return s3err.InvalidBucketState.WithMessage("An Object Lock configuration is present on this bucket, so the versioning state cannot be changed.")
		}
		c.Versioning = req.Status
		return nil
	})
	if err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusOK)
	return nil
}

func (q *request) getACL() error {
	if q.key != "" {
		if _, err := q.s.Layer.StatObject(q.ctx(), q.bucket, q.key, q.versionID()); err != nil {
			return err
		}
	} else if _, err := q.s.Layer.BucketInfo(q.ctx(), q.bucket); err != nil {
		return err
	}
	return q.writeRaw(http.StatusOK, `<AccessControlPolicy xmlns="`+xmlns+`"><Owner><ID>`+pinionOwner.ID+
		`</ID><DisplayName>`+pinionOwner.DisplayName+`</DisplayName></Owner><AccessControlList><Grant>`+
		`<Grantee xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:type="CanonicalUser"><ID>`+pinionOwner.ID+
		`</ID><DisplayName>`+pinionOwner.DisplayName+`</DisplayName></Grantee><Permission>FULL_CONTROL</Permission>`+
		`</Grant></AccessControlList></AccessControlPolicy>`)
}

const maxXMLBody = 2 << 20

func readXMLBody(body *auth.BodyChecker, v any) error {
	raw, err := io.ReadAll(io.LimitReader(body, maxXMLBody+1))
	if err != nil {
		return err
	}
	if len(raw) > maxXMLBody {
		return s3err.InvalidRequest.WithMessage("The XML request body is too large.")
	}
	if err := xml.Unmarshal(raw, v); err != nil {
		return s3err.MalformedXML
	}
	return nil
}

func (q *request) deleteObjects() error {
	if _, err := q.s.Layer.BucketInfo(q.ctx(), q.bucket); err != nil {
		return err
	}
	var req deleteRequest
	if err := readXMLBody(q.auth.Body, &req); err != nil {
		return err
	}
	if len(req.Objects) == 0 || len(req.Objects) > 1000 {
		return s3err.MalformedXML.WithMessage("The request must contain between 1 and 1000 objects.")
	}
	res := deleteResult{Xmlns: xmlns}
	bypassHeader := strings.EqualFold(q.r.Header.Get("X-Amz-Bypass-Governance-Retention"), "true")
	for _, o := range req.Objects {
		bypass := false
		var dr storage.DeleteResult
		err := validKey(o.Key)
		if err == nil {
			action := "s3:DeleteObject"
			if o.VersionID != "" {
				action = "s3:DeleteObjectVersion"
			}
			err = q.authorize(action, arnObject(q.bucket, o.Key))
		}
		if err == nil && bypassHeader {
			bypass, err = q.bypassGovernance(o.Key)
		}
		if err == nil {
			dr, err = q.s.Layer.DeleteObject(q.ctx(), q.bucket, o.Key, storage.DeleteOptions{VersionID: o.VersionID, BypassGovernance: bypass})
			if errors.Is(err, storage.ErrObjectNotFound) || errors.Is(err, storage.ErrVersionNotFound) {
				err = nil
			}
		}
		if err != nil {
			e := mapError(err)
			if e == nil {
				q.s.Log.Error("delete object", "bucket", q.bucket, "key", o.Key, "err", err)
				e = s3err.InternalError
			}
			res.Errors = append(res.Errors, deleteErrorXML{Key: o.Key, VersionID: o.VersionID, Code: e.Code, Message: e.Message})
			continue
		}
		q.emit(deleteEventName(dr, o.VersionID), storage.ObjectInfo{Key: o.Key, VersionID: dr.VersionID})
		if !req.Quiet {
			d := deletedXML{Key: o.Key, VersionID: o.VersionID}
			if dr.DeleteMarker {
				d.DeleteMarker = true
				if o.VersionID == "" {
					d.DeleteMarkerVersionID = dr.VersionID
				}
			}
			res.Deleted = append(res.Deleted, d)
		}
	}
	return q.writeXML(http.StatusOK, res)
}

// ---------------------------------------------------------------- listing

func parseMaxKeys(r *http.Request, name string) (int, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return 1000, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, s3err.InvalidArgument.WithMessage("Provided %s not an integer or within integer range.", name)
	}
	if n > 1000 {
		n = 1000
	}
	return n, nil
}

type encoder func(string) string

func listEncoder(r *http.Request) (encoder, string, error) {
	switch et := r.URL.Query().Get("encoding-type"); et {
	case "":
		return func(s string) string { return s }, "", nil
	case "url":
		return func(s string) string { return auth.URIEncode(s, false) }, "url", nil
	default:
		return nil, "", s3err.InvalidArgument.WithMessage("Invalid Encoding Method specified in Request.")
	}
}

// storageClass returns the storage class listings show for o.
func storageClass(o storage.ObjectInfo) string {
	if o.StorageClass == "" {
		return storage.StandardClass
	}
	return o.StorageClass
}

func objectsXML(objs []storage.ObjectInfo, enc encoder, withOwner bool) []objectXML {
	out := make([]objectXML, 0, len(objs))
	for _, o := range objs {
		x := objectXML{Key: enc(o.Key), LastModified: isoTime(o.ModTime), ETag: `"` + o.ETag + `"`, Size: o.Size, StorageClass: storageClass(o)}
		if withOwner {
			ow := pinionOwner
			x.Owner = &ow
		}
		out = append(out, x)
	}
	return out
}

func prefixesXML(ps []string, enc encoder) []commonPrefix {
	out := make([]commonPrefix, 0, len(ps))
	for _, p := range ps {
		out = append(out, commonPrefix{Prefix: enc(p)})
	}
	return out
}

func (q *request) listObjectsV1() error {
	v := q.r.URL.Query()
	maxKeys, err := parseMaxKeys(q.r, "max-keys")
	if err != nil {
		return err
	}
	enc, et, err := listEncoder(q.r)
	if err != nil {
		return err
	}
	prefix, delim, marker := v.Get("prefix"), v.Get("delimiter"), v.Get("marker")
	res, err := q.s.Layer.ListObjects(q.ctx(), q.bucket, prefix, delim, marker, maxKeys)
	if err != nil {
		return err
	}
	out := listBucketResult{
		Xmlns: xmlns, Name: q.bucket, Prefix: enc(prefix), Marker: enc(marker), MaxKeys: maxKeys,
		Delimiter: enc(delim), IsTruncated: res.IsTruncated, EncodingType: et,
		Contents: objectsXML(res.Objects, enc, true), CommonPrefixes: prefixesXML(res.Prefixes, enc),
	}
	if res.IsTruncated {
		out.NextMarker = enc(res.NextMarker)
	}
	return q.writeXML(http.StatusOK, out)
}

func (q *request) listObjectsV2() error {
	v := q.r.URL.Query()
	maxKeys, err := parseMaxKeys(q.r, "max-keys")
	if err != nil {
		return err
	}
	enc, et, err := listEncoder(q.r)
	if err != nil {
		return err
	}
	prefix, delim, startAfter, token := v.Get("prefix"), v.Get("delimiter"), v.Get("start-after"), v.Get("continuation-token")
	after := startAfter
	if token != "" {
		raw, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil {
			return s3err.InvalidArgument.WithMessage("The continuation token provided is incorrect.")
		}
		if string(raw) > after {
			after = string(raw)
		}
	}
	res, err := q.s.Layer.ListObjects(q.ctx(), q.bucket, prefix, delim, after, maxKeys)
	if err != nil {
		return err
	}
	out := listBucketV2Result{
		Xmlns: xmlns, Name: q.bucket, Prefix: enc(prefix), MaxKeys: maxKeys, Delimiter: enc(delim),
		IsTruncated: res.IsTruncated, ContinuationToken: token, StartAfter: enc(startAfter), EncodingType: et,
		KeyCount:       len(res.Objects) + len(res.Prefixes),
		Contents:       objectsXML(res.Objects, enc, v.Get("fetch-owner") == "true"),
		CommonPrefixes: prefixesXML(res.Prefixes, enc),
	}
	if res.IsTruncated {
		out.NextContinuationToken = base64.RawURLEncoding.EncodeToString([]byte(res.NextMarker))
	}
	return q.writeXML(http.StatusOK, out)
}

// listObjectVersions serves ListObjectVersions.
func (q *request) listObjectVersions() error {
	v := q.r.URL.Query()
	maxKeys, err := parseMaxKeys(q.r, "max-keys")
	if err != nil {
		return err
	}
	enc, et, err := listEncoder(q.r)
	if err != nil {
		return err
	}
	prefix, delim, keyMarker, vidMarker := v.Get("prefix"), v.Get("delimiter"), v.Get("key-marker"), v.Get("version-id-marker")
	if vidMarker != "" && keyMarker == "" {
		return s3err.InvalidArgument.WithMessage("A version-id marker cannot be specified without a key marker.")
	}
	res, err := q.s.Layer.ListObjectVersions(q.ctx(), q.bucket, prefix, delim, keyMarker, vidMarker, maxKeys)
	if err != nil {
		return err
	}
	out := listVersionsResult{
		Xmlns: xmlns, Name: q.bucket, Prefix: enc(prefix), KeyMarker: enc(keyMarker),
		VersionIDMarker: vidMarker, MaxKeys: maxKeys, Delimiter: enc(delim),
		IsTruncated: res.IsTruncated, EncodingType: et, CommonPrefixes: prefixesXML(res.Prefixes, enc),
	}
	for _, o := range res.Versions {
		vid := o.VersionID
		if vid == "" {
			vid = storage.NullVersionID // objects written before versioning, as in S3
		}
		e := versionXML{
			Key: enc(o.Key), VersionID: vid, IsLatest: o.IsLatest, LastModified: isoTime(o.ModTime), Owner: pinionOwner,
		}
		if o.DeleteMarker {
			e.XMLName.Local = "DeleteMarker"
		} else {
			e.XMLName.Local = "Version"
			e.ETag, e.Size, e.StorageClass = `"`+o.ETag+`"`, &o.Size, storageClass(o)
		}
		out.Entries = append(out.Entries, e)
	}
	if res.IsTruncated {
		out.NextKeyMarker = enc(res.NextKeyMarker)
		out.NextVersionIDMarker = res.NextVersionIDMarker
	}
	return q.writeXML(http.StatusOK, out)
}

// ValidBucketName reports whether b is a valid bucket name for Pinion.
func ValidBucketName(b string) error { return validBucketName(b) }

func (q *request) getBucketTagging() error {
	cfg, err := q.s.Layer.GetBucketConfig(q.ctx(), q.bucket)
	if err != nil {
		return err
	}
	if len(cfg.Tags) == 0 {
		return s3err.NoSuchTagSet
	}
	res := tagging{Xmlns: xmlns, Tags: []tagXML{}}
	keys := make([]string, 0, len(cfg.Tags))
	for k := range cfg.Tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		res.Tags = append(res.Tags, tagXML{Key: k, Value: cfg.Tags[k]})
	}
	return q.writeXML(http.StatusOK, res)
}

func (q *request) putBucketTagging() error {
	var req tagging
	if err := readXMLBody(q.auth.Body, &req); err != nil {
		return err
	}
	tags := map[string]string{}
	for _, t := range req.Tags {
		if _, dup := tags[t.Key]; dup {
			return s3err.InvalidTag.WithMessage("Cannot provide multiple Tags with the same key %q.", t.Key)
		}
		tags[t.Key] = t.Value
	}
	if len(tags) > 50 {
		return s3err.InvalidTag.WithMessage("A bucket can have at most 50 tags.")
	}
	for k, v := range tags {
		if k == "" || len(k) > 128 || len(v) > 256 {
			return s3err.InvalidTag.WithMessage("Tag keys are 1-128 characters and values at most 256.")
		}
	}
	if err := q.s.Layer.UpdateBucketConfig(q.ctx(), q.bucket, func(c *storage.BucketConfig) error {
		c.Tags = tags
		return nil
	}); err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusNoContent)
	return nil
}

func (q *request) deleteBucketTagging() error {
	if err := q.s.Layer.UpdateBucketConfig(q.ctx(), q.bucket, func(c *storage.BucketConfig) error {
		c.Tags = nil
		return nil
	}); err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusNoContent)
	return nil
}
