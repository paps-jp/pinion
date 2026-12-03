// SPDX-License-Identifier: MIT OR Apache-2.0

package s3

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/checksum"
	"github.com/paps-jp/pinion/internal/s3err"
	"github.com/paps-jp/pinion/internal/storage"
)

func (q *request) uploadID() string { return q.r.URL.Query().Get("uploadId") }

func (q *request) partNumber() (int, error) {
	n, err := strconv.Atoi(q.r.URL.Query().Get("partNumber"))
	if err != nil || n < 1 || n > storage.MaxPartNumber {
		return 0, s3err.InvalidArgument.WithMessage("Part number must be an integer between 1 and 10000, inclusive.")
	}
	return n, nil
}

func (q *request) createMultipartUpload() error {
	opts, err := putOptions(q.r.Header)
	if err != nil {
		return err
	}
	if err := q.lockOptions(&opts); err != nil {
		return err
	}
	algo := strings.ToUpper(q.r.Header.Get("X-Amz-Checksum-Algorithm"))
	typ := strings.ToUpper(q.r.Header.Get("X-Amz-Checksum-Type"))
	if algo != "" && !checksum.Valid(algo) {
		return s3err.InvalidRequest.WithMessage("Checksum algorithm %q is not supported.", algo)
	}
	switch {
	case typ != "" && typ != checksum.TypeFullObject && typ != checksum.TypeComposite:
		return s3err.InvalidRequest.WithMessage("Value for x-amz-checksum-type header is invalid.")
	case typ != "" && algo == "":
		return s3err.InvalidRequest.WithMessage("The x-amz-checksum-type header can only be used with the x-amz-checksum-algorithm header.")
	case typ == checksum.TypeFullObject && !checksum.SupportsFullObject(algo):
		return s3err.InvalidRequest.WithMessage("The %s checksum algorithm does not support the FULL_OBJECT checksum type.", algo)
	case typ == checksum.TypeComposite && algo == checksum.CRC64NVME:
		return s3err.InvalidRequest.WithMessage("The CRC64NVME checksum algorithm only supports the FULL_OBJECT checksum type.")
	}
	if algo != "" && typ == "" {
		typ = checksum.DefaultType(algo)
	}
	opts.ChecksumAlgorithm, opts.ChecksumType = algo, typ
	if err := q.runHooks("CreateMultipartUpload", q.key, -1, opts); err != nil {
		return err
	}
	sr, err := q.writeEncryption()
	if err != nil {
		return err
	}
	if sr != nil {
		// The data key is sealed into the upload; every part uses it.
		if opts.Encryption, _, _, err = q.newEncryption(sr, q.bucket, q.key); err != nil {
			return err
		}
	}
	u, err := q.s.Layer.NewMultipartUpload(q.ctx(), q.bucket, q.key, opts)
	if err != nil {
		return err
	}
	setSSEHeaders(q.w.Header(), u.Encryption)
	if algo != "" {
		q.w.Header().Set("X-Amz-Checksum-Algorithm", algo)
		q.w.Header().Set("X-Amz-Checksum-Type", typ)
	}
	return q.writeXML(http.StatusOK, initiateMultipartUploadResult{Xmlns: xmlns, Bucket: q.bucket, Key: q.key, UploadID: u.UploadID})
}

func (q *request) uploadPart() error {
	n, err := q.partNumber()
	if err != nil {
		return err
	}
	size, err := q.bodyLength()
	if err != nil {
		return err
	}
	if size > storage.MaxPutSize {
		return s3err.EntityTooLarge.WithHint("Each part is limited to 5 GiB.")
	}
	if err := q.checkQuota(size); err != nil {
		return err
	}
	u, err := q.s.Layer.GetUpload(q.ctx(), q.bucket, q.key, q.uploadID())
	if err != nil {
		return err
	}
	if u.ChecksumAlgorithm != "" {
		q.auth.Body.PreferAlgorithm(u.ChecksumAlgorithm)
		if a, _ := q.auth.Body.Algorithm(); a != u.ChecksumAlgorithm {
			return s3err.InvalidRequest.WithMessage("Checksum Type mismatch occurred, expected checksum Type: %s, actual checksum Type: %s.",
				strings.ToLower(u.ChecksumAlgorithm), strings.ToLower(a))
		}
	}
	po := storage.PartOptions{Checksums: q.auth.Body.Checksums}
	body, err := q.partBody(u, n, q.auth.Body, &po)
	if err != nil {
		return err
	}
	p, err := q.s.Layer.PutObjectPart(q.ctx(), q.bucket, q.key, q.uploadID(), n, body, po)
	if err != nil {
		return err
	}
	setSSEHeaders(q.w.Header(), u.Encryption)
	q.w.Header().Set("ETag", `"`+p.ETag+`"`)
	if u.ChecksumAlgorithm != "" {
		setChecksumHeaders(q.w.Header(), p.Checksums, "")
	}
	q.w.WriteHeader(http.StatusOK)
	return nil
}

func (q *request) uploadPartCopy() error {
	n, err := q.partNumber()
	if err != nil {
		return err
	}
	u, err := q.s.Layer.GetUpload(q.ctx(), q.bucket, q.key, q.uploadID())
	if err != nil {
		return err
	}
	sb, sk, svid, err := parseCopySource(q.r.Header.Get("X-Amz-Copy-Source"))
	if err != nil {
		return err
	}
	if err := q.authorizeCopySource(sb, sk, svid); err != nil {
		return err
	}
	src, err := q.s.Layer.OpenObject(q.ctx(), sb, sk, svid)
	if err != nil {
		return err
	}
	defer src.Close()
	info := src.Info()
	if nm, err := checkReadPreconditions(q.r.Header, "X-Amz-Copy-Source-", info); err != nil || nm {
		return s3err.PreconditionFailed
	}
	start, length := int64(0), info.Size
	if rh := q.r.Header.Get("X-Amz-Copy-Source-Range"); rh != "" {
		s, l, ok, err := parseRange(rh, info.Size)
		if err != nil || !ok || !strings.Contains(rh, "-") || strings.HasPrefix(strings.TrimPrefix(rh, "bytes="), "-") {
			return s3err.InvalidArgument.WithMessage("The x-amz-copy-source-range value must be of the form bytes=first-last where first and last are the zero-based offsets of the first and last bytes to copy.")
		}
		start, length = s, l
	}
	if length > storage.MaxPutSize {
		return s3err.EntityTooLarge.WithHint("Each part is limited to 5 GiB.")
	}
	if err := q.checkQuota(length); err != nil {
		return err
	}
	rd, err := q.sourceReader(src, sb, sk, start, length)
	if err != nil {
		return err
	}
	defer rd.Close()
	algo := u.ChecksumAlgorithm
	if algo == "" {
		algo = checksum.CRC64NVME
	}
	hr := newHashingReader(rd, algo)
	po := storage.PartOptions{Checksums: hr.Checksums}
	body, err := q.partBody(u, n, hr, &po)
	if err != nil {
		return err
	}
	p, err := q.s.Layer.PutObjectPart(q.ctx(), q.bucket, q.key, q.uploadID(), n, body, po)
	if err != nil {
		return err
	}
	setSSEHeaders(q.w.Header(), u.Encryption)
	res := copyPartResult{Xmlns: xmlns, LastModified: isoTime(p.ModTime), ETag: `"` + p.ETag + `"`}
	if u.ChecksumAlgorithm != "" {
		res.checksumXML = newChecksumXML(p.Checksums)
	}
	return q.writeXML(http.StatusOK, res)
}

// completeChecksum checks the object checksum headers of a
// CompleteMultipartUpload request against the upload and returns the
// checksum the backend has to compare (nil when there is nothing to
// compare: no header, or an upload created without a checksum algorithm,
// whose parts were verified one by one as they arrived).
func completeChecksum(u storage.UploadInfo, algo, value, typ string) (map[string]string, error) {
	typ = strings.ToUpper(typ)
	if typ != "" && typ != checksum.TypeFullObject && typ != checksum.TypeComposite {
		return nil, s3err.InvalidRequest.WithMessage("Value for x-amz-checksum-type header is invalid.")
	}
	if u.ChecksumAlgorithm == "" {
		return nil, nil
	}
	if algo != "" && algo != u.ChecksumAlgorithm {
		return nil, s3err.InvalidRequest.WithMessage("Checksum Type mismatch occurred, expected checksum Type: %s, actual checksum Type: %s.",
			strings.ToLower(u.ChecksumAlgorithm), strings.ToLower(algo))
	}
	uploadType := u.ChecksumType
	if uploadType == "" {
		uploadType = checksum.DefaultType(u.ChecksumAlgorithm)
	}
	if typ != "" && typ != uploadType {
		return nil, s3err.BadDigest.WithMessage("The x-amz-checksum-type you specified (%s) is not the checksum type of the multipart upload (%s).", typ, uploadType).
			WithHint("Send the checksum type the upload was created with, or leave the header out.")
	}
	if algo == "" {
		return nil, nil
	}
	return map[string]string{algo: value}, nil
}

func (q *request) completeMultipartUpload() error {
	// On this request an x-amz-checksum-* header is the checksum of the
	// whole object, not of the XML body.
	wantAlgo, want := q.auth.Body.ObjectChecksum()
	var req completeMultipartUpload
	if err := readXMLBody(q.auth.Body, &req); err != nil {
		return err
	}
	if len(req.Parts) == 0 {
		return s3err.MalformedXML.WithMessage("You must specify at least one part.")
	}
	parts := make([]storage.CompletePart, len(req.Parts))
	for i, p := range req.Parts {
		parts[i] = storage.CompletePart{Number: p.PartNumber, ETag: p.ETag, Checksums: p.checksumXML.toMap()}
	}
	opts := storage.PutOptions{IfMatch: q.r.Header.Get("If-Match"), IfNoneMatch: q.r.Header.Get("If-None-Match")}
	if err := q.checkUploadQuota(parts); err != nil {
		return err
	}
	if u, err := q.s.Layer.GetUpload(q.ctx(), q.bucket, q.key, q.uploadID()); err == nil {
		opts.ReplicationStatus = q.replicationStatus(q.key, u.Tags)
		if opts.WantChecksums, err = completeChecksum(u, wantAlgo, want, q.r.Header.Get("X-Amz-Checksum-Type")); err != nil {
			return err
		}
	}
	oi, err := q.s.Layer.CompleteMultipartUpload(q.ctx(), q.bucket, q.key, q.uploadID(), parts, opts)
	if errors.Is(err, storage.ErrChecksumMismatch) {
		return s3err.BadDigest.WithMessage("The %s you specified did not match the calculated checksum.", checksum.HeaderName(wantAlgo)).
			WithHint("The parts listed in the request do not add up to the object checksum sent with it. The upload is kept: complete it again with the right checksum, or abort it.")
	}
	repeat := false
	if errors.Is(err, storage.ErrUploadNotFound) {
		oi, repeat = q.s.completed.lookup(q.uploadID(), q.bucket, q.key, parts)
		if repeat {
			err = nil
		}
	}
	if err != nil {
		return err
	}
	if !repeat {
		q.s.completed.remember(q.uploadID(), q.bucket, q.key, parts, oi)
	}
	scheme := "http"
	if q.r.TLS != nil {
		scheme = "https"
	}
	q.setVersionHeader(q.w.Header(), "X-Amz-Version-Id", oi.VersionID)
	setSSEHeaders(q.w.Header(), oi.Encryption)
	if !repeat {
		q.emit("s3:ObjectCreated:CompleteMultipartUpload", oi)
	}
	return q.writeXML(http.StatusOK, completeMultipartUploadResult{
		Xmlns: xmlns, Location: scheme + "://" + q.r.Host + "/" + q.bucket + "/" + q.key,
		Bucket: q.bucket, Key: q.key, ETag: `"` + oi.ETag + `"`,
		checksumXML: newChecksumXML(oi.Checksums), ChecksumType: oi.ChecksumType,
	})
}

func (q *request) abortMultipartUpload() error {
	if err := q.s.Layer.AbortMultipartUpload(q.ctx(), q.bucket, q.key, q.uploadID()); err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusNoContent)
	return nil
}

func (q *request) listParts() error {
	u, err := q.s.Layer.GetUpload(q.ctx(), q.bucket, q.key, q.uploadID())
	if err != nil {
		return err
	}
	parts, err := q.s.Layer.ListParts(q.ctx(), q.bucket, q.key, q.uploadID())
	if err != nil {
		return err
	}
	maxParts, err := parseMaxKeys(q.r, "max-parts")
	if err != nil {
		return err
	}
	marker := 0
	if v := q.r.URL.Query().Get("part-number-marker"); v != "" {
		if marker, err = strconv.Atoi(v); err != nil || marker < 0 {
			return s3err.InvalidArgument.WithMessage("Invalid part-number-marker.")
		}
	}
	res := listPartsResult{
		Xmlns: xmlns, Bucket: q.bucket, Key: q.key, UploadID: u.UploadID, Initiator: pinionOwner, Owner: pinionOwner,
		StorageClass: "STANDARD", PartNumberMarker: marker, MaxParts: maxParts,
		ChecksumAlgorithm: u.ChecksumAlgorithm, ChecksumType: u.ChecksumType, Parts: []partXML{},
	}
	for _, p := range parts {
		if p.Number <= marker {
			continue
		}
		if len(res.Parts) == maxParts {
			res.IsTruncated = true
			break
		}
		res.Parts = append(res.Parts, partXML{
			PartNumber: p.Number, LastModified: isoTime(p.ModTime), ETag: `"` + p.ETag + `"`, Size: p.Size,
			checksumXML: newChecksumXML(p.Checksums),
		})
		res.NextPartNumberMarker = p.Number
	}
	return q.writeXML(http.StatusOK, res)
}

func (q *request) listMultipartUploads() error {
	v := q.r.URL.Query()
	maxUploads, err := parseMaxKeys(q.r, "max-uploads")
	if err != nil {
		return err
	}
	enc, et, err := listEncoder(q.r)
	if err != nil {
		return err
	}
	prefix, delim, keyMarker, idMarker := v.Get("prefix"), v.Get("delimiter"), v.Get("key-marker"), v.Get("upload-id-marker")
	ups, err := q.s.Layer.ListUploads(q.ctx(), q.bucket, prefix)
	if err != nil {
		return err
	}
	res := listMultipartUploadsResult{
		Xmlns: xmlns, Bucket: q.bucket, KeyMarker: enc(keyMarker), UploadIDMarker: idMarker,
		Prefix: enc(prefix), Delimiter: enc(delim), MaxUploads: maxUploads, EncodingType: et, Uploads: []uploadXML{},
	}
	pastIDMarker := idMarker == ""
	lastCP := ""
	for _, u := range ups {
		if keyMarker != "" {
			if u.Key < keyMarker || (u.Key == keyMarker && idMarker == "") {
				continue
			}
			if u.Key == keyMarker && !pastIDMarker {
				if u.UploadID == idMarker {
					pastIDMarker = true
				}
				continue
			}
		}
		if delim != "" {
			rest := u.Key[len(prefix):]
			if i := strings.Index(rest, delim); i >= 0 {
				cp := prefix + rest[:i+len(delim)]
				if cp == lastCP || cp <= keyMarker {
					continue
				}
				if len(res.Uploads)+len(res.CommonPrefixes) == maxUploads {
					res.IsTruncated = true
					break
				}
				res.CommonPrefixes = append(res.CommonPrefixes, commonPrefix{Prefix: enc(cp)})
				lastCP = cp
				res.NextKeyMarker, res.NextUploadIDMarker = enc(cp), ""
				continue
			}
		}
		if len(res.Uploads)+len(res.CommonPrefixes) == maxUploads {
			res.IsTruncated = true
			break
		}
		res.Uploads = append(res.Uploads, uploadXML{
			Key: enc(u.Key), UploadID: u.UploadID, Initiator: pinionOwner, Owner: pinionOwner,
			StorageClass: "STANDARD", Initiated: isoTime(u.Initiated),
			ChecksumAlgorithm: u.ChecksumAlgorithm, ChecksumType: u.ChecksumType,
		})
		res.NextKeyMarker, res.NextUploadIDMarker = enc(u.Key), u.UploadID
	}
	return q.writeXML(http.StatusOK, res)
}

// partBody encrypts a part of an encrypted upload with the upload's data
// key (SSE-C uploads need the customer key on every part).
func (q *request) partBody(u storage.UploadInfo, n int, r io.Reader, po *storage.PartOptions) (io.Reader, error) {
	if u.Encryption == nil {
		return r, nil
	}
	dk, base, err := q.openEncryption(u.Encryption, q.bucket, q.key, prefixSSEC)
	if err != nil {
		return nil, err
	}
	sr, err := newSealingReader(r, nil, dk, base, n)
	if err != nil {
		return nil, err
	}
	po.PlainSize = sr.er.PlainSize
	if u.Encryption.Algorithm == algS3 {
		po.ETag = func() string { return hex.EncodeToString(sr.er.PlainMD5()) }
	}
	return sr, nil
}

// completedUploads remembers recently completed uploads so that a repeated
// CompleteMultipartUpload (a client retry after a lost response) answers
// like the first one, as S3 does.
type completedUploads struct {
	mu sync.Mutex
	m  map[string]completedUpload
}

type completedUpload struct {
	bucket, key, parts string
	info               storage.ObjectInfo
	at                 time.Time
}

const completedTTL = time.Hour

func partsDigest(parts []storage.CompletePart) string {
	var b strings.Builder
	for _, p := range parts {
		fmt.Fprintf(&b, "%d:%s,", p.Number, strings.Trim(p.ETag, `"`))
	}
	return b.String()
}

func (c *completedUploads) remember(id, bucket, key string, parts []storage.CompletePart, oi storage.ObjectInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]completedUpload{}
	}
	now := time.Now()
	if len(c.m) >= 10000 {
		for k, v := range c.m {
			if now.Sub(v.at) > completedTTL || len(c.m) >= 10000 {
				delete(c.m, k)
			}
		}
	}
	c.m[id] = completedUpload{bucket: bucket, key: key, parts: partsDigest(parts), info: oi, at: now}
}

func (c *completedUploads) lookup(id, bucket, key string, parts []storage.CompletePart) (storage.ObjectInfo, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	u, ok := c.m[id]
	if !ok || u.bucket != bucket || u.key != key || u.parts != partsDigest(parts) || time.Since(u.at) > completedTTL {
		return storage.ObjectInfo{}, false
	}
	return u.info, true
}
