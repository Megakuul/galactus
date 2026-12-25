package nodes

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"

	"github.com/megakuul/galactus/internal/proto"
	"github.com/megakuul/galactus/internal/wsync"
)

// assignedJobs returns the open jobs placed on the node that use the
// workspace, newest first. This is the whole access rule: a node can read a
// working tree only while a job that needs it is assigned to it. It does not
// depend on the WebSocket being up, so a sync survives a reconnect.
func (s *Service) assignedJobs(nodeID, workspace string) []*job {
	s.mu.Lock()
	defer s.mu.Unlock()
	ns := s.nodes[nodeID]
	if ns == nil {
		return nil
	}
	var out []*job
	for _, j := range ns.jobs {
		if j.spec.WorkspaceID == workspace {
			out = append(out, j)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].seq > out[b].seq })
	return out
}

func (s *Service) handleManifest(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	// Two jobs of one session share a workspace ID and may be open on the
	// node at once, each with the manifest it was started from; the job
	// parameter says whose sync this is.
	jobID := r.URL.Query().Get("job")
	if jobID == "" {
		http.Error(w, "the job query parameter is required: manifest?job=<job ID>", http.StatusBadRequest)
		return
	}
	var j *job
	for _, cand := range s.assignedJobs(nodeID, r.PathValue("workspace")) {
		if cand.id == jobID {
			j = cand
		}
	}
	if j == nil {
		// Same answer whether the workspace or the job exists or not.
		http.Error(w, "that job is not assigned to this node with that workspace", http.StatusNotFound)
		return
	}
	m, err := j.loadManifest(r.Context())
	if err != nil {
		s.log.Error("manifest failed", "job", j.id, "err", err)
		http.Error(w, "could not build the workspace manifest: "+err.Error(), http.StatusInternalServerError)
		return
	}
	s.count(nodeID, func(c *counters) { c.manifests.Add(1) })
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(m)
}

// count bumps a counter of the service and of the node, if it still exists.
func (s *Service) count(nodeID string, bump func(*counters)) {
	bump(&s.ctr)
	s.mu.Lock()
	ns := s.nodes[nodeID]
	s.mu.Unlock()
	if ns != nil {
		bump(&ns.ctr)
	}
}

// loadManifest builds the job's manifest once. Failures are not cached, so
// an aborted request does not poison the job.
func (j *job) loadManifest(ctx context.Context) (*proto.Manifest, error) {
	j.mmu.Lock()
	defer j.mmu.Unlock()
	if j.manifest != nil {
		return j.manifest, nil
	}
	m, err := j.s.buildManifest(ctx, j.req.Dir, j.spec.WorkspaceID)
	if err != nil {
		return nil, err
	}
	m.WorkspaceID = j.spec.WorkspaceID
	blobs := make(map[string]bool, len(m.Files))
	var size int64
	for _, f := range m.Files {
		size += f.Size
		if f.SHA256 != "" {
			blobs[f.SHA256] = true
		}
	}
	j.manifest, j.blobs = &m, blobs
	j.s.noteTreeSize(j.spec.WorkspaceID, size)
	return j.manifest, nil
}

func (s *Service) noteTreeSize(workspace string, size int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.treeSize == nil || len(s.treeSize) > 4096 {
		s.treeSize = map[string]int64{}
	}
	s.treeSize[workspace] = size
}

func (j *job) manifestWith(sha string) *proto.Manifest {
	j.mmu.Lock()
	defer j.mmu.Unlock()
	if j.manifest == nil || !j.blobs[sha] {
		return nil
	}
	return j.manifest
}

// forgetManifest drops a manifest that no longer matches the tree, so the
// node's next manifest request gets a fresh one instead of the same stale
// list forever.
func (j *job) forgetManifest(m *proto.Manifest) {
	j.mmu.Lock()
	if j.manifest == m {
		j.manifest, j.blobs = nil, nil
	}
	j.mmu.Unlock()
}

func (s *Service) handleBlob(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	sha := r.PathValue("sha256")
	if !isSHA256(sha) {
		http.Error(w, "blob name must be a lowercase hex sha256", http.StatusBadRequest)
		return
	}
	// Blobs are only served by hash and only if a manifest handed to this
	// node lists them; a path never comes from the request.
	for _, j := range s.assignedJobs(nodeID, r.PathValue("workspace")) {
		m := j.manifestWith(sha)
		if m == nil {
			continue
		}
		rc, err := s.openBlob(j.req.Dir, *m, sha)
		if err != nil {
			s.log.Warn("blob failed", "job", j.id, "sha256", sha, "err", err)
			if errors.Is(err, wsync.ErrChanged) {
				j.forgetManifest(m)
				http.Error(w, "the file changed since the manifest was built; fetch the manifest again", http.StatusConflict)
				return
			}
			http.Error(w, "blob is not readable: "+err.Error(), http.StatusInternalServerError)
			return
		}
		defer rc.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		n, err := io.Copy(w, rc)
		s.count(nodeID, func(c *counters) {
			c.blobs.Add(1)
			c.blobBytes.Add(uint64(max(n, 0)))
		})
		if err != nil {
			if errors.Is(err, wsync.ErrChanged) {
				j.forgetManifest(m)
			}
			// The status line is already out. Ending the response normally
			// would make a truncated blob look complete, so the connection
			// is torn down instead.
			panic(http.ErrAbortHandler)
		}
		return
	}
	http.Error(w, "blob is not part of a manifest served to this node", http.StatusNotFound)
}

func isSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
