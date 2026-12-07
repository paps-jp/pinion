// SPDX-License-Identifier: MIT OR Apache-2.0

package admin

import (
	"context"
	"net/http"

	"github.com/paps-jp/pinion/internal/iam"
)

// Topology reports this server and the servers it replicates with.
type Topology interface {
	// Topology puts together what the server knows: itself, the servers it
	// sends replicas to and receives them from, and the checks of its
	// protection that it can judge on its own. It reads; it stores nothing.
	Topology(ctx context.Context) (any, error)
}

// topology serves GET /topology.
func (h *Handler) topology(w http.ResponseWriter, r *http.Request, id iam.Identity) error {
	if err := h.allow(id, "admin:Topology"); err != nil {
		return err
	}
	if h.Topology == nil {
		return errf(http.StatusNotFound, "NotFound", "", "the topology is not available on this server")
	}
	v, err := h.Topology.Topology(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, v)
	return nil
}
