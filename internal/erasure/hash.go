// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash/crc32"
)

// Hash is the per-block hash of shard files, which detects bitrot.
type Hash uint8

const (
	// HashSHA256 stores 32 bytes per block (shard files written before
	// CRC-32C became the default).
	HashSHA256 Hash = iota
	// HashCRC32C stores the CRC-32C (Castagnoli) of the block in 4 bytes,
	// little endian. CPUs compute it about ten times faster than SHA-256.
	HashCRC32C
)

// MaxHashSize is the size of the largest per-block hash.
const MaxHashSize = sha256.Size

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// Size returns the bytes the hash takes in front of every shard block.
func (h Hash) Size() int {
	if h == HashCRC32C {
		return 4
	}
	return sha256.Size
}

// Name returns the name stored in object metadata ("" for SHA-256, the
// format that predates the name).
func (h Hash) Name() string {
	if h == HashCRC32C {
		return "crc32c"
	}
	return ""
}

// ParseHash parses a name stored in object metadata.
func ParseHash(name string) (Hash, error) {
	switch name {
	case "", "sha256":
		return HashSHA256, nil
	case "crc32c":
		return HashCRC32C, nil
	}
	return 0, fmt.Errorf("erasure: unknown block hash %q", name)
}

// put writes the hash of p into dst[:h.Size()].
func (h Hash) put(dst, p []byte) {
	if h == HashCRC32C {
		binary.LittleEndian.PutUint32(dst, crc32.Checksum(p, castagnoli))
		return
	}
	sum := sha256.Sum256(p)
	copy(dst, sum[:])
}

// ok reports whether hdr (h.Size() bytes) is the hash of p.
func (h Hash) ok(hdr, p []byte) bool {
	if h == HashCRC32C {
		return binary.LittleEndian.Uint32(hdr) == crc32.Checksum(p, castagnoli)
	}
	sum := sha256.Sum256(p)
	return string(sum[:]) == string(hdr[:sha256.Size])
}
