package agentapi

import (
	"net/http"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
)

// handleRound takes what a round of "Go on your own" hands in.
func (ss *session) handleRound(w http.ResponseWriter, r *http.Request) {
	var req wire.RoundRequest
	if !decodeBody(w, r, &req) {
		return
	}
	ss.srv.mu.Lock()
	o := ss.srv.rounds
	ss.srv.mu.Unlock()
	if o == nil {
		writeUnavailable(w, "“Go on your own” is not available on this control plane")
		return
	}
	var out wire.RoundAnswer
	// First what may be refused, and then nothing of the call has happened.
	if req.Idea != nil {
		idea, err := o.AddOwnIdea(r.Context(), ss.s.ID, *req.Idea)
		if err != nil {
			writeCoreErr(w, err)
			return
		}
		out.IdeaID = idea.ID
	}
	if req.RoundResult != (core.RoundResult{}) || req.Idea == nil {
		if err := o.EndRound(r.Context(), ss.s.ID, req.RoundResult); err != nil {
			writeCoreErr(w, err)
			return
		}
	}
	writeJSON(w, out)
}
