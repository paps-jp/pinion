// SPDX-License-Identifier: MIT OR Apache-2.0

// Command goguest is a Go program built for GOOS=wasip1 to test the
// interpreter with a real runtime (goroutines, GC, maps, fmt, time).
package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

func main() {
	var wg sync.WaitGroup
	results := make([]int, 8)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := 0
			for j := 0; j < 10000; j++ {
				s += j % (i + 1)
			}
			results[i] = s
		}(i)
	}
	wg.Wait()
	m := map[string]int{}
	for _, w := range strings.Fields("the quick brown fox jumps over the lazy dog the end") {
		m[w]++
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var garbage [][]byte
	for i := 0; i < 2000; i++ {
		garbage = append(garbage, make([]byte, 1024))
		if len(garbage) > 100 {
			garbage = garbage[1:]
		}
	}
	start := time.Now()
	time.Sleep(5 * time.Millisecond)
	slept := time.Since(start) >= 5*time.Millisecond
	sum := sha256.Sum256([]byte("pinion"))
	fmt.Printf("results=%v keys=%v the=%d slept=%v sha=%x args=%v env=%s\n", results, keys, m["the"], slept, sum[:4], os.Args[1:], os.Getenv("PLUGIN"))
	fmt.Fprintln(os.Stderr, "to stderr")
	if len(os.Args) > 1 && os.Args[1] == "fail" {
		os.Exit(3)
	}
}
