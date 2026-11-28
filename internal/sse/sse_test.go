// SPDX-License-Identifier: MIT OR Apache-2.0

package sse

import (
	"bytes"
	"errors"
	"io"
	"math/rand"
	"testing"
)

func encrypt(t *testing.T, plain []byte, key [32]byte, base [12]byte, part int) []byte {
	t.Helper()
	er, err := NewEncryptReader(bytes.NewReader(plain), key, base, part)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := io.ReadAll(er)
	if err != nil {
		t.Fatal(err)
	}
	if er.PlainSize() != int64(len(plain)) {
		t.Fatalf("plain size %d", er.PlainSize())
	}
	return ct
}

func TestRoundTripAndRanges(t *testing.T) {
	key, base := NewDataKey()
	r := rand.New(rand.NewSource(1))
	for _, n := range []int{0, 1, PackageSize - 1, PackageSize, PackageSize + 1, 3*PackageSize + 77} {
		plain := make([]byte, n)
		r.Read(plain)
		ct := encrypt(t, plain, key, base, 3)
		if int64(len(ct)) != StoredSize(int64(n)) {
			t.Fatalf("n=%d: stored %d, expected %d", n, len(ct), StoredSize(int64(n)))
		}
		for _, rg := range [][2]int{{0, n}, {n / 3, n / 2}, {max(0, n-5), min(5, n)}, {PackageSize / 2, PackageSize}} {
			off, l := int64(rg[0]), int64(rg[1])
			if off+l > int64(n) || (l == 0 && n > 0) {
				continue
			}
			so, sl, skip, first := Range(int64(n), off, l)
			dr, err := NewDecryptReader(bytes.NewReader(ct[so:so+sl]), key, base, 3, int64(n), first, skip, l)
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(dr)
			if err != nil || !bytes.Equal(got, plain[off:off+l]) {
				t.Fatalf("n=%d range %d+%d: %v", n, off, l, err)
			}
		}
	}
}

func TestTamperingDetected(t *testing.T) {
	key, base := NewDataKey()
	plain := bytes.Repeat([]byte("x"), 3*PackageSize)
	ct := encrypt(t, plain, key, base, 1)
	read := func(ct []byte, part int, n int64) error {
		dr, _ := NewDecryptReader(bytes.NewReader(ct), key, base, part, n, 0, 0, n)
		_, err := io.ReadAll(dr)
		return err
	}
	bad := append([]byte(nil), ct...)
	bad[10] ^= 1
	if err := read(bad, 1, int64(len(plain))); !errors.Is(err, ErrTampered) {
		t.Fatalf("flipped bit: %v", err)
	}
	if err := read(ct, 2, int64(len(plain))); !errors.Is(err, ErrTampered) {
		t.Fatalf("wrong part: %v", err)
	}
	// Truncation after a full package is detected (the last kept package is
	// not marked final).
	if err := read(ct[:2*(PackageSize+Overhead)], 1, 2*PackageSize); !errors.Is(err, ErrTampered) {
		t.Fatalf("truncated: %v", err)
	}
	other, _ := NewDataKey()
	dr, _ := NewDecryptReader(bytes.NewReader(ct), other, base, 1, int64(len(plain)), 0, 0, int64(len(plain)))
	if _, err := io.ReadAll(dr); !errors.Is(err, ErrTampered) {
		t.Fatalf("wrong key: %v", err)
	}
}

func TestSealing(t *testing.T) {
	kek := bytes.Repeat([]byte{7}, 32)
	key, base := NewDataKey()
	sealed, err := Seal(kek, key, base, "bucket/obj")
	if err != nil {
		t.Fatal(err)
	}
	k2, b2, err := Unseal(kek, sealed, "bucket/obj")
	if err != nil || k2 != key || b2 != base {
		t.Fatalf("unseal: %v", err)
	}
	if _, _, err := Unseal(kek, sealed, "bucket/other"); !errors.Is(err, ErrTampered) {
		t.Fatalf("moved to another key: %v", err)
	}
	ck, _ := CustomerKEK(bytes.Repeat([]byte{1}, 32))
	if _, _, err := Unseal(ck, sealed, "bucket/obj"); !errors.Is(err, ErrTampered) {
		t.Fatalf("wrong kek: %v", err)
	}
}
