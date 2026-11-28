// SPDX-License-Identifier: MIT OR Apache-2.0

package minioformat

import (
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"os"
	"testing"
)

func TestXXH64Vectors(t *testing.T) {
	// Published test values for XXH64.
	for _, tc := range []struct {
		in   string
		seed uint64
		want uint64
	}{
		{"", 0, 0xef46db3751d8e999},
		{"a", 0, 0xd24ec4f1a98c6e5b},
		{"abc", 0, 0x44bc2cf5ad770999},
		{"Nobody inspects the spammish repetition", 0, 0xfbcea83c8a378bf1},
	} {
		if got := XXH64([]byte(tc.in), tc.seed); got != tc.want {
			t.Errorf("XXH64(%q) = %x, want %x", tc.in, got, tc.want)
		}
	}
}

// TestProbe tries candidate checksums against the values found in the
// xl.meta named by PINION_PROBE. An observation aid; skipped otherwise.
func TestProbe(t *testing.T) {
	p := os.Getenv("PINION_PROBE")
	if p == "" {
		t.Skip("set PINION_PROBE")
	}
	b, _ := os.ReadFile(p)
	meta, rest, err := Decode(b[8:])
	if err != nil {
		t.Fatal(err)
	}
	crcV, rest, _ := Decode(rest)
	fmt.Printf("stored crc %08x\n", crcV.I)
	cands := map[string][]byte{"meta bin": meta.Raw, "file prefix": b[:len(b)-len(rest)-5], "file prefix+bin hdr": b[8 : len(b)-len(rest)-5]}
	for name, in := range cands {
		x := XXH64(in, 0)
		fmt.Printf("%-20s xxh64 %016x crc32 %08x crc32c %08x\n", name, x, crc32.ChecksumIEEE(in), crc32.Checksum(in, crc32.MakeTable(crc32.Castagnoli)))
	}
	// Version header signatures.
	in := meta.Raw
	var items []Value
	for len(in) > 0 {
		var v Value
		v, in, err = Decode(in)
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, v)
	}
	for i := 3; i+1 < len(items); i += 2 {
		hdr, _, _ := Decode(items[i].Raw)
		sig := hdr.Items[2].Raw
		m := items[i+1].Raw
		x := XXH64(m, 0)
		var x4 [8]byte
		binary.LittleEndian.PutUint64(x4[:], x)
		fmt.Printf("sig %x  xxh64(meta)=%016x le=%x crc32=%08x\n", sig, x, x4[:4], crc32.ChecksumIEEE(m))
	}
	// Inline data bitrot hash candidates.
	if len(rest) > 0 {
		_, rest, _ = Decode(rest[0:]) // version byte
		inl, _, err := Decode(rest)
		if err == nil && inl.Kind == Map {
			for i := range inl.Keys {
				d := inl.Vals[i].Raw
				h, data := d[:32], d[32:]
				s256 := sha256.Sum256(data)
				s512 := sha512.Sum512_256(data)
				m5 := md5.Sum(data)
				s1 := sha1.Sum(data)
				fmt.Printf("inline %s hash %x\n sha256 %x\n sha512/256 %x\n md5 %x sha1 %x\n", inl.Keys[i].S, h, s256, s512, m5, s1)
			}
		}
	}
}
