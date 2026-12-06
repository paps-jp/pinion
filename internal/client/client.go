// SPDX-License-Identifier: MIT OR Apache-2.0

// Package client is a small S3 client used by the pinion CLI. It has no
// dependencies beyond the standard library.
package client

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/auth"
	"github.com/paps-jp/pinion/internal/checksum"
)

// Client talks to one S3 endpoint.
type Client struct {
	Endpoint  *url.URL
	AccessKey string
	SecretKey string
	Region    string
	// SessionToken is the security token of temporary (STS) credentials.
	SessionToken string
	HTTP         *http.Client
	// MultipartThreshold and PartSize override the multipart defaults.
	MultipartThreshold int64
	PartSize           int64
}

// New creates a client.
func New(endpoint, ak, sk, region string) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(endpoint, "/"))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("invalid endpoint %q (expected http://host:port)", endpoint)
	}
	if region == "" {
		region = "us-east-1"
	}
	return &Client{Endpoint: u, AccessKey: ak, SecretKey: sk, Region: region, HTTP: &http.Client{Transport: newTransport()}}, nil
}

// newTransport keeps enough idle connections for many requests in flight
// (migrations run hundreds): Go's default keeps 2 per host, so the others
// are closed after each request and the client runs out of ports.
func newTransport() *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConns = 1024
	tr.MaxIdleConnsPerHost = 512
	return tr
}

// APIError is an S3 error response.
type APIError struct {
	Status  int
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
	Hint    string `xml:"Hint"`
	raw     []byte
}

func (e *APIError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("HTTP %d", e.Status)
	}
	return e.Code + ": " + e.Message
}

// IsCode reports whether err is an APIError with the given code.
func IsCode(err error, code string) bool {
	var e *APIError
	return errors.As(err, &e) && e.Code == code
}

func (c *Client) do(ctx context.Context, method, bucket, key string, q url.Values, h http.Header, body io.Reader, size int64) (*http.Response, error) {
	p := "/"
	if bucket != "" {
		p += bucket
		if key != "" {
			p += "/" + key
		}
	}
	return c.doPath(ctx, method, p, q, h, body, size)
}

// doPath sends a signed request to an absolute path.
func (c *Client) doPath(ctx context.Context, method, path string, q url.Values, h http.Header, body io.Reader, size int64) (*http.Response, error) {
	u := *c.Endpoint
	u.Path = path
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	req.URL.Path = u.Path // keep the unescaped path for signing
	for k, vs := range h {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	if body != nil {
		req.ContentLength = size
	}
	// Disable Go's transparent gzip decoding: objects stored with
	// Content-Encoding: gzip must be copied byte for byte.
	req.Header.Set("Accept-Encoding", "identity")
	if c.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", c.SessionToken)
	}
	auth.SignRequest(req, c.AccessKey, c.SecretKey, c.Region, time.Now(), auth.UnsignedPayload)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotModified {
		defer resp.Body.Close()
		e := &APIError{Status: resp.StatusCode}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		e.raw = raw
		_ = xml.Unmarshal(raw, e)
		if e.Hint == "" {
			e.Hint = resp.Header.Get("X-Pinion-Hint")
		}
		if e.Code == "" {
			e.Code = http.StatusText(resp.StatusCode)
			if resp.StatusCode == http.StatusNotFound {
				e.Code = "NotFound"
			}
		}
		return nil, e
	}
	return resp, nil
}

func (c *Client) doXML(ctx context.Context, method, bucket, key string, q url.Values, h http.Header, body []byte, out any) error {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	resp, err := c.do(ctx, method, bucket, key, q, h, rd, int64(len(body)))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return xml.NewDecoder(resp.Body).Decode(out)
}

// Bucket is a bucket entry.
type Bucket struct {
	Name         string `xml:"Name"`
	CreationDate string `xml:"CreationDate"`
}

// ListBuckets lists buckets.
func (c *Client) ListBuckets(ctx context.Context) ([]Bucket, error) {
	var out struct {
		Buckets []Bucket `xml:"Buckets>Bucket"`
	}
	err := c.doXML(ctx, http.MethodGet, "", "", nil, nil, nil, &out)
	return out.Buckets, err
}

// MakeBucket creates a bucket.
func (c *Client) MakeBucket(ctx context.Context, bucket string) error {
	return c.doXML(ctx, http.MethodPut, bucket, "", nil, nil, nil, nil)
}

// RemoveBucket deletes an empty bucket.
func (c *Client) RemoveBucket(ctx context.Context, bucket string) error {
	return c.doXML(ctx, http.MethodDelete, bucket, "", nil, nil, nil, nil)
}

// Object is a listing entry.
type Object struct {
	Key          string `xml:"Key" json:"key"`
	LastModified string `xml:"LastModified" json:"lastModified"`
	ETag         string `xml:"ETag" json:"etag"`
	Size         int64  `xml:"Size" json:"size"`
}

// ListPage is one page of ListObjectsV2.
type ListPage struct {
	Objects  []Object
	Prefixes []string
	// Truncated is set when more pages follow.
	Truncated bool
}

// List lists objects, calling fn for every page.
func (c *Client) List(ctx context.Context, bucket, prefix, delimiter string, fn func(ListPage) error) error {
	return c.ListFrom(ctx, bucket, prefix, delimiter, "", fn)
}

// ListFrom is List starting after the key startAfter ("" = from the start).
func (c *Client) ListFrom(ctx context.Context, bucket, prefix, delimiter, startAfter string, fn func(ListPage) error) error {
	return c.ListFromN(ctx, bucket, prefix, delimiter, startAfter, 0, fn)
}

// ListFromN is ListFrom with pages of at most maxKeys entries (objects and
// common prefixes together; 0 = the server's default, 1000).
func (c *Client) ListFromN(ctx context.Context, bucket, prefix, delimiter, startAfter string, maxKeys int, fn func(ListPage) error) error {
	token := ""
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
		if maxKeys > 0 {
			q.Set("max-keys", strconv.Itoa(maxKeys))
		}
		if startAfter != "" && token == "" {
			q.Set("start-after", startAfter)
		}
		if delimiter != "" {
			q.Set("delimiter", delimiter)
		}
		if token != "" {
			q.Set("continuation-token", token)
		}
		var out struct {
			Contents       []Object `xml:"Contents"`
			CommonPrefixes []struct {
				Prefix string `xml:"Prefix"`
			} `xml:"CommonPrefixes"`
			IsTruncated           bool   `xml:"IsTruncated"`
			NextContinuationToken string `xml:"NextContinuationToken"`
		}
		if err := c.doXML(ctx, http.MethodGet, bucket, "", q, nil, nil, &out); err != nil {
			return err
		}
		page := ListPage{Objects: out.Contents, Truncated: out.IsTruncated && out.NextContinuationToken != ""}
		for _, p := range out.CommonPrefixes {
			page.Prefixes = append(page.Prefixes, p.Prefix)
		}
		for i := range page.Objects {
			page.Objects[i].ETag = strings.Trim(page.Objects[i].ETag, `"`)
		}
		if err := fn(page); err != nil {
			return err
		}
		if !out.IsTruncated || out.NextContinuationToken == "" {
			return nil
		}
		token = out.NextContinuationToken
	}
}

// ObjectInfo is the result of HEAD.
type ObjectInfo struct {
	Key          string            `json:"key"`
	Size         int64             `json:"size"`
	ETag         string            `json:"etag"`
	LastModified time.Time         `json:"lastModified"`
	ContentType  string            `json:"contentType"`
	Metadata     map[string]string `json:"metadata,omitempty"`
	SysMeta      map[string]string `json:"sysMeta,omitempty"`
	TagCount     int               `json:"tagCount,omitempty"`
	// Encrypted reports server-side encryption on the source object.
	Encrypted bool   `json:"encrypted,omitempty"`
	VersionID string `json:"versionId,omitempty"`
	// Object Lock: retention mode and date (as sent, RFC 3339) and legal hold.
	LockMode    string `json:"lockMode,omitempty"`
	RetainUntil string `json:"retainUntil,omitempty"`
	LegalHold   bool   `json:"legalHold,omitempty"`
}

// SysMetaHeaders are standard headers preserved by copies and migrations.
var SysMetaHeaders = []string{"Cache-Control", "Content-Disposition", "Content-Encoding", "Content-Language", "Expires"}

func infoFromHeader(key string, h http.Header, size int64) ObjectInfo {
	oi := ObjectInfo{Key: key, Size: size, ETag: strings.Trim(h.Get("ETag"), `"`), ContentType: h.Get("Content-Type")}
	oi.LastModified, _ = http.ParseTime(h.Get("Last-Modified"))
	for _, name := range SysMetaHeaders {
		if v := h.Get(name); v != "" {
			if oi.SysMeta == nil {
				oi.SysMeta = map[string]string{}
			}
			oi.SysMeta[name] = v
		}
	}
	oi.TagCount, _ = strconv.Atoi(h.Get("X-Amz-Tagging-Count"))
	oi.LockMode, oi.RetainUntil = h.Get("X-Amz-Object-Lock-Mode"), h.Get("X-Amz-Object-Lock-Retain-Until-Date")
	oi.LegalHold = h.Get("X-Amz-Object-Lock-Legal-Hold") == "ON"
	oi.Encrypted = h.Get("X-Amz-Server-Side-Encryption") != "" || h.Get("X-Amz-Server-Side-Encryption-Customer-Algorithm") != ""
	for k, v := range h {
		if l := strings.ToLower(k); strings.HasPrefix(l, "x-amz-meta-") {
			if oi.Metadata == nil {
				oi.Metadata = map[string]string{}
			}
			oi.Metadata[strings.TrimPrefix(l, "x-amz-meta-")] = strings.Join(v, ",")
		}
	}
	return oi
}

// Stat returns object metadata.
func (c *Client) Stat(ctx context.Context, bucket, key string) (ObjectInfo, error) {
	resp, err := c.do(ctx, http.MethodHead, bucket, key, nil, nil, nil, 0)
	if err != nil {
		return ObjectInfo{}, err
	}
	resp.Body.Close()
	n, _ := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64)
	return infoFromHeader(key, resp.Header, n), nil
}

// Get downloads an object. The caller closes the reader.
func (c *Client) Get(ctx context.Context, bucket, key string) (io.ReadCloser, ObjectInfo, error) {
	return c.GetVersion(ctx, bucket, key, "")
}

// GetVersion downloads a specific version ("" for the latest).
func (c *Client) GetVersion(ctx context.Context, bucket, key, versionID string) (io.ReadCloser, ObjectInfo, error) {
	var q url.Values
	if versionID != "" {
		q = url.Values{"versionId": {versionID}}
	}
	resp, err := c.do(ctx, http.MethodGet, bucket, key, q, nil, nil, 0)
	if err != nil {
		return nil, ObjectInfo{}, err
	}
	oi := infoFromHeader(key, resp.Header, resp.ContentLength)
	oi.VersionID = resp.Header.Get("X-Amz-Version-Id")
	return resp.Body, oi, nil
}

// GetTagsVersion returns the tag set of a version.
func (c *Client) GetTagsVersion(ctx context.Context, bucket, key, versionID string) (map[string]string, error) {
	if versionID == "" {
		return c.GetTags(ctx, bucket, key)
	}
	var out struct {
		Tags []struct {
			Key   string `xml:"Key"`
			Value string `xml:"Value"`
		} `xml:"TagSet>Tag"`
	}
	q := url.Values{"tagging": {""}, "versionId": {versionID}}
	if err := c.doXML(ctx, http.MethodGet, bucket, key, q, nil, nil, &out); err != nil {
		return nil, err
	}
	tags := map[string]string{}
	for _, t := range out.Tags {
		tags[t.Key] = t.Value
	}
	return tags, nil
}

// SetVersioning sets the bucket versioning status (Enabled or Suspended).
func (c *Client) SetVersioning(ctx context.Context, bucket, status string) error {
	body := []byte("<VersioningConfiguration><Status>" + status + "</Status></VersioningConfiguration>")
	return c.doXML(ctx, http.MethodPut, bucket, "", url.Values{"versioning": {""}}, nil, body, nil)
}

// Version is one entry of ListObjectVersions (a version or a delete marker).
type Version struct {
	Key          string `json:"key"`
	VersionID    string `json:"versionId"`
	IsLatest     bool   `json:"isLatest"`
	DeleteMarker bool   `json:"deleteMarker,omitempty"`
	LastModified string `json:"lastModified"`
	ETag         string `json:"etag,omitempty"`
	Size         int64  `json:"size"`
}

// ListVersions lists every version and delete marker under prefix, in S3
// order (by key, newest first), calling fn for each.
func (c *Client) ListVersions(ctx context.Context, bucket, prefix string, fn func(Version) error) error {
	return c.ListVersionsFrom(ctx, bucket, prefix, "", "", fn)
}

// ListVersionsFrom is ListVersions with a delimiter (keys under a common
// prefix are left out) starting after every version of the key afterKey
// ("" = from the start).
func (c *Client) ListVersionsFrom(ctx context.Context, bucket, prefix, delimiter, afterKey string, fn func(Version) error) error {
	keyMarker, idMarker := afterKey, ""
	for {
		q := url.Values{"versions": {""}, "prefix": {prefix}}
		if delimiter != "" {
			q.Set("delimiter", delimiter)
		}
		if keyMarker != "" {
			q.Set("key-marker", keyMarker)
			q.Set("version-id-marker", idMarker)
		}
		var out struct {
			Name            string `xml:"Name"`
			Prefix          string `xml:"Prefix"`
			KeyMarker       string `xml:"KeyMarker"`
			VersionIDMarker string `xml:"VersionIdMarker"`
			MaxKeys         int    `xml:"MaxKeys"`
			Delimiter       string `xml:"Delimiter"`
			EncodingType    string `xml:"EncodingType"`
			IsTruncated     bool   `xml:"IsTruncated"`
			NextKey         string `xml:"NextKeyMarker"`
			NextID          string `xml:"NextVersionIdMarker"`
			// Version and DeleteMarker elements, in document order.
			Entries []struct {
				XMLName      xml.Name
				Key          string `xml:"Key"`
				VersionID    string `xml:"VersionId"`
				IsLatest     bool   `xml:"IsLatest"`
				LastModified string `xml:"LastModified"`
				ETag         string `xml:"ETag"`
				Size         int64  `xml:"Size"`
			} `xml:",any"`
		}
		if err := c.doXML(ctx, http.MethodGet, bucket, "", q, nil, nil, &out); err != nil {
			return err
		}
		for _, e := range out.Entries {
			if e.XMLName.Local != "Version" && e.XMLName.Local != "DeleteMarker" {
				continue
			}
			v := Version{Key: e.Key, VersionID: e.VersionID, IsLatest: e.IsLatest, DeleteMarker: e.XMLName.Local == "DeleteMarker",
				LastModified: e.LastModified, ETag: strings.Trim(e.ETag, `"`), Size: e.Size}
			if err := fn(v); err != nil {
				return err
			}
		}
		if !out.IsTruncated || out.NextKey == "" {
			return nil
		}
		keyMarker, idMarker = out.NextKey, out.NextID
	}
}

// Delete deletes one object.
func (c *Client) Delete(ctx context.Context, bucket, key string) error {
	return c.doXML(ctx, http.MethodDelete, bucket, key, nil, nil, nil, nil)
}

// DeleteMany deletes up to 1000 keys per request and returns per-key errors.
func (c *Client) DeleteMany(ctx context.Context, bucket string, keys []string) (map[string]error, error) {
	failed := map[string]error{}
	for len(keys) > 0 {
		n := min(len(keys), 1000)
		batch := keys[:n]
		keys = keys[n:]
		var b bytes.Buffer
		b.WriteString(`<Delete><Quiet>true</Quiet>`)
		for _, k := range batch {
			b.WriteString("<Object><Key>")
			_ = xml.EscapeText(&b, []byte(k))
			b.WriteString("</Key></Object>")
		}
		b.WriteString(`</Delete>`)
		sum := md5.Sum(b.Bytes())
		h := http.Header{"Content-Md5": {base64.StdEncoding.EncodeToString(sum[:])}, "Content-Type": {"application/xml"}}
		var out struct {
			Errors []struct {
				Key, Code, Message string
			} `xml:"Error"`
		}
		if err := c.doXML(ctx, http.MethodPost, bucket, "", url.Values{"delete": {""}}, h, b.Bytes(), &out); err != nil {
			return nil, err
		}
		for _, e := range out.Errors {
			failed[e.Key] = &APIError{Code: e.Code, Message: e.Message}
		}
	}
	return failed, nil
}

// Copy performs a server-side copy.
func (c *Client) Copy(ctx context.Context, srcBucket, srcKey, dstBucket, dstKey string) error {
	h := http.Header{"X-Amz-Copy-Source": {auth.URIEncode("/"+srcBucket+"/"+srcKey, false)}}
	return c.doXML(ctx, http.MethodPut, dstBucket, dstKey, nil, h, nil, nil)
}

// Default multipart settings.
const (
	DefaultMultipartThreshold = 64 << 20
	DefaultPartSize           = 16 << 20
)

// MultipartThreshold is the default size above which Put uses multipart upload.
const MultipartThreshold = DefaultMultipartThreshold

func (c *Client) threshold() int64 {
	if c.MultipartThreshold > 0 {
		return c.MultipartThreshold
	}
	return DefaultMultipartThreshold
}

func (c *Client) partSize() int64 {
	if c.PartSize > 0 {
		return c.PartSize
	}
	return DefaultPartSize
}

// PutOptions controls PutObject.
type PutOptions struct {
	ContentType string
	Metadata    map[string]string // x-amz-meta-*
	SysMeta     map[string]string // Cache-Control, Content-Disposition, ...
	Tags        map[string]string
	// Checksum asks the server for a CRC64NVME full-object checksum so the
	// caller can verify the stored bytes end to end.
	Checksum bool
	// Header adds request headers (e.g. replication markers).
	Header http.Header
}

// PutResult is the result of PutObject.
type PutResult struct {
	ETag      string
	CRC64NVME string // base64; empty if the server returned none
}

func (o PutOptions) header() http.Header {
	h := http.Header{}
	if o.ContentType != "" {
		h.Set("Content-Type", o.ContentType)
	}
	for k, v := range o.Metadata {
		h.Set("X-Amz-Meta-"+k, v)
	}
	for k, v := range o.SysMeta {
		h.Set(k, v)
	}
	if len(o.Tags) > 0 {
		q := url.Values{}
		for k, v := range o.Tags {
			q.Set(k, v)
		}
		h.Set("X-Amz-Tagging", q.Encode())
	}
	for k, vs := range o.Header {
		for _, v := range vs {
			h.Add(k, v)
		}
	}
	return h
}

// Put uploads r (size bytes).
func (c *Client) Put(ctx context.Context, bucket, key string, r io.Reader, size int64, contentType string) (string, error) {
	res, err := c.PutObject(ctx, bucket, key, r, size, PutOptions{ContentType: contentType})
	return res.ETag, err
}

// PutObject uploads r (size bytes), using multipart upload for large objects.
func (c *Client) PutObject(ctx context.Context, bucket, key string, r io.Reader, size int64, o PutOptions) (PutResult, error) {
	h := o.header()
	if size > c.threshold() {
		return c.putMultipart(ctx, bucket, key, r, size, h, o.Checksum)
	}
	if size == 0 {
		r = http.NoBody
	}
	resp, err := c.do(ctx, http.MethodPut, bucket, key, nil, h, r, size)
	if err != nil {
		return PutResult{}, err
	}
	resp.Body.Close()
	return PutResult{ETag: strings.Trim(resp.Header.Get("ETag"), `"`), CRC64NVME: resp.Header.Get("X-Amz-Checksum-Crc64nvme")}, nil
}

func (c *Client) putMultipart(ctx context.Context, bucket, key string, r io.Reader, size int64, h http.Header, withSum bool) (PutResult, error) {
	if withSum {
		h.Set("X-Amz-Checksum-Algorithm", checksum.CRC64NVME)
		h.Set("X-Amz-Checksum-Type", checksum.TypeFullObject)
	}
	var init struct {
		UploadID string `xml:"UploadId"`
	}
	if err := c.doXML(ctx, http.MethodPost, bucket, key, url.Values{"uploads": {""}}, h, nil, &init); err != nil {
		return PutResult{}, err
	}
	abort := func() {
		_ = c.doXML(context.Background(), http.MethodDelete, bucket, key, url.Values{"uploadId": {init.UploadID}}, nil, nil, nil)
	}
	var done bytes.Buffer
	done.WriteString("<CompleteMultipartUpload>")
	ps := c.partSize()
	buf := make([]byte, ps)
	for n, off := 1, int64(0); off < size; n++ {
		chunk := min(ps, size-off)
		if _, err := io.ReadFull(r, buf[:chunk]); err != nil {
			abort()
			return PutResult{}, err
		}
		q := url.Values{"partNumber": {strconv.Itoa(n)}, "uploadId": {init.UploadID}}
		ph := http.Header{}
		partSum := ""
		if withSum {
			hh := checksum.New(checksum.CRC64NVME)
			hh.Write(buf[:chunk])
			partSum = checksum.Encode(hh)
			ph.Set("X-Amz-Checksum-Crc64nvme", partSum)
		}
		resp, err := c.do(ctx, http.MethodPut, bucket, key, q, ph, bytes.NewReader(buf[:chunk]), chunk)
		if err != nil {
			abort()
			return PutResult{}, err
		}
		resp.Body.Close()
		fmt.Fprintf(&done, "<Part><PartNumber>%d</PartNumber><ETag>%s</ETag>", n, resp.Header.Get("ETag"))
		if partSum != "" {
			fmt.Fprintf(&done, "<ChecksumCRC64NVME>%s</ChecksumCRC64NVME>", partSum)
		}
		done.WriteString("</Part>")
		off += chunk
	}
	done.WriteString("</CompleteMultipartUpload>")
	var res struct {
		ETag      string `xml:"ETag"`
		CRC64NVME string `xml:"ChecksumCRC64NVME"`
	}
	if err := c.doXML(ctx, http.MethodPost, bucket, key, url.Values{"uploadId": {init.UploadID}}, nil, done.Bytes(), &res); err != nil {
		abort()
		return PutResult{}, err
	}
	return PutResult{ETag: strings.Trim(res.ETag, `"`), CRC64NVME: res.CRC64NVME}, nil
}

// GetTags returns the tag set of an object.
func (c *Client) GetTags(ctx context.Context, bucket, key string) (map[string]string, error) {
	var out struct {
		Tags []struct {
			Key   string `xml:"Key"`
			Value string `xml:"Value"`
		} `xml:"TagSet>Tag"`
	}
	if err := c.doXML(ctx, http.MethodGet, bucket, key, url.Values{"tagging": {""}}, nil, nil, &out); err != nil {
		return nil, err
	}
	tags := map[string]string{}
	for _, t := range out.Tags {
		tags[t.Key] = t.Value
	}
	return tags, nil
}

// notConfigured lists error codes that mean "this bucket feature is not set".
var notConfigured = map[string]bool{
	"NoSuchBucketPolicy": true, "NoSuchCORSConfiguration": true, "NoSuchLifecycleConfiguration": true,
	"NoSuchTagSet": true, "NoSuchWebsiteConfiguration": true, "ServerSideEncryptionConfigurationNotFoundError": true,
	"ObjectLockConfigurationNotFoundError": true, "ReplicationConfigurationNotFoundError": true,
	"NotImplemented": true,
}

// BucketSubresource fetches a bucket configuration such as "policy" or
// "lifecycle". found is false when the bucket has no such configuration.
func (c *Client) BucketSubresource(ctx context.Context, bucket, sub string) (body []byte, found bool, err error) {
	resp, err := c.do(ctx, http.MethodGet, bucket, "", url.Values{sub: {""}}, nil, nil, 0)
	if err != nil {
		var ae *APIError
		if errors.As(err, &ae) && notConfigured[ae.Code] {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer resp.Body.Close()
	body, err = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return body, err == nil, err
}

// PutBucketSubresource sets a bucket configuration such as "policy" or
// "lifecycle" to body (sent with its Content-MD5).
func (c *Client) PutBucketSubresource(ctx context.Context, bucket, sub string, body []byte) error {
	sum := md5.Sum(body)
	h := http.Header{"Content-Md5": {base64.StdEncoding.EncodeToString(sum[:])}}
	return c.doXML(ctx, http.MethodPut, bucket, "", url.Values{sub: {""}}, h, body, nil)
}

// Versioning returns the bucket versioning status ("", "Enabled", "Suspended").
func (c *Client) Versioning(ctx context.Context, bucket string) (string, error) {
	var out struct {
		Status string `xml:"Status"`
	}
	err := c.doXML(ctx, http.MethodGet, bucket, "", url.Values{"versioning": {""}}, nil, nil, &out)
	return out.Status, err
}

// CountVersions counts non-current versions and delete markers in a bucket.
func (c *Client) CountVersions(ctx context.Context, bucket string) (noncurrent, deleteMarkers int64, err error) {
	return c.CountVersionsProgress(ctx, bucket, nil)
}

// CountVersionsProgress is CountVersions that calls page, when not nil,
// after every page with the number of versions and delete markers seen;
// counting stops (without an error) when page returns false.
func (c *Client) CountVersionsProgress(ctx context.Context, bucket string, page func(seen int64) bool) (noncurrent, deleteMarkers int64, err error) {
	keyMarker, idMarker := "", ""
	var seen int64
	for {
		q := url.Values{"versions": {""}}
		if keyMarker != "" {
			q.Set("key-marker", keyMarker)
			q.Set("version-id-marker", idMarker)
		}
		var out struct {
			Versions []struct {
				IsLatest bool `xml:"IsLatest"`
			} `xml:"Version"`
			DeleteMarkers []struct{} `xml:"DeleteMarker"`
			IsTruncated   bool       `xml:"IsTruncated"`
			NextKey       string     `xml:"NextKeyMarker"`
			NextID        string     `xml:"NextVersionIdMarker"`
		}
		if err := c.doXML(ctx, http.MethodGet, bucket, "", q, nil, nil, &out); err != nil {
			return 0, 0, err
		}
		for _, v := range out.Versions {
			if !v.IsLatest {
				noncurrent++
			}
		}
		deleteMarkers += int64(len(out.DeleteMarkers))
		seen += int64(len(out.Versions) + len(out.DeleteMarkers))
		if page != nil && !page(seen) {
			return noncurrent, deleteMarkers, nil
		}
		if !out.IsTruncated || out.NextKey == "" {
			return noncurrent, deleteMarkers, nil
		}
		keyMarker, idMarker = out.NextKey, out.NextID
	}
}

// ServerHeader returns the Server response header (e.g. "Pinion", "MinIO").
func (c *Client) ServerHeader(ctx context.Context) (string, error) {
	resp, err := c.do(ctx, http.MethodGet, "", "", nil, nil, nil, 0)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	return resp.Header.Get("Server"), nil
}

// Ready checks the readiness endpoint.
func (c *Client) Ready(ctx context.Context) error {
	u := *c.Endpoint
	u.Path = "/minio/health/ready"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("not ready (HTTP %d)", resp.StatusCode)
	}
	return nil
}

// IsDev reports whether the server runs in development mode (it marks its
// health answers with X-Pinion-Dev).
func (c *Client) IsDev(ctx context.Context) (bool, error) {
	u := *c.Endpoint
	u.Path = "/pinion/health/live"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return false, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return false, err
	}
	resp.Body.Close()
	return resp.Header.Get("X-Pinion-Dev") == "true", nil
}

// Admin calls the Pinion admin API (path relative to /pinion/admin/v1).
// in is sent as JSON (or raw when it is []byte); out receives the JSON
// response (or the raw body when it is *[]byte).
func (c *Client) Admin(ctx context.Context, method, path string, h http.Header, in, out any) error {
	return c.JSON(ctx, method, "/pinion/admin/v1"+path, h, in, out)
}

// JSON sends a signed request with a JSON body (in: nil, []byte or a value
// to encode) to a path of the server and decodes the JSON answer into out
// (nil discards it, *[]byte keeps it raw). Errors in the admin API's JSON
// form are reported as an *APIError.
func (c *Client) JSON(ctx context.Context, method, path string, h http.Header, in, out any) error {
	var body io.Reader
	var size int64
	switch v := in.(type) {
	case nil:
	case []byte:
		body, size = bytes.NewReader(v), int64(len(v))
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		body, size = bytes.NewReader(raw), int64(len(raw))
		if h == nil {
			h = http.Header{}
		}
		h.Set("Content-Type", "application/json")
	}
	var q url.Values
	if p, raw, ok := strings.Cut(path, "?"); ok {
		path = p
		q, _ = url.ParseQuery(raw)
	}
	resp, err := c.doPath(ctx, method, path, q, h, body, size)
	if err != nil {
		// The admin API answers with JSON errors; do() only parses XML.
		var ae *APIError
		if errors.As(err, &ae) && ae.raw != nil {
			var je struct {
				Error struct{ Code, Message, Hint string } `json:"error"`
			}
			if json.Unmarshal(ae.raw, &je) == nil && je.Error.Code != "" {
				ae.Code, ae.Message, ae.Hint = je.Error.Code, je.Error.Message, je.Error.Hint
			}
		}
		return err
	}
	defer resp.Body.Close()
	switch o := out.(type) {
	case nil:
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	case *[]byte:
		*o, err = io.ReadAll(resp.Body)
		return err
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// GetLifecycle returns the lifecycle XML, or nil when none is configured.
func (c *Client) GetLifecycle(ctx context.Context, bucket string) ([]byte, error) {
	body, found, err := c.BucketSubresource(ctx, bucket, "lifecycle")
	if err != nil || !found {
		return nil, err
	}
	return body, nil
}

// PutLifecycle stores a lifecycle configuration (XML).
func (c *Client) PutLifecycle(ctx context.Context, bucket string, xmlDoc []byte) error {
	sum := md5.Sum(xmlDoc)
	h := http.Header{"Content-Md5": {base64.StdEncoding.EncodeToString(sum[:])}, "Content-Type": {"application/xml"}}
	return c.doXML(ctx, http.MethodPut, bucket, "", url.Values{"lifecycle": {""}}, h, xmlDoc, nil)
}

// DeleteLifecycle removes the lifecycle configuration.
func (c *Client) DeleteLifecycle(ctx context.Context, bucket string) error {
	return c.doXML(ctx, http.MethodDelete, bucket, "", url.Values{"lifecycle": {""}}, nil, nil, nil)
}

// CopyVersion performs a server-side copy of a specific source version.
func (c *Client) CopyVersion(ctx context.Context, srcBucket, srcKey, srcVersion, dstBucket, dstKey string) error {
	src := auth.URIEncode("/"+srcBucket+"/"+srcKey, false)
	if srcVersion != "" {
		src += "?versionId=" + url.QueryEscape(srcVersion)
	}
	return c.doXML(ctx, http.MethodPut, dstBucket, dstKey, nil, http.Header{"X-Amz-Copy-Source": {src}}, nil, nil)
}

// DeleteVersion deletes one object version permanently ("" = latest semantics).
func (c *Client) DeleteVersion(ctx context.Context, bucket, key, versionID string) error {
	var q url.Values
	if versionID != "" {
		q = url.Values{"versionId": {versionID}}
	}
	return c.doXML(ctx, http.MethodDelete, bucket, key, q, nil, nil, nil)
}

// SetTLS trusts the PEM certificates in caFile (in addition to the system
// roots) or, with insecure, skips verification (development only).
func (c *Client) SetTLS(caFile string, insecure bool) error {
	if caFile == "" && !insecure {
		return nil
	}
	var pem []byte
	if caFile != "" {
		var err error
		if pem, err = os.ReadFile(caFile); err != nil {
			return fmt.Errorf("read CA file: %w", err)
		}
	}
	if err := c.SetTLSPEM(pem, insecure); err != nil {
		return fmt.Errorf("%s: %w", caFile, err)
	}
	return nil
}

// SetTLSPEM trusts the PEM certificates (in addition to the system roots)
// or, with insecure, skips verification.
func (c *Client) SetTLSPEM(pem []byte, insecure bool) error {
	if len(pem) == 0 && !insecure {
		return nil
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: insecure} //nolint:gosec // opt-in
	if len(pem) > 0 {
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return fmt.Errorf("no certificates found")
		}
		cfg.RootCAs = pool
	}
	tr := newTransport()
	tr.TLSClientConfig = cfg
	c.HTTP = &http.Client{Transport: tr}
	return nil
}

// SetTLSPin trusts exactly the server certificate whose SHA-256 (hex) is
// fp, whoever signed it: a self-signed certificate a pairing vouched for.
func (c *Client) SetTLSPin(fp string) {
	tr := newTransport()
	tr.TLSClientConfig = PinnedTLS(fp)
	c.HTTP = &http.Client{Transport: tr}
}

// PinnedTLS returns a TLS configuration that accepts only the certificate
// with SHA-256 (hex) fp.
func PinnedTLS(fp string) *tls.Config {
	fp = strings.ToLower(fp)
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, //nolint:gosec // checked against the fingerprint below
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("the server presented no certificate")
			}
			sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
			if hex.EncodeToString(sum[:]) != fp {
				return errors.New("the server's certificate is not the one paired with (it changed, or something between the servers answers)")
			}
			return nil
		},
	}
}

// GetBucketPolicy returns the bucket policy JSON, or nil when none is set.
func (c *Client) GetBucketPolicy(ctx context.Context, bucket string) ([]byte, error) {
	body, found, err := c.BucketSubresource(ctx, bucket, "policy")
	if err != nil || !found {
		return nil, err
	}
	return body, nil
}

// PutBucketPolicy stores a bucket policy.
func (c *Client) PutBucketPolicy(ctx context.Context, bucket string, policy []byte) error {
	return c.doXML(ctx, http.MethodPut, bucket, "", url.Values{"policy": {""}}, http.Header{"Content-Type": {"application/json"}}, policy, nil)
}

// DeleteBucketPolicy removes the bucket policy.
func (c *Client) DeleteBucketPolicy(ctx context.Context, bucket string) error {
	return c.doXML(ctx, http.MethodDelete, bucket, "", url.Values{"policy": {""}}, nil, nil, nil)
}

// GetCORS returns the CORS configuration XML, or nil when none is set.
func (c *Client) GetCORS(ctx context.Context, bucket string) ([]byte, error) {
	body, found, err := c.BucketSubresource(ctx, bucket, "cors")
	if err != nil || !found {
		return nil, err
	}
	return body, nil
}

// PutCORS stores a CORS configuration (XML).
func (c *Client) PutCORS(ctx context.Context, bucket string, xmlDoc []byte) error {
	sum := md5.Sum(xmlDoc)
	h := http.Header{"Content-Md5": {base64.StdEncoding.EncodeToString(sum[:])}, "Content-Type": {"application/xml"}}
	return c.doXML(ctx, http.MethodPut, bucket, "", url.Values{"cors": {""}}, h, xmlDoc, nil)
}

// DeleteCORS removes the CORS configuration.
func (c *Client) DeleteCORS(ctx context.Context, bucket string) error {
	return c.doXML(ctx, http.MethodDelete, bucket, "", url.Values{"cors": {""}}, nil, nil, nil)
}

// PutNotification stores a bucket notification configuration (XML).
func (c *Client) PutNotification(ctx context.Context, bucket string, xmlDoc []byte) error {
	return c.doXML(ctx, http.MethodPut, bucket, "", url.Values{"notification": {""}}, http.Header{"Content-Type": {"application/xml"}}, xmlDoc, nil)
}

// PresignGet returns a presigned GET URL for an object.
func (c *Client) PresignGet(bucket, key string, expires time.Duration) string {
	u := *c.Endpoint
	u.Path = "/" + bucket + "/" + key
	if c.SessionToken != "" {
		q := u.Query()
		q.Set("X-Amz-Security-Token", c.SessionToken)
		u.RawQuery = q.Encode()
	}
	return auth.Presign(http.MethodGet, &u, c.AccessKey, c.SecretKey, c.Region, time.Now(), expires)
}

// ---------------------------------------------------------------- Object Lock

// MakeBucketWithLock creates a bucket with Object Lock enabled (which also
// enables versioning).
func (c *Client) MakeBucketWithLock(ctx context.Context, bucket string) error {
	return c.doXML(ctx, http.MethodPut, bucket, "", nil, http.Header{"X-Amz-Bucket-Object-Lock-Enabled": {"true"}}, nil, nil)
}

// LockConfig is a bucket's Object Lock configuration.
type LockConfig struct {
	Enabled bool
	Mode    string // default retention mode ("" = none)
	Days    int
	Years   int
}

type lockConfigXML struct {
	XMLName           xml.Name `xml:"ObjectLockConfiguration"`
	Xmlns             string   `xml:"xmlns,attr,omitempty"`
	ObjectLockEnabled string   `xml:"ObjectLockEnabled"`
	Rule              *struct {
		DefaultRetention struct {
			Mode  string `xml:"Mode"`
			Days  int    `xml:"Days,omitempty"`
			Years int    `xml:"Years,omitempty"`
		} `xml:"DefaultRetention"`
	} `xml:"Rule,omitempty"`
}

// GetLockConfig returns the Object Lock configuration (Enabled false when
// the bucket has none).
func (c *Client) GetLockConfig(ctx context.Context, bucket string) (LockConfig, error) {
	body, found, err := c.BucketSubresource(ctx, bucket, "object-lock")
	if err != nil || !found {
		return LockConfig{}, err
	}
	var x lockConfigXML
	if err := xml.Unmarshal(body, &x); err != nil {
		return LockConfig{}, err
	}
	lc := LockConfig{Enabled: x.ObjectLockEnabled == "Enabled"}
	if x.Rule != nil {
		lc.Mode, lc.Days, lc.Years = x.Rule.DefaultRetention.Mode, x.Rule.DefaultRetention.Days, x.Rule.DefaultRetention.Years
	}
	return lc, nil
}

// PutLockConfig sets the default retention (Mode "" removes the default).
func (c *Client) PutLockConfig(ctx context.Context, bucket string, lc LockConfig) error {
	x := lockConfigXML{Xmlns: "http://s3.amazonaws.com/doc/2006-03-01/", ObjectLockEnabled: "Enabled"}
	if lc.Mode != "" {
		x.Rule = &struct {
			DefaultRetention struct {
				Mode  string `xml:"Mode"`
				Days  int    `xml:"Days,omitempty"`
				Years int    `xml:"Years,omitempty"`
			} `xml:"DefaultRetention"`
		}{}
		x.Rule.DefaultRetention.Mode, x.Rule.DefaultRetention.Days, x.Rule.DefaultRetention.Years = lc.Mode, lc.Days, lc.Years
	}
	raw, _ := xml.Marshal(x)
	sum := md5.Sum(raw)
	h := http.Header{"Content-Md5": {base64.StdEncoding.EncodeToString(sum[:])}, "Content-Type": {"application/xml"}}
	return c.doXML(ctx, http.MethodPut, bucket, "", url.Values{"object-lock": {""}}, h, raw, nil)
}

// Retention of an object version.
type Retention struct {
	Mode  string    `xml:"Mode,omitempty"`
	Until time.Time `xml:"-"`
}

func versionQuery(sub, versionID string) url.Values {
	q := url.Values{sub: {""}}
	if versionID != "" {
		q.Set("versionId", versionID)
	}
	return q
}

// GetRetention returns the retention of a version (nil when none).
func (c *Client) GetRetention(ctx context.Context, bucket, key, versionID string) (*Retention, error) {
	var x struct {
		Mode            string `xml:"Mode"`
		RetainUntilDate string `xml:"RetainUntilDate"`
	}
	err := c.doXML(ctx, http.MethodGet, bucket, key, versionQuery("retention", versionID), nil, nil, &x)
	if IsCode(err, "NoSuchObjectLockConfiguration") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t, err := time.Parse(time.RFC3339, x.RetainUntilDate)
	if err != nil {
		return nil, err
	}
	return &Retention{Mode: x.Mode, Until: t}, nil
}

// PutRetention sets (or, with nil, removes) the retention of a version.
func (c *Client) PutRetention(ctx context.Context, bucket, key, versionID string, r *Retention, bypass bool) error {
	body := `<Retention xmlns="http://s3.amazonaws.com/doc/2006-03-01/"></Retention>`
	if r != nil {
		body = `<Retention xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Mode>` + r.Mode + `</Mode><RetainUntilDate>` +
			r.Until.UTC().Format(time.RFC3339) + `</RetainUntilDate></Retention>`
	}
	sum := md5.Sum([]byte(body))
	h := http.Header{"Content-Md5": {base64.StdEncoding.EncodeToString(sum[:])}, "Content-Type": {"application/xml"}}
	if bypass {
		h.Set("X-Amz-Bypass-Governance-Retention", "true")
	}
	return c.doXML(ctx, http.MethodPut, bucket, key, versionQuery("retention", versionID), h, []byte(body), nil)
}

// GetLegalHold reports whether a legal hold is set on a version.
func (c *Client) GetLegalHold(ctx context.Context, bucket, key, versionID string) (bool, error) {
	var x struct {
		Status string `xml:"Status"`
	}
	err := c.doXML(ctx, http.MethodGet, bucket, key, versionQuery("legal-hold", versionID), nil, nil, &x)
	if IsCode(err, "NoSuchObjectLockConfiguration") {
		return false, nil
	}
	return x.Status == "ON", err
}

// PutLegalHold sets or clears the legal hold of a version.
func (c *Client) PutLegalHold(ctx context.Context, bucket, key, versionID string, on bool) error {
	status := "OFF"
	if on {
		status = "ON"
	}
	body := `<LegalHold xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Status>` + status + `</Status></LegalHold>`
	sum := md5.Sum([]byte(body))
	h := http.Header{"Content-Md5": {base64.StdEncoding.EncodeToString(sum[:])}, "Content-Type": {"application/xml"}}
	return c.doXML(ctx, http.MethodPut, bucket, key, versionQuery("legal-hold", versionID), h, []byte(body), nil)
}

// ParseLockSpec parses a default retention such as "governance:30d",
// "compliance:1y" or "compliance:90" (days).
func ParseLockSpec(v string) (LockConfig, error) {
	mode, dur, ok := strings.Cut(strings.TrimSpace(v), ":")
	lc := LockConfig{Enabled: true, Mode: strings.ToUpper(mode)}
	if lc.Mode != "GOVERNANCE" && lc.Mode != "COMPLIANCE" {
		return lc, fmt.Errorf("%q: use governance:DURATION or compliance:DURATION (e.g. governance:30d, compliance:1y)", v)
	}
	if !ok || dur == "" {
		return lc, fmt.Errorf("%q: missing the retention period (e.g. %s:30d)", v, mode)
	}
	unit := dur[len(dur)-1]
	num := dur
	if unit == 'y' || unit == 'd' {
		num = dur[:len(dur)-1]
	}
	n, err := strconv.Atoi(num)
	if err != nil || n <= 0 {
		return lc, fmt.Errorf("%q is not a positive number of days (30d) or years (1y)", dur)
	}
	if unit == 'y' {
		lc.Years = n
	} else {
		lc.Days = n
	}
	return lc, nil
}

// ---------------------------------------------------------------- encryption

// GetEncryption returns the bucket default encryption: "" (none), "AES256"
// or "aws:kms" and the KMS key.
func (c *Client) GetEncryption(ctx context.Context, bucket string) (alg, keyID string, err error) {
	body, found, err := c.BucketSubresource(ctx, bucket, "encryption")
	if err != nil || !found {
		return "", "", err
	}
	var x struct {
		Rules []struct {
			Alg string `xml:"ApplyServerSideEncryptionByDefault>SSEAlgorithm"`
			Key string `xml:"ApplyServerSideEncryptionByDefault>KMSMasterKeyID"`
		} `xml:"Rule"`
	}
	if err := xml.Unmarshal(body, &x); err != nil || len(x.Rules) == 0 {
		return "", "", err
	}
	return x.Rules[0].Alg, x.Rules[0].Key, nil
}

// PutEncryption sets the bucket default encryption ("AES256", or "aws:kms"
// with an optional key).
func (c *Client) PutEncryption(ctx context.Context, bucket, alg, keyID string) error {
	body := `<ServerSideEncryptionConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Rule><ApplyServerSideEncryptionByDefault><SSEAlgorithm>` +
		alg + `</SSEAlgorithm>`
	if keyID != "" {
		body += `<KMSMasterKeyID>` + keyID + `</KMSMasterKeyID>`
	}
	body += `</ApplyServerSideEncryptionByDefault></Rule></ServerSideEncryptionConfiguration>`
	sum := md5.Sum([]byte(body))
	h := http.Header{"Content-Md5": {base64.StdEncoding.EncodeToString(sum[:])}, "Content-Type": {"application/xml"}}
	return c.doXML(ctx, http.MethodPut, bucket, "", url.Values{"encryption": {""}}, h, []byte(body), nil)
}

// DeleteEncryption removes the bucket default encryption.
func (c *Client) DeleteEncryption(ctx context.Context, bucket string) error {
	return c.doXML(ctx, http.MethodDelete, bucket, "", url.Values{"encryption": {""}}, nil, nil, nil)
}
