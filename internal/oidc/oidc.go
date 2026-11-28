// SPDX-License-Identifier: MIT OR Apache-2.0

// Package oidc verifies OpenID Connect ID tokens (standard library only):
// provider discovery, JWKS with key rotation, JWS signatures (RS256/384/512,
// PS256/384/512, ES256/384/512, EdDSA) and the iss, aud, exp and nbf
// claims. It also builds authorization-code + PKCE logins for the console.
package oidc

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Config configures a provider (PINION_IDENTITY_OPENID_* / MINIO_IDENTITY_OPENID_*).
type Config struct {
	ConfigURL    string // https://issuer/.well-known/openid-configuration
	ClientID     string // expected audience
	ClientSecret string // for the console login
	// ClaimName holds the policy names (default "policy").
	ClaimName string
	// RolePolicy, when set, grants these policies to every valid token
	// instead of reading ClaimName.
	RolePolicy string
	Scopes     []string
	// RedirectURI is the console callback (https://console/api/oidc/callback).
	RedirectURI string
	// UserClaim names the session (default preferred_username, then email, sub).
	UserClaim string
	HTTP      *http.Client
}

type discovery struct {
	Issuer        string `json:"issuer"`
	JWKSURI       string `json:"jwks_uri"`
	AuthEndpoint  string `json:"authorization_endpoint"`
	TokenEndpoint string `json:"token_endpoint"`
}

// Provider verifies tokens of one issuer.
type Provider struct {
	cfg Config

	mu      sync.Mutex
	disc    *discovery
	keys    map[string]crypto.PublicKey
	fetched time.Time
	now     func() time.Time
}

// ErrInvalidToken reports a token that failed verification.
var ErrInvalidToken = errors.New("invalid web identity token")

// New returns a provider; discovery happens on first use.
func New(cfg Config) *Provider {
	if cfg.ClaimName == "" {
		cfg.ClaimName = "policy"
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{"openid", "profile", "email"}
	}
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{Timeout: 10 * time.Second}
	}
	return &Provider{cfg: cfg, keys: map[string]crypto.PublicKey{}, now: time.Now}
}

// Config returns the configuration.
func (p *Provider) Config() Config { return p.cfg }

func (p *Provider) getJSON(ctx context.Context, u string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := p.cfg.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: HTTP %d", u, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(v)
}

func (p *Provider) discover(ctx context.Context) (*discovery, error) {
	p.mu.Lock()
	d := p.disc
	p.mu.Unlock()
	if d != nil {
		return d, nil
	}
	var nd discovery
	if err := p.getJSON(ctx, p.cfg.ConfigURL, &nd); err != nil {
		return nil, fmt.Errorf("OpenID discovery: %w", err)
	}
	if nd.Issuer == "" || nd.JWKSURI == "" {
		return nil, errors.New("OpenID discovery: issuer or jwks_uri missing")
	}
	p.mu.Lock()
	p.disc = &nd
	p.mu.Unlock()
	return &nd, nil
}

type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

func b64(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

func (k jwk) key() (crypto.PublicKey, error) {
	switch k.Kty {
	case "RSA":
		n, err1 := b64(k.N)
		e, err2 := b64(k.E)
		if err1 != nil || err2 != nil || len(n) == 0 || len(e) == 0 {
			return nil, errors.New("bad RSA key")
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}, nil
	case "EC":
		var c elliptic.Curve
		switch k.Crv {
		case "P-256":
			c = elliptic.P256()
		case "P-384":
			c = elliptic.P384()
		case "P-521":
			c = elliptic.P521()
		default:
			return nil, fmt.Errorf("unsupported curve %q", k.Crv)
		}
		x, err1 := b64(k.X)
		y, err2 := b64(k.Y)
		if err1 != nil || err2 != nil {
			return nil, errors.New("bad EC key")
		}
		return &ecdsa.PublicKey{Curve: c, X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}, nil
	case "OKP":
		x, err := b64(k.X)
		if err != nil || k.Crv != "Ed25519" || len(x) != ed25519.PublicKeySize {
			return nil, errors.New("bad OKP key")
		}
		return ed25519.PublicKey(x), nil
	}
	return nil, fmt.Errorf("unsupported key type %q", k.Kty)
}

// refreshKeys fetches the JWKS (at most every 10 seconds).
func (p *Provider) refreshKeys(ctx context.Context, d *discovery) error {
	p.mu.Lock()
	if p.now().Sub(p.fetched) < 10*time.Second && len(p.keys) > 0 {
		p.mu.Unlock()
		return nil
	}
	p.mu.Unlock()
	var set struct {
		Keys []jwk `json:"keys"`
	}
	if err := p.getJSON(ctx, d.JWKSURI, &set); err != nil {
		return fmt.Errorf("JWKS: %w", err)
	}
	keys := map[string]crypto.PublicKey{}
	for _, k := range set.Keys {
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		if pk, err := k.key(); err == nil {
			keys[k.Kid] = pk
		}
	}
	p.mu.Lock()
	p.keys, p.fetched = keys, p.now()
	p.mu.Unlock()
	return nil
}

// Claims are the verified claims of a token.
type Claims map[string]any

// String returns a string claim.
func (c Claims) String(name string) string {
	s, _ := c[name].(string)
	return s
}

// Strings returns a claim that is a string, a comma-separated string or a
// list of strings.
func (c Claims) Strings(name string) []string {
	var out []string
	switch v := c[name].(type) {
	case string:
		for _, s := range strings.Split(v, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok && s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func (c Claims) time(name string) (time.Time, bool) {
	switch v := c[name].(type) {
	case float64:
		return time.Unix(int64(v), 0), true
	case json.Number:
		n, err := v.Int64()
		return time.Unix(n, 0), err == nil
	}
	return time.Time{}, false
}

// Expiry returns the exp claim.
func (c Claims) Expiry() time.Time {
	t, _ := c.time("exp")
	return t
}

// UserName returns a display name for the session.
func (c Claims) UserName(claim string) string {
	for _, n := range []string{claim, "preferred_username", "email", "sub"} {
		if n != "" {
			if v := c.String(n); v != "" {
				return v
			}
		}
	}
	return ""
}

func hashFor(alg string) (crypto.Hash, func() hash.Hash) {
	switch alg[2:] {
	case "384":
		return crypto.SHA384, sha512.New384
	case "512":
		return crypto.SHA512, sha512.New
	}
	return crypto.SHA256, sha256.New
}

func verifySig(alg string, key crypto.PublicKey, signed, sig []byte) error {
	switch {
	case alg == "EdDSA":
		k, ok := key.(ed25519.PublicKey)
		if !ok || !ed25519.Verify(k, signed, sig) {
			return ErrInvalidToken
		}
		return nil
	case strings.HasPrefix(alg, "RS"), strings.HasPrefix(alg, "PS"):
		k, ok := key.(*rsa.PublicKey)
		if !ok {
			return ErrInvalidToken
		}
		ch, hf := hashFor(alg)
		h := hf()
		h.Write(signed)
		var err error
		if alg[0] == 'R' {
			err = rsa.VerifyPKCS1v15(k, ch, h.Sum(nil), sig)
		} else {
			err = rsa.VerifyPSS(k, ch, h.Sum(nil), sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
		}
		if err != nil {
			return ErrInvalidToken
		}
		return nil
	case strings.HasPrefix(alg, "ES"):
		k, ok := key.(*ecdsa.PublicKey)
		if !ok {
			return ErrInvalidToken
		}
		_, hf := hashFor(alg)
		h := hf()
		h.Write(signed)
		n := (k.Curve.Params().BitSize + 7) / 8
		if len(sig) != 2*n {
			return ErrInvalidToken
		}
		r, s := new(big.Int).SetBytes(sig[:n]), new(big.Int).SetBytes(sig[n:])
		if !ecdsa.Verify(k, h.Sum(nil), r, s) {
			return ErrInvalidToken
		}
		return nil
	}
	return fmt.Errorf("%w: unsupported algorithm %q", ErrInvalidToken, alg)
}

const leeway = time.Minute

// Verify checks a JWT and returns its claims. nonce, when not empty, must
// match the nonce claim (console logins).
func (p *Provider) Verify(ctx context.Context, raw, nonce string) (Claims, error) {
	d, err := p.discover(ctx)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("%w: not a JWS compact token", ErrInvalidToken)
	}
	hb, err1 := b64(parts[0])
	pb, err2 := b64(parts[1])
	sig, err3 := b64(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return nil, fmt.Errorf("%w: bad base64", ErrInvalidToken)
	}
	var hdr struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(hb, &hdr); err != nil || hdr.Alg == "" || hdr.Alg == "none" || strings.HasPrefix(hdr.Alg, "HS") {
		return nil, fmt.Errorf("%w: unacceptable algorithm %q", ErrInvalidToken, hdr.Alg)
	}
	key, err := p.findKey(ctx, d, hdr.Kid)
	if err != nil {
		return nil, err
	}
	if err := verifySig(hdr.Alg, key, []byte(parts[0]+"."+parts[1]), sig); err != nil {
		return nil, err
	}
	var c Claims
	dec := json.NewDecoder(strings.NewReader(string(pb)))
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%w: bad claims", ErrInvalidToken)
	}
	if c.String("iss") != d.Issuer {
		return nil, fmt.Errorf("%w: issuer %q is not %q", ErrInvalidToken, c.String("iss"), d.Issuer)
	}
	if p.cfg.ClientID != "" {
		ok := false
		for _, a := range c.Strings("aud") {
			if a == p.cfg.ClientID {
				ok = true
			}
		}
		if !ok && c.String("azp") != p.cfg.ClientID {
			return nil, fmt.Errorf("%w: audience does not include %q", ErrInvalidToken, p.cfg.ClientID)
		}
	}
	now := p.now()
	exp, ok := c.time("exp")
	if !ok || !now.Before(exp.Add(leeway)) {
		return nil, fmt.Errorf("%w: expired", ErrInvalidToken)
	}
	if nbf, ok := c.time("nbf"); ok && now.Add(leeway).Before(nbf) {
		return nil, fmt.Errorf("%w: not valid yet", ErrInvalidToken)
	}
	if nonce != "" && c.String("nonce") != nonce {
		return nil, fmt.Errorf("%w: nonce mismatch", ErrInvalidToken)
	}
	return c, nil
}

func (p *Provider) findKey(ctx context.Context, d *discovery, kid string) (crypto.PublicKey, error) {
	lookup := func() (crypto.PublicKey, bool) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if k, ok := p.keys[kid]; ok {
			return k, true
		}
		if kid == "" && len(p.keys) == 1 {
			for _, k := range p.keys {
				return k, true
			}
		}
		return nil, false
	}
	if k, ok := lookup(); ok {
		return k, nil
	}
	// Unknown key ID: the provider may have rotated its keys.
	if err := p.refreshKeys(ctx, d); err != nil {
		return nil, err
	}
	if k, ok := lookup(); ok {
		return k, nil
	}
	return nil, fmt.Errorf("%w: unknown signing key %q", ErrInvalidToken, kid)
}

// Policies returns the policy names a token grants.
func (p *Provider) Policies(c Claims) []string {
	if p.cfg.RolePolicy != "" {
		return Claims{"p": p.cfg.RolePolicy}.Strings("p")
	}
	return c.Strings(p.cfg.ClaimName)
}

// ---------------------------------------------------------------- login

// AuthURL returns the authorization endpoint URL of a login. redirect
// overrides Config.RedirectURI when not empty.
func (p *Provider) AuthURL(ctx context.Context, redirect, state, nonce, challenge string) (string, error) {
	if redirect == "" {
		redirect = p.cfg.RedirectURI
	}
	d, err := p.discover(ctx)
	if err != nil {
		return "", err
	}
	if d.AuthEndpoint == "" {
		return "", errors.New("the provider has no authorization_endpoint")
	}
	q := url.Values{"response_type": {"code"}, "client_id": {p.cfg.ClientID}, "redirect_uri": {redirect},
		"scope": {strings.Join(p.cfg.Scopes, " ")}, "state": {state}, "nonce": {nonce},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"}}
	sep := "?"
	if strings.Contains(d.AuthEndpoint, "?") {
		sep = "&"
	}
	return d.AuthEndpoint + sep + q.Encode(), nil
}

// Exchange redeems an authorization code for an ID token (redirect as in
// AuthURL).
func (p *Provider) Exchange(ctx context.Context, redirect, code, verifier string) (string, error) {
	if redirect == "" {
		redirect = p.cfg.RedirectURI
	}
	d, err := p.discover(ctx)
	if err != nil {
		return "", err
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect},
		"client_id": {p.cfg.ClientID}, "code_verifier": {verifier}}
	if p.cfg.ClientSecret != "" {
		form.Set("client_secret", p.cfg.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := p.cfg.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
		Desc    string `json:"error_description"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return "", fmt.Errorf("token endpoint: %w", err)
	}
	if out.Error != "" || out.IDToken == "" {
		return "", fmt.Errorf("token endpoint: %s %s", out.Error, out.Desc)
	}
	return out.IDToken, nil
}

// Challenge returns the S256 PKCE challenge of a verifier.
func Challenge(verifier string) string {
	s := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(s[:])
}
