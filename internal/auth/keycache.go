// SPDX-License-Identifier: MIT OR Apache-2.0

package auth

import "sync"

// The SigV4 signing key depends only on the secret key and the credential
// scope (date, region, service), so one key serves every request of a client
// for a day. Deriving it takes four HMAC-SHA256 computations, about a third
// of the cost of verifying a header-signed request, so verified requests use
// a small cache instead.

// keyCacheMax bounds the cache; it is cleared when full (a new day or many
// distinct clients), which only costs a re-derivation per client.
const keyCacheMax = 4096

var keyCache struct {
	sync.RWMutex
	m map[string][]byte
}

// cachedSigningKey returns SigningKey(secret, date, region, service). The
// returned slice is shared and must not be modified. A changed secret key
// gives a different cache entry, so rotated credentials never reuse a key.
func cachedSigningKey(secret, date, region, service string) []byte {
	id := date + "\x00" + region + "\x00" + service + "\x00" + secret
	keyCache.RLock()
	k, ok := keyCache.m[id]
	keyCache.RUnlock()
	if ok {
		return k
	}
	k = SigningKey(secret, date, region, service)
	keyCache.Lock()
	if keyCache.m == nil || len(keyCache.m) >= keyCacheMax {
		keyCache.m = make(map[string][]byte)
	}
	keyCache.m[id] = k
	keyCache.Unlock()
	return k
}
