package project

import (
	"bytes"
	"context"
	"fmt"
	"strings"
)

const (
	undeliveredCommits = 50
	undeliveredFiles   = 100
)

// Undelivered describes the work in a session's checkout that the default
// branch does not have, for someone who only reads (the project chat): the
// commits, the names of files changed since, and the commits' diff, cut
// after limit bytes. "" when there is none. sessionID is Session.Checkout().
//
// Contents come from committed objects only, through the snapshot, never
// from the working tree: git follows whatever the session puts there.
func (s *Service) Undelivered(ctx context.Context, projectID, sessionID string, limit int) (string, error) {
	p, err := s.activeProject(ctx, projectID)
	if err != nil {
		return "", err
	}
	dir, err := s.existingCheckout(p, sessionID)
	if err != nil {
		return "", err
	}
	unlock := s.lock(p.ID)
	defer unlock()
	in, err := s.inspect(ctx, p, dir)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if in.Uncommitted > 0 {
		fmt.Fprintf(&b, "Changed but not committed (%d files):\n", in.Uncommitted)
		for i, f := range in.files {
			if i == undeliveredFiles {
				fmt.Fprintf(&b, "  and %d more\n", len(in.files)-i)
				break
			}
			fmt.Fprintf(&b, "  %q\n", f)
		}
	}
	if in.Ahead == 0 {
		return b.String(), nil
	}
	branch, err := s.sessionBranch(ctx, p, sessionID)
	if err != nil {
		return "", err
	}
	tip, err := s.collect(ctx, p, dir, branch)
	if err != nil || tip == "" {
		return b.String(), err
	}
	repo, def := s.repoDir(p), "refs/heads/"+p.DefaultBranch
	log, err := s.git(ctx, repo, "log", "--format=  %h %ci %s", fmt.Sprintf("--max-count=%d", undeliveredCommits), tip, "^"+def)
	if err != nil {
		return "", err
	}
	if log == "" {
		return b.String(), nil
	}
	fmt.Fprintf(&b, "Commits on %s that %s does not have, newest first:\n%s\n\n", branch, p.DefaultBranch, log)
	diff := &capped{limit: limit}
	// Three dots: what the branch changed, not what it is behind by.
	if _, err := s.gitWith(ctx, repo, gitOpts{stdout: diff}, "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--stat", "--patch", def+"..."+tip); err != nil {
		return "", err
	}
	b.Write(bytes.ToValidUTF8(diff.buf.Bytes(), nil))
	if diff.cut {
		fmt.Fprintf(&b, "\n(the diff is longer; the rest after %d bytes is left out)\n", limit)
	}
	return b.String(), nil
}

// capped keeps the first limit bytes written to it.
type capped struct {
	buf   bytes.Buffer
	limit int
	cut   bool
}

func (c *capped) Write(p []byte) (int, error) {
	keep := p
	if room := c.limit - c.buf.Len(); len(p) > room {
		keep, c.cut = p[:room], true
	}
	c.buf.Write(keep)
	return len(p), nil
}
