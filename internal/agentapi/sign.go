package agentapi

import (
	"net/http"

	"github.com/megakuul/galactus/internal/agentapi/wire"
)

// handleSignCommit signs a commit made in the sandbox with the key of the
// user the session works for, which stays outside of it.
func (ss *session) handleSignCommit(w http.ResponseWriter, r *http.Request) {
	var req wire.SignRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if ss.srv.deps.SignCommit == nil {
		writeUnavailable(w, "this control plane signs no commits")
		return
	}
	sig, err := ss.srv.deps.SignCommit(ss.s.ID, req.Commit)
	if err != nil {
		status, e := coreErr(err)
		writeErr(w, status, e.Code, e.Message)
		return
	}
	writeJSON(w, wire.SignResponse{Signature: sig})
}
