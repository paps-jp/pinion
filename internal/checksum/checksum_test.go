// SPDX-License-Identifier: MIT OR Apache-2.0

package checksum

import (
	"encoding/binary"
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
