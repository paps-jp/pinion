// SPDX-License-Identifier: MIT OR Apache-2.0

package admin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/paps-jp/pinion/internal/approval"
	"github.com/paps-jp/pinion/internal/iam"
)

// ApproveAction is the IAM action needed to approve or reject agent
// actions and to see every request.
const ApproveAction = "admin:ApproveAgentAction"

func (h *Handler) isApprover(id iam.Identity) bool { return h.allow(id, ApproveAction) == nil }

func approvalErr(err error) error {
	switch {
	case errors.Is(err, approval.ErrNotFound):
		return errf(http.StatusNotFound, "NoSuchApproval", "List the requests with `pinion mcp approvals ALIAS`.", "%v", err)
	case errors.Is(err, approval.ErrExpired):
		return errf(http.StatusConflict, "ApprovalExpired", "Ask the agent to make the call again.", "%v", err)
	case errors.Is(err, approval.ErrDecided):
		return errf(http.StatusConflict, "ApprovalDecided", "", "%v", err)
	case errors.Is(err, approval.ErrSelfApprove):
		return errf(http.StatusForbidden, "SelfApproval", "Approve with a person's own key, not the agent's.", "%v", err)
	case errors.Is(err, approval.ErrRateLimited):
		return errf(http.StatusTooManyRequests, "SlowDown", "Wait for decisions on the open requests.", "%v", err)
	}
	return err
}

// approvals serves /approvals: agents create requests, people with
// admin:ApproveAgentAction list and decide them.
func (h *Handler) approvals(w http.ResponseWriter, r *http.Request, id iam.Identity, name string, body io.Reader) error {
	if h.Approvals == nil {
		return errf(http.StatusNotImplemented, "NotImplemented", "", "approvals are not available on this server")
	}
	m := r.Method
	switch {
	case name == "" && m == http.MethodPost:
		var in struct {
			Tool string          `json:"tool"`
			Args json.RawMessage `json:"args"`
		}
		if err := decode(body, &in); err != nil {
			return err
		}
		if in.Tool == "" {
			return errf(http.StatusBadRequest, "InvalidRequest", "", "tool is required")
		}
		if len(in.Args) == 0 {
			in.Args = json.RawMessage("{}")
		}
		token := r.Header.Get("X-Amz-Security-Token")
		if token == "" {
			token = r.URL.Query().Get("X-Amz-Security-Token")
		}
		summary, err := h.PlanApproval(r.Context(), id.AccessKey, token, in.Tool, in.Args)
		if err != nil {
			return errf(http.StatusBadRequest, "InvalidPlan", "Fix the arguments; nothing was recorded.", "%v", err)
		}
		req, err := h.Approvals.Create(approval.Request{Tool: in.Tool, Args: in.Args, Summary: summary, Requester: id.AccessKey,
			RequesterName: id.Username, Session: r.Header.Get("X-Pinion-Agent-Session"), Token: token})
		if err != nil {
			return approvalErr(err)
		}
		writeJSON(w, http.StatusAccepted, req.Public())
		return nil
	case name == "" && m == http.MethodGet:
		all, err := h.Approvals.List()
		if err != nil {
			return err
		}
		status := r.URL.Query().Get("status")
		approver := h.isApprover(id)
		out := []approval.Request{}
		for _, a := range all {
			if (!approver && a.Requester != id.AccessKey) || (status != "" && a.Status != status) {
				continue
			}
			out = append(out, a.Public())
		}
		writeJSON(w, http.StatusOK, map[string]any{"approvals": out})
		return nil
	}
	reqID, verb, _ := strings.Cut(name, "/")
	switch {
	case verb == "" && m == http.MethodGet:
		a, err := h.Approvals.Get(reqID)
		if err != nil {
			return approvalErr(err)
		}
		if a.Requester != id.AccessKey && !h.isApprover(id) {
			return approvalErr(approval.ErrNotFound)
		}
		writeJSON(w, http.StatusOK, a.Public())
		return nil
	case (verb == "approve" || verb == "reject") && m == http.MethodPost:
		if err := h.allow(id, ApproveAction); err != nil {
			return err
		}
		a, err := h.Approvals.Decide(r.Context(), reqID, id.AccessKey, id.Username, verb == "approve")
		if err != nil {
			return approvalErr(err)
		}
		writeJSON(w, http.StatusOK, a)
		return nil
	}
	return errf(http.StatusNotFound, "NotFound", "", "no such approvals endpoint")
}
