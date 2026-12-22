package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/megakuul/galactus/internal/proto"
	"github.com/megakuul/galactus/internal/wsync"
)

// Syncer downloads workspaces from the control plane over HTTPS with the
// node's client certificate.
type Syncer struct {
	// BaseURL is the control plane's node endpoint without the protocol path.
	BaseURL string
	Client  *http.Client
	Logf    func(format string, args ...any)
}

func (s *Syncer) get(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(s.BaseURL, "/")+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.Client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s: %s: %s", path, resp.Status, strings.TrimSpace(string(body)))
	}
	return resp, nil
}

// Sync makes dir match the control plane's current manifest of the
// workspace and returns the paths it lists. It has the signature of
// runner.SyncFunc.
func (s *Syncer) Sync(ctx context.Context, workspaceID, jobID, dir string) ([]string, error) {
	// The agent keeps editing while a sync runs. A file that changed
	// between manifest and download makes its blob unavailable; a fresh
	// manifest fixes that, and everything already matching is skipped.
	var files []string
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if files, err = s.syncOnce(ctx, workspaceID, jobID, dir); err == nil || ctx.Err() != nil {
			break
		}
		if s.Logf != nil {
			s.Logf("workspace %s: sync attempt %d failed: %v", workspaceID, attempt+1, err)
		}
	}
	return files, err
}

func (s *Syncer) syncOnce(ctx context.Context, workspaceID, jobID, dir string) ([]string, error) {
	base := proto.PathWorkspaces + url.PathEscape(workspaceID)
	// The control plane needs the job to know which of a session's open
	// jobs the tree is for (proto.PathWorkspaces).
	resp, err := s.get(ctx, base+"/manifest?job="+url.QueryEscape(jobID))
	if err != nil {
		return nil, err
	}
	var m proto.Manifest
	// A manifest of a large repository is tens of megabytes at most.
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<30)).Decode(&m)
	resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	if m.WorkspaceID != "" && m.WorkspaceID != workspaceID {
		return nil, fmt.Errorf("asked for workspace %q, got the manifest of %q", workspaceID, m.WorkspaceID)
	}
	stats, err := wsync.Apply(ctx, dir, m, func(ctx context.Context, sha string) (io.ReadCloser, error) {
		resp, err := s.get(ctx, base+"/blob/"+sha)
		if err != nil {
			return nil, err
		}
		return resp.Body, nil
	})
	if err != nil {
		return nil, err
	}
	if s.Logf != nil {
		s.Logf("workspace %s: %d files, %d downloaded (%d bytes), %d copied, %d deleted in %v",
			workspaceID, stats.Files, stats.Downloaded, stats.Bytes, stats.Copied, stats.Deleted, stats.Duration.Round(1e6))
	}
	files := make([]string, len(m.Files))
	for i, e := range m.Files {
		files[i] = e.Path
	}
	return files, nil
}
