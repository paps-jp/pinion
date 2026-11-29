// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/approval"
	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/mcp"
	"github.com/paps-jp/pinion/internal/otel"
	"github.com/paps-jp/pinion/internal/s3"
	"github.com/paps-jp/pinion/internal/topology"
	"github.com/paps-jp/pinion/internal/version"
)

// fileApprovals stores approval requests as files on every drive root.
type fileApprovals struct{ dirs []string }

func (b fileApprovals) Load() (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, d := range b.dirs {
		ents, err := os.ReadDir(d)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			continue
		}
		for _, e := range ents {
			if e.IsDir() || strings.Contains(e.Name(), ".tmp-") {
				continue
			}
			if raw, err := os.ReadFile(filepath.Join(d, e.Name())); err == nil {
				out[e.Name()] = raw
			}
		}
		return out, nil
	}
	return out, nil
}

func (b fileApprovals) Put(id string, val []byte) error {
	var firstErr error
	ok := 0
	for _, d := range b.dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			firstErr = err
			continue
		}
		tmp := filepath.Join(d, id+".tmp-"+topology.NewID())
		if err := os.WriteFile(tmp, val, 0o600); err != nil {
			firstErr = err
			continue
		}
		if err := os.Rename(tmp, filepath.Join(d, id)); err != nil {
			os.Remove(tmp)
			firstErr = err
			continue
		}
		ok++
	}
	if ok == 0 {
		return firstErr
	}
	return nil
}

func (b fileApprovals) Delete(id string) error {
	for _, d := range b.dirs {
		_ = os.Remove(filepath.Join(d, id))
	}
	return nil
}

// raftApprovals stores approval requests in the cluster metadata.
type raftApprovals struct{ c *cluster }

const approvalPrefix = "approvals/"

func (b raftApprovals) Load() (map[string][]byte, error) {
	out := map[string][]byte{}
	for k, v := range b.c.meta.prefix(approvalPrefix) {
		out[strings.TrimPrefix(k, approvalPrefix)] = v
	}
	return out, nil
}

func (b raftApprovals) Put(id string, val []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return b.c.setMeta(ctx, approvalPrefix+id, val)
}

func (b raftApprovals) Delete(id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return b.c.deleteMeta(ctx, approvalPrefix+id)
}

// resealingApprovals re-seals, with the current root password, the requests
// it loads that were sealed with the previous one (PINION_ROOT_PASSWORD_OLD).
type resealingApprovals struct {
	approval.Backend
	key    rootSealer
	log    *slog.Logger
	reseal *resealer // in the background (cluster metadata); nil: at once
}

func (b *resealingApprovals) Load() (map[string][]byte, error) {
	all, err := b.Backend.Load()
	if err != nil {
		return all, err
	}
	stale := map[string][]byte{}
	for id, raw := range all {
		if pt, old, err := b.key.open(raw); err == nil && old {
			stale[id] = pt
		}
	}
	if len(stale) == 0 {
		return all, nil
	}
	work := func(context.Context) error {
		var errs error
		for id, pt := range stale {
			ct, err := b.key.seal(pt)
			if err == nil {
				err = b.Backend.Put(id, ct)
			}
			errs = errors.Join(errs, err)
		}
		return errs
	}
	if b.reseal != nil {
		b.reseal.start("approval requests", work)
	} else {
		logReseal(b.log, "approval requests", work(context.Background()))
	}
	return all, nil
}

// inProcessTransport sends client requests straight into a handler.
type inProcessTransport struct {
	h      http.Handler
	remote string // RemoteAddr seen by policies (aws:SourceIp)
}

func (t inProcessTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req.RemoteAddr = t.remote
	if req.RemoteAddr == "" {
		req.RemoteAddr = "127.0.0.1:0"
	}
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, req)
	return rec.Result(), nil
}

// clientAs returns a client that calls the S3 handler in process with the
// credentials of an access key (and its session token).
func clientAs(h http.Handler, store *iam.Store, region, ak, token, remote string) (*client.Client, error) {
	creds, ok := store.Lookup(ak)
	if !ok {
		return nil, fmt.Errorf("the access key %s is no longer valid", ak)
	}
	c, err := client.New("http://pinion.internal", ak, creds.SecretKey, region)
	if err != nil {
		return nil, err
	}
	c.SessionToken = token
	c.HTTP = &http.Client{Transport: inProcessTransport{h: h, remote: remote}}
	return c, nil
}

// newApprovals sets up the approval manager of the MCP write tools.
func (in *Instance) newApprovals(cfg Config, backend approval.Backend) *approval.Manager {
	h, store, region := in.Handler, in.IAM, cfg.Region
	return &approval.Manager{
		Backend: backend,
		Seal:    func(p []byte) ([]byte, error) { return iam.Seal(p, cfg.RootPassword) },
		Open: func(c []byte) ([]byte, error) {
			pt, _, err := rootSealer{secret: cfg.RootPassword, old: cfg.RootPasswordOld}.open(c)
			return pt, err
		},
		Exec: func(ctx context.Context, r approval.Request) (string, error) {
			op, ok := mcp.FindWriteOp(r.Tool)
			if !ok {
				return "", fmt.Errorf("unknown tool %q", r.Tool)
			}
			c, err := clientAs(h, store, region, r.Requester, r.Token, "")
			if err != nil {
				return "", err
			}
			ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			defer cancel()
			return op.Exec(ctx, c, r.Args)
		},
		Audit: func(event string, r approval.Request) {
			args, _ := json.Marshal(r.Args)
			cfg.Log.Info("agent approval "+event, "id", r.ID, "tool", r.Tool, "requester", r.Requester, "approver", r.Approver,
				"session", r.Session, "summary", r.Summary, "error", r.Error)
			if t := cfg.Telemetry; t != nil {
				sev := otel.SeverityInfo
				if event == approval.Failed {
					sev = otel.SeverityWarn
				}
				t.Log(sev, "agent approval "+event, nil, "event.name", "pinion.mcp.approval", "pinion.approval.event", event,
					"pinion.approval.id", r.ID, "pinion.approval.tool", r.Tool, "pinion.approval.args", string(args),
					"pinion.approval.summary", r.Summary, "user.id", r.Requester, "pinion.approval.approver", r.Approver,
					"pinion.agent.session", r.Session, "error.message", r.Error)
			}
		},
	}
}

// planApproval validates a write tool call with the requester's rights and
// describes it.
func (in *Instance) planApproval(region string) func(ctx context.Context, ak, token, tool string, args json.RawMessage) (string, error) {
	return func(ctx context.Context, ak, token, tool string, args json.RawMessage) (string, error) {
		op, ok := mcp.FindWriteOp(tool)
		if !ok {
			return "", fmt.Errorf("unknown tool %q", tool)
		}
		c, err := clientAs(in.Handler, in.IAM, region, ak, token, "")
		if err != nil {
			return "", err
		}
		return op.Plan(ctx, c, args)
	}
}

// mcpHTTP serves /pinion/mcp: the read tools, plus the approval-gated
// write tools with ?write=1, as the authenticated caller.
func (in *Instance) mcpHTTP(region string) s3.MCPHandler {
	return func(w http.ResponseWriter, r *http.Request, ak, token string, body io.Reader) {
		c, err := clientAs(in.Handler, in.IAM, region, ak, token, r.RemoteAddr)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		tools := mcp.ReadTools(c)
		mode := "Read-only: add ?write=1 to the URL for write tools (each needs a person's approval)."
		if r.URL.Query().Get("write") == "1" {
			tools = append(tools, mcp.GatedTools(c, r.Header.Get("X-Pinion-Agent-Session"))...)
			mode = "Write tools only record a plan: a person must approve each one before it runs; then check approval_status."
		}
		srv := &mcp.Server{Name: "pinion", Version: version.Version, Tools: tools,
			Instructions: "Tools for this Pinion S3 object storage server. " + mode + " Use search_objects to find objects by tags, metadata, size or age."}
		srv.ServeHTTP(w, r, body)
	}
}
