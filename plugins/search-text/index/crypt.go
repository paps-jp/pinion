// SPDX-License-Identifier: MIT OR Apache-2.0

package index

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
)

// Encrypted indexes. Pinion encrypts the index of a bucket whose objects it
// encrypts by default: it derives a 32-byte key for the index from the
// bucket's KMS key and sends it with every call about the bucket. The key
// is kept in memory while the bucket is open (merges need it) and never
// written to disk.
//
// Every part of a segment (texts, document table, token directory, row
// blocks, footer) is deflated, then sealed with AES-256-GCM under a key of
// the segment: HKDF-SHA256 of the index key with the segment's random salt,
// which is in the header in place of the zero word of a plain segment. The
// nonce of a part is its offset in the file, so no two parts of a segment
// share one. The CRC of a part covers the sealed bytes. The manifest stays
// plain (segment names, days and counts) and records a check value of the
// key, so an index made with another key, or plain, is rebuilt.

// KeySize is the size of an index key.
const KeySize = 32

// ErrKeySize reports an index key of the wrong size.
var ErrKeySize = errors.New("search-text: an index key is 32 bytes")

func checkKey(key []byte) error {
	if len(key) != 0 && len(key) != KeySize {
		return ErrKeySize
	}
	return nil
}

// keyCheck is the check value the manifest records for a key ("" for a
// plain index).
func keyCheck(key []byte) string {
	if len(key) == 0 {
		return ""
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte("pinion-search-text key check v1"))
	return hex.EncodeToString(m.Sum(nil)[:16])
}

// newSalt returns the salt of a new encrypted segment; it is never zero,
// which marks a plain segment.
func newSalt() (salt [8]byte) {
	rand.Read(salt[:])
	salt[7] |= 0x80
	return salt
}

func segmentAEAD(key []byte, salt []byte) (cipher.AEAD, error) {
	k, err := hkdf.Key(sha256.New, key, salt, "pinion-search-text segment v1", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// partNonce is the nonce of the part at off.
func partNonce(off int64) []byte {
	n := make([]byte, 12)
	binary.LittleEndian.PutUint64(n, uint64(off))
	return n
}
