// SPDX-License-Identifier: MIT OR Apache-2.0

package console

import (
	"crypto/subtle"
	"net/http"
	"net/url"
	"time"

	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/oidc"
)

// Single sign-on: the console runs the authorization code flow with PKCE,
// state and nonce, verifies the ID token and turns it into temporary (STS)
// credentials, exactly like AssumeRoleWithWebIdentity. The browser never
// sees the keys.

const (
	oidcCookie = "pinion_oidc"
	oidcTTL    = 10 * time.Minute
)

type pendingLogin struct {
	verifier, nonce, redirect string
	expires                   time.Time
}

func (h *Handler) redirectURI(r *http.Request) string {
	if u := h.OIDC.Config().RedirectURI; u != "" {
		return u
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host + "/api/oidc/callback"
}

func (h *Handler) oidcLogin(w http.ResponseWriter, r *http.Request) {
	state, nonce, verifier := newToken(), newToken(), newToken()+newToken()
	redirect := h.redirectURI(r)
	u, err := h.OIDC.AuthURL(r.Context(), redirect, state, nonce, oidc.Challenge(verifier))
	if err != nil {
		h.Log.Warn("OpenID login failed", "err", err)
		http.Error(w, "The OpenID provider is not available: "+err.Error(), http.StatusBadGateway)
		return
	}
	h.mu.Lock()
	now := time.Now()
	for k, p := range h.pending {
		if now.After(p.expires) {
			delete(h.pending, k)
		}
	}
	if len(h.pending) > 10000 {
		clear(h.pending)
	}
	h.pending[state] = &pendingLogin{verifier: verifier, nonce: nonce, redirect: redirect, expires: now.Add(oidcTTL)}
	h.mu.Unlock()
	// Lax: the callback is a top-level navigation from the provider's site.
	http.SetCookie(w, &http.Cookie{Name: oidcCookie, Value: state, Path: "/api/oidc/", HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil, MaxAge: int(oidcTTL.Seconds())})
	http.Redirect(w, r, u, http.StatusFound)
}

func loginError(w http.ResponseWriter, r *http.Request, msg string) {
	http.Redirect(w, r, "/?login_error="+url.QueryEscape(msg)+"#/login", http.StatusFound)
}

func (h *Handler) oidcCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	http.SetCookie(w, &http.Cookie{Name: oidcCookie, Value: "", Path: "/api/oidc/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	if e := q.Get("error"); e != "" {
		loginError(w, r, "The identity provider refused the login: "+e+" "+q.Get("error_description"))
		return
	}
	c, err := r.Cookie(oidcCookie)
	state := q.Get("state")
	if err != nil || state == "" || subtle.ConstantTimeCompare([]byte(c.Value), []byte(state)) != 1 {
		loginError(w, r, "The login state does not match; start the login again.")
		return
	}
	h.mu.Lock()
	p := h.pending[state]
	delete(h.pending, state)
	h.mu.Unlock()
	if p == nil || time.Now().After(p.expires) {
		loginError(w, r, "The login expired; start it again.")
		return
	}
	raw, err := h.OIDC.Exchange(r.Context(), p.redirect, q.Get("code"), p.verifier)
	if err != nil {
		h.Log.Warn("OpenID code exchange failed", "err", err)
		loginError(w, r, "The identity provider did not return a token: "+err.Error())
		return
	}
	claims, err := h.OIDC.Verify(r.Context(), raw, p.nonce)
	if err != nil {
		h.Log.Warn("OpenID token rejected", "err", err)
		loginError(w, r, err.Error())
		return
	}
	var policies []string
	for _, n := range h.OIDC.Policies(claims) {
		if h.IAM.PolicyExists(n) {
			policies = append(policies, n)
		}
	}
	if len(policies) == 0 {
		loginError(w, r, "Your account has no Pinion policy; ask an administrator to add one to the \""+h.OIDC.Config().ClaimName+"\" claim.")
		return
	}
	name := claims.UserName(h.OIDC.Config().UserClaim)
	sess, sk, token, err := h.IAM.IssueSession(iam.Session{Policies: policies, Subject: claims.String("sub"),
		Issuer: claims.String("iss"), Name: name}, sessionTTL)
	if err != nil {
		loginError(w, r, err.Error())
		return
	}
	admin := false
	if id, err := h.IAM.SessionIdentity(sess.AccessKey, token); err == nil {
		admin = h.IAM.Authorize(id, iam.Request{Action: "admin:ListUsers", Resource: "arn:pinion:admin:::*"}) == iam.Allow
	}
	tok := newToken()
	h.mu.Lock()
	h.sessions[tok] = &session{AccessKey: sess.AccessKey, SecretKey: sk, SessionToken: token, Name: name,
		Admin: admin, Expires: sess.Expires}
	h.mu.Unlock()
	h.Log.Info("console single sign-on", "user", name, "subject", sess.Subject, "policies", policies)
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: tok, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: r.TLS != nil, MaxAge: int(time.Until(sess.Expires).Seconds())})
	http.Redirect(w, r, "/#/buckets", http.StatusFound)
}
