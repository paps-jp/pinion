// SPDX-License-Identifier: MIT OR Apache-2.0

package auth

import (
	"bytes"
	"strconv"
	"testing"
)

func TestCachedSigningKey(t *testing.T) {
	want := SigningKey("secret-1", "20261130", "us-east-1", "s3")
	for i := 0; i < 2; i++ { // miss, then hit
		if got := cachedSigningKey("secret-1", "20261130", "us-east-1", "s3"); !bytes.Equal(got, want) {
			t.Fatalf("round %d: key differs from SigningKey", i)
		}
	}
	// A rotated secret, another day or another service never reuse the key.
	for _, c := range [][4]string{
		{"secret-2", "20261130", "us-east-1", "s3"},
		{"secret-1", "20261201", "us-east-1", "s3"},
		{"secret-1", "20261130", "us-east-1", "sts"},
	} {
		got := cachedSigningKey(c[0], c[1], c[2], c[3])
		if !bytes.Equal(got, SigningKey(c[0], c[1], c[2], c[3])) || bytes.Equal(got, want) {
			t.Fatalf("%v: wrong key", c)
		}
	}
	// The cache stays bounded.
	for i := 0; i < keyCacheMax+10; i++ {
		cachedSigningKey("s"+strconv.Itoa(i), "20261130", "us-east-1", "s3")
	}
	keyCache.RLock()
	n := len(keyCache.m)
	keyCache.RUnlock()
	if n > keyCacheMax {
		t.Fatalf("cache holds %d keys", n)
	}
}
