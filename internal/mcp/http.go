// SPDX-License-Identifier: MIT OR Apache-2.0

package mcp

import (
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// Path is where the S3 port serves MCP over Streamable HTTP. It lives under
// /pinion/ because "mcp" is a valid bucket name.
const Path = "/pinion/mcp"

// bearerPrefix starts the bearer tokens made by `pinion mcp token`.
const bearerPrefix = "pnmcp_"

// EncodeBearer packs temporary credentials into a bearer token.
func EncodeBearer(accessKey, secretKey, sessionToken string) string {
	return bearerPrefix + base64.RawURLEncoding.EncodeToString([]byte(accessKey+"\n"+secretKey+"\n"+sessionToken))
}

// DecodeBearer unpacks a bearer token.
func DecodeBearer(tok string) (accessKey, secretKey, sessionToken string, err error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(tok, bearerPrefix))
	parts := strings.Split(string(raw), "\n")
	if !strings.HasPrefix(tok, bearerPrefix) || err != nil || len(parts) != 3 || parts[0] == "" || parts[2] == "" {
		return "", "", "", errors.New("not a Pinion MCP token (create one with `pinion mcp token ALIAS`)")
	}
	return parts[0], parts[1], parts[2], nil
}

// ServeHTTP answers one Streamable HTTP request: a POSTed JSON-RPC message
// gets a JSON response (202 for notifications). The server never opens a
// stream of its own, so GET and DELETE are refused.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request, body io.Reader) {
	if o := r.Header.Get("Origin"); o != "" {
		u, err := url.Parse(o)
		if err != nil || !strings.EqualFold(u.Host, r.Host) {
			http.Error(w, "cross-origin MCP requests are refused", http.StatusForbidden)
			return
		}
	}
	if v := r.Header.Get("MCP-Protocol-Version"); v != "" && !slices.Contains(protocolVersions, v) {
		http.Error(w, "unsupported MCP-Protocol-Version "+v, http.StatusBadRequest)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "use POST (this server does not open server-sent event streams)", http.StatusMethodNotAllowed)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(body, 16<<20))
	if err != nil {
		http.Error(w, "could not read the request", http.StatusBadRequest)
		return
	}
	out := s.HandleMessage(r.Context(), raw)
	if out == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(out)
}
