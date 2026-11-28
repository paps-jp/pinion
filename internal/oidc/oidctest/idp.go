// SPDX-License-Identifier: MIT OR Apache-2.0

// Package oidctest runs a small OpenID Connect provider for tests: discovery,
// JWKS, token signing with RSA, ECDSA and Ed25519 keys, and an
// authorization code flow with PKCE that logs in a configurable user.
package oidctest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"time"
)

// IdP is a test identity provider.
type IdP struct {
	*httptest.Server
	ClientID string

	mu    sync.Mutex
	rsa   *rsa.PrivateKey
	ec    *ecdsa.PrivateKey
	ed    ed25519.PrivateKey
	kidN  int
	codes map[string]codeGrant
	// User holds the claims of the user who "logs in" at /authorize.
	User map[string]any
	// JWKSFetches counts JWKS downloads.
	JWKSFetches int
}

type codeGrant struct {
	claims                     map[string]any
	challenge, redirect, nonce string
}

// New starts an IdP for clientID.
func New(clientID string) *IdP {
	p := &IdP{ClientID: clientID, codes: map[string]codeGrant{}}
	p.rsa, _ = rsa.GenerateKey(rand.Reader, 2048)
	p.ec, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	_, p.ed, _ = ed25519.GenerateKey(rand.Reader)
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", p.discovery)
	mux.HandleFunc("/jwks", p.jwks)
	mux.HandleFunc("/authorize", p.authorize)
	mux.HandleFunc("/token", p.token)
	p.Server = httptest.NewServer(mux)
	return p
}

// ConfigURL is the discovery URL.
func (p *IdP) ConfigURL() string { return p.URL + "/.well-known/openid-configuration" }

// RotateRSA replaces the RSA key (and its key ID).
func (p *IdP) RotateRSA() {
	k, _ := rsa.GenerateKey(rand.Reader, 2048)
	p.mu.Lock()
	p.rsa = k
	p.kidN++
	p.mu.Unlock()
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (p *IdP) kid(alg string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case strings.HasPrefix(alg, "RS"), strings.HasPrefix(alg, "PS"):
		return "rsa-" + string(rune('a'+p.kidN))
	case strings.HasPrefix(alg, "ES"):
		return "ec"
	}
	return "ed"
}

func (p *IdP) discovery(w http.ResponseWriter, r *http.Request) {
	_ = json.NewEncoder(w).Encode(map[string]any{"issuer": p.URL, "jwks_uri": p.URL + "/jwks",
		"authorization_endpoint": p.URL + "/authorize", "token_endpoint": p.URL + "/token"})
}

func (p *IdP) jwks(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.JWKSFetches++
	rk, ek, ed := p.rsa, p.ec, p.ed
	p.mu.Unlock()
	pad := func(b []byte, n int) []byte { return append(make([]byte, n-len(b)), b...) }
	keys := []map[string]string{
		{"kty": "RSA", "kid": p.kid("RS256"), "use": "sig", "n": b64(rk.N.Bytes()), "e": b64(big.NewInt(int64(rk.E)).Bytes())},
		{"kty": "EC", "kid": "ec", "crv": "P-256", "x": b64(pad(ek.X.Bytes(), 32)), "y": b64(pad(ek.Y.Bytes(), 32))},
		{"kty": "OKP", "kid": "ed", "crv": "Ed25519", "x": b64(ed.Public().(ed25519.PublicKey))},
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
}

// Claims returns standard claims for a subject, valid for an hour.
func (p *IdP) Claims(sub string, extra map[string]any) map[string]any {
	now := time.Now()
	c := map[string]any{"iss": p.URL, "aud": p.ClientID, "sub": sub, "iat": now.Unix(),
		"exp": now.Add(time.Hour).Unix(), "nbf": now.Add(-time.Minute).Unix()}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

// Sign returns a JWT with the claims, signed with alg (RS256, RS384,
// RS512, PS256, ES256 or EdDSA).
func (p *IdP) Sign(alg string, claims map[string]any) string {
	hdr, _ := json.Marshal(map[string]string{"alg": alg, "typ": "JWT", "kid": p.kid(alg)})
	body, _ := json.Marshal(claims)
	signed := b64(hdr) + "." + b64(body)
	p.mu.Lock()
	rk, ek, ed := p.rsa, p.ec, p.ed
	p.mu.Unlock()
	var sig []byte
	digest := func(h crypto.Hash) []byte {
		switch h {
		case crypto.SHA384:
			s := sha512.Sum384([]byte(signed))
			return s[:]
		case crypto.SHA512:
			s := sha512.Sum512([]byte(signed))
			return s[:]
		}
		s := sha256.Sum256([]byte(signed))
		return s[:]
	}
	hashOf := map[string]crypto.Hash{"256": crypto.SHA256, "384": crypto.SHA384, "512": crypto.SHA512}
	switch {
	case strings.HasPrefix(alg, "RS"):
		h := hashOf[alg[2:]]
		sig, _ = rsa.SignPKCS1v15(rand.Reader, rk, h, digest(h))
	case strings.HasPrefix(alg, "PS"):
		h := hashOf[alg[2:]]
		sig, _ = rsa.SignPSS(rand.Reader, rk, h, digest(h), &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
	case alg == "ES256":
		r, s, _ := ecdsa.Sign(rand.Reader, ek, digest(crypto.SHA256))
		sig = append(append(make([]byte, 0, 64), pad32(r)...), pad32(s)...)
	case alg == "EdDSA":
		sig = ed25519.Sign(ed, []byte(signed))
	}
	return signed + "." + b64(sig)
}

func pad32(n *big.Int) []byte {
	b := n.Bytes()
	return append(make([]byte, 32-len(b)), b...)
}

func (p *IdP) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("client_id") != p.ClientID || q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" {
		http.Error(w, "bad authorization request", http.StatusBadRequest)
		return
	}
	code := b64([]byte(time.Now().String()))
	p.mu.Lock()
	user := p.User
	p.codes[code] = codeGrant{claims: user, challenge: q.Get("code_challenge"), redirect: q.Get("redirect_uri"), nonce: q.Get("nonce")}
	p.mu.Unlock()
	u, _ := url.Parse(q.Get("redirect_uri"))
	rq := u.Query()
	rq.Set("code", code)
	rq.Set("state", q.Get("state"))
	u.RawQuery = rq.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

func (p *IdP) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	p.mu.Lock()
	g, ok := p.codes[r.PostForm.Get("code")]
	delete(p.codes, r.PostForm.Get("code"))
	p.mu.Unlock()
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	w.Header().Set("Content-Type", "application/json")
	if !ok || b64(sum[:]) != g.challenge || r.PostForm.Get("redirect_uri") != g.redirect || r.PostForm.Get("client_id") != p.ClientID {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
		return
	}
	extra := map[string]any{"nonce": g.nonce}
	for k, v := range g.claims {
		extra[k] = v
	}
	sub, _ := extra["sub"].(string)
	_ = json.NewEncoder(w).Encode(map[string]string{"id_token": p.Sign("RS256", p.Claims(sub, extra)), "token_type": "Bearer"})
}
