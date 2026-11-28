// SPDX-License-Identifier: MIT OR Apache-2.0

package minioformat

import (
	"encoding/binary"
	"fmt"
	"os"
	"strings"
	"testing"
)

// TestDump prints the structure of the xl.meta files named in PINION_DUMP
// (separated by ";"). An observation aid; skipped otherwise.
func TestDump(t *testing.T) {
	paths := os.Getenv("PINION_DUMP")
	if paths == "" {
		t.Skip("set PINION_DUMP")
	}
	for _, p := range strings.Split(paths, ";") {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("=== %s (%d bytes)\n", p, len(b))
		fmt.Printf("magic %q major %d minor %d\n", b[:4], binary.LittleEndian.Uint16(b[4:]), binary.LittleEndian.Uint16(b[6:]))
		rest := b[8:]
		for i := 0; len(rest) > 0; i++ {
			v, r, err := Decode(rest)
			if err != nil {
				fmt.Printf("value %d: %v (%d bytes left: %x)\n", i, err, len(rest), rest[:min(len(rest), 64)])
				break
			}
			fmt.Printf("value %d (%d bytes): %s\n", i, len(rest)-len(r), v)
			if v.Kind == Bin {
				// Bins hold nested MessagePack values.
				in := v.Raw
				for j := 0; len(in) > 0; j++ {
					w, r2, err := Decode(in)
					if err != nil {
						fmt.Printf("  inner %d: %v\n", j, err)
						break
					}
					fmt.Printf("  inner %d (%d bytes): %s\n", j, len(in)-len(r2), w)
					if w.Kind == Bin {
						if x, _, err := Decode(w.Raw); err == nil {
							fmt.Printf("    nested: %s\n", x)
						}
					}
					in = r2
				}
			}
			rest = r
		}
	}
}
