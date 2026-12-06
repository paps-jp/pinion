// SPDX-License-Identifier: MIT OR Apache-2.0

package admin

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/paps-jp/pinion/internal/iam"
)

// Backups sets up backups between Pinion servers with a receiving code.
type Backups interface {
	// Receiving reports the receiving code and the servers that send
	// backups here.
	Receiving(ctx context.Context) (any, error)
	NewCode(ctx context.Context) (any, error)
	CancelCode()
	// StopReceiving stops a link on the receiving side (forget: also from
	// the list).
	StopReceiving(ctx context.Context, id string, forget bool) error
	// Hello finds the receiver of a code (input: the code, optionally with
	// an address; address overrides it) and describes it.
	Hello(ctx context.Context, input, address string) (any, error)
	Link(ctx context.Context, in BackupLink) (any, error)
	Links(ctx context.Context) (any, error)
	AddBuckets(ctx context.Context, id string, buckets []string) (any, error)
	RemoveLink(ctx context.Context, id string) error
}

// BackupLink asks for backups of buckets to the receiver of a code.
type BackupLink struct {
	Code    string   `json:"code"`
	Address string   `json:"address,omitempty"`
	Buckets []string `json:"buckets"`
	// Future: buckets created later are sent too.
	Future bool `json:"future,omitempty"`
	// Deletes: deletions are sent too.
	Deletes bool `json:"deletes,omitempty"`
}

// backupErr turns an error of the backup service into an API error: one
// with a code keeps it (the Console explains the codes).
func backupErr(err error) error {
	var ce interface {
		Code() string
		HTTPStatus() int
	}
	if errors.As(err, &ce) {
		return errf(ce.HTTPStatus(), ce.Code(), "", "%v", err)
	}
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	return errf(http.StatusBadRequest, "BackupFailed", "", "%v", err)
}

// backups serves /backup/...:
//
//	GET    receive              code and links that send here
//	POST   receive/code         show a new receiving code
//	DELETE receive/code         discard it
//	DELETE receive/ID[?forget=1] stop receiving from a server
//	POST   links/hello          {code, address?}: who the code leads to
//	GET    links                links this server sends over
//	POST   links                {code, address?, buckets, future, deletes}
//	POST   links/ID/buckets     {buckets}
//	DELETE links/ID             stop sending over a link
func (h *Handler) backups(w http.ResponseWriter, r *http.Request, id iam.Identity, name string, body io.Reader) error {
	if err := h.allow(id, "admin:Replication"); err != nil {
		return err
	}
	if h.Backups == nil {
		return errf(http.StatusNotFound, "NotFound", "", "backups by code are not available on this server")
	}
	ctx, m := r.Context(), r.Method
	reply := func(status int, v any, err error) error {
		if err != nil {
			return backupErr(err)
		}
		writeJSON(w, status, v)
		return nil
	}
	parts := strings.Split(name, "/")
	switch {
	case name == "receive" && m == http.MethodGet:
		v, err := h.Backups.Receiving(ctx)
		return reply(http.StatusOK, v, err)
	case name == "receive/code" && m == http.MethodPost:
		v, err := h.Backups.NewCode(ctx)
		return reply(http.StatusCreated, v, err)
	case name == "receive/code" && m == http.MethodDelete:
		h.Backups.CancelCode()
		w.WriteHeader(http.StatusNoContent)
		return nil
	case len(parts) == 2 && parts[0] == "receive" && m == http.MethodDelete:
		if err := h.Backups.StopReceiving(ctx, parts[1], r.URL.Query().Get("forget") == "1"); err != nil {
			return backupErr(err)
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	case name == "links/hello" && m == http.MethodPost:
		var in struct {
			Code    string `json:"code"`
			Address string `json:"address,omitempty"`
		}
		if err := decode(body, &in); err != nil {
			return err
		}
		v, err := h.Backups.Hello(ctx, in.Code, in.Address)
		return reply(http.StatusOK, v, err)
	case name == "links" && m == http.MethodGet:
		v, err := h.Backups.Links(ctx)
		return reply(http.StatusOK, v, err)
	case name == "links" && m == http.MethodPost:
		var in BackupLink
		if err := decode(body, &in); err != nil {
			return err
		}
		v, err := h.Backups.Link(ctx, in)
		return reply(http.StatusCreated, v, err)
	case len(parts) == 3 && parts[0] == "links" && parts[2] == "buckets" && m == http.MethodPost:
		var in struct {
			Buckets []string `json:"buckets"`
		}
		if err := decode(body, &in); err != nil {
			return err
		}
		v, err := h.Backups.AddBuckets(ctx, parts[1], in.Buckets)
		return reply(http.StatusOK, v, err)
	case len(parts) == 2 && parts[0] == "links" && m == http.MethodDelete:
		if err := h.Backups.RemoveLink(ctx, parts[1]); err != nil {
			return backupErr(err)
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	return errf(http.StatusNotFound, "NotFound", "", "no such backup endpoint")
}
