// SPDX-License-Identifier: MIT OR Apache-2.0

package discover

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"time"
)

// Identity is the pairing key and certificate of a waiting server. It is
// kept in a directory so that the server shows the same code after a
// restart.
type Identity struct {
	Cert tls.Certificate
	FP   string // SHA-256 of the certificate (hex)
	ID   string // short, stable identifier
}

// Code is the server's 6-digit pairing code.
func (i Identity) Code() string { return Code(i.FP) }

// LoadIdentity reads the identity in dir, or creates one.
func LoadIdentity(dir string) (Identity, error) {
	certFile, keyFile := filepath.Join(dir, "pair.crt"), filepath.Join(dir, "pair.key")
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if errors.Is(err, fs.ErrNotExist) {
		if err := create(dir, certFile, keyFile); err != nil {
			return Identity{}, err
		}
		cert, err = tls.LoadX509KeyPair(certFile, keyFile)
	}
	if err != nil {
		return Identity{}, err
	}
	fp := Fingerprint(cert.Certificate[0])
	return Identity{Cert: cert, FP: fp, ID: fp[:16]}, nil
}

// Fingerprint is the SHA-256 of a DER certificate (hex).
func Fingerprint(der []byte) string {
	s := sha256.Sum256(der)
	return hex.EncodeToString(s[:])
}

func create(dir, certFile, keyFile string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	host, _ := os.Hostname()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "pinion pairing " + host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(10 * 365 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		return err
	}
	return os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
}

// pinned trusts exactly the certificate with fingerprint fp ("" trusts any
// certificate and reports it through got).
func pinned(fp string, got *string) *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, // checked below against the fingerprint
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("no certificate")
			}
			f := Fingerprint(raw[0])
			if got != nil {
				*got = f
			}
			if fp != "" && f != fp {
				return errors.New("the server's certificate is not the one it announced")
			}
			return nil
		},
	}
}
