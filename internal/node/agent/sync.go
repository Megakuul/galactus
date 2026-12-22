package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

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
	// Stall is how long a request may go without receiving anything before
	// it is given up and tried again. Zero means two minutes.
	Stall time.Duration
}

// errStalled ends a request that receives nothing any more. Without it a
// connection that died silently would hold the job, and every later job of
// the same workspace, in "syncing" for good.
var errStalled = errors.New("the control plane sent nothing for too long")

// stallBody ends its request when no read makes progress for a while.
type stallBody struct {
	io.ReadCloser
	timer  *time.Timer
	after  time.Duration
	ctx    context.Context
	cancel context.CancelCauseFunc
}

func (b *stallBody) Read(p []byte) (int, error) {
	// Only the time spent waiting for the network counts, not what the
	// caller does between two reads.
	b.timer.Reset(b.after)
	n, err := b.ReadCloser.Read(p)
	b.timer.Stop()
	if err != nil && err != io.EOF && context.Cause(b.ctx) == errStalled {
		err = errStalled
	}
	return n, err
}

func (b *stallBody) Close() error {
	b.timer.Stop()
	err := b.ReadCloser.Close()
	b.cancel(nil)
	return err
}

func (s *Syncer) get(ctx context.Context, path string) (*http.Response, error) {
	after := s.Stall
	if after <= 0 {
		after = 2 * time.Minute
	}
	ctx, cancel := context.WithCancelCause(ctx)
	timer := time.AfterFunc(after, func() { cancel(errStalled) })
	fail := func(err error) (*http.Response, error) {
		timer.Stop()
		if context.Cause(ctx) == errStalled {
			err = fmt.Errorf("GET %s: %w", path, errStalled)
		}
		cancel(nil)
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(s.BaseURL, "/")+path, nil)
	if err != nil {
		return fail(err)
	}
	resp, err := s.Client.Do(req)
	if err != nil {
		return fail(err)
	}
	timer.Stop()
	resp.Body = &stallBody{ReadCloser: resp.Body, timer: timer, after: after, ctx: ctx, cancel: cancel}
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
