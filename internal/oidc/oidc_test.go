// SPDX-License-Identifier: MIT OR Apache-2.0

package oidc_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/oidc"
	"github.com/paps-jp/pinion/internal/oidc/oidctest"
)

func TestVerifyAlgorithmsAndClaims(t *testing.T) {
	idp := oidctest.New("pinion")
	defer idp.Close()
	p := oidc.New(oidc.Config{ConfigURL: idp.ConfigURL(), ClientID: "pinion"})
	ctx := context.Background()
	for _, alg := range []string{"RS256", "RS384", "RS512", "PS256", "ES256", "EdDSA"} {
		c, err := p.Verify(ctx, idp.Sign(alg, idp.Claims("alice", map[string]any{"policy": "readonly,diagnostics"})), "")
		if err != nil {
			t.Fatalf("%s: %v", alg, err)
		}
		if got := p.Policies(c); strings.Join(got, "|") != "readonly|diagnostics" {
			t.Fatalf("%s: policies %v", alg, got)
		}
	}
	// A list-valued claim and the audience as a list.
	c, err := p.Verify(ctx, idp.Sign("ES256", idp.Claims("bob", map[string]any{"aud": []string{"other", "pinion"}, "policy": []string{"readwrite"}})), "")
	if err != nil || strings.Join(p.Policies(c), ",") != "readwrite" {
		t.Fatalf("list claims: %v %v", err, c)
	}

	bad := map[string]string{
		"expired":     idp.Sign("RS256", idp.Claims("a", map[string]any{"exp": time.Now().Add(-2 * time.Minute).Unix()})),
		"not yet":     idp.Sign("RS256", idp.Claims("a", map[string]any{"nbf": time.Now().Add(5 * time.Minute).Unix()})),
		"audience":    idp.Sign("RS256", idp.Claims("a", map[string]any{"aud": "someone-else"})),
		"issuer":      idp.Sign("RS256", idp.Claims("a", map[string]any{"iss": "https://evil.example"})),
		"no exp":      idp.Sign("RS256", idp.Claims("a", map[string]any{"exp": nil})),
		"garbage":     "not.a.token",
		"two parts":   "a.b",
		"none alg":    "eyJhbGciOiJub25lIn0." + strings.Split(idp.Sign("RS256", idp.Claims("a", nil)), ".")[1] + ".",
		"hmac alg":    "eyJhbGciOiJIUzI1NiJ9." + strings.Split(idp.Sign("RS256", idp.Claims("a", nil)), ".")[1] + ".c2ln",
		"unknown kid": "eyJhbGciOiJSUzI1NiIsImtpZCI6Im5vcGUifQ." + strings.Split(idp.Sign("RS256", idp.Claims("a", nil)), ".")[1] + ".c2ln",
	}
	// A valid signature over different claims.
	good := strings.Split(idp.Sign("RS256", idp.Claims("a", nil)), ".")
	other := strings.Split(idp.Sign("RS256", idp.Claims("root", map[string]any{"policy": "consoleAdmin"})), ".")
	bad["swapped body"] = good[0] + "." + other[1] + "." + good[2]
	for name, tok := range bad {
		if _, err := p.Verify(ctx, tok, ""); !errors.Is(err, oidc.ErrInvalidToken) {
			t.Errorf("%s: want ErrInvalidToken, got %v", name, err)
		}
	}
	// A token from another provider with the same issuer URL is rejected.
	other2 := oidctest.New("pinion")
	defer other2.Close()
	if _, err := p.Verify(ctx, other2.Sign("RS256", idp.Claims("a", nil)), ""); !errors.Is(err, oidc.ErrInvalidToken) {
		t.Errorf("foreign key: %v", err)
	}
	// Nonce check.
	tok := idp.Sign("RS256", idp.Claims("a", map[string]any{"nonce": "n1"}))
	if _, err := p.Verify(ctx, tok, "n2"); !errors.Is(err, oidc.ErrInvalidToken) {
		t.Errorf("nonce mismatch accepted: %v", err)
	}
	if _, err := p.Verify(ctx, tok, "n1"); err != nil {
		t.Errorf("nonce: %v", err)
	}
}

func TestKeyRotation(t *testing.T) {
	idp := oidctest.New("pinion")
	defer idp.Close()
	p := oidc.New(oidc.Config{ConfigURL: idp.ConfigURL(), ClientID: "pinion"})
	ctx := context.Background()
	if _, err := p.Verify(ctx, idp.Sign("RS256", idp.Claims("a", nil)), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Verify(ctx, idp.Sign("EdDSA", idp.Claims("a", nil)), ""); err != nil {
		t.Fatal(err)
	}
	if idp.JWKSFetches != 1 {
		t.Fatalf("JWKS fetched %d times, want 1 (cached)", idp.JWKSFetches)
	}
	idp.RotateRSA()
	// The new key ID is unknown, but the cache is younger than 10 s: the
	// provider does not refetch yet (protection against key-ID floods).
	if _, err := p.Verify(ctx, idp.Sign("RS256", idp.Claims("a", nil)), ""); err == nil {
		t.Fatal("verified with a key that was not fetched")
	}
	oidc.SetClock(p, func() time.Time { return time.Now().Add(11 * time.Second) })
	if _, err := p.Verify(ctx, idp.Sign("RS256", idp.Claims("a", nil)), ""); err != nil {
		t.Fatalf("after rotation: %v", err)
	}
}

func TestRolePolicy(t *testing.T) {
	idp := oidctest.New("pinion")
	defer idp.Close()
	p := oidc.New(oidc.Config{ConfigURL: idp.ConfigURL(), ClientID: "pinion", RolePolicy: "readonly"})
	c, err := p.Verify(context.Background(), idp.Sign("RS256", idp.Claims("a", map[string]any{"policy": "consoleAdmin"})), "")
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Policies(c); len(got) != 1 || got[0] != "readonly" {
		t.Fatalf("role policy: %v", got)
	}
}
