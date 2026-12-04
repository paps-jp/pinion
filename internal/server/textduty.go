// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/plugin"
	"github.com/paps-jp/pinion/internal/rpc"
	"github.com/paps-jp/pinion/internal/textindex"
)

// Text search in a cluster: one node, the metadata (Raft) leader, holds
// the index (the duty). The others pass it every call of the plugin: the
// contents they read and send, searches, counts and status. A node that
// becomes the duty drops its old indexes and indexes the enabled buckets
// again, unless it was the last duty (it lost and regained the lead with
// no other node taking over); the duty is recorded in the metadata so
// that every node knows it, and a node that is no longer the duty drops
// its indexes to free their space.

const (
	mText       = "/pinion.text.v1.Text/Call"
	textDutyKey = "text/duty"
)

// errNotDuty tells a caller to try again (the lead is changing).
var errNotDuty = errors.New("no node holds the text index yet (the cluster is choosing its metadata leader)")

// textDuty routes the plugin calls of a node of a cluster.
type textDuty struct {
	c     *cluster
	local func() textindex.Plugin // this node's plugin, or nil

	mu      sync.Mutex
	ready   bool   // this node leads and has taken the duty over
	dropped string // the duty this node dropped its indexes for
}

// plugin returns what the feeder calls: this node's plugin while it holds
// the duty, else the duty over RPC (never nil, so that events are queued
// while the duty changes hands).
func (d *textDuty) plugin() textindex.Plugin {
	if d.isReady() {
		return d.local()
	}
	return dutyPlugin{d}
}

func (d *textDuty) isReady() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.ready && d.c.raft.Status().State == "leader"
}

// holds reports whether this node holds the duty (it runs the backfills).
func (d *textDuty) holds() bool { return d.isReady() }

// node returns the duty's URL ("" when none is recorded).
func (d *textDuty) node() string {
	v, _ := d.c.meta.get(textDutyKey)
	return string(v)
}

// watch takes the duty over when this node leads, and drops this node's
// indexes when another node holds it.
func (d *textDuty) watch(ctx context.Context, f *textindex.Feeder) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		d.step(ctx, f)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (d *textDuty) step(ctx context.Context, f *textindex.Feeder) {
	self := d.c.nodes[d.c.self]
	leads := d.c.raft.Status().State == "leader"
	if !leads {
		d.mu.Lock()
		d.ready = false
		d.mu.Unlock()
		if duty := d.node(); duty != "" && duty != self {
			d.dropAll(ctx, duty)
		}
		return
	}
	if d.isReady() {
		return
	}
	p := d.local()
	if p == nil {
		return // no plugin here: calls fail as on a single node without it
	}
	// Read the recorded duty only once every entry of the earlier terms is
	// applied here: a new leader's log ends with its own first entry, so
	// this holds once all of it is committed and applied.
	st := d.c.raft.Status()
	if st.Commit < st.Last {
		return
	}
	if err := d.c.raft.WaitApplied(ctx, st.Commit); err != nil {
		return
	}
	if d.node() != self {
		// Drop first: a node that stops between the two steps drops again
		// when it leads next, rather than keep an index that missed changes.
		if err := d.dropLocal(ctx, p); err != nil {
			d.c.log.Warn("text index: taking the duty over: dropping the old indexes failed", "err", err)
			return
		}
		if err := d.c.setMeta(ctx, textDutyKey, []byte(self)); err != nil {
			d.c.log.Warn("text index: taking the duty over failed", "err", err)
			return
		}
		d.c.log.Info("text index: this node holds the index now; indexing the enabled buckets again")
	}
	d.mu.Lock()
	d.ready, d.dropped = true, ""
	d.mu.Unlock()
	f.Resume(ctx) // backfills of the dropped indexes
}

// dropAll drops this node's indexes once for each new duty elsewhere.
func (d *textDuty) dropAll(ctx context.Context, duty string) {
	d.mu.Lock()
	done := d.dropped == duty
	d.mu.Unlock()
	p := d.local()
	if done || p == nil {
		return
	}
	if err := d.dropLocal(ctx, p); err != nil {
		d.c.log.Warn("text index: dropping the indexes of a former duty failed", "err", err)
		return
	}
	d.mu.Lock()
	d.dropped = duty
	d.mu.Unlock()
}

// dropLocal drops every index this node's plugin holds.
func (d *textDuty) dropLocal(ctx context.Context, p textindex.Plugin) error {
	sts, err := p.IndexStatus(ctx, plugin.IndexStatusRequest{})
	if err != nil {
		return err
	}
	for _, s := range sts {
		if err := p.DropIndex(ctx, s.Bucket); err != nil {
			return err
		}
	}
	return nil
}

// textCall is a plugin call passed to the duty.
type textCall struct {
	Method string          `json:"m"`
	Req    json.RawMessage `json:"r"`
}

// textReply is its answer; Kind names errors the caller tells apart.
type textReply struct {
	Resp  json.RawMessage `json:"r,omitempty"`
	Err   string          `json:"e,omitempty"`
	Kind  string          `json:"k,omitempty"`
	Retry bool            `json:"retry,omitempty"`
}

// serve answers a call from another node with this node's plugin.
func (d *textDuty) serve(ctx context.Context, raw []byte) ([]byte, error) {
	var call textCall
	if err := json.Unmarshal(raw, &call); err != nil {
		return nil, rpc.Errorf(rpc.InvalidArgument, "%v", err)
	}
	if !d.isReady() {
		return json.Marshal(textReply{Err: errNotDuty.Error(), Retry: true})
	}
	p := d.local()
	if p == nil {
		return json.Marshal(textReply{Err: textindex.ErrNoPlugin.Error(), Kind: "noplugin"})
	}
	resp, err := callPlugin(ctx, p, call)
	if err != nil {
		r := textReply{Err: err.Error()}
		switch {
		case errors.Is(err, plugin.ErrNotProvided):
			r.Kind = "notprovided"
		case errors.Is(err, plugin.ErrNoTextSearch):
			r.Kind = "noplugin"
		}
		return json.Marshal(r)
	}
	return json.Marshal(textReply{Resp: resp})
}

func callPlugin(ctx context.Context, p textindex.Plugin, call textCall) (json.RawMessage, error) {
	switch call.Method {
	case "Index":
		var req plugin.IndexRequest
		if err := json.Unmarshal(call.Req, &req); err != nil {
			return nil, err
		}
		return nil, p.Index(ctx, req)
	case "Search":
		var req plugin.SearchTextRequest
		if err := json.Unmarshal(call.Req, &req); err != nil {
			return nil, err
		}
		return marshal(p.Search(ctx, req))
	case "IndexStatus":
		var req plugin.IndexStatusRequest
		if err := json.Unmarshal(call.Req, &req); err != nil {
			return nil, err
		}
		return marshal(p.IndexStatus(ctx, req))
	case "DropIndex":
		var bucket string
		if err := json.Unmarshal(call.Req, &bucket); err != nil {
			return nil, err
		}
		return nil, p.DropIndex(ctx, bucket)
	case "ListSkipped":
		var req plugin.ListSkippedRequest
		if err := json.Unmarshal(call.Req, &req); err != nil {
			return nil, err
		}
		return marshal(p.ListSkipped(ctx, req))
	case "Count":
		var req plugin.CountRequest
		if err := json.Unmarshal(call.Req, &req); err != nil {
			return nil, err
		}
		return marshal(p.Count(ctx, req))
	}
	return nil, fmt.Errorf("unknown text index call %q", call.Method)
}

func marshal[T any](v T, err error) (json.RawMessage, error) {
	if err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

// dutyPlugin passes the plugin calls to the duty.
type dutyPlugin struct{ d *textDuty }

func (p dutyPlugin) Name() string { return "pinion-search-text (on the text index duty)" }

func (p dutyPlugin) call(ctx context.Context, method string, req any, out any) error {
	st := p.d.c.raft.Status()
	if st.State == "leader" || st.Leader == "" {
		return errNotDuty // this node leads but has not taken over yet, or no leader
	}
	cl := p.d.c.clientFor(st.Leader)
	if cl == nil {
		return fmt.Errorf("unknown metadata leader %s", st.Leader)
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return err
	}
	msg, err := json.Marshal(textCall{Method: method, Req: raw})
	if err != nil {
		return err
	}
	resp, err := cl.Unary(ctx, mText, msg)
	if err != nil {
		return fmt.Errorf("the text index duty (%s): %w", st.Leader, err)
	}
	var r textReply
	if err := json.Unmarshal(resp, &r); err != nil {
		return err
	}
	switch {
	case r.Kind == "notprovided":
		return plugin.ErrNotProvided
	case r.Kind == "noplugin":
		return fmt.Errorf("%w (on the text index duty %s)", textindex.ErrNoPlugin, st.Leader)
	case r.Retry:
		return errNotDuty
	case r.Err != "":
		return fmt.Errorf("the text index duty (%s): %s", st.Leader, r.Err)
	}
	if out != nil && len(r.Resp) > 0 {
		return json.Unmarshal(r.Resp, out)
	}
	return nil
}

func (p dutyPlugin) Index(ctx context.Context, req plugin.IndexRequest) error {
	return p.call(ctx, "Index", req, nil)
}

func (p dutyPlugin) Search(ctx context.Context, req plugin.SearchTextRequest) (plugin.SearchTextResponse, error) {
	var r plugin.SearchTextResponse
	err := p.call(ctx, "Search", req, &r)
	return r, err
}

func (p dutyPlugin) IndexStatus(ctx context.Context, req plugin.IndexStatusRequest) ([]plugin.BucketIndexStatus, error) {
	var r []plugin.BucketIndexStatus
	err := p.call(ctx, "IndexStatus", req, &r)
	return r, err
}

func (p dutyPlugin) DropIndex(ctx context.Context, bucket string) error {
	return p.call(ctx, "DropIndex", bucket, nil)
}

func (p dutyPlugin) ListSkipped(ctx context.Context, req plugin.ListSkippedRequest) (plugin.ListSkippedResponse, error) {
	var r plugin.ListSkippedResponse
	err := p.call(ctx, "ListSkipped", req, &r)
	return r, err
}

func (p dutyPlugin) Count(ctx context.Context, req plugin.CountRequest) (plugin.CountResponse, error) {
	var r plugin.CountResponse
	err := p.call(ctx, "Count", req, &r)
	return r, err
}
