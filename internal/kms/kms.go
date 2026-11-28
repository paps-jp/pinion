// SPDX-License-Identifier: MIT OR Apache-2.0

// Package kms is Pinion's built-in key management for server-side
// encryption. A single master key is configured with
//
//	PINION_KMS_SECRET_KEY=<name>:<base64 of 32 bytes>
//
// (MINIO_KMS_SECRET_KEY uses the same format and is accepted too). Further
// named keys for SSE-KMS are derived from the master key with HKDF, so no
// key material is ever stored; only the list of created key names is kept
// (replicated in a cluster). External KMS (Vault, cloud KMS, HSM) will plug
// in through the gRPC plugin interface.
package kms

import (
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// ErrNotConfigured reports a server without a master key.
var ErrNotConfigured = errors.New("no KMS master key is configured (set PINION_KMS_SECRET_KEY=name:base64-of-32-bytes)")

// ErrUnknownKey reports a key ID that was never created.
var ErrUnknownKey = errors.New("unknown KMS key")

// Registry persists the names of created keys.
type Registry interface {
	Keys() []string
	AddKey(name string) error
}

// KMS derives key-encryption keys.
type KMS struct {
	master   []byte
	name     string
	registry Registry

	mu sync.Mutex
}

var keyName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Parse parses "name:base64" into a KMS. registry may be nil (only the
// master key's name is then usable).
func Parse(spec string, registry Registry) (*KMS, error) {
	name, b64, ok := strings.Cut(strings.TrimSpace(spec), ":")
	if !ok || !keyName.MatchString(name) {
		return nil, fmt.Errorf("KMS secret key: want name:base64 (e.g. my-key:%s)", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(raw) != 32 {
		return nil, errors.New("KMS secret key: the key must be 32 bytes, base64-encoded (e.g. `openssl rand -base64 32`)")
	}
	return &KMS{master: raw, name: name, registry: registry}, nil
}

// DefaultKey returns the name of the master key (used for SSE-S3 and for
// SSE-KMS requests without a key ID).
func (k *KMS) DefaultKey() string { return k.name }

// Keys returns the usable key names.
func (k *KMS) Keys() []string {
	out := []string{k.name}
	if k.registry != nil {
		for _, n := range k.registry.Keys() {
			if n != k.name {
				out = append(out, n)
			}
		}
	}
	sort.Strings(out[1:])
	return out
}

// CreateKey registers a new key name.
func (k *KMS) CreateKey(name string) error {
	if !keyName.MatchString(name) {
		return fmt.Errorf("invalid key name %q (letters, digits, '.', '_' and '-', up to 64)", name)
	}
	if k.registry == nil {
		return errors.New("this server cannot store additional KMS keys")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, n := range k.Keys() {
		if n == name {
			return fmt.Errorf("key %q already exists", name)
		}
	}
	return k.registry.AddKey(name)
}

// KEK returns the key-encryption key of a key ID ("" = default).
func (k *KMS) KEK(id string) ([]byte, error) {
	if id == "" {
		id = k.name
	}
	id = strings.TrimPrefix(id, "arn:aws:kms:")
	found := false
	for _, n := range k.Keys() {
		if n == id {
			found = true
		}
	}
	if !found {
		return nil, fmt.Errorf("%w %q (create it with `pinion admin kms key create`)", ErrUnknownKey, id)
	}
	return hkdf.Key(sha256.New, k.master, nil, "pinion-kms-v1:"+id, 32)
}

// MasterName returns the configured master key name.
func (k *KMS) MasterName() string { return k.name }
