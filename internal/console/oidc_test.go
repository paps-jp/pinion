// SPDX-License-Identifier: MIT OR Apache-2.0

package console_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/paps-jp/pinion/internal/console"
	"github.com/paps-jp/pinion/internal/oidc"
	"github.com/paps-jp/pinion/internal/oidc/oidctest"
	"github.com/paps-jp/pinion/internal/server"
)

func TestConsoleSingleSignOn(t *testing.T) {
	idp := oidctest.New("console")
	defer idp.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	prov := oidc.New(oidc.Config{ConfigURL: idp.ConfigURL(), ClientID: "console"})
	inst, err := server.New(context.Background(), server.Config{
		Drives: []string{t.TempDir()}, RootUser: rootUser, RootPassword: rootPass, Region: "us-east-1", Log: log, OIDC: prov,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := console.New(inst.Handler, inst.IAM, "us-east-1", log)
	h.OIDC = prov
	ts := httptest.NewServer(h)
	defer ts.Close()

	// Root creates a bucket for the SSO user to see.
	admin := newBrowser(t, ts.URL)
	admin.ok("POST", "/login", map[string]string{"accessKey": rootUser, "secretKey": rootPass})
	admin.ok("POST", "/buckets", map[string]any{"name": "team-data"})

	b := newBrowser(t, ts.URL)
	if _, out := b.call("GET", "/oidc", nil, false); out["enabled"] != true {
		t.Fatalf("oidc not advertised: %v", out)
	}
	login := func(claims map[string]any) *http.Response {
		idp.User = claims
		resp, err := b.c.Get(ts.URL + "/api/oidc/login")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	// The flow ends on the console with a session (redirects followed).
	resp := login(map[string]any{"sub": "u-1", "preferred_username": "alice", "policy": "readonly"})
	if resp.Request.URL.Path != "/" || resp.Request.URL.Query().Get("login_error") != "" {
		t.Fatalf("login ended at %s", resp.Request.URL)
	}
	_, me := b.call("GET", "/session", nil, false)
	if me["user"] != "alice" || me["sso"] != true || me["admin"] != false {
		t.Fatalf("session: %v", me)
	}
	// The session uses temporary credentials with the token's policy.
	if _, out := b.call("GET", "/buckets", nil, false); !strings.Contains(fmt.Sprint(out), "team-data") {
		t.Fatalf("buckets: %v", out)
	}
	if code, _ := b.call("POST", "/buckets", map[string]any{"name": "alice-new"}, true); code != http.StatusForbidden {
		t.Fatalf("readonly user created a bucket: %d", code)
	}
	b.ok("POST", "/logout", nil)

	// A user without a Pinion policy is sent back with an error.
	resp = login(map[string]any{"sub": "u-2", "preferred_username": "mallory", "policy": "nothing"})
	if !strings.Contains(resp.Request.URL.Query().Get("login_error"), "no Pinion policy") {
		t.Fatalf("no policy: %s", resp.Request.URL)
	}
	// A callback with a state that was never issued is refused.
	c2 := newBrowser(t, ts.URL)
	r2, err := c2.c.Get(ts.URL + "/api/oidc/callback?code=x&state=forged")
	if err != nil {
		t.Fatal(err)
	}
	r2.Body.Close()
	if !strings.Contains(r2.Request.URL.Query().Get("login_error"), "state") {
		t.Fatalf("forged state: %s", r2.Request.URL)
	}
	// An admin policy gives an admin session.
	resp = login(map[string]any{"sub": "u-3", "email": "ops@example.com", "policy": []string{"consoleAdmin"}})
	_, me = b.call("GET", "/session", nil, false)
	if me["user"] != "ops@example.com" || me["admin"] != true {
		t.Fatalf("admin session: %v (%s)", me, resp.Request.URL)
	}
}
