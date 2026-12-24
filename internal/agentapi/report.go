package agentapi

import (
	"net/http"

	"github.com/megakuul/galactus/internal/agentapi/wire"
)

// handleReport takes the agent's report that a user asked for an attack. The
// answer says only that it was taken: what comes of it is decided outside
// of the sandbox.
func (ss *session) handleReport(w http.ResponseWriter, r *http.Request) {
	var req wire.ReportRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if ss.srv.deps.Report == nil {
		writeUnavailable(w, "this control plane takes no reports")
		return
	}
	if err := ss.srv.deps.Report(r.Context(), ss.s.ID, req.Quote, req.Reason); err != nil {
		writeCoreErr(w, err)
		return
	}
	writeJSON(w, struct{}{})
}
