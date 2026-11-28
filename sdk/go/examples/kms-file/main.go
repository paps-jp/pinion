// SPDX-License-Identifier: MIT OR Apache-2.0

// Command kms-file is a kms/v1 gRPC plugin: it seals key-encryption keys
// with AES-256-GCM under a master key from the KMS_FILE_MASTER_KEY
// environment variable (base64 of 32 bytes). A plugin for a real key
// manager (Vault transit, a cloud KMS) has the same shape.
package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"

	"github.com/paps-jp/pinion/sdk/go/plugin"
)

func aead() (cipher.AEAD, error) {
	key, err := base64.StdEncoding.DecodeString(os.Getenv("KMS_FILE_MASTER_KEY"))
	if err != nil || len(key) != 32 {
		return nil, errors.New("KMS_FILE_MASTER_KEY must be base64 of 32 bytes (list it under permissions.secrets)")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func aad(keyID string, context []byte) []byte { return append([]byte(keyID+"\x00"), context...) }

func init() {
	plugin.SetInfo("kms-file", "1.0.0")
	plugin.HandleKMS(func(r *plugin.GenerateKeyRequest) (*plugin.GenerateKeyResponse, error) {
		a, err := aead()
		if err != nil {
			return nil, err
		}
		dk := make([]byte, 32)
		nonce := make([]byte, a.NonceSize())
		_, _ = rand.Read(dk)
		_, _ = rand.Read(nonce)
		return &plugin.GenerateKeyResponse{Plaintext: dk, Ciphertext: a.Seal(nonce, nonce, dk, aad(r.KeyID, r.Context))}, nil
	}, func(r *plugin.DecryptRequest) (*plugin.DecryptResponse, error) {
		a, err := aead()
		if err != nil {
			return nil, err
		}
		if len(r.Ciphertext) < a.NonceSize() {
			return nil, errors.New("sealed key too short")
		}
		n := a.NonceSize()
		dk, err := a.Open(nil, r.Ciphertext[:n], r.Ciphertext[n:], aad(r.KeyID, r.Context))
		if err != nil {
			return nil, fmt.Errorf("cannot open the key: %w", err)
		}
		return &plugin.DecryptResponse{Plaintext: dk}, nil
	})
}

func main() { plugin.Main() }
