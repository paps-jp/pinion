// SPDX-License-Identifier: MIT OR Apache-2.0

package checksum

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"strings"
	"testing"
)

// Standard CRC catalogue check values for the input "123456789".
func TestCheckValues(t *testing.T) {
	cases := map[string]uint64{
		CRC32:     0xcbf43926,
		CRC32C:    0xe3069283,
		CRC64NVME: 0xae8b14860a799888,
	}
	for algo, want := range cases {
		h := New(algo)
		h.Write([]byte("123456789"))
		sum := h.Sum(nil)
		var got uint64
		if len(sum) == 4 {
			got = uint64(binary.BigEndian.Uint32(sum))
		} else {
			got = binary.BigEndian.Uint64(sum)
		}
		if got != want {
			t.Errorf("%s = %x, want %x", algo, got, want)
		}
	}
}

func TestComputeAndComposite(t *testing.T) {
	v, err := Compute(SHA256, strings.NewReader(""))
	if err != nil || v != "47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU=" {
		t.Fatalf("sha256 empty = %q %v", v, err)
	}
	c, ok := Composite(CRC32, []string{"AAAAAA==", "AAAAAA=="})
	if !ok || !strings.HasSuffix(c, "-2") {
		t.Fatalf("composite = %q", c)
	}
	if FromHeaderName("X-Amz-Checksum-Crc32c") != CRC32C || FromHeaderName("x-amz-checksum-algorithm") != "" {
		t.Fatal("FromHeaderName")
	}
}

func TestSameObject(t *testing.T) {
	for _, tc := range []struct {
		declared, computed string
		want               bool
	}{
		{"PbFsQQ==", "PbFsQQ==", true},      // full object
		{"PbFsQQ==-3", "PbFsQQ==-3", true},  // composite, as computed
		{"PbFsQQ==", "PbFsQQ==-3", true},    // composite, declared without the part count
		{"PbFsQQ==-2", "PbFsQQ==-3", false}, // other part count
		{"PbFsQQ==-3", "PbFsQQ==", false},   // composite declared, full object computed
		{"AAAAAA==", "PbFsQQ==-3", false},
		{"AAAAAA==", "PbFsQQ==", false},
		{"", "PbFsQQ==", false},
	} {
		if got := SameObject(tc.declared, tc.computed); got != tc.want {
			t.Errorf("SameObject(%q, %q) = %v", tc.declared, tc.computed, got)
		}
	}
}

// FullObject gives the checksum of the whole object from those of its parts.
func TestFullObject(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	data := make([]byte, 300_000)
	for i := range data {
		data[i] = byte(r.Uint32())
	}
	for _, algo := range []string{CRC32, CRC32C, CRC64NVME} {
		for _, sizes := range [][]int64{{0}, {300_000}, {1, 299_999}, {299_999, 1}, {0, 300_000}, {300_000, 0},
			{65_536, 65_536, 65_536, 103_392}, {7, 0, 99_993, 131_072, 68_928}} {
			var sums []string
			var off int64
			for _, n := range sizes {
				sum, _ := Compute(algo, bytes.NewReader(data[off:off+n]))
				sums, off = append(sums, sum), off+n
			}
			want, _ := Compute(algo, bytes.NewReader(data[:off]))
			if got, ok := FullObject(algo, sums, sizes); !ok || got != want {
				t.Errorf("%s %v: got %q %v, want %q", algo, sizes, got, ok, want)
			}
			if len(sizes) == 4 { // the order of the parts counts
				sums[0], sums[1] = sums[1], sums[0]
				if got, _ := FullObject(algo, sums, sizes); got == want {
					t.Errorf("%s: swapped parts give the same checksum", algo)
				}
			}
		}
	}
	for name, f := range map[string]func() (string, bool){
		"sha256":        func() (string, bool) { return FullObject(SHA256, []string{"AAAAAA=="}, []int64{1}) },
		"no checksum":   func() (string, bool) { return FullObject(CRC32C, []string{"AAAAAA==", ""}, []int64{1, 1}) },
		"wrong length":  func() (string, bool) { return FullObject(CRC64NVME, []string{"AAAAAA=="}, []int64{1}) },
		"missing sizes": func() (string, bool) { return FullObject(CRC32C, []string{"AAAAAA=="}, nil) },
	} {
		if got, ok := f(); ok {
			t.Errorf("%s: accepted, %q", name, got)
		}
	}
}
