// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"io"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	minio "github.com/minio/minio-go/v7"
	miniocreds "github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/paps-jp/pinion/internal/checksum"
)

// minio-go with TrailingHeaders (the setting of `mc`) sends the checksum of
// the whole object and its type as headers of CompleteMultipartUpload.
// Pinion took that header for a checksum of the XML body and answered
// BadDigest, so every multipart upload of such a client failed at the very
// end (`mc pipe` of a stream larger than one part).
func TestMinioGoCompleteWithObjectChecksum(t *testing.T) {
	ts := startServer(t)
	mc, err := minio.New(strings.TrimPrefix(ts.URL, "http://"), &minio.Options{
		Creds: miniocreds.NewStaticV4(testAK, testSK, ""), Secure: false, Region: "us-east-1", TrailingHeaders: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := mc.MakeBucket(ctx, "mc-sum", minio.MakeBucketOptions{}); err != nil {
		t.Fatal(err)
	}
	data := randBytes(11 << 20)
	for _, tc := range []struct {
		name  string
		sized bool
		opts  minio.PutObjectOptions
	}{
		{"stream", false, minio.PutObjectOptions{}},
		{"stream-composite", false, minio.PutObjectOptions{Checksum: minio.ChecksumCRC32C}},
		{"stream-full-object", false, minio.PutObjectOptions{Checksum: minio.ChecksumFullObjectCRC32C}},
		{"stream-crc64nvme", false, minio.PutObjectOptions{Checksum: minio.ChecksumCRC64NVME}},
		{"sized", true, minio.PutObjectOptions{}},
		{"sized-full-object", true, minio.PutObjectOptions{Checksum: minio.ChecksumFullObjectCRC32C}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			size := int64(-1) // unknown length: what `mc pipe` sends
			if tc.sized {
				size = int64(len(data))
			}
			tc.opts.PartSize = 5 << 20
			info, err := mc.PutObject(ctx, "mc-sum", tc.name, bytes.NewReader(data), size, tc.opts)
			if err != nil {
				t.Fatalf("PutObject: %v", err)
			}
			if !strings.HasSuffix(info.ETag, "-3") {
				t.Fatalf("ETag %q is not that of 3 parts", info.ETag)
			}
			obj, err := mc.GetObject(ctx, "mc-sum", tc.name, minio.GetObjectOptions{})
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(obj)
			obj.Close()
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("GetObject: %v (got %d bytes)", err, len(got))
			}
		})
	}
}

func crc32cB64(b []byte) string {
	var raw [4]byte
	binary.BigEndian.PutUint32(raw[:], crc32.Checksum(b, crc32.MakeTable(crc32.Castagnoli)))
	return base64.StdEncoding.EncodeToString(raw[:])
}

// The object checksum sent with CompleteMultipartUpload is compared with the
// one computed from the stored parts; a wrong one commits nothing.
func TestCompleteMultipartUploadObjectChecksum(t *testing.T) {
	ts := startServer(t)
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	const bucket = "mpu-sum"
	if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(bucket)}); err != nil {
		t.Fatal(err)
	}
	parts := [][]byte{randBytes(5 << 20), randBytes(1234)}
	all := append(append([]byte{}, parts[0]...), parts[1]...)
	var rawSums []byte
	for _, p := range parts {
		raw, _ := base64.StdEncoding.DecodeString(crc32cB64(p))
		rawSums = append(rawSums, raw...)
	}
	composite, full := crc32cB64(rawSums), crc32cB64(all)

	start := func(t *testing.T, key string, typ types.ChecksumType) (*string, []types.CompletedPart) {
		t.Helper()
		up, err := c.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String(bucket), Key: aws.String(key),
			ChecksumAlgorithm: types.ChecksumAlgorithmCrc32c, ChecksumType: typ})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		var done []types.CompletedPart
		for i, p := range parts {
			res, err := c.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String(bucket), Key: aws.String(key), UploadId: up.UploadId,
				PartNumber: aws.Int32(int32(i + 1)), Body: bytes.NewReader(p), ChecksumAlgorithm: types.ChecksumAlgorithmCrc32c})
			if err != nil {
				t.Fatalf("UploadPart %d: %v", i+1, err)
			}
			done = append(done, types.CompletedPart{PartNumber: aws.Int32(int32(i + 1)), ETag: res.ETag, ChecksumCRC32C: res.ChecksumCRC32C})
		}
		return up.UploadId, done
	}
	complete := func(key string, id *string, done []types.CompletedPart, mod func(*s3.CompleteMultipartUploadInput)) (*s3.CompleteMultipartUploadOutput, error) {
		in := &s3.CompleteMultipartUploadInput{Bucket: aws.String(bucket), Key: aws.String(key), UploadId: id,
			MultipartUpload: &types.CompletedMultipartUpload{Parts: done}}
		mod(in)
		return c.CompleteMultipartUpload(ctx, in)
	}
	absent := func(t *testing.T, key string) {
		t.Helper()
		if _, err := c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)}); err == nil {
			t.Fatalf("%s exists after a refused CompleteMultipartUpload", key)
		}
	}
	same := func(t *testing.T, key string) {
		t.Helper()
		g, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		got, _ := io.ReadAll(g.Body)
		g.Body.Close()
		if !bytes.Equal(got, all) {
			t.Fatalf("content of %s differs (%d bytes)", key, len(got))
		}
	}

	t.Run("composite", func(t *testing.T) {
		id, done := start(t, "composite", "")
		_, err := complete("composite", id, done, func(in *s3.CompleteMultipartUploadInput) { in.ChecksumCRC32C = aws.String("AAAAAA==") })
		if apiCode(err) != "BadDigest" {
			t.Fatalf("wrong checksum: %v", err)
		}
		_, err = complete("composite", id, done, func(in *s3.CompleteMultipartUploadInput) { in.ChecksumCRC32C = aws.String(full) })
		if apiCode(err) != "BadDigest" {
			t.Fatalf("full-object checksum on a composite upload: %v", err)
		}
		_, err = complete("composite", id, done, func(in *s3.CompleteMultipartUploadInput) { in.ChecksumCRC32C = aws.String(composite + "-3") })
		if apiCode(err) != "BadDigest" {
			t.Fatalf("wrong part count: %v", err)
		}
		_, err = complete("composite", id, done, func(in *s3.CompleteMultipartUploadInput) {
			in.ChecksumCRC32C, in.ChecksumType = aws.String(composite), types.ChecksumTypeFullObject
		})
		if apiCode(err) != "BadDigest" {
			t.Fatalf("wrong checksum type: %v", err)
		}
		_, err = complete("composite", id, done, func(in *s3.CompleteMultipartUploadInput) { in.ChecksumCRC32 = aws.String("AAAAAA==") })
		if apiCode(err) != "InvalidRequest" {
			t.Fatalf("other algorithm: %v", err)
		}
		absent(t, "composite")
		// The upload survived the refusals.
		out, err := complete("composite", id, done, func(in *s3.CompleteMultipartUploadInput) {
			in.ChecksumCRC32C, in.ChecksumType = aws.String(composite+"-2"), types.ChecksumTypeComposite
		})
		if err != nil {
			t.Fatalf("Complete: %v", err)
		}
		if aws.ToString(out.ChecksumCRC32C) != composite+"-2" || out.ChecksumType != types.ChecksumTypeComposite {
			t.Fatalf("checksum %q type %q", aws.ToString(out.ChecksumCRC32C), out.ChecksumType)
		}
		same(t, "composite")
	})
	t.Run("composite without the part count", func(t *testing.T) {
		id, done := start(t, "bare", "")
		if _, err := complete("bare", id, done, func(in *s3.CompleteMultipartUploadInput) { in.ChecksumCRC32C = aws.String(composite) }); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		same(t, "bare")
	})
	t.Run("full object", func(t *testing.T) {
		id, done := start(t, "full", types.ChecksumTypeFullObject)
		_, err := complete("full", id, done, func(in *s3.CompleteMultipartUploadInput) { in.ChecksumCRC32C = aws.String(composite) })
		if apiCode(err) != "BadDigest" {
			t.Fatalf("composite checksum on a full-object upload: %v", err)
		}
		absent(t, "full")
		out, err := complete("full", id, done, func(in *s3.CompleteMultipartUploadInput) {
			in.ChecksumCRC32C, in.ChecksumType = aws.String(full), types.ChecksumTypeFullObject
		})
		if err != nil {
			t.Fatalf("Complete: %v", err)
		}
		if aws.ToString(out.ChecksumCRC32C) != full {
			t.Fatalf("checksum %q, want %q", aws.ToString(out.ChecksumCRC32C), full)
		}
		same(t, "full")
	})
	t.Run("no header", func(t *testing.T) {
		id, done := start(t, "plain", "")
		if _, err := complete("plain", id, done, func(*s3.CompleteMultipartUploadInput) {}); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		same(t, "plain")
	})
}

// The data of an encrypted upload is ciphertext at rest: the full-object
// checksum comes from the checksums of the parts. A wrong one is refused as
// for an upload without encryption, and the object has a checksum.
func TestCompleteEncryptedMultipartFullObjectChecksum(t *testing.T) {
	ts, _ := startKMSServer(t, true)
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	b := aws.String("encrypted-sums")
	if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: b}); err != nil {
		t.Fatal(err)
	}
	parts := [][]byte{bytes.Repeat([]byte("first part "), 5<<20/11+1), bytes.Repeat([]byte("second "), 5<<20/7+1), []byte("tail")}
	all := bytes.Join(parts, nil)
	key := bytes.Repeat([]byte("k"), 32)
	keyMD5 := md5.Sum(key)
	ck, ckMD5 := aws.String(base64.StdEncoding.EncodeToString(key)), aws.String(base64.StdEncoding.EncodeToString(keyMD5[:]))

	for _, enc := range []string{"SSE-S3", "SSE-KMS", "SSE-C"} {
		for _, algo := range []types.ChecksumAlgorithm{types.ChecksumAlgorithmCrc32, types.ChecksumAlgorithmCrc32c, types.ChecksumAlgorithmCrc64nvme} {
			t.Run(enc+" "+string(algo), func(t *testing.T) {
				k := aws.String(enc + "/" + string(algo))
				create := &s3.CreateMultipartUploadInput{Bucket: b, Key: k, ChecksumAlgorithm: algo, ChecksumType: types.ChecksumTypeFullObject}
				var ca, cv, cm *string // SSE-C headers
				switch enc {
				case "SSE-S3":
					create.ServerSideEncryption = types.ServerSideEncryptionAes256
				case "SSE-KMS":
					create.ServerSideEncryption = types.ServerSideEncryptionAwsKms
				case "SSE-C":
					ca, cv, cm = aws.String("AES256"), ck, ckMD5
				}
				create.SSECustomerAlgorithm, create.SSECustomerKey, create.SSECustomerKeyMD5 = ca, cv, cm
				up, err := c.CreateMultipartUpload(ctx, create)
				if err != nil {
					t.Fatal(err)
				}
				var done []types.CompletedPart
				for i, p := range parts {
					res, err := c.UploadPart(ctx, &s3.UploadPartInput{Bucket: b, Key: k, UploadId: up.UploadId, PartNumber: aws.Int32(int32(i + 1)),
						Body: bytes.NewReader(p), ChecksumAlgorithm: algo, SSECustomerAlgorithm: ca, SSECustomerKey: cv, SSECustomerKeyMD5: cm})
					if err != nil {
						t.Fatal(err)
					}
					done = append(done, types.CompletedPart{PartNumber: aws.Int32(int32(i + 1)), ETag: res.ETag})
				}
				complete := func(parts []types.CompletedPart, sum string) (*s3.CompleteMultipartUploadOutput, error) {
					in := &s3.CompleteMultipartUploadInput{Bucket: b, Key: k, UploadId: up.UploadId, ChecksumType: types.ChecksumTypeFullObject,
						MultipartUpload: &types.CompletedMultipartUpload{Parts: parts}, SSECustomerAlgorithm: ca, SSECustomerKey: cv, SSECustomerKeyMD5: cm}
					switch algo {
					case types.ChecksumAlgorithmCrc32:
						in.ChecksumCRC32 = aws.String(sum)
					case types.ChecksumAlgorithmCrc32c:
						in.ChecksumCRC32C = aws.String(sum)
					default:
						in.ChecksumCRC64NVME = aws.String(sum)
					}
					return c.CompleteMultipartUpload(ctx, in)
				}
				full, _ := checksum.Compute(string(algo), bytes.NewReader(all))
				wrong, _ := checksum.Compute(string(algo), strings.NewReader("something else"))
				if _, err := complete(done, wrong); apiCode(err) != "BadDigest" {
					t.Fatalf("wrong checksum: %v", err)
				}
				// A part left out: every listed part is fine, the object is not.
				if _, err := complete(append(append([]types.CompletedPart{}, done[0]), done[2]), full); apiCode(err) != "BadDigest" {
					t.Fatalf("part left out: %v", err)
				}
				head := &s3.HeadObjectInput{Bucket: b, Key: k, ChecksumMode: types.ChecksumModeEnabled,
					SSECustomerAlgorithm: ca, SSECustomerKey: cv, SSECustomerKeyMD5: cm}
				if _, err := c.HeadObject(ctx, head); err == nil {
					t.Fatal("the object exists after a refused CompleteMultipartUpload")
				}
				out, err := complete(done, full)
				if err != nil {
					t.Fatalf("right checksum: %v", err)
				}
				if got := aws.ToString(out.ChecksumCRC32) + aws.ToString(out.ChecksumCRC32C) + aws.ToString(out.ChecksumCRC64NVME); got != full || out.ChecksumType != types.ChecksumTypeFullObject {
					t.Fatalf("answer: checksum %q type %q, want %q", got, out.ChecksumType, full)
				}
				h, err := c.HeadObject(ctx, head)
				if err != nil {
					t.Fatal(err)
				}
				if got := aws.ToString(h.ChecksumCRC32) + aws.ToString(h.ChecksumCRC32C) + aws.ToString(h.ChecksumCRC64NVME); got != full {
					t.Fatalf("HEAD: checksum %q, want %q", got, full)
				}
				if got := getBody(t)(c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: k, SSECustomerAlgorithm: ca, SSECustomerKey: cv, SSECustomerKeyMD5: cm})); !bytes.Equal(got, all) {
					t.Fatal("content differs")
				}
			})
		}
	}
}
