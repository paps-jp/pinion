// SPDX-License-Identifier: MIT OR Apache-2.0

package objmeta

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/paps-jp/pinion/internal/storage"
)

func TestDefaultInlineMax(t *testing.T) {
	for drives, want := range map[int]int64{0: 32 << 10, 1: 32 << 10, 4: 32 << 10, 8: 16 << 10, 16: 8 << 10, 32: 4 << 10, 64: 4 << 10} {
		if got := DefaultInlineMax(drives); got != want {
			t.Errorf("%d drives: %d, want %d", drives, got, want)
		}
	}
	if InlineLimit(-1, 4) != 0 || InlineLimit(0, 16) != 8<<10 || InlineLimit(100, 4) != 100 {
		t.Fatal("InlineLimit")
	}
}

func TestReadInline(t *testing.T) {
	for _, tc := range []struct {
		size   int
		limit  int64
		inline bool
	}{{0, 10, true}, {10, 10, true}, {11, 10, false}, {1000, 10, false}, {5, 0, false}} {
		body := bytes.Repeat([]byte("x"), tc.size)
		data, rest, inline, err := ReadInline(bytes.NewReader(body), tc.limit)
		if err != nil || inline != tc.inline {
			t.Fatalf("%+v: inline %v, %v", tc, inline, err)
		}
		if inline {
			if !bytes.Equal(data, body) {
				t.Fatalf("%+v: data", tc)
			}
			continue
		}
		// The rest yields the whole body again.
		got, _ := io.ReadAll(rest)
		if !bytes.Equal(got, body) {
			t.Fatalf("%+v: rest has %d bytes", tc, len(got))
		}
	}
	// A failing body is an error, not inline data.
	bad := io.MultiReader(strings.NewReader("abc"), iotestErr{})
	if _, _, _, err := ReadInline(bad, 100); err == nil {
		t.Fatal("body error ignored")
	}
}

type iotestErr struct{}

func (iotestErr) Read([]byte) (int, error) { return 0, errors.New("checksum mismatch") }

func TestInlineMarshalVersions(t *testing.T) {
	m := &Meta{Key: "k", Versions: []Version{{VersionID: "a", Size: 3, Parts: []PartRef{{N: 1, Size: 3, File: "d-1"}}}}}
	raw, _ := Marshal(m)
	if !strings.HasPrefix(string(raw), `{"v":2,`) {
		t.Fatalf("plain metadata: %s", raw)
	}
	v := Version{VersionID: "b", Size: 3, Parts: []PartRef{{N: 1, Size: 3, File: "d-2"}}}
	v.SetInline([]byte("abc"))
	if v.Parts[0].File != "" || !v.IsInline() {
		t.Fatalf("SetInline: %+v", v)
	}
	m.Versions = append([]Version{v}, m.Versions...)
	raw, _ = Marshal(m)
	if !strings.HasPrefix(string(raw), `{"v":3,`) {
		t.Fatalf("inline metadata: %s", raw)
	}
	back, err := Parse(raw, "test")
	if err != nil {
		t.Fatal(err)
	}
	if data, err := back.Versions[0].InlineData(); err != nil || string(data) != "abc" {
		t.Fatalf("inline data: %q %v", data, err)
	}
	if InlineBytes(back) != 3 {
		t.Fatal("InlineBytes")
	}
	back.Versions[0].Inline[0] = 'x'
	if _, err := back.Versions[0].InlineData(); err == nil {
		t.Fatal("damaged inline data accepted")
	}
	// Removing the inline version leaves no file to delete for it.
	if f := UnreferencedFiles(back.Versions[:1], back.Versions[1:]); len(f) != 0 {
		t.Fatalf("files of an inline version: %v", f)
	}
	// A data file with CRC-32C block hashes makes it v4, whatever else the
	// versions hold; SHA-256 (no name) does not.
	m.Versions = append(m.Versions, Version{VersionID: "c", Parts: []PartRef{{N: 1, File: "d-3"}}, EC: &EC{K: 2, M: 2}})
	if raw, _ = Marshal(m); !strings.HasPrefix(string(raw), `{"v":3,`) {
		t.Fatalf("SHA-256 shards: %s", raw)
	}
	m.Versions[2].EC.Hash = "crc32c"
	if raw, _ = Marshal(m); !strings.HasPrefix(string(raw), `{"v":4,`) {
		t.Fatalf("CRC-32C shards: %s", raw)
	}
	if back, err := Parse(raw, "test"); err != nil || back.Versions[2].EC.Hash != "crc32c" {
		t.Fatalf("parse v4: %v", err)
	}
	// A newer version is refused.
	if _, err := Parse([]byte(`{"v":5,"key":"k"}`), "test"); !errors.Is(err, storage.ErrUnsupportedFormat) {
		t.Fatalf("v5: %v", err)
	}
}
