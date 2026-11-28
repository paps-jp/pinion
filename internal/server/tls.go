// SPDX-License-Identifier: MIT OR Apache-2.0

package server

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
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

// TLSFiles locates a certificate and key. MinIO's layout is used:
// <certs-dir>/public.crt and <certs-dir>/private.key.
type TLSFiles struct {
	Cert, Key string
}

// FindCerts returns the certificate files in dir, or ok=false if absent.
func FindCerts(dir string) (TLSFiles, bool, error) {
	f := TLSFiles{Cert: filepath.Join(dir, "public.crt"), Key: filepath.Join(dir, "private.key")}
	_, e1 := os.Stat(f.Cert)
	_, e2 := os.Stat(f.Key)
	switch {
	case e1 == nil && e2 == nil:
		return f, true, nil
	case errors.Is(e1, fs.ErrNotExist) && errors.Is(e2, fs.ErrNotExist):
		return f, false, nil
	case e1 != nil && !errors.Is(e1, fs.ErrNotExist):
		return f, false, e1
	case e2 != nil && !errors.Is(e2, fs.ErrNotExist):
		return f, false, e2
	}
	return f, false, fmt.Errorf("%s needs both public.crt and private.key", dir)
}

// TLSConfig loads the certificate into a server TLS configuration
// (TLS 1.2+, Go's default cipher suites and key exchanges, which include
// the post-quantum hybrid X25519MLKEM768).
func TLSConfig(f TLSFiles) (*tls.Config, *x509.Certificate, error) {
	pair, err := tls.LoadX509KeyPair(f.Cert, f.Key)
	if err != nil {
		return nil, nil, fmt.Errorf("load TLS certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, nil, err
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}}, leaf, nil
}

// SelfSigned writes a self-signed certificate for local development into
// dir and returns its files. The certificate is valid for localhost, the
// loopback addresses and the host name, for one year.
func SelfSigned(dir string) (TLSFiles, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return TLSFiles{}, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return TLSFiles{}, err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	host, _ := os.Hostname()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "Pinion development", Organization: []string{"Pinion (self-signed)"}},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(365 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
		IsCA:         true, BasicConstraintsValid: true,
	}
	if host != "" {
		tmpl.DNSNames = append(tmpl.DNSNames, host)
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return TLSFiles{}, err
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return TLSFiles{}, err
	}
	f := TLSFiles{Cert: filepath.Join(dir, "public.crt"), Key: filepath.Join(dir, "private.key")}
	if err := os.WriteFile(f.Cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return TLSFiles{}, err
	}
	if err := os.WriteFile(f.Key, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		return TLSFiles{}, err
	}
	return f, nil
}

// Fingerprint returns the SHA-256 fingerprint of a certificate.
func Fingerprint(c *x509.Certificate) string {
	s := sha256.Sum256(c.Raw)
	return hex.EncodeToString(s[:])
}

// RPCClientTLS returns the TLS configuration a node uses to call the other
// nodes: the system roots plus this node's own certificate (clusters often
// share one certificate) and the CAs in certsDir/CAs.
func RPCClientTLS(serverCfg *tls.Config, certsDir string) (*tls.Config, error) {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	for _, c := range serverCfg.Certificates {
		for _, der := range c.Certificate {
			if cert, err := x509.ParseCertificate(der); err == nil {
				pool.AddCert(cert)
			}
		}
	}
	if certsDir != "" {
		ents, err := os.ReadDir(filepath.Join(certsDir, "CAs"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		for _, e := range ents {
			raw, err := os.ReadFile(filepath.Join(certsDir, "CAs", e.Name()))
			if err != nil {
				return nil, err
			}
			pool.AppendCertsFromPEM(raw)
		}
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}, nil
}
