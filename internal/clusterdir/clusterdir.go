// SPDX-License-Identifier: MIT OR Apache-2.0

// Package clusterdir manages a node's cluster directory (default
// ~/.pinion/cluster) created by `pinion cluster init` or `pinion cluster
// join`:
//
//	cluster.json   cluster ID, this node's URL, the pool endpoints
//	ca.crt         the cluster CA (every node)
//	ca.key         the CA key (only the node that ran `cluster init`)
//	node.crt/key   this node's certificate, issued by the CA, used for TLS
//	               and for mutual TLS between nodes
//
// Joining needs no manual certificate handling: the join token carries the
// CA fingerprint (so the joining node can trust the cluster) and a one-time
// secret (so the cluster can trust the joining node).
package clusterdir

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Version of cluster.json.
const Version = 1

// Config is cluster.json.
type Config struct {
	V         int      `json:"v"`
	ClusterID string   `json:"clusterId"`
	Self      string   `json:"self"` // scheme://host:port of this node
	Pool      []string `json:"pool"` // drive endpoints, the same on every node
	// Bootstrap is the initial metadata membership: [self] on the node
	// that ran `cluster init`, empty on joined nodes (they receive it).
	Bootstrap []string `json:"bootstrap,omitempty"`
	// JoinSecret is the SHA-256 of the current join secret (CA node only).
	JoinSecret string `json:"joinSecret,omitempty"`
	// Groups are the drive counts of the pools in Pool (empty: one pool).
	Groups []int `json:"groups,omitempty"`
	// Drives are this node's drives while it waits to be added to the
	// deployment as part of a new pool (`pinion join`).
	Drives []string `json:"drives,omitempty"`
	// Converted marks a cluster made from the drives of a server that ran
	// alone (`pinion cluster init` with local paths): its first start puts
	// the server's configuration into the cluster metadata.
	Converted bool `json:"converted,omitempty"`
	// LocalDrives are the paths that server ran with: given to `pinion
	// server` again, they stand for Pool.
	LocalDrives []string `json:"localDrives,omitempty"`
	// MetaDir is the directory that holds this node's metadata log
	// (.pinion.sys/raft), fixed on the first start: the pools of the node
	// may change, its log stays.
	MetaDir string `json:"metaDir,omitempty"`
	// Witness marks a node that holds no drive: it votes in the metadata
	// group and holds locks (`pinion cluster add ALIAS --witness`).
	Witness bool `json:"witness,omitempty"`
}

// SetMetaDir records the directory of this node's metadata log.
func (d Dir) SetMetaDir(dir string) error {
	c, err := d.Load()
	if err != nil {
		return err
	}
	c.MetaDir = dir
	return d.save(c)
}

// Dir is a cluster directory.
type Dir struct{ Path string }

func (d Dir) file(name string) string { return filepath.Join(d.Path, name) }

// Exists reports whether the directory holds a cluster configuration.
func (d Dir) Exists() bool {
	_, err := os.Stat(d.file("cluster.json"))
	return err == nil
}

// Load reads cluster.json.
func (d Dir) Load() (Config, error) {
	raw, err := os.ReadFile(d.file("cluster.json"))
	if err != nil {
		return Config{}, err
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return Config{}, fmt.Errorf("%s: %w", d.file("cluster.json"), err)
	}
	if c.V > Version {
		return Config{}, fmt.Errorf("%s was written by a newer Pinion", d.file("cluster.json"))
	}
	return c, nil
}

func (d Dir) save(c Config) error {
	c.V = Version
	raw, _ := json.MarshalIndent(c, "", "  ")
	return writeFile(d.file("cluster.json"), raw, 0o600)
}

func writeFile(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// NodeBase returns scheme://host:port of an endpoint or URL.
func NodeBase(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("%q is not an http(s) URL", raw)
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		host, port = u.Host, "9000"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return u.Scheme + "://" + net.JoinHostPort(host, port), nil
}

// inPool reports whether node is one of the pool's nodes.
func inPool(pool []string, node string) bool {
	for _, e := range pool {
		if b, err := NodeBase(e); err == nil && b == node {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- certificates

func newKey() (*ecdsa.PrivateKey, []byte, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	der, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		return nil, nil, err
	}
	return k, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), nil
}

func serial() *big.Int {
	n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	return n
}

// nodeTemplate is the certificate of a node: server and client auth for its
// host name or IP.
func nodeTemplate(node string) (*x509.Certificate, error) {
	u, err := url.Parse(node)
	if err != nil {
		return nil, err
	}
	host := u.Hostname()
	t := &x509.Certificate{
		SerialNumber: serial(),
		Subject:      pkix.Name{CommonName: host, Organization: []string{"Pinion cluster node"}},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(5 * 365 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		URIs:         []*url.URL{u},
	}
	if ip := net.ParseIP(host); ip != nil {
		t.IPAddresses = []net.IP{ip}
	} else {
		t.DNSNames = []string{host}
	}
	if host == "localhost" {
		t.IPAddresses = append(t.IPAddresses, net.ParseIP("127.0.0.1"), net.ParseIP("::1"))
	}
	return t, nil
}

func loadCA(d Dir) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	cp, err := os.ReadFile(d.file("ca.crt"))
	if err != nil {
		return nil, nil, err
	}
	kp, err := os.ReadFile(d.file("ca.key"))
	if err != nil {
		return nil, nil, fmt.Errorf("this node does not hold the cluster CA key (run join requests against the node that ran `cluster init`): %w", err)
	}
	cb, _ := pem.Decode(cp)
	kb, _ := pem.Decode(kp)
	if cb == nil || kb == nil {
		return nil, nil, errors.New("corrupt cluster CA files")
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, nil, err
	}
	key, err := x509.ParseECPrivateKey(kb.Bytes)
	return cert, key, err
}

// Fingerprint is the SHA-256 of a DER certificate, in hex.
func Fingerprint(der []byte) string {
	s := sha256.Sum256(der)
	return hex.EncodeToString(s[:])
}

// ---------------------------------------------------------------- init

// Init creates a new cluster in d: a CA, this node's certificate and the
// configuration. self is this node's URL (scheme://host:port), pool the
// drive endpoints of every node. It returns a join token.
func Init(d Dir, self string, pool []string) (string, error) {
	return InitWith(d, self, pool, InitOptions{})
}

// InitOptions configures InitWith.
type InitOptions struct {
	// Groups are the drive counts of the pools in pool (empty: one pool).
	Groups []int
	// LocalDrives are the paths of a server that ran alone with these drives
	// (pool are the same drives as URLs of this node): the cluster is made
	// from that server.
	LocalDrives []string
}

// InitWith is Init with options.
func InitWith(d Dir, self string, pool []string, o InitOptions) (string, error) {
	if d.Exists() {
		return "", fmt.Errorf("%s already holds a cluster; remove it to start over", d.Path)
	}
	base, err := NodeBase(self)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(base, "https://") {
		return "", errors.New("cluster nodes talk over HTTPS: give --advertise https://HOST:PORT")
	}
	if !inPool(pool, base) {
		return "", fmt.Errorf("%s is not one of the pool's nodes", base)
	}
	caKey, caKeyPEM, err := newKey()
	if err != nil {
		return "", err
	}
	ca := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: "Pinion cluster CA", Organization: []string{"Pinion"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(20 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLenZero:        true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		return "", err
	}
	caCert, _ := x509.ParseCertificate(caDER)
	nodeKey, nodeKeyPEM, err := newKey()
	if err != nil {
		return "", err
	}
	tmpl, err := nodeTemplate(base)
	if err != nil {
		return "", err
	}
	nodeDER, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &nodeKey.PublicKey, caKey)
	if err != nil {
		return "", err
	}
	if err := writeFile(d.file("ca.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o644); err != nil {
		return "", err
	}
	if err := writeFile(d.file("ca.key"), caKeyPEM, 0o600); err != nil {
		return "", err
	}
	if err := writeFile(d.file("node.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: nodeDER}), 0o644); err != nil {
		return "", err
	}
	if err := writeFile(d.file("node.key"), nodeKeyPEM, 0o600); err != nil {
		return "", err
	}
	var id [16]byte
	rand.Read(id[:])
	c := Config{ClusterID: hex.EncodeToString(id[:]), Self: base, Pool: pool, Bootstrap: []string{base},
		Groups: o.Groups, Converted: len(o.LocalDrives) > 0, LocalDrives: o.LocalDrives}
	if err := d.save(c); err != nil {
		return "", err
	}
	return d.NewToken()
}

// token is the content of a join token.
type token struct {
	URL         string `json:"u"`
	Fingerprint string `json:"f"` // CA certificate SHA-256
	Secret      string `json:"s"`
	// A token for new nodes of a pool (`pinion join`) also names the nodes
	// that can answer (any of them), the pool request and the drive paths
	// the existing nodes use.
	URLs    []string `json:"us,omitempty"`
	Request string   `json:"r,omitempty"`
	Drives  []string `json:"d,omitempty"`
	// Witness: the machine joins as a witness (no drive).
	Witness bool `json:"w,omitempty"`
}

const tokenPrefix = "pinion-join-"

// NewToken issues a new join token (the previous one stops working). Only
// the node holding the CA key can issue tokens.
func (d Dir) NewToken() (string, error) {
	c, err := d.Load()
	if err != nil {
		return "", err
	}
	caCert, _, err := loadCA(d)
	if err != nil {
		return "", err
	}
	var s [24]byte
	rand.Read(s[:])
	secret := base64.RawURLEncoding.EncodeToString(s[:])
	sum := sha256.Sum256([]byte(secret))
	c.JoinSecret = hex.EncodeToString(sum[:])
	if err := d.save(c); err != nil {
		return "", err
	}
	raw, _ := json.Marshal(token{URL: c.Self, Fingerprint: Fingerprint(caCert.Raw), Secret: secret})
	return tokenPrefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

func parseToken(s string) (token, error) {
	var t token
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(strings.TrimSpace(s), tokenPrefix))
	if err != nil || !strings.HasPrefix(strings.TrimSpace(s), tokenPrefix) || json.Unmarshal(raw, &t) != nil || t.URL == "" || t.Secret == "" {
		return t, errors.New("invalid join token (copy it exactly as `pinion cluster init` or `pinion cluster token` printed it)")
	}
	return t, nil
}

// ---------------------------------------------------------------- join

// JoinRequest is sent by a joining node.
type JoinRequest struct {
	Secret string `json:"secret"`
	Node   string `json:"node"`
	CSR    string `json:"csr"`
	// For a node of a new pool: the request of the token, the node's drive
	// paths and, when Node is empty, its port (the cluster uses the address
	// the request comes from).
	Request string   `json:"request,omitempty"`
	Drives  []string `json:"drives,omitempty"`
	Port    string   `json:"port,omitempty"`
}

// JoinResponse is returned to the joining node.
type JoinResponse struct {
	ClusterID string   `json:"clusterId"`
	CA        string   `json:"ca"`
	Cert      string   `json:"cert"`
	Pool      []string `json:"pool"`
	// For a node of a new pool: the deployment's pool groups, the node's
	// URL and its drive endpoints, and the secrets every node shares (the
	// root credentials sign the internal RPC; the KMS key decrypts SSE).
	Groups       []int    `json:"groups,omitempty"`
	Node         string   `json:"node,omitempty"`
	Drives       []string `json:"drives,omitempty"`
	RootUser     string   `json:"rootUser,omitempty"`
	RootPassword string   `json:"rootPassword,omitempty"`
	KMSSecretKey string   `json:"kmsSecretKey,omitempty"`
	// Witness: the node joined as a witness.
	Witness bool `json:"witness,omitempty"`
}

// JoinPath is the HTTP path of the join endpoint.
const JoinPath = "/pinion/cluster/v1/join"

// Join enrolls this node in the cluster that issued token: it creates a key,
// has the CA node sign its certificate and stores everything in d.
func Join(ctx context.Context, d Dir, tok, self string) (Config, error) {
	if d.Exists() {
		return Config{}, fmt.Errorf("%s already holds a cluster; remove it to join another one", d.Path)
	}
	t, err := parseToken(tok)
	if err != nil {
		return Config{}, err
	}
	base, err := NodeBase(self)
	if err != nil {
		return Config{}, err
	}
	key, keyPEM, err := newKey()
	if err != nil {
		return Config{}, err
	}
	tmpl, err := nodeTemplate(base)
	if err != nil {
		return Config{}, err
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: tmpl.Subject, DNSNames: tmpl.DNSNames, IPAddresses: tmpl.IPAddresses, URIs: tmpl.URIs,
	}, key)
	if err != nil {
		return Config{}, err
	}
	body, _ := json.Marshal(JoinRequest{Secret: t.Secret, Node: base, CSR: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER}))})
	hc := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: pinnedTLS(t.Fingerprint)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.URL+JoinPath, bytes.NewReader(body))
	if err != nil {
		return Config{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return Config{}, fmt.Errorf("contact %s: %w", t.URL, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return Config{}, fmt.Errorf("join refused by %s: %s", t.URL, strings.TrimSpace(string(raw)))
	}
	var jr JoinResponse
	if err := json.Unmarshal(raw, &jr); err != nil {
		return Config{}, err
	}
	if err := writeFile(d.file("ca.crt"), []byte(jr.CA), 0o644); err != nil {
		return Config{}, err
	}
	if err := writeFile(d.file("node.crt"), []byte(jr.Cert), 0o644); err != nil {
		return Config{}, err
	}
	if err := writeFile(d.file("node.key"), keyPEM, 0o600); err != nil {
		return Config{}, err
	}
	c := Config{ClusterID: jr.ClusterID, Self: base, Pool: jr.Pool}
	if err := d.save(c); err != nil {
		return Config{}, err
	}
	return c, nil
}

// HandleJoin validates a join request and signs the node certificate. The
// caller adds the node to the metadata membership.
func (d Dir) HandleJoin(req JoinRequest) (JoinResponse, error) {
	c, err := d.Load()
	if err != nil {
		return JoinResponse{}, err
	}
	sum := sha256.Sum256([]byte(req.Secret))
	if c.JoinSecret == "" || subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(c.JoinSecret)) != 1 {
		return JoinResponse{}, errors.New("invalid join secret (issue a new token with `pinion cluster token`)")
	}
	base, err := NodeBase(req.Node)
	if err != nil {
		return JoinResponse{}, err
	}
	if !inPool(c.Pool, base) {
		return JoinResponse{}, fmt.Errorf("%s is not one of the pool's nodes %v", base, c.Pool)
	}
	block, _ := pem.Decode([]byte(req.CSR))
	if block == nil {
		return JoinResponse{}, errors.New("missing certificate request")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return JoinResponse{}, err
	}
	if err := csr.CheckSignature(); err != nil {
		return JoinResponse{}, err
	}
	caCert, caKey, err := loadCA(d)
	if err != nil {
		return JoinResponse{}, err
	}
	tmpl, err := nodeTemplate(base)
	if err != nil {
		return JoinResponse{}, err
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, csr.PublicKey, caKey)
	if err != nil {
		return JoinResponse{}, err
	}
	return JoinResponse{
		ClusterID: c.ClusterID,
		CA:        string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caCert.Raw})),
		Cert:      string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		Pool:      c.Pool,
	}, nil
}

// ---------------------------------------------------------------- TLS

func (d Dir) caPool() (*x509.CertPool, error) {
	raw, err := os.ReadFile(d.file("ca.crt"))
	if err != nil {
		return nil, err
	}
	p := x509.NewCertPool()
	if !p.AppendCertsFromPEM(raw) {
		return nil, errors.New("corrupt ca.crt")
	}
	return p, nil
}

func (d Dir) nodeCert() (tls.Certificate, error) {
	pair, err := tls.LoadX509KeyPair(d.file("node.crt"), d.file("node.key"))
	if err != nil {
		return pair, err
	}
	// Send the CA with the leaf so joining nodes can pin it.
	if raw, err := os.ReadFile(d.file("ca.crt")); err == nil {
		if b, _ := pem.Decode(raw); b != nil {
			pair.Certificate = append(pair.Certificate, b.Bytes)
		}
	}
	return pair, nil
}

// ServerTLS returns the server TLS configuration of this node: its cluster
// certificate, and client certificates verified against the cluster CA when
// presented (S3 clients do not present one; nodes do).
func (d Dir) ServerTLS() (*tls.Config, error) {
	pair, err := d.nodeCert()
	if err != nil {
		return nil, err
	}
	pool, err := d.caPool()
	if err != nil {
		return nil, err
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair},
		ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: pool}, nil
}

// ClientTLS returns the TLS configuration for calls to other nodes (mutual
// TLS with the node certificate).
func (d Dir) ClientTLS() (*tls.Config, error) {
	pair, err := d.nodeCert()
	if err != nil {
		return nil, err
	}
	pool, err := d.caPool()
	if err != nil {
		return nil, err
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool, Certificates: []tls.Certificate{pair}}, nil
}

// CAFile returns the path of ca.crt (for `pinion alias set --ca`).
func (d Dir) CAFile() string { return d.file("ca.crt") }

// IsNotExist reports whether err means the directory has no cluster.
func IsNotExist(err error) bool { return errors.Is(err, fs.ErrNotExist) }
