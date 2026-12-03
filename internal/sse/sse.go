// SPDX-License-Identifier: MIT OR Apache-2.0

// Package sse implements the encrypted object format used for server-side
// encryption (SSE-S3, SSE-KMS and SSE-C).
//
// Every object (version) has its own random 256-bit data key. The plaintext
// of each part is cut into packages of 64 KiB that are sealed with
// AES-256-GCM:
//
//	nonce = base (12 bytes, random per object) XOR (part number << 32 | package number)
//	AAD   = 1 byte: 1 for the final package of the part, 0 otherwise
//
// so packages cannot be reordered, moved between parts or truncated
// unnoticed. A part always has at least one (possibly empty) package. A
// stored package is its plaintext length plus a 16-byte tag, which makes
// the position of every plaintext byte computable: ranges are decrypted by
// reading only the packages they touch.
//
// The data key itself is stored sealed: by the KMS (SSE-S3, SSE-KMS) or by
// a key derived from the customer's key (SSE-C).
package sse

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
)

// PackageSize is the plaintext size of a package.
const PackageSize = 64 << 10

// Overhead is the size of the GCM tag added to each package.
const Overhead = 16

// ErrTampered reports ciphertext that fails authentication.
var ErrTampered = errors.New("sse: encrypted data failed authentication (wrong key or corrupted data)")

// Packages returns the number of packages of n plaintext bytes.
func Packages(n int64) int64 {
	if n <= 0 {
		return 1
	}
	return (n + PackageSize - 1) / PackageSize
}

// StoredSize returns the encrypted size of n plaintext bytes.
func StoredSize(n int64) int64 { return n + Overhead*Packages(n) }

// NewDataKey returns a random data key and nonce base.
func NewDataKey() (key [32]byte, base [12]byte) {
	rand.Read(key[:])
	rand.Read(base[:])
	return
}

func nonce(base [12]byte, part int, pkg int64) []byte {
	n := base
	v := binary.BigEndian.Uint64(n[4:]) ^ (uint64(part)<<32 | uint64(pkg))
	binary.BigEndian.PutUint64(n[4:], v)
	return n[:]
}

func gcm(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

var (
	aadFinal = []byte{1}
	aadMore  = []byte{0}
)

// EncryptReader encrypts a part.
type EncryptReader struct {
	src   io.Reader
	aead  cipher.AEAD
	base  [12]byte
	part  int
	pkg   int64
	buf   []byte // next plaintext package (read ahead to detect the end)
	out   []byte
	done  bool
	err   error
	plain int64
	md5   hash.Hash
}

// NewEncryptReader returns a reader of the encrypted form of src.
func NewEncryptReader(src io.Reader, key [32]byte, base [12]byte, part int) (*EncryptReader, error) {
	a, err := gcm(key[:])
	if err != nil {
		return nil, err
	}
	return &EncryptReader{src: src, aead: a, base: base, part: part, md5: md5.New()}, nil
}

// PlainSize returns the plaintext bytes read so far (all of them at EOF).
func (e *EncryptReader) PlainSize() int64 { return e.plain }

// PlainMD5 returns the MD5 of the plaintext read so far.
func (e *EncryptReader) PlainMD5() []byte { return e.md5.Sum(nil) }

func (e *EncryptReader) fill() {
	if e.buf == nil {
		e.buf = make([]byte, 0, PackageSize)
		n, err := io.ReadFull(e.src, e.buf[:PackageSize])
		e.buf = e.buf[:n]
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			e.err = err
			return
		}
	}
	// Look ahead one package to know whether the current one is final.
	next := make([]byte, PackageSize)
	n, err := io.ReadFull(e.src, next)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		e.err = err
		return
	}
	final := n == 0
	e.plain += int64(len(e.buf))
	e.md5.Write(e.buf)
	aad := aadMore
	if final {
		aad = aadFinal
	}
	e.out = e.aead.Seal(e.out[:0], nonce(e.base, e.part, e.pkg), e.buf, aad)
	e.pkg++
	if final {
		e.done = true
		e.buf = nil
		return
	}
	e.buf = next[:n]
}

func (e *EncryptReader) Read(p []byte) (int, error) {
	for len(e.out) == 0 {
		if e.err != nil {
			return 0, e.err
		}
		if e.done {
			return 0, io.EOF
		}
		e.fill()
	}
	n := copy(p, e.out)
	e.out = e.out[n:]
	return n, nil
}

// Range maps a plaintext range of a part of plainSize bytes to the stored
// range that holds it and the number of plaintext bytes to skip in the
// first package.
func Range(plainSize, off, length int64) (storedOff, storedLen, skip, firstPkg int64) {
	if length <= 0 {
		return 0, 0, 0, 0
	}
	p0 := off / PackageSize
	p1 := (off + length - 1) / PackageSize
	storedOff = p0 * (PackageSize + Overhead)
	last := Packages(plainSize) - 1
	end := (p1 + 1) * (PackageSize + Overhead)
	if p1 == last {
		end = StoredSize(plainSize)
	}
	return storedOff, end - storedOff, off - p0*PackageSize, p0
}

// DecryptReader decrypts stored packages of a part.
type DecryptReader struct {
	src       io.Reader
	aead      cipher.AEAD
	base      [12]byte
	part      int
	pkg       int64
	lastPkg   int64
	skip      int64
	remaining int64
	buf       []byte
	out       []byte
	err       error
}

// NewDecryptReader decrypts length plaintext bytes starting skip bytes into
// package firstPkg, reading packages from src (positioned at firstPkg).
// plainSize is the plaintext size of the whole part.
func NewDecryptReader(src io.Reader, key [32]byte, base [12]byte, part int, plainSize, firstPkg, skip, length int64) (*DecryptReader, error) {
	a, err := gcm(key[:])
	if err != nil {
		return nil, err
	}
	return &DecryptReader{src: src, aead: a, base: base, part: part, pkg: firstPkg, lastPkg: Packages(plainSize) - 1,
		skip: skip, remaining: length, buf: make([]byte, PackageSize+Overhead)}, nil
}

func (d *DecryptReader) Read(p []byte) (int, error) {
	for len(d.out) == 0 {
		if d.err != nil {
			return 0, d.err
		}
		if d.remaining <= 0 {
			return 0, io.EOF
		}
		size := PackageSize + Overhead
		final := d.pkg == d.lastPkg
		n, err := io.ReadFull(d.src, d.buf[:size])
		if err == io.ErrUnexpectedEOF && final {
			err = nil
		}
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			d.err = err
			continue
		}
		aad := aadMore
		if final {
			aad = aadFinal
		}
		pt, err := d.aead.Open(d.buf[:0], nonce(d.base, d.part, d.pkg), d.buf[:n], aad)
		if err != nil {
			d.err = ErrTampered
			continue
		}
		d.pkg++
		pt = pt[d.skip:]
		d.skip = 0
		if int64(len(pt)) > d.remaining {
			pt = pt[:d.remaining]
		}
		d.remaining -= int64(len(pt))
		d.out = pt
	}
	n := copy(p, d.out)
	d.out = d.out[n:]
	return n, nil
}

// ---------------------------------------------------------------- key sealing

// ObjectAAD is the associated data an object's data key is sealed with:
// its bucket, key and SSE-KMS encryption context.
func ObjectAAD(bucket, key, context string) string { return bucket + "/" + key + "\x00" + context }

// Seal encrypts a data key and nonce base with a key-encryption key bound to
// the associated data (e.g. "bucket/key").
func Seal(kek []byte, key [32]byte, base [12]byte, aad string) ([]byte, error) {
	a, err := gcm(kek)
	if err != nil {
		return nil, err
	}
	n := make([]byte, a.NonceSize())
	rand.Read(n)
	pt := append(key[:], base[:]...)
	return append([]byte{1}, a.Seal(n, n, pt, []byte(aad))...), nil
}

// Unseal decrypts a sealed data key.
func Unseal(kek []byte, sealed []byte, aad string) (key [32]byte, base [12]byte, err error) {
	a, err := gcm(kek)
	if err != nil {
		return key, base, err
	}
	if len(sealed) < 1+a.NonceSize()+a.Overhead() || sealed[0] != 1 {
		return key, base, fmt.Errorf("sse: unrecognized sealed key")
	}
	ns := a.NonceSize()
	pt, err := a.Open(nil, sealed[1:1+ns], sealed[1+ns:], []byte(aad))
	if err != nil || len(pt) != 44 {
		return key, base, ErrTampered
	}
	copy(key[:], pt[:32])
	copy(base[:], pt[32:])
	return key, base, nil
}

// CustomerKEK derives the key-encryption key of an SSE-C customer key.
func CustomerKEK(customerKey []byte) ([]byte, error) {
	return hkdf.Key(sha256.New, customerKey, nil, "pinion-ssec-v1", 32)
}
