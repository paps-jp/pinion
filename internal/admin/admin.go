// SPDX-License-Identifier: MIT OR Apache-2.0

// Package admin implements Pinion's own admin API (/pinion/admin/v1): JSON
// over HTTPS, authenticated with SigV4 like the S3 API and authorized with
// admin:* IAM actions. The contract is described in openapi.json.
package admin

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	mrand "math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/approval"
	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/lifecycle"
	"github.com/paps-jp/pinion/internal/notify"
	"github.com/paps-jp/pinion/internal/plugin"
	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/textindex"
)

// Prefix is the URL prefix of the admin API.
const Prefix = "/pinion/admin/v1"

//go:embed openapi.json
var openAPI []byte

// OpenAPI returns the OpenAPI document.
func OpenAPI() []byte { return openAPI }

// Handler serves the admin API.
type Handler struct {
	Layer *storage.ClusterLayer
	IAM   *iam.Store
	Log   *slog.Logger
	// Info returns server information for GET /info.
	Info func(ctx context.Context) map[string]any
	// Notify manages notification delivery (optional).
	Notify interface {
		Status() []notify.TargetStatus
		Replay(target string, since time.Time) (int, error)
		RetryDLQ(target string) (int, error)
	}
	// Convert controls the conversion of a MinIO deployment served in
	// place (GET /convert, POST /convert?action=start|pause); nil without a
	// takeover.
	Convert interface {
		Status() any
		Start(rate float64, workers int) error
		Pause() error
	}
	// Lifecycle runs a lifecycle scan on demand (POST /lifecycle/run).
	Lifecycle interface {
		ScanOnce(ctx context.Context, at time.Time) lifecycle.Stats
	}
	// Chaos enables fault injection (nil when disabled).
	Chaos Chaos
	// Replication manages replication targets and queues (optional).
	Replication ReplicationAdmin
	// Backups sets up backups between Pinion servers by code (optional).
	Backups Backups
	// Topology reports this server and the servers it replicates with
	// (GET /topology; optional).
	Topology Topology
	// KMS reports and manages the server-side encryption keys.
	KMS interface {
		Status() map[string]any
		CreateKey(name string) error
	}
	// Cluster manages the nodes of a distributed pool (nil on one node).
	Cluster interface {
		Status(ctx context.Context) map[string]any
		Remove(ctx context.Context, node string) error
		// UpgradeCheck tells whether the nodes can be stopped one at a time
		// now (GET /cluster/upgrade-check).
		UpgradeCheck(ctx context.Context) any
	}

	// PoolRequests asks for the nodes of a new pool, which join with
	// `pinion join TOKEN` (deployments created with `pinion cluster
	// init`).
	// Discover lists the new servers waiting on the network (`pinion join`
	// without a token) and adds them (GET /cluster/discover, POST
	// /cluster/discover/probe and /cluster/discover/adopt).
	Discover Discoverer

	// Relayout turns the pools of a distributed deployment into one pool
	// over every machine (GET/POST/PATCH/DELETE /cluster/relayout).
	Relayout interface {
		Status(ctx context.Context) (any, error)
		Start(ctx context.Context, rate int64, cleanTrash bool, by string) (any, error)
		SetRate(ctx context.Context, rate int64) error
		Cancel(ctx context.Context) error
	}

	PoolRequests interface {
		Request(ctx context.Context, nodes int, drives []string, by string) (any, error)
		// RequestWitness opens a request for a witness: a machine with no
		// drive that votes and holds locks (two machines).
		RequestWitness(ctx context.Context, by string) (any, error)
		RequestStatus(ctx context.Context) any // nil: no open request
		CancelRequest(ctx context.Context) error
		// Defaults reports whether new nodes can join this deployment and
		// the drive paths they use unless told otherwise.
		Defaults() (joinable bool, drives []string)
	}

	// Pools reports the pools of a deployment with several and runs their
	// decommissions (nil: one pool).
	Pools interface {
		Status(ctx context.Context) any
		Decommission(ctx context.Context, index int) error
		Cancel(ctx context.Context, index int) error
	}

	// Approvals gates the write tools of AI agents (optional), and
	// PlanApproval validates and describes a tool call with the
	// requester's rights.
	Approvals *approval.Manager
	// IAMSync waits until the IAM changes made on this node are committed
	// to the cluster (nil on a single node).
	IAMSync func(ctx context.Context) error
	// Plugins reports and reloads the WASM and gRPC plugins (optional).
	Plugins interface {
		Status() []plugin.Status
		Reload(name string) error
	}
	PlanApproval func(ctx context.Context, accessKey, token, tool string, args json.RawMessage) (string, error)
	// Text indexes object contents for text: searches (nil without a
	// search/v1 plugin manager).
	Text *textindex.Feeder

	jobs healJobs
}

type apiError struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

func (e *apiError) Error() string { return e.Code + ": " + e.Message }

func errf(status int, code, hint, format string, args ...any) *apiError {
	return &apiError{Status: status, Code: code, Message: fmt.Sprintf(format, args...), Hint: hint}
}

func mapErr(err error) *apiError {
	var ae *apiError
	switch {
	case errors.As(err, &ae):
		return ae
	case errors.Is(err, iam.ErrNotFound):
		return errf(http.StatusNotFound, "NotFound", "", "%v", err)
	case errors.Is(err, iam.ErrExists):
		return errf(http.StatusConflict, "AlreadyExists", "", "%v", err)
	case errors.Is(err, iam.ErrPolicyInUse):
		return errf(http.StatusConflict, "PolicyInUse", "Detach the policy from every user and group first.", "%v", err)
	case errors.Is(err, iam.ErrBuiltinPolicy):
		return errf(http.StatusBadRequest, "BuiltinPolicy", "Create a policy with a new name instead.", "%v", err)
	case errors.Is(err, iam.ErrInvalid):
		return errf(http.StatusBadRequest, "InvalidRequest", "", "%v", err)
	case errors.Is(err, storage.ErrBucketNotFound):
		return errf(http.StatusNotFound, "NoSuchBucket", "", "%v", err)
	}
	return errf(http.StatusInternalServerError, "InternalError", "Check the server log.", "internal error")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ServeAdmin implements s3.AdminHandler.
func (h *Handler) ServeAdmin(w http.ResponseWriter, r *http.Request, id iam.Identity, body io.Reader, requestID string) {
	w.Header().Set("X-Amz-Request-Id", requestID)
	if h.IAMSync != nil && r.Method != http.MethodGet && changesIAM(r.URL.Path) {
		h.serveIAMChange(w, r, id, body)
		return
	}
	if err := h.route(w, r, id, body); err != nil {
		e := mapErr(err)
		if e.Status >= 500 {
			h.Log.Error("admin API error", "path", r.URL.Path, "err", err, "requestId", requestID)
		}
		writeJSON(w, e.Status, map[string]any{"error": e})
	}
}

// serveIAMChange runs a change of users, groups, policies or service
// accounts in a cluster and answers once it is committed. When another node
// changed the IAM state at the same time, the local store already holds the
// winning state, so the request is simply run again on top of it.
func (h *Handler) serveIAMChange(w http.ResponseWriter, r *http.Request, id iam.Identity, body io.Reader) {
	raw, err := io.ReadAll(io.LimitReader(body, 1<<20+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": errf(http.StatusBadRequest, "InvalidRequest", "", "%v", err)})
		return
	}
	for attempt := 1; ; attempt++ {
		buf := &bufferedResponse{h: w.Header()}
		if err := h.route(buf, r, id, bytes.NewReader(raw)); err != nil {
			e := mapErr(err)
			writeJSON(w, e.Status, map[string]any{"error": e})
			return
		}
		if buf.status < 300 {
			if err := h.IAMSync(r.Context()); err != nil {
				if errors.Is(err, ErrIAMConflict) && attempt < 5 {
					time.Sleep(time.Duration(attempt*attempt*10+mrand.IntN(20)) * time.Millisecond)
					continue
				}
				status, code := http.StatusServiceUnavailable, "NotReplicated"
				if errors.Is(err, ErrIAMConflict) {
					status, code = http.StatusConflict, "ConcurrentChange"
				}
				writeJSON(w, status, map[string]any{"error": errf(status, code, "Repeat the request.", "%v", err)})
				return
			}
		}
		w.WriteHeader(max(buf.status, 200))
		_, _ = w.Write(buf.body.Bytes())
		return
	}
}

// ErrIAMConflict reports an IAM change that lost to a concurrent change
// made on another node of the cluster.
var ErrIAMConflict = errors.New("another node changed users or policies at the same time; repeat the request")

// changesIAM reports admin paths whose non-GET requests change the IAM state.
func changesIAM(path string) bool {
	rest := strings.TrimPrefix(path, Prefix+"/")
	for _, p := range []string{"users", "groups", "policies", "service-accounts", "config/restore"} {
		if rest == p || strings.HasPrefix(rest, p+"/") {
			return true
		}
	}
	return false
}

// bufferedResponse holds a response until the IAM change is replicated.
type bufferedResponse struct {
	h      http.Header
	status int
	body   bytes.Buffer
}

func (b *bufferedResponse) Header() http.Header { return b.h }

func (b *bufferedResponse) WriteHeader(code int) {
	if b.status == 0 {
		b.status = code
	}
}

func (b *bufferedResponse) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	return b.body.Write(p)
}

func (h *Handler) allow(id iam.Identity, action string) error {
	if id.Root {
		return nil
	}
	d := h.IAM.Authorize(id, iam.Request{Action: action, Resource: "arn:pinion:admin:::*"})
	if d == iam.Allow {
		return nil
	}
	return errf(http.StatusForbidden, "AccessDenied",
		"Attach a policy that allows "+action+" (for example the built-in consoleAdmin policy).",
		"%s is not allowed to perform %s", id.Username, action)
}

func decode(body io.Reader, v any) error {
	dec := json.NewDecoder(io.LimitReader(body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return errf(http.StatusBadRequest, "InvalidRequest", "", "invalid JSON body: %v", err)
	}
	return nil
}

func (h *Handler) route(w http.ResponseWriter, r *http.Request, id iam.Identity, body io.Reader) error {
	path := strings.TrimPrefix(r.URL.Path, Prefix)
	if path == r.URL.Path {
		return errf(http.StatusNotFound, "NotFound", "The admin API lives under "+Prefix+".", "unknown admin API version")
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	res, name := parts[0], ""
	if len(parts) > 1 {
		name = strings.Join(parts[1:], "/")
	}
	m := r.Method
	switch {
	case res == "openapi.json" && m == http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		_, err := w.Write(openAPI)
		return err
	case res == "info" && m == http.MethodGet:
		if err := h.allow(id, "admin:ServerInfo"); err != nil {
			return err
		}
		info := map[string]any{}
		if h.Info != nil {
			info = h.Info(r.Context())
		}
		writeJSON(w, http.StatusOK, info)
		return nil
	case res == "plugins":
		if err := h.allow(id, "admin:Plugins"); err != nil {
			return err
		}
		if h.Plugins == nil {
			return errf(http.StatusNotFound, "NoPlugins", "Start the server with PINION_PLUGINS_DIR (or --plugins-dir) pointing at the plugin directories.", "no plugins are configured")
		}
		switch {
		case name == "" && m == http.MethodGet:
			writeJSON(w, http.StatusOK, map[string]any{"plugins": h.Plugins.Status()})
			return nil
		case name == "reload" && m == http.MethodPost:
			if err := h.Plugins.Reload(r.URL.Query().Get("name")); err != nil {
				return errf(http.StatusBadRequest, "PluginLoad", "Check the manifest with `pinion plugin validate`.", "%v", err)
			}
			writeJSON(w, http.StatusOK, map[string]any{"plugins": h.Plugins.Status()})
			return nil
		}
		return errf(http.StatusNotFound, "NotFound", "", "no such plugins endpoint")
	case res == "approvals":
		return h.approvals(w, r, id, name, body)
	case res == "search" && name == "" && m == http.MethodGet:
		return h.search(w, r, id)
	case res == "search" && name == "" && m == http.MethodPost:
		return h.searchPost(w, r, id, body)
	case res == "search" && name == "capabilities" && m == http.MethodGet:
		return h.searchCapabilities(w, r, id)
	case res == "search" && name == "count" && m == http.MethodPost:
		return h.searchCount(w, r, id, body)
	case res == "text-index":
		return h.textIndex(w, r, id, name, body)
	case res == "users":
		return h.users(w, r, id, name, body)
	case res == "groups":
		return h.groups(w, r, id, name, body)
	case res == "policies":
		return h.policies(w, r, id, name, body)
	case res == "service-accounts":
		return h.serviceAccounts(w, r, id, name, body)
	case res == "notify":
		return h.notify(w, r, id, name)
	case res == "lifecycle" && name == "run" && m == http.MethodPost:
		if err := h.allow(id, "admin:Lifecycle"); err != nil {
			return err
		}
		if h.Lifecycle == nil {
			return errf(http.StatusNotImplemented, "NotImplemented", "", "the lifecycle scanner is not running")
		}
		var at time.Time
		if v := r.URL.Query().Get("at"); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				return errf(http.StatusBadRequest, "InvalidRequest", "Use RFC 3339, e.g. 2026-12-01T00:00:00Z.", "invalid at: %v", err)
			}
			at = t
		}
		writeJSON(w, http.StatusOK, h.Lifecycle.ScanOnce(r.Context(), at))
		return nil
	case res == "convert" && name == "":
		return h.convert(w, r, id)
	case res == "heal" && name == "":
		return h.heal(w, r, id, "heal")
	case res == "verify" && name == "" && m == http.MethodPost:
		return h.heal(w, r, id, "verify")
	case res == "pools":
		return h.pools(w, r, id, name)
	case res == "cluster":
		if err := h.allow(id, "admin:Cluster"); err != nil {
			return err
		}
		if h.Cluster == nil {
			return errf(http.StatusNotFound, "NotClustered", "Start the server with http(s)://node/path endpoints or `pinion cluster init`.",
				"this server is a single node")
		}
		switch {
		case name == "" && m == http.MethodGet:
			writeJSON(w, http.StatusOK, h.Cluster.Status(r.Context()))
			return nil
		case name == "upgrade-check" && m == http.MethodGet:
			writeJSON(w, http.StatusOK, h.Cluster.UpgradeCheck(r.Context()))
			return nil
		case name == "add":
			return h.poolRequest(w, r, id)
		case name == "relayout":
			return h.relayout(w, r, id)
		case name == "discover" || strings.HasPrefix(name, "discover/"):
			return h.discover(w, r, id, strings.TrimPrefix(strings.TrimPrefix(name, "discover"), "/"))
		case name == "remove" && m == http.MethodPost:
			node := r.URL.Query().Get("node")
			if node == "" {
				return errf(http.StatusBadRequest, "InvalidRequest", "Pass ?node=https://host:port.", "missing node")
			}
			if err := h.Cluster.Remove(r.Context(), node); err != nil {
				return errf(http.StatusConflict, "ClusterChange", "Check `pinion cluster status`; membership changes need a metadata quorum.", "%v", err)
			}
			w.WriteHeader(http.StatusNoContent)
			return nil
		}
		return errf(http.StatusNotFound, "NotFound", "", "no such cluster endpoint")
	case res == "buckets" && strings.HasSuffix(name, "/quota"):
		return h.quota(w, r, id, strings.TrimSuffix(name, "/quota"), body)
	case res == "replication":
		return h.replication(w, r, id, name, body)
	case res == "backup":
		return h.backups(w, r, id, name, body)
	case res == "topology" && name == "" && m == http.MethodGet:
		return h.topology(w, r, id)
	case res == "kms":
		if err := h.allow(id, "admin:KMS"); err != nil {
			return err
		}
		if h.KMS == nil {
			return errf(http.StatusNotFound, "NotFound", "", "no KMS")
		}
		switch {
		case name == "" && m == http.MethodGet:
			writeJSON(w, http.StatusOK, h.KMS.Status())
			return nil
		case name == "keys" && m == http.MethodPost:
			key := r.URL.Query().Get("name")
			if err := h.KMS.CreateKey(key); err != nil {
				return errf(http.StatusBadRequest, "InvalidRequest", "Set PINION_KMS_SECRET_KEY on the server; key names use letters, digits, '.', '_' and '-'.", "%v", err)
			}
			writeJSON(w, http.StatusCreated, map[string]any{"name": key})
			return nil
		}
		return errf(http.StatusNotFound, "NotFound", "", "no such kms endpoint")
	case res == "chaos" && name == "":
		return h.chaos(w, r, id, body)
	case res == "config" && name == "backup" && m == http.MethodGet:
		return h.backup(w, r, id)
	case res == "config" && name == "restore" && m == http.MethodPost:
		return h.restore(w, r, id, body)
	}
	return errf(http.StatusNotFound, "NotFound", "See "+Prefix+"/openapi.json for the available endpoints.", "no such admin endpoint: %s %s", m, r.URL.Path)
}

// ---------------------------------------------------------------- users

type userReq struct {
	AccessKey string    `json:"accessKey"`
	SecretKey string    `json:"secretKey,omitempty"`
	Policies  []string  `json:"policies,omitempty"`
	Status    *string   `json:"status,omitempty"`
	Set       *[]string `json:"setPolicies,omitempty"`
}

func (h *Handler) users(w http.ResponseWriter, r *http.Request, id iam.Identity, name string, body io.Reader) error {
	switch {
	case name == "" && r.Method == http.MethodGet:
		if err := h.allow(id, "admin:ListUsers"); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"users": h.IAM.ListUsers()})
	case name == "" && r.Method == http.MethodPost:
		if err := h.allow(id, "admin:CreateUser"); err != nil {
			return err
		}
		var req userReq
		if err := decode(body, &req); err != nil {
			return err
		}
		u, err := h.IAM.AddUser(req.AccessKey, req.SecretKey, req.Policies)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, u) // includes the secret, once
	case name != "" && r.Method == http.MethodGet:
		if err := h.allow(id, "admin:GetUser"); err != nil && id.Username != name {
			return err
		}
		u, err := h.IAM.GetUser(name)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, u)
	case name != "" && r.Method == http.MethodPatch:
		if err := h.allow(id, "admin:UpdateUser"); err != nil {
			return err
		}
		var req struct {
			Status    *string   `json:"status,omitempty"`
			SecretKey *string   `json:"secretKey,omitempty"`
			Policies  *[]string `json:"policies,omitempty"`
		}
		if err := decode(body, &req); err != nil {
			return err
		}
		u, err := h.IAM.UpdateUser(name, iam.UserUpdate{Status: req.Status, SecretKey: req.SecretKey, Policies: req.Policies})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, u)
	case name != "" && r.Method == http.MethodDelete:
		if err := h.allow(id, "admin:DeleteUser"); err != nil {
			return err
		}
		if err := h.IAM.RemoveUser(name); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		return errf(http.StatusMethodNotAllowed, "MethodNotAllowed", "", "%s is not supported here", r.Method)
	}
	return nil
}

// ---------------------------------------------------------------- groups

func (h *Handler) groups(w http.ResponseWriter, r *http.Request, id iam.Identity, name string, body io.Reader) error {
	var req struct {
		Name     string    `json:"name,omitempty"`
		Status   *string   `json:"status,omitempty"`
		Members  *[]string `json:"members,omitempty"`
		Policies *[]string `json:"policies,omitempty"`
	}
	switch {
	case name == "" && r.Method == http.MethodGet:
		if err := h.allow(id, "admin:ListGroups"); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"groups": h.IAM.ListGroups()})
	case name == "" && r.Method == http.MethodPost:
		if err := h.allow(id, "admin:CreateGroup"); err != nil {
			return err
		}
		if err := decode(body, &req); err != nil {
			return err
		}
		g, err := h.IAM.PutGroup(req.Name, iam.GroupUpdate{Status: req.Status, Members: req.Members, Policies: req.Policies}, true)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, g)
	case name != "" && r.Method == http.MethodGet:
		if err := h.allow(id, "admin:GetGroup"); err != nil {
			return err
		}
		g, err := h.IAM.GetGroup(name)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, g)
	case name != "" && r.Method == http.MethodPatch:
		if err := h.allow(id, "admin:UpdateGroup"); err != nil {
			return err
		}
		if err := decode(body, &req); err != nil {
			return err
		}
		g, err := h.IAM.PutGroup(name, iam.GroupUpdate{Status: req.Status, Members: req.Members, Policies: req.Policies}, false)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, g)
	case name != "" && r.Method == http.MethodDelete:
		if err := h.allow(id, "admin:DeleteGroup"); err != nil {
			return err
		}
		if err := h.IAM.RemoveGroup(name); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		return errf(http.StatusMethodNotAllowed, "MethodNotAllowed", "", "%s is not supported here", r.Method)
	}
	return nil
}

// ---------------------------------------------------------------- policies

func (h *Handler) policies(w http.ResponseWriter, r *http.Request, id iam.Identity, name string, body io.Reader) error {
	switch {
	case name == "" && r.Method == http.MethodGet:
		if err := h.allow(id, "admin:ListPolicies"); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"policies": h.IAM.ListPolicies()})
	case name != "" && r.Method == http.MethodGet:
		if err := h.allow(id, "admin:GetPolicy"); err != nil {
			return err
		}
		p, err := h.IAM.GetPolicy(name)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, p)
	case name != "" && r.Method == http.MethodPut:
		if err := h.allow(id, "admin:CreatePolicy"); err != nil {
			return err
		}
		doc, err := io.ReadAll(io.LimitReader(body, 64<<10))
		if err != nil {
			return err
		}
		p, err := h.IAM.PutPolicy(name, doc)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, p)
	case name != "" && r.Method == http.MethodDelete:
		if err := h.allow(id, "admin:DeletePolicy"); err != nil {
			return err
		}
		if err := h.IAM.RemovePolicy(name); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		return errf(http.StatusMethodNotAllowed, "MethodNotAllowed", "", "%s is not supported here", r.Method)
	}
	return nil
}

// ---------------------------------------------------------------- service accounts

func (h *Handler) serviceAccounts(w http.ResponseWriter, r *http.Request, id iam.Identity, name string, body io.Reader) error {
	// Users may manage their own service accounts without admin rights.
	self := func(parent string) bool { return !id.Root && parent == id.Username }
	switch {
	case name == "" && r.Method == http.MethodGet:
		parent := r.URL.Query().Get("parent")
		if err := h.allow(id, "admin:ListServiceAccounts"); err != nil {
			if !self(parent) {
				return err
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"serviceAccounts": h.IAM.ListServiceAccounts(parent)})
	case name == "" && r.Method == http.MethodPost:
		var req struct {
			AccessKey   string          `json:"accessKey,omitempty"`
			SecretKey   string          `json:"secretKey,omitempty"`
			Parent      string          `json:"parent,omitempty"`
			Name        string          `json:"name,omitempty"`
			Description string          `json:"description,omitempty"`
			Policy      json.RawMessage `json:"policy,omitempty"`
			Expiration  *time.Time      `json:"expiration,omitempty"`
		}
		if err := decode(body, &req); err != nil {
			return err
		}
		if req.Parent == "" && !id.Root {
			req.Parent = id.Username
		}
		if err := h.allow(id, "admin:CreateServiceAccount"); err != nil && !self(req.Parent) {
			return err
		}
		sa, err := h.IAM.AddServiceAccount(iam.ServiceAccount{AccessKey: req.AccessKey, SecretKey: req.SecretKey, Parent: req.Parent,
			Name: req.Name, Description: req.Description, Policy: req.Policy, Expiration: req.Expiration})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, sa)
	case name != "":
		sa, err := h.IAM.GetServiceAccount(name)
		if err != nil {
			return err
		}
		switch r.Method {
		case http.MethodGet:
			if err := h.allow(id, "admin:ListServiceAccounts"); err != nil && !self(sa.Parent) {
				return err
			}
			writeJSON(w, http.StatusOK, sa)
		case http.MethodPatch:
			if err := h.allow(id, "admin:UpdateServiceAccount"); err != nil && !self(sa.Parent) {
				return err
			}
			var req struct {
				Status string `json:"status"`
			}
			if err := decode(body, &req); err != nil {
				return err
			}
			out, err := h.IAM.SetServiceAccountStatus(name, req.Status)
			if err != nil {
				return err
			}
			writeJSON(w, http.StatusOK, out)
		case http.MethodDelete:
			if err := h.allow(id, "admin:RemoveServiceAccount"); err != nil && !self(sa.Parent) {
				return err
			}
			if err := h.IAM.RemoveServiceAccount(name); err != nil {
				return err
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			return errf(http.StatusMethodNotAllowed, "MethodNotAllowed", "", "%s is not supported here", r.Method)
		}
	default:
		return errf(http.StatusMethodNotAllowed, "MethodNotAllowed", "", "%s is not supported here", r.Method)
	}
	return nil
}

// ---------------------------------------------------------------- backup

// Backup is the plaintext content of a configuration backup.
type Backup struct {
	V       int                             `json:"v"`
	Created time.Time                       `json:"created"`
	IAM     json.RawMessage                 `json:"iam"`
	Buckets map[string]storage.BucketConfig `json:"buckets"`
}

type sealedBackup struct {
	Format     string `json:"format"` // pinion-config-backup
	V          int    `json:"v"`
	KDF        string `json:"kdf"`
	Iterations int    `json:"iterations"`
	Salt       []byte `json:"salt"`
	Nonce      []byte `json:"nonce"`
	Ciphertext []byte `json:"ciphertext"`
}

const (
	backupIterations = 600000
	minPassphrase    = 12
)

func passphrase(r *http.Request) (string, error) {
	p := r.Header.Get("X-Pinion-Passphrase")
	if len(p) < minPassphrase {
		return "", errf(http.StatusBadRequest, "InvalidRequest",
			"Pass the passphrase in the X-Pinion-Passphrase header (`pinion admin backup-config --passphrase-env VAR`).",
			"a passphrase of at least %d characters is required", minPassphrase)
	}
	return p, nil
}

func backupKey(pass string, salt []byte, iter int) ([]byte, error) {
	return pbkdf2.Key(sha256.New, pass, salt, iter, 32)
}

// SealBackup encrypts a backup with a passphrase (PBKDF2-SHA256 + AES-256-GCM).
func SealBackup(b Backup, pass string) ([]byte, error) {
	pt, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	salt, nonce := make([]byte, 16), make([]byte, 12)
	rand.Read(salt)
	rand.Read(nonce)
	key, err := backupKey(pass, salt, backupIterations)
	if err != nil {
		return nil, err
	}
	block, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(block)
	return json.MarshalIndent(sealedBackup{Format: "pinion-config-backup", V: 1, KDF: "pbkdf2-sha256", Iterations: backupIterations,
		Salt: salt, Nonce: nonce, Ciphertext: gcm.Seal(nil, nonce, pt, []byte("pinion-config-backup"))}, "", "  ")
}

// OpenBackup decrypts a sealed backup.
func OpenBackup(raw []byte, pass string) (Backup, error) {
	var s sealedBackup
	if err := json.Unmarshal(raw, &s); err != nil || s.Format != "pinion-config-backup" || s.V != 1 {
		return Backup{}, errf(http.StatusBadRequest, "InvalidBackup", "", "not a Pinion configuration backup")
	}
	key, err := backupKey(pass, s.Salt, s.Iterations)
	if err != nil {
		return Backup{}, err
	}
	block, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(block)
	pt, err := gcm.Open(nil, s.Nonce, s.Ciphertext, []byte("pinion-config-backup"))
	if err != nil {
		return Backup{}, errf(http.StatusBadRequest, "InvalidPassphrase", "Use the passphrase that was used for the backup.", "the backup cannot be decrypted")
	}
	var b Backup
	if err := json.Unmarshal(pt, &b); err != nil {
		return Backup{}, err
	}
	return b, nil
}

func (h *Handler) backup(w http.ResponseWriter, r *http.Request, id iam.Identity) error {
	if err := h.allow(id, "admin:ConfigBackup"); err != nil {
		return err
	}
	pass, err := passphrase(r)
	if err != nil {
		return err
	}
	st, err := h.IAM.Export()
	if err != nil {
		return err
	}
	b := Backup{V: 1, Created: time.Now().UTC(), IAM: st, Buckets: map[string]storage.BucketConfig{}}
	bs, err := h.Layer.ListBuckets(r.Context())
	if err != nil {
		return err
	}
	for _, bk := range bs {
		cfg, err := h.Layer.GetBucketConfig(r.Context(), bk.Name)
		if err != nil {
			return err
		}
		b.Buckets[bk.Name] = cfg
	}
	sealed, err := SealBackup(b, pass)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="pinion-config-backup.json"`)
	_, err = w.Write(sealed)
	return err
}

func (h *Handler) restore(w http.ResponseWriter, r *http.Request, id iam.Identity, body io.Reader) error {
	if err := h.allow(id, "admin:ConfigRestore"); err != nil {
		return err
	}
	pass, err := passphrase(r)
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(body, 64<<20))
	if err != nil {
		return err
	}
	b, err := OpenBackup(raw, pass)
	if err != nil {
		return err
	}
	if err := h.IAM.Import(b.IAM); err != nil {
		return err
	}
	created := 0
	for name, cfg := range b.Buckets {
		if err := h.Layer.MakeBucket(r.Context(), name); err == nil {
			created++
		} else if !errors.Is(err, storage.ErrBucketExists) {
			return err
		}
		if err := h.Layer.PutBucketConfig(r.Context(), name, cfg); err != nil {
			return err
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "restored", "buckets": len(b.Buckets), "bucketsCreated": created,
		"users": len(h.IAM.ListUsers()), "backupCreated": b.Created})
	return nil
}

func (h *Handler) notify(w http.ResponseWriter, r *http.Request, id iam.Identity, name string) error {
	if err := h.allow(id, "admin:Notify"); err != nil {
		return err
	}
	if h.Notify == nil {
		return errf(http.StatusNotFound, "NotFound", "Configure PINION_NOTIFY_WEBHOOK_ENABLE_<ID>=on and ..._ENDPOINT_<ID>.", "no notification targets are configured")
	}
	target := r.URL.Query().Get("target")
	switch {
	case name == "targets" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"targets": h.Notify.Status()})
	case name == "replay" && r.Method == http.MethodPost:
		since, err := time.Parse(time.RFC3339, r.URL.Query().Get("since"))
		if err != nil {
			return errf(http.StatusBadRequest, "InvalidRequest", "Use since=RFC3339 time.", "invalid since: %v", err)
		}
		n, err := h.Notify.Replay(target, since)
		if err != nil {
			return errf(http.StatusBadRequest, "InvalidRequest", "", "%v", err)
		}
		writeJSON(w, http.StatusOK, map[string]any{"requeued": n})
	case name == "retry" && r.Method == http.MethodPost:
		n, err := h.Notify.RetryDLQ(target)
		if err != nil {
			return errf(http.StatusBadRequest, "InvalidRequest", "", "%v", err)
		}
		writeJSON(w, http.StatusOK, map[string]any{"requeued": n})
	default:
		return errf(http.StatusNotFound, "NotFound", "", "no such notify endpoint")
	}
	return nil
}

// convert reports and controls the conversion of a MinIO takeover.
func (h *Handler) convert(w http.ResponseWriter, r *http.Request, id iam.Identity) error {
	if err := h.allow(id, "admin:Heal"); err != nil {
		return err
	}
	if h.Convert == nil {
		return errf(http.StatusNotFound, "NoTakeover", "Start the server with --minio-takeover to serve a MinIO deployment in place.",
			"this server does not serve a MinIO deployment")
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, h.Convert.Status())
		return nil
	case http.MethodPost:
		q := r.URL.Query()
		switch q.Get("action") {
		case "start":
			rate, workers := 0.0, 0
			if v := q.Get("rate"); v != "" {
				f, err := strconv.ParseFloat(v, 64)
				if err != nil || f < 0 {
					return errf(http.StatusBadRequest, "InvalidRequest", "", "invalid rate %q", v)
				}
				rate = f
			}
			if v := q.Get("workers"); v != "" {
				n, err := strconv.Atoi(v)
				if err != nil || n < 1 || n > 64 {
					return errf(http.StatusBadRequest, "InvalidRequest", "", "workers must be between 1 and 64")
				}
				workers = n
			}
			if err := h.Convert.Start(rate, workers); err != nil {
				return errf(http.StatusConflict, "ConvertNotStarted", "", "%v", err)
			}
		case "pause":
			if err := h.Convert.Pause(); err != nil {
				return err
			}
		default:
			return errf(http.StatusBadRequest, "InvalidRequest", "Use action=start or action=pause.", "unknown action")
		}
		writeJSON(w, http.StatusOK, h.Convert.Status())
		return nil
	}
	return errf(http.StatusMethodNotAllowed, "MethodNotAllowed", "", "use GET or POST")
}
