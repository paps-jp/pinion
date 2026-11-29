// SPDX-License-Identifier: MIT OR Apache-2.0

package minioformat

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/paps-jp/pinion/internal/minioformat/minioformattest"
)

// The observation corpus: objects with known content, written through S3 to
// a running MinIO server by scripts/minio-observe.sh. The files MinIO writes
// for them are what docs/minio-format.md is derived from (black-box
// observation; see AGENTS.md rule 1).

// Pattern returns n bytes of deterministic content: a 1009-byte
// pseudo-random block (from seed) repeated, so the data compresses well in
// testdata while every erasure-coding block still differs from its
// neighbours.
func Pattern(seed int64, n int) []byte {
	r := rand.New(rand.NewSource(seed))
	block := make([]byte, 1009)
	r.Read(block)
	out := make([]byte, n)
	for i := range out {
		out[i] = block[i%len(block)]
	}
	return out
}

// Fill returns n bytes of the value b.
func Fill(b byte, n int) []byte { return bytes.Repeat([]byte{b}, n) }

// CorpusObject is one entry of the manifest written next to the captured
// MinIO data.
type CorpusObject = minioformattest.Object

type corpusPut struct {
	bucket, key string
	content     string
	body        []byte
	contentType string
	meta        map[string]string
	tags        string
	parts       []int // multipart upload with these part sizes
	del         bool  // DELETE instead of PUT (versioned buckets: a delete marker)
	headers     bool  // set Cache-Control, Content-Disposition, ... (fixed values)
	lock        bool  // GOVERNANCE retention until corpusRetainUntil and a legal hold
	optional    bool  // the server may refuse it, or not list it (Hidden in the manifest)
}

var corpusRetainUntil = time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)

func pat(seed int64, n int) (string, []byte) {
	return fmt.Sprintf("pattern:%d:%d", seed, n), Pattern(seed, n)
}

func corpus() []corpusPut {
	var puts []corpusPut
	add := func(p corpusPut) { puts = append(puts, p) }
	c, b := "", []byte(nil)

	add(corpusPut{bucket: "obs", key: "empty", content: "empty"})
	add(corpusPut{bucket: "obs", key: "small.txt", content: "text:hello minio\n", body: []byte("hello minio\n"),
		contentType: "text/plain", meta: map[string]string{"owner": "alice", "Project": "Pinion"}, tags: "team=infra&cost=42"})
	c, b = pat(1, 100<<10)
	add(corpusPut{bucket: "obs", key: "inline-100k", content: c, body: b})
	c, b = pat(2, 200<<10)
	add(corpusPut{bucket: "obs", key: "medium-200k", content: c, body: b})
	c, b = pat(3, 3<<20+123)
	add(corpusPut{bucket: "obs", key: "large-3m", content: c, body: b, contentType: "application/octet-stream"})
	c, b = pat(4, 5<<20+1<<20+7)
	add(corpusPut{bucket: "obs", key: "multipart", content: c, body: b, parts: []int{5 << 20, 1<<20 + 7}})
	c, b = pat(5, 4096)
	add(corpusPut{bucket: "obs", key: "dir/nested/key.bin", content: c, body: b})
	add(corpusPut{bucket: "obs", key: "日本語/キー 1.txt", content: "text:japanese key\n", body: []byte("japanese key\n")})
	// Unit blocks: one 1 MiB block whose first half is 0x01 and second half
	// 0x00 (and the other way round). With two data shards the parity
	// shards then hold one column of the coding matrix each.
	add(corpusPut{bucket: "obs", key: "ec-unit-0", content: "fill:1:524288+fill:0:524288", body: append(Fill(1, 512<<10), Fill(0, 512<<10)...)})
	add(corpusPut{bucket: "obs", key: "ec-unit-1", content: "fill:0:524288+fill:1:524288", body: append(Fill(0, 512<<10), Fill(1, 512<<10)...)})
	add(corpusPut{bucket: "obs", key: "ec-ones-1m", content: "fill:1:1048576", body: Fill(1, 1<<20)})

	// Versioned bucket: three versions and a delete marker, and an object
	// whose latest version is a delete marker.
	for i, s := range []string{"v1\n", "version two\n", "the third version\n"} {
		if i == 2 {
			add(corpusPut{bucket: "obsv", key: "doc", del: true})
		}
		add(corpusPut{bucket: "obsv", key: "doc", content: "text:" + s, body: []byte(s)})
	}
	c, b = pat(6, 300<<10)
	add(corpusPut{bucket: "obsv", key: "gone", content: c, body: b})
	add(corpusPut{bucket: "obsv", key: "gone", del: true})

	// Keys whose S3 order differs from a plain directory walk ("a" < "a-b" <
	// "a.b" < "a/b" < "a0"), and a key below another key (MinIO may refuse
	// it).
	for _, k := range []string{"order/a-b", "order/a.b", "order/a0", "order/a", "order/a/b", "order/a/b/c", "order/a/!", "order/b"} {
		add(corpusPut{bucket: "obs", key: k, content: "text:" + k, body: []byte(k), optional: true})
	}
	// A prefix next to keys that sort between "p" and "p/".
	for _, k := range []string{"sort/p/2", "sort/p-q", "sort/p.r", "sort/p/1", "sort/p0", "sort/p/1x/deep"} {
		add(corpusPut{bucket: "obs", key: k, content: "text:" + k, body: []byte(k)})
	}
	add(corpusPut{bucket: "obs", key: "headers.html", content: "text:<p>hi</p>\n", body: []byte("<p>hi</p>\n"),
		contentType: "text/html", headers: true})
	// Object Lock bucket (versioned by MinIO): retention and a legal hold.
	add(corpusPut{bucket: "obslock", key: "locked.txt", content: "text:keep me\n", body: []byte("keep me\n"), lock: true})
	return puts
}

func corpusClient(endpoint, ak, sk string) *s3.Client {
	return s3.New(s3.Options{
		Region: "us-east-1", BaseEndpoint: aws.String(endpoint), UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider(ak, sk, ""),
	})
}

// TestWriteCorpus writes the corpus to the server at PINION_OBSERVE_ENDPOINT
// and the manifest to PINION_OBSERVE_OUT/manifest.json. It is run by
// scripts/minio-observe.sh and skipped otherwise.
func TestWriteCorpus(t *testing.T) {
	endpoint, out := os.Getenv("PINION_OBSERVE_ENDPOINT"), os.Getenv("PINION_OBSERVE_OUT")
	if endpoint == "" || out == "" {
		t.Skip("set PINION_OBSERVE_ENDPOINT and PINION_OBSERVE_OUT (scripts/minio-observe.sh)")
	}
	ctx := context.Background()
	c := corpusClient(endpoint, os.Getenv("PINION_OBSERVE_USER"), os.Getenv("PINION_OBSERVE_PASSWORD"))
	for _, bk := range []string{"obs", "obsv"} {
		if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(bk)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("obslock"), ObjectLockEnabledForBucket: aws.Bool(true)}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{Bucket: aws.String("obsv"),
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled}}); err != nil {
		t.Fatal(err)
	}
	// Bucket configuration, to see how it is stored.
	if _, err := c.PutBucketTagging(ctx, &s3.PutBucketTaggingInput{Bucket: aws.String("obs"), Tagging: &types.Tagging{
		TagSet: []types.Tag{{Key: aws.String("team"), Value: aws.String("infra")}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{Bucket: aws.String("obs"), Policy: aws.String(
		`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":["*"]},"Action":["s3:GetObject"],"Resource":["arn:aws:s3:::obs/dir/*"]}]}`)}); err != nil {
		t.Fatal(err)
	}
	contents := map[string]string{} // bucket/key/version -> content spec
	for _, p := range corpus() {
		switch {
		case p.del:
			out, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &p.bucket, Key: &p.key})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("delete %s/%s marker=%s", p.bucket, p.key, aws.ToString(out.VersionId))
		case p.parts != nil:
			mp, err := c.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: &p.bucket, Key: &p.key})
			if err != nil {
				t.Fatal(err)
			}
			var done []types.CompletedPart
			off := 0
			for i, n := range p.parts {
				pn := int32(i + 1)
				up, err := c.UploadPart(ctx, &s3.UploadPartInput{Bucket: &p.bucket, Key: &p.key, UploadId: mp.UploadId,
					PartNumber: &pn, Body: bytes.NewReader(p.body[off : off+n])})
				if err != nil {
					t.Fatal(err)
				}
				done = append(done, types.CompletedPart{PartNumber: &pn, ETag: up.ETag})
				off += n
			}
			res, err := c.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: &p.bucket, Key: &p.key,
				UploadId: mp.UploadId, MultipartUpload: &types.CompletedMultipartUpload{Parts: done}})
			if err != nil {
				t.Fatal(err)
			}
			contents[p.bucket+"/"+p.key+"/"+aws.ToString(res.VersionId)] = p.content
		default:
			in := &s3.PutObjectInput{Bucket: &p.bucket, Key: &p.key, Body: bytes.NewReader(p.body), Metadata: p.meta}
			if p.contentType != "" {
				in.ContentType = &p.contentType
			}
			if p.tags != "" {
				in.Tagging = &p.tags
			}
			if p.headers {
				in.CacheControl = aws.String("max-age=60")
				in.ContentDisposition = aws.String(`attachment; filename="a.html"`)
				in.ContentEncoding = aws.String("identity")
				in.ContentLanguage = aws.String("ja")
				in.Expires = aws.Time(time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC))
			}
			if p.lock {
				in.ObjectLockMode = types.ObjectLockModeGovernance
				in.ObjectLockRetainUntilDate = aws.Time(corpusRetainUntil)
				in.ObjectLockLegalHoldStatus = types.ObjectLockLegalHoldStatusOn
			}
			res, err := c.PutObject(ctx, in)
			if err != nil && p.optional {
				t.Logf("refused %s/%s: %v", p.bucket, p.key, err)
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			contents[p.bucket+"/"+p.key+"/"+aws.ToString(res.VersionId)] = p.content
		}
	}

	// Read everything back: the manifest records what S3 reports, which is
	// what an importer must reproduce from the files alone.
	var objs []CorpusObject
	for _, bk := range []string{"obs", "obslock", "obsv"} {
		lv, err := c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: aws.String(bk)})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range lv.DeleteMarkers {
			objs = append(objs, CorpusObject{Bucket: bk, Key: aws.ToString(m.Key), VersionID: aws.ToString(m.VersionId),
				DeleteMarker: true, IsLatest: aws.ToBool(m.IsLatest), LastModified: m.LastModified.UTC().Format("2006-01-02T15:04:05.000000000Z")})
		}
		for _, v := range lv.Versions {
			key, vid := aws.ToString(v.Key), aws.ToString(v.VersionId)
			in := &s3.GetObjectInput{Bucket: aws.String(bk), Key: &key}
			if vid != "" && vid != "null" {
				in.VersionId = &vid
			}
			g, err := c.GetObject(ctx, in)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(g.Body)
			g.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			md := md5.Sum(body)
			sh := sha256.Sum256(body)
			o := CorpusObject{Bucket: bk, Key: key, VersionID: vid, IsLatest: aws.ToBool(v.IsLatest), Size: int64(len(body)),
				ETag: aws.ToString(g.ETag), MD5: hex.EncodeToString(md[:]), SHA256: hex.EncodeToString(sh[:]),
				ContentType: aws.ToString(g.ContentType), Metadata: g.Metadata,
				LastModified: v.LastModified.UTC().Format("2006-01-02T15:04:05.000000000Z"),
				Content:      contents[bk+"/"+key+"/"+vid]}
			if o.Content == "" {
				o.Content = contents[bk+"/"+key+"/"]
			}
			o.CacheControl, o.ContentDisposition = aws.ToString(g.CacheControl), aws.ToString(g.ContentDisposition)
			o.ContentEncoding, o.ContentLanguage = aws.ToString(g.ContentEncoding), aws.ToString(g.ContentLanguage)
			o.Expires = aws.ToString(g.ExpiresString)
			o.LockMode, o.LegalHold = string(g.ObjectLockMode), string(g.ObjectLockLegalHoldStatus)
			if g.ObjectLockRetainUntilDate != nil {
				o.RetainUntil = g.ObjectLockRetainUntilDate.UTC().Format(time.RFC3339)
			}
			tg, err := c.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: aws.String(bk), Key: &key, VersionId: in.VersionId})
			if err == nil && len(tg.TagSet) > 0 {
				o.Tags = map[string]string{}
				for _, x := range tg.TagSet {
					o.Tags[aws.ToString(x.Key)] = aws.ToString(x.Value)
				}
			}
			objs = append(objs, o)
		}
	}
	// Keys the listing did not show but GET serves (MinIO does not list keys
	// below another key).
	listed := map[string]bool{}
	for _, o := range objs {
		listed[o.Bucket+"/"+o.Key] = true
	}
	for _, p := range corpus() {
		if !p.optional || listed[p.bucket+"/"+p.key] {
			continue
		}
		g, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: &p.bucket, Key: &p.key})
		if err != nil {
			continue
		}
		body, _ := io.ReadAll(g.Body)
		g.Body.Close()
		md := md5.Sum(body)
		sh := sha256.Sum256(body)
		objs = append(objs, CorpusObject{Bucket: p.bucket, Key: p.key, VersionID: aws.ToString(g.VersionId), IsLatest: true,
			Size: int64(len(body)), ETag: aws.ToString(g.ETag), MD5: hex.EncodeToString(md[:]), SHA256: hex.EncodeToString(sh[:]),
			ContentType: aws.ToString(g.ContentType), LastModified: g.LastModified.UTC().Format("2006-01-02T15:04:05.000000000Z"),
			Content: p.content, Hidden: true})
		listed[p.bucket+"/"+p.key] = true
	}
	sort.Slice(objs, func(i, j int) bool {
		if objs[i].Bucket+objs[i].Key != objs[j].Bucket+objs[j].Key {
			return objs[i].Bucket+objs[i].Key < objs[j].Bucket+objs[j].Key
		}
		return objs[i].LastModified < objs[j].LastModified
	})
	raw, _ := json.MarshalIndent(objs, "", "  ")
	if err := os.WriteFile(filepath.Join(out, "manifest.json"), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %d entries", len(objs))
}
