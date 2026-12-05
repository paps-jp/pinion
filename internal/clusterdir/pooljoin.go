// SPDX-License-Identifier: MIT OR Apache-2.0

package clusterdir

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/version"
)

// A new pool's nodes join with `pinion join TOKEN`: the token comes from a
// pool request made on a running node (`pinion cluster add`, the Console)
// and is accepted by any node of the deployment, which holds the CA in the
// cluster metadata. The joining node needs no address: the cluster takes
// the one its request comes from.

// pinnedTLS trusts exactly the CA whose certificate has fingerprint fp.
func pinnedTLS(fp string) *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, // verified below against the pinned CA
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			pool := x509.NewCertPool()
			var ca *x509.Certificate
			for _, der := range raw {
				if Fingerprint(der) == fp {
					ca, _ = x509.ParseCertificate(der)
				}
			}
			if ca == nil || len(raw) == 0 {
				return errors.New("the server is not part of the cluster named in the token (CA fingerprint mismatch)")
			}
			pool.AddCert(ca)
			leaf, err := x509.ParseCertificate(raw[0])
			if err != nil {
				return err
			}
			_, err = leaf.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
			return err
		},
	}
}

// CAFiles returns the CA certificate and key (PEM) of the node that ran
// `cluster init`.
func (d Dir) CAFiles() (certPEM, keyPEM []byte, err error) {
	if certPEM, err = os.ReadFile(d.file("ca.crt")); err != nil {
		return nil, nil, err
	}
	if keyPEM, err = os.ReadFile(d.file("ca.key")); err != nil {
		return nil, nil, err
	}
	return certPEM, keyPEM, nil
}

// CACert returns the CA certificate (PEM).
func (d Dir) CACert() ([]byte, error) { return os.ReadFile(d.file("ca.crt")) }

// SignCSR issues the certificate of node base (scheme://host:port) for the
// key of a certificate request, with the CA given in PEM.
func SignCSR(caCertPEM, caKeyPEM []byte, csrPEM, base string) (string, error) {
	cb, _ := pem.Decode(caCertPEM)
	kb, _ := pem.Decode(caKeyPEM)
	if cb == nil || kb == nil {
		return "", errors.New("corrupt cluster CA")
	}
	caCert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return "", err
	}
	caKey, err := x509.ParseECPrivateKey(kb.Bytes)
	if err != nil {
		return "", err
	}
	block, _ := pem.Decode([]byte(csrPEM))
	if block == nil {
		return "", errors.New("missing certificate request")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return "", err
	}
	if err := csr.CheckSignature(); err != nil {
		return "", err
	}
	tmpl, err := nodeTemplate(base)
	if err != nil {
		return "", err
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, csr.PublicKey, caKey)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), nil
}

// NewPoolToken makes the token of a pool request: urls are the nodes that
// accept the join (the first is tried first), drives the drive paths the
// new nodes use unless told otherwise.
func NewPoolToken(urls []string, caCertPEM []byte, request, secret string, drives []string) (string, error) {
	cb, _ := pem.Decode(caCertPEM)
	if cb == nil || len(urls) == 0 {
		return "", errors.New("corrupt cluster CA or no node")
	}
	raw, _ := json.Marshal(token{URL: urls[0], URLs: urls, Fingerprint: Fingerprint(cb.Bytes), Secret: secret, Request: request, Drives: drives})
	return tokenPrefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

// NewWitnessToken makes the token of a request for a witness: a machine with
// no drive that votes in the metadata group and holds locks.
func NewWitnessToken(urls []string, caCertPEM []byte, request, secret string) (string, error) {
	cb, _ := pem.Decode(caCertPEM)
	if cb == nil || len(urls) == 0 {
		return "", errors.New("corrupt cluster CA or no node")
	}
	raw, _ := json.Marshal(token{URL: urls[0], URLs: urls, Fingerprint: Fingerprint(cb.Bytes), Secret: secret, Request: request, Witness: true})
	return tokenPrefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

// NewSecret returns a random join secret.
func NewSecret() string {
	var s [24]byte
	rand.Read(s[:])
	return base64.RawURLEncoding.EncodeToString(s[:])
}

// TokenInfo is what a join token tells the joining node.
type TokenInfo struct {
	URLs    []string // nodes to ask
	Request string   // pool request ("": a node of the initial pool)
	Drives  []string // suggested drive paths
	Witness bool     // the machine joins as a witness (no drive)
}

// InspectToken decodes a token.
func InspectToken(tok string) (TokenInfo, error) {
	t, err := parseToken(tok)
	if err != nil {
		return TokenInfo{}, err
	}
	urls := t.URLs
	if len(urls) == 0 {
		urls = []string{t.URL}
	}
	return TokenInfo{URLs: urls, Request: t.Request, Drives: t.Drives, Witness: t.Witness}, nil
}

// JoinOptions are the choices of a node joining as part of a new pool.
type JoinOptions struct {
	// Self is the node's URL (https://host:port); empty lets the cluster
	// take the address the request comes from, with Port.
	Self string
	Port string
	// Drives are the node's drive paths (default: the token's).
	Drives []string
}

// JoinPool enrolls this node as a node of a new pool: it gets its
// certificate and the deployment's endpoint list, and records its drives;
// the deployment adds the pool once all its nodes joined and run.
func JoinPool(ctx context.Context, d Dir, tok string, o JoinOptions) (Config, error) {
	if d.Exists() {
		return Config{}, fmt.Errorf("%s already holds a cluster; remove it to join another one", d.Path)
	}
	t, err := parseToken(tok)
	if err != nil {
		return Config{}, err
	}
	if t.Request == "" {
		return Config{}, errors.New("this token joins a node of the initial pool: use `pinion cluster join TOKEN --advertise https://HOST:PORT`")
	}
	if o.Self != "" {
		if o.Self, err = NodeBase(o.Self); err != nil {
			return Config{}, err
		}
		if !strings.HasPrefix(o.Self, "https://") {
			return Config{}, errors.New("cluster nodes talk over HTTPS: give --advertise https://HOST:PORT")
		}
	}
	drives := o.Drives
	if len(drives) == 0 {
		drives = t.Drives
	}
	if t.Witness {
		drives = nil // a witness holds no drive
	} else if len(drives) == 0 {
		return Config{}, errors.New("no drive given (--drives /data{1...4})")
	}
	key, keyPEM, err := newKey()
	if err != nil {
		return Config{}, err
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: "pinion node", Organization: []string{"Pinion cluster node"}}}, key)
	if err != nil {
		return Config{}, err
	}
	body, _ := json.Marshal(JoinRequest{Secret: t.Secret, Node: o.Self, Port: o.Port, Request: t.Request, Drives: drives,
		CSR: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER}))})
	hc := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: pinnedTLS(t.Fingerprint)}}
	urls := t.URLs
	if len(urls) == 0 {
		urls = []string{t.URL}
	}
	var jr JoinResponse
	var last error
	for _, u := range urls {
		if jr, last = postJoin(ctx, hc, u, body); last == nil {
			break
		}
		var refused *refusedError
		if errors.As(last, &refused) {
			return Config{}, last // the cluster answered: another node would say the same
		}
	}
	if last != nil {
		return Config{}, last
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
	if jr.RootUser != "" {
		raw, _ := json.MarshalIndent(Secrets{RootUser: jr.RootUser, RootPassword: jr.RootPassword, KMSSecretKey: jr.KMSSecretKey}, "", "  ")
		if err := writeFile(d.file("secrets.json"), raw, 0o600); err != nil {
			return Config{}, err
		}
	}
	c := Config{ClusterID: jr.ClusterID, Self: jr.Node, Pool: jr.Pool, Groups: jr.Groups, Drives: jr.Drives, Witness: jr.Witness}
	if err := d.save(c); err != nil {
		return Config{}, err
	}
	return c, nil
}

// Secrets are the root credentials and KMS key a node received when it
// joined (secrets.json, readable by the server's user only).
type Secrets struct {
	RootUser     string `json:"rootUser"`
	RootPassword string `json:"rootPassword"`
	KMSSecretKey string `json:"kmsSecretKey,omitempty"`
}

// Secrets returns the secrets received when this node joined (ok false:
// none; the environment or ~/.pinion/credentials.json provide them).
func (d Dir) Secrets() (Secrets, bool, error) {
	raw, err := os.ReadFile(d.file("secrets.json"))
	if err != nil {
		if IsNotExist(err) {
			return Secrets{}, false, nil
		}
		return Secrets{}, false, err
	}
	var s Secrets
	if err := json.Unmarshal(raw, &s); err != nil {
		return Secrets{}, false, fmt.Errorf("%s: %w", d.file("secrets.json"), err)
	}
	return s, true, nil
}

type refusedError struct{ msg string }

func (e *refusedError) Error() string { return e.msg }

func postJoin(ctx context.Context, hc *http.Client, url string, body []byte) (JoinResponse, error) {
	var jr JoinResponse
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+JoinPath, bytes.NewReader(body))
	if err != nil {
		return jr, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return jr, fmt.Errorf("contact %s: %w", url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusBadRequest {
		return jr, &refusedError{msg: fmt.Sprintf("join refused by %s: %s", url, strings.TrimSpace(string(raw)))}
	}
	if resp.StatusCode != http.StatusOK {
		return jr, fmt.Errorf("join failed at %s: %s", url, strings.TrimSpace(string(raw)))
	}
	if err := json.Unmarshal(raw, &jr); err != nil {
		return jr, err
	}
	return jr, nil
}

// SaveTopology records the deployment's endpoint list and pool groups once
// it changed (a pool was added); a node waiting to be added stops waiting.
func (d Dir) SaveTopology(pool []string, groups []int) error {
	c, err := d.Load()
	if err != nil {
		return err
	}
	c.Pool, c.Groups, c.Drives = pool, groups, nil
	return d.save(c)
}

// JoinCommand is the command that joins a machine with token.
func JoinCommand(token string) string { return "pinion join " + token }

// DockerJoin is the `docker run` of a new node with token: the cluster
// directory goes to a named volume so that the container can be recreated,
// and the drives are mounted at the same paths. The image is the version of
// this build, which is the cluster's: release candidates have no "latest"
// tag, and a new node runs the version of the nodes it joins.
func DockerJoin(token string, drives []string) string {
	out := []string{"docker run -d --name pinion --restart unless-stopped --network host --user 0:0 -v pinion:/home/nonroot/.pinion"}
	for _, d := range drives {
		out = append(out, "-v "+d+":"+d)
	}
	out = append(out, DockerImage+":"+version.Version+" join "+token)
	return strings.Join(out, " ")
}

// DockerImage is the published container image, without a tag.
const DockerImage = "ghcr.io/paps-jp/pinion"
