// SPDX-License-Identifier: MIT OR Apache-2.0

// Command gencid turns Adobe's Unicode CMaps (UniJIS-UTF32-H and so on,
// from https://github.com/adobe-type-tools/cmap-resources, BSD-3-Clause)
// into the CID-to-Unicode tables the PDF reader embeds:
//
//	go run ./extract/internal/gencid -o extract/cid DIR
//
// DIR holds UniJIS-UTF32-H, UniGB-UTF32-H, UniCNS-UTF32-H and
// UniKS-UTF32-H. A table is a flate-compressed list of runs: uvarint(CID
// delta from the end of the previous run), uvarint(Unicode), uvarint(run
// length), where CID and Unicode go up together within a run.
package main

import (
	"bufio"
	"bytes"
	"compress/flate"
	"encoding/binary"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

var tables = map[string]string{
	"Japan1": "UniJIS-UTF32-H",
	"GB1":    "UniGB-UTF32-H",
	"CNS1":   "UniCNS-UTF32-H",
	"Korea1": "UniKS-UTF32-H",
}

func main() {
	out := flag.String("o", "extract/cid", "output directory")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: gencid [-o DIR] CMAP-DIR")
		os.Exit(2)
	}
	for ordering, name := range tables {
		m, err := parse(filepath.Join(flag.Arg(0), name))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		raw := encode(m)
		var b bytes.Buffer
		w, _ := flate.NewWriter(&b, flate.BestCompression)
		w.Write(raw)
		w.Close()
		path := filepath.Join(*out, ordering+".bin")
		if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Printf("%s: %d CIDs, %d bytes\n", path, len(m), b.Len())
	}
}

// compat reports code points that are a worse choice when several map to
// the same CID: radicals (Kangxi and CJK radicals share CIDs with the
// ideographs), compatibility ideographs, vertical, half- and full-width
// forms.
func compat(u rune) bool {
	return u >= 0x2E80 && u <= 0x2FDF || u >= 0xF900 && u <= 0xFAFF || u >= 0x2F800 && u <= 0x2FA1F ||
		u >= 0xFF00 && u <= 0xFFEF || u >= 0xFE10 && u <= 0xFE4F
}

func better(u, old rune) bool {
	if compat(u) != compat(old) {
		return !compat(u)
	}
	return u < old
}

// parse reads the cidrange and cidchar sections of a UTF-32 CMap and
// inverts them: CID -> Unicode.
func parse(path string) (map[uint32]rune, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	m := map[uint32]rune{}
	set := func(cid uint32, u rune) {
		if old, ok := m[cid]; !ok || better(u, old) {
			m[cid] = u
		}
	}
	hex := func(s string) (uint64, error) {
		return strconv.ParseUint(strings.Trim(s, "<>"), 16, 32)
	}
	sc := bufio.NewScanner(f)
	section := ""
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasSuffix(line, "begincidrange"):
			section = "range"
			continue
		case strings.HasSuffix(line, "begincidchar"):
			section = "char"
			continue
		case strings.HasPrefix(line, "end"):
			section = ""
			continue
		}
		fs := strings.Fields(line)
		switch {
		case section == "range" && len(fs) == 3:
			lo, err1 := hex(fs[0])
			hi, err2 := hex(fs[1])
			cid, err3 := strconv.ParseUint(fs[2], 10, 32)
			if err1 != nil || err2 != nil || err3 != nil || hi < lo {
				return nil, fmt.Errorf("%s: bad range %q", path, line)
			}
			for u := lo; u <= hi; u++ {
				set(uint32(cid+u-lo), rune(u))
			}
		case section == "char" && len(fs) == 2:
			u, err1 := hex(fs[0])
			cid, err2 := strconv.ParseUint(fs[1], 10, 32)
			if err1 != nil || err2 != nil {
				return nil, fmt.Errorf("%s: bad char %q", path, line)
			}
			set(uint32(cid), rune(u))
		}
	}
	return m, sc.Err()
}

func encode(m map[uint32]rune) []byte {
	cids := make([]uint32, 0, len(m))
	for c := range m {
		cids = append(cids, c)
	}
	sort.Slice(cids, func(i, j int) bool { return cids[i] < cids[j] })
	var out []byte
	end := uint32(0)
	for i := 0; i < len(cids); {
		j := i + 1
		for j < len(cids) && cids[j] == cids[j-1]+1 && m[cids[j]] == m[cids[j-1]]+1 {
			j++
		}
		out = binary.AppendUvarint(out, uint64(cids[i]-end))
		out = binary.AppendUvarint(out, uint64(m[cids[i]]))
		out = binary.AppendUvarint(out, uint64(j-i))
		end = cids[j-1] + 1
		i = j
	}
	return out
}
