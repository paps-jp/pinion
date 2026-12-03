// SPDX-License-Identifier: MIT OR Apache-2.0

// Package checksum implements the S3 "flexible checksum" algorithms.
package checksum

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"hash"
	"hash/crc32"
	"hash/crc64"
	"io"
	"strconv"
	"strings"
)

// Algorithm names as used by S3 (x-amz-checksum-algorithm values).
const (
	CRC32     = "CRC32"
	CRC32C    = "CRC32C"
	CRC64NVME = "CRC64NVME"
	SHA1      = "SHA1"
	SHA256    = "SHA256"
)

// Checksum types.
const (
	TypeFullObject = "FULL_OBJECT"
	TypeComposite  = "COMPOSITE"
)

// Algorithms lists the supported algorithms in a stable order.
var Algorithms = []string{CRC32, CRC32C, CRC64NVME, SHA1, SHA256}

// CRC-64/NVME: reflected polynomial 0x9a6c9329ac4bc9b5, init and xorout
// all ones, which is exactly what hash/crc64 computes for a reversed poly.
var (
	crc64NVMETable = crc64.MakeTable(0x9a6c9329ac4bc9b5)
	crc32cTable    = crc32.MakeTable(crc32.Castagnoli)
)

// Valid reports whether algo is a supported algorithm name (case-insensitive).
func Valid(algo string) bool {
	switch strings.ToUpper(algo) {
	case CRC32, CRC32C, CRC64NVME, SHA1, SHA256:
		return true
	}
	return false
}

// New returns a new hash for algo, or nil if unsupported.
func New(algo string) hash.Hash {
	switch strings.ToUpper(algo) {
	case CRC32:
		return crc32.NewIEEE()
	case CRC32C:
		return crc32.New(crc32cTable)
	case CRC64NVME:
		return crc64.New(crc64NVMETable)
	case SHA1:
		return sha1.New()
	case SHA256:
		return sha256.New()
	}
	return nil
}

// HeaderName returns the HTTP header for algo, e.g. "x-amz-checksum-crc32".
func HeaderName(algo string) string { return "x-amz-checksum-" + strings.ToLower(algo) }

// FromHeaderName returns the algorithm for a header such as
// "X-Amz-Checksum-Crc32c", or "" if it is not a checksum header.
func FromHeaderName(h string) string {
	h = strings.ToLower(h)
	if !strings.HasPrefix(h, "x-amz-checksum-") {
		return ""
	}
	a := strings.ToUpper(strings.TrimPrefix(h, "x-amz-checksum-"))
	if Valid(a) {
		return a
	}
	return ""
}

// DefaultType returns the default checksum type for multipart uploads.
func DefaultType(algo string) string {
	if strings.ToUpper(algo) == CRC64NVME {
		return TypeFullObject
	}
	return TypeComposite
}

// SupportsFullObject reports whether algo can be combined into a full-object
// checksum for multipart uploads.
func SupportsFullObject(algo string) bool {
	switch strings.ToUpper(algo) {
	case CRC32, CRC32C, CRC64NVME:
		return true
	}
	return false
}

// Encode returns the base64 encoding of h's sum.
func Encode(h hash.Hash) string { return base64.StdEncoding.EncodeToString(h.Sum(nil)) }

// Compute returns the base64 checksum of r.
func Compute(algo string, r io.Reader) (string, error) {
	h := New(algo)
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return Encode(h), nil
}

// Composite computes a composite multipart checksum: the checksum of the
// concatenated raw part checksums, suffixed with "-N".
func Composite(algo string, partChecksums []string) (string, bool) {
	h := New(algo)
	for _, p := range partChecksums {
		raw, err := base64.StdEncoding.DecodeString(p)
		if err != nil || p == "" {
			return "", false
		}
		h.Write(raw)
	}
	return Encode(h) + "-" + strconv.Itoa(len(partChecksums)), true
}

// SameObject reports whether the object checksum a client declared equals
// the computed one. A composite checksum is computed with its "-N" suffix;
// clients declare it with or without the suffix.
func SameObject(declared, computed string) bool {
	if declared == computed {
		return true
	}
	if i := strings.LastIndexByte(computed, '-'); i >= 0 && !strings.Contains(declared, "-") {
		return declared == computed[:i]
	}
	return false
}
