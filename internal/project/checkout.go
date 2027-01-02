package project

// Session checkouts.
//
// # Object storage: full copies, not shared objects (decided 2026-12-21)
//
// Every session checkout is a `git clone --no-hardlinks` of repo.git and
// holds a full copy of the project's objects. Sharing them (`git clone
// --reference`, i.e. .git/objects/info/alternates pointing at
// repo.git/objects) was evaluated and rejected for now:
//
//   - The sandbox would have to mount <projects>/<slug>/repo.git/objects
//     read-only at the same absolute path. Without that mount every git
//     command in the session fails ("unable to find alternate object
//     database"), so the checkout stops being self-contained, which is what
//     core.Projects.Checkout promises and what lets the sandbox mount only
//     the checkout. Every other place that opens the checkout (the session
//     package's hook, attach terminals, future sandboxes on other hosts)
//     would need the same mount.
//   - repo.git's objects are not immutable: `git gc --auto` after fetches
//     repacks and prunes. Objects that become unreachable in repo.git (GitHub
//     force-pushes the default branch, a session branch is deleted) are
//     pruned after two weeks while session clones may still depend on them,
//     silently corrupting long-lived sessions. Sharing safely would need
//     gc.auto=0 / gc.pruneExpire=never on repo.git and our own collection.
//   - "The session cannot modify repo.git's objects" rests entirely on the
//     read-only bind mount, which a test of this package cannot demonstrate
//     without bubblewrap or root (CONTRIBUTING: tests need neither).
//
// The cost is one copy of the packed history per live checkout; checkouts
// are removed by ReleaseCheckout. Revisit if disk use becomes a problem: the
// sandbox owner would mount exactly one extra read-only path per session,
// <DataDir>/projects/<slug>/repo.git/objects, and repo.git would need the gc
// settings above.
//
// # What runs against a checkout
//
// galactusd never runs git with a checkout's .git as repository, git
// directory or object directory (security review M1 and C1). Each access:
//
//   - refs (collect, sessionRefs, sessionHasBranch, SyncCheckout, readBranch):
//     read as text in Go through os.Root; only object IDs come out.
//   - objects (collect and therefore Push, OpenPR, release, ResolveCommit,
//     SyncCheckout; CheckoutStatus): copied file by file through os.Root
//     into a snapshot repository galactusd owns, which is the only thing git
//     reads; see snapshot.go for why this, and not a check, is airtight.
//   - index and working tree (WriteInstructions, CheckoutStatus): indexView,
//     a private git directory with its own config, an index copy and a
//     private or snapshot object directory.
//   - writes (WriteInstructions, SyncCheckout's pack and ref, the index
//     copy written back): through os.Root, temporary name plus rename.
//
// Checkout itself runs git in the new clone only before it is renamed into
// place, i.e. before any session has seen it.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/storage"
)

// BranchPrefix starts the session branches of projects whose AI traces are
// visible, NeutralBranchPrefix (traces.go) those of the others. Push only
// ever pushes the one branch that was derived for the checkout.
const BranchPrefix = "galactus/"

// pushURLNotice is set as the push URL of origin in session checkouts, so an
// agent's `git push` fails with a message that says what to do instead.
const pushURLNotice = "/galactus-pushes-for-you/use-galactus-ship"

// shortID is the session part of a branch name: the last 8 characters of
// the sanitised ID. core.NewID puts the timestamp first, so the tail is the
// random part.
func shortID(sessionID string) string {
	s := slugify(sessionID)
	if len(s) > 8 {
		s = strings.Trim(s[len(s)-8:], "-")
	}
	return s
}

// branchName derives the branch from the checkout key (Session.Checkout()).
// Sessions that continue another one after a handoff pass the same key and
// therefore work on the same branch and directory.
func branchName(prefix, sessionID string) (string, error) {
	short := shortID(sessionID)
	if short == "" {
		return "", invalid("session id %q gives no usable branch name", sessionID)
	}
	return prefix + short, nil
}

// branchPrefix is the prefix for new session branches of the project.
func branchPrefix(p core.Project) string {
	if tracesHidden(p) {
		return NeutralBranchPrefix
	}
	return BranchPrefix
}

// isSessionBranch reports whether a branch name could be a session branch.
func isSessionBranch(branch string) bool {
	return strings.HasPrefix(branch, BranchPrefix) || strings.HasPrefix(branch, NeutralBranchPrefix)
}

// branchFile records, outside the checkout and therefore out of the agent's
// reach, which branch name a checkout was created with.
func (s *Service) branchFile(p core.Project, sessionID string) string {
	return filepath.Join(s.projectDir(p), "branches", sessionID)
}

// sessionBranch is the branch of a checkout key. The AI traces setting
// decides the prefix when a checkout is created; a checkout that exists
// keeps the name it was created with when the setting changes, and so does
// a released session whose branch is in repo.git. The name is always one of
// the two derived from the session ID, never something the session says.
func (s *Service) sessionBranch(ctx context.Context, p core.Project, sessionID string) (string, error) {
	cur, err := branchName(branchPrefix(p), sessionID)
	if err != nil {
		return "", err
	}
	other := BranchPrefix
	if branchPrefix(p) == BranchPrefix {
		other = NeutralBranchPrefix
	}
	alt, _ := branchName(other, sessionID)
	dir, err := s.sessionDir(p, sessionID)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(dir); err == nil {
		b, err := os.ReadFile(s.branchFile(p, sessionID))
		switch got := strings.TrimSpace(string(b)); {
		case err == nil && (got == cur || got == alt):
			return got, nil
		case err == nil || errors.Is(err, os.ErrNotExist):
			// Checkouts made before the setting existed.
			return branchName(BranchPrefix, sessionID)
		default:
			return "", err
		}
	}
	repo := s.repoDir(p)
	if sha, err := s.revParse(ctx, repo, "refs/heads/"+cur); err != nil {
		return "", err
	} else if sha == "" {
		if sha, err := s.revParse(ctx, repo, "refs/heads/"+alt); err != nil {
			return "", err
		} else if sha != "" {
			return alt, nil
		}
	}
	return cur, nil
}

func (s *Service) sessionDir(p core.Project, sessionID string) (string, error) {
	if sessionID == "" || sessionID != filepath.Base(sessionID) || strings.HasPrefix(sessionID, ".") {
		return "", invalid("session id %q", sessionID)
	}
	return filepath.Join(s.projectDir(p), "sessions", sessionID), nil
}

// existingCheckout returns the directory of a checkout that exists, or an
// error wrapping core.ErrNotFound.
func (s *Service) existingCheckout(p core.Project, sessionID string) (string, error) {
	dir, err := s.sessionDir(p, sessionID)
	if err != nil {
		return "", err
	}
	if err := storage.Check(dir); errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%w: no checkout for session %s in project %s", core.ErrNotFound, sessionID, p.Slug)
	} else if err != nil {
		return "", err
	}
	return dir, nil
}

// Checkout creates the session's working tree: a clone of repo.git on branch
// work/<short-id> (galactus/<short-id> when AI traces are visible), started from GitHub's current default branch, or from
// the session branch if repo.git already has it (a released and resumed
// session). An existing checkout is returned as is.
//
// When GitHub cannot be reached within CheckoutFetchTimeout the checkout is
// made from repo.git's last fetched state and a warning is logged: a session
// on a stale base is better than no session.
func (s *Service) Checkout(ctx context.Context, projectID, sessionID string) (string, string, error) {
	p, err := s.activeProject(ctx, projectID)
	if err != nil {
		return "", "", err
	}
	branch, err := s.sessionBranch(ctx, p, sessionID)
	if err != nil {
		return "", "", err
	}
	dir, err := s.sessionDir(p, sessionID)
	if err != nil {
		return "", "", err
	}
	unlock := s.lock(p.ID)
	defer unlock()

	if _, err := os.Lstat(dir); err == nil {
		if err := storage.Check(dir); err != nil {
			return "", "", err
		}
		return dir, branch, nil
	}
	repo := s.repoDir(p)
	if err := s.refreshBounded(ctx, &p); err != nil {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		local, lerr := s.revParse(ctx, repo, "refs/heads/"+p.DefaultBranch)
		if lerr != nil || local == "" {
			return "", "", fmt.Errorf("fetch %s: %w", p.GitHubRepo, err)
		}
		s.warn("project: GitHub unreachable, checkout made from the last fetched state",
			"project", p.Slug, "session", sessionID, "base", local, "err", err)
	}
	if branch == p.DefaultBranch {
		return "", "", fmt.Errorf("session branch %s would be the default branch", branch)
	}
	start := "origin/" + p.DefaultBranch
	if sha, err := s.revParse(ctx, repo, "refs/heads/"+branch); err != nil {
		return "", "", err
	} else if sha != "" {
		start = "origin/" + branch
	} else if sha, err := s.revParse(ctx, repo, "refs/heads/"+p.DefaultBranch); err != nil {
		return "", "", err
	} else if sha == "" {
		return "", "", fmt.Errorf("default branch %s has no commits", p.DefaultBranch)
	}

	// Build next to the final path and rename, so a crash never leaves a
	// half-made checkout that the idempotent path would hand out.
	sessions := filepath.Dir(dir)
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		return "", "", err
	}
	tmp, err := s.disks.MkdirTemp(sessions, ".tmp-"+sessionID+"-")
	if err != nil {
		return "", "", err
	}
	defer s.disks.Remove(context.WithoutCancel(ctx), tmp)
	// --no-hardlinks: a hardlinked object file would let the session modify
	// repo.git's objects in place.
	if _, err := s.git(ctx, sessions, "clone", "--quiet", "--no-hardlinks", "--no-checkout", repo, tmp); err != nil {
		return "", "", err
	}
	// The identity of this moment: a clone that exists keeps the one it was
	// made with.
	gitName, gitEmail := s.committer(ctx)
	steps := [][]string{
		{"checkout", "--quiet", "--no-track", "-b", branch, start},
		{"config", "user.name", gitName},
		{"config", "user.email", gitEmail},
		{"config", "remote.origin.pushurl", pushURLNotice},
	}
	for _, args := range steps {
		if _, err := s.git(ctx, tmp, args...); err != nil {
			return "", "", err
		}
	}
	if tracesHidden(p) {
		// Before the rename no session has seen the clone, so git may run in it.
		tracked, err := s.git(ctx, tmp, "ls-files", "-z")
		if err != nil {
			return "", "", err
		}
		lines := "# Agent tool files stay out of this repository (Galactus, AI traces hidden).\n" +
			strings.Join(traceExcludes(strings.Split(tracked, "\x00")), "\n") + "\n"
		f, err := os.OpenFile(filepath.Join(tmp, ".git", "info", "exclude"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return "", "", err
		}
		_, werr := f.WriteString(lines)
		if cerr := f.Close(); werr != nil || cerr != nil {
			return "", "", errors.Join(werr, cerr)
		}
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(filepath.Dir(s.branchFile(p, sessionID)), 0o700); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(s.branchFile(p, sessionID), []byte(branch+"\n"), 0o600); err != nil {
		return "", "", err
	}
	if err := os.Rename(tmp, dir); err != nil {
		return "", "", err
	}
	return dir, branch, nil
}

// refreshBounded is refresh(p, 0) limited to CheckoutFetchTimeout.
func (s *Service) refreshBounded(ctx context.Context, p *core.Project) error {
	if s.CheckoutFetchTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.CheckoutFetchTimeout)
		defer cancel()
	}
	return s.refresh(ctx, p, 0)
}

// ReleaseCheckout collects the session branch into repo.git and removes the
// working tree. It refuses, with an error wrapping core.ErrConflict that
// lists what would be lost, while the checkout has uncommitted changes
// (untracked files included) or commits that are not on GitHub (for a
// project without GitHub: not in repo.git). ReleaseCheckoutForce removes it
// anyway.
func (s *Service) ReleaseCheckout(ctx context.Context, projectID, sessionID string) error {
	return s.release(ctx, projectID, sessionID, false)
}

// ReleaseCheckoutForce is ReleaseCheckout without the check: uncommitted
// changes and commits outside the session branch are discarded. The session
// branch itself is still collected into repo.git first.
func (s *Service) ReleaseCheckoutForce(ctx context.Context, projectID, sessionID string) error {
	return s.release(ctx, projectID, sessionID, true)
}

func (s *Service) release(ctx context.Context, projectID, sessionID string, force bool) error {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return err
	}
	branch, err := s.sessionBranch(ctx, p, sessionID)
	if err != nil {
		return err
	}
	dir, err := s.sessionDir(p, sessionID)
	if err != nil {
		return err
	}
	unlock := s.lock(p.ID)
	defer unlock()
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if has, err := s.sessionHasBranch(ctx, p, dir, branch); err != nil {
		if !force {
			return err
		}
	} else if has {
		if _, err := s.collect(ctx, p, dir, branch); err != nil && !force {
			return fmt.Errorf("keep session branch before removing checkout: %w", err)
		}
	}
	if !force {
		st, err := s.inspect(ctx, p, dir)
		if err != nil {
			return fmt.Errorf("cannot tell whether removing the checkout of session %s loses work (%v); release it with force to discard it anyway", sessionID, err)
		}
		if lost := st.wouldLose(p); lost != "" {
			return fmt.Errorf("%w: the checkout of session %s still has %s; deliver it (galactus ship) or commit it first, or release with force to discard it",
				core.ErrConflict, sessionID, lost)
		}
	}
	return s.removeCheckout(p, sessionID, dir)
}

// removingPrefix starts the names of checkouts that are being deleted.
const removingPrefix = ".removing-"

// removeCheckout deletes a checkout and what Galactus keeps about it. It is
// moved out of the way first: galactusd can stop in the middle, and half a
// checkout would pass for one in which somebody deleted files.
// SweepCheckouts finishes what was interrupted.
func (s *Service) removeCheckout(p core.Project, sessionID, dir string) error {
	if _, err := s.disks.Remove(context.Background(), s.snapshotDir(p, dir)); err != nil {
		return err
	}
	gone := filepath.Join(filepath.Dir(dir), removingPrefix+sessionID)
	if _, err := s.disks.Remove(context.Background(), gone); err != nil {
		return err
	}
	if err := os.Rename(dir, gone); err != nil {
		return err
	}
	os.Remove(s.branchFile(p, sessionID))
	_, err := s.disks.Remove(context.Background(), gone)
	return err
}

// Push sends the session branch to GitHub. It derives the branch from the
// session ID, never from anything the session says, refuses any destination
// that is or could be the default branch, and only force-pushes when GitHub's
// branch is exactly what Galactus pushed last.
func (s *Service) Push(ctx context.Context, projectID, sessionID string) error {
	p, err := s.activeProject(ctx, projectID)
	if err != nil {
		return err
	}
	unlock := s.lock(p.ID)
	defer unlock()
	_, err = s.push(ctx, p, sessionID, sessionID, false)
	return err
}

// push pushes the branch of the checkout sessionID. ask: it is for a pull
// request, and the owner is asked where they have to approve it. What waits does
// not get to GitHub at all: a workflow there could merge it.
func (s *Service) push(ctx context.Context, p core.Project, sessionID, actingSessionID string, ask bool) (string, error) {
	if p.GitHubRepo == "" {
		return "", fmt.Errorf("%w: project %s is not linked to a GitHub repository", core.ErrConflict, p.Slug)
	}
	branch, err := s.sessionBranch(ctx, p, sessionID)
	if err != nil {
		return "", err
	}
	dir, err := s.existingCheckout(p, sessionID)
	if err != nil {
		return "", err
	}
	repo := s.repoDir(p)
	ref := "refs/heads/" + branch

	if err := s.configureOrigin(ctx, repo, p.GitHubRepo); err != nil {
		return "", err
	}
	remoteHead, err := s.remoteDefault(ctx, repo, p.GitHubRepo)
	if err != nil {
		return "", err
	}
	if err := checkPushTarget(ref, branch, p.DefaultBranch, remoteHead); err != nil {
		return "", err
	}

	sha, err := s.collect(ctx, p, dir, branch)
	if err != nil {
		return "", err
	}
	if sha == "" {
		return "", fmt.Errorf("session has no branch %s", branch)
	}

	if core.MemoryOnly(ctx) {
		if err := s.refresh(ctx, &p, 0); err != nil {
			return "", err
		}
		if err := s.checkMemoryOnly(ctx, repo, "refs/remotes/origin/"+p.DefaultBranch, sha); err != nil {
			return "", err
		}
	}

	// What GitHub has now, and what we last put there.
	tracking := "refs/remotes/origin/" + branch
	if _, err := s.gitAuth(ctx, repo, p.GitHubRepo, "fetch", "--quiet", "--no-tags", "origin", "+"+ref+":"+tracking); err != nil {
		// A missing remote branch is not an error for us; anything else is.
		if out, lerr := s.gitAuth(ctx, repo, p.GitHubRepo, "ls-remote", "--heads", "origin", ref); lerr != nil || strings.TrimSpace(out) != "" {
			return "", err
		}
		s.git(ctx, repo, "update-ref", "-d", tracking)
	}
	remoteSHA, err := s.revParse(ctx, repo, tracking)
	if err != nil {
		return "", err
	}
	pushedRef := "refs/galactus/pushed/" + branch
	lastPushed, err := s.revParse(ctx, repo, pushedRef)
	if err != nil {
		return "", err
	}
	if remoteSHA == sha {
		if err := s.mayLeave(ctx, p, sessionID, actingSessionID, branch, sha, ask); err != nil {
			return "", err
		}
		_, err := s.git(ctx, repo, "update-ref", pushedRef, sha)
		return branch, err
	}
	if err := s.checkTraces(ctx, p, repo, sha); err != nil {
		return "", err
	}
	if err := s.checkLargeFiles(ctx, p, repo, sha); err != nil {
		return "", err
	}
	if err := s.mayLeave(ctx, p, sessionID, actingSessionID, branch, sha, ask); err != nil {
		return "", err
	}

	args := []string{"push", "--quiet", "--porcelain"}
	refspec := sha + ":" + ref
	switch {
	case remoteSHA == "":
		args = append(args, "--force-with-lease="+ref+":")
	case remoteSHA == lastPushed:
		// GitHub holds exactly our last push: the session may rewrite it.
		args = append(args, "--force-with-lease="+ref+":"+lastPushed)
		refspec = "+" + refspec
	default:
		// Someone else pushed to the branch: fast-forward only.
		anc, err := s.isAncestor(ctx, repo, remoteSHA, sha)
		if err != nil {
			return "", err
		}
		if !anc {
			return "", fmt.Errorf("%w: %s on GitHub has commits Raincall did not push; refusing to overwrite them (merge or rebase onto origin/%s first)", core.ErrConflict, branch, branch)
		}
		args = append(args, "--force-with-lease="+ref+":"+remoteSHA)
	}
	if err := checkPushTarget(ref, branch, p.DefaultBranch, remoteHead); err != nil {
		return "", err
	}
	args = append(args, "origin", refspec)
	if _, err := s.gitAuth(ctx, repo, p.GitHubRepo, args...); err != nil {
		return "", fmt.Errorf("push %s: %w", branch, err)
	}
	if _, err := s.git(ctx, repo, "update-ref", pushedRef, sha); err != nil {
		return "", err
	}
	_, err = s.git(ctx, repo, "update-ref", tracking, sha)
	return branch, err
}

// checkPushTarget is the last gate before any push of a session branch:
// the destination is exactly the branch derived for the checkout (want),
// carries a session prefix and is not the default branch.
func checkPushTarget(ref, want, defaultBranch, remoteHead string) error {
	branch, ok := strings.CutPrefix(ref, "refs/heads/")
	if !ok || branch != want || !isSessionBranch(branch) || strings.ContainsAny(branch, "*:^~ ") {
		return fmt.Errorf("refusing to push %q: not a session branch", ref)
	}
	if branch == defaultBranch || branch == remoteHead || defaultBranch == "" {
		return fmt.Errorf("refusing to push %q: it is the default branch", ref)
	}
	return nil
}

// remoteDefault asks GitHub which branch its HEAD points to.
func (s *Service) remoteDefault(ctx context.Context, repo, ghRepo string) (string, error) {
	out, err := s.gitAuth(ctx, repo, ghRepo, "ls-remote", "--symref", "origin", "HEAD")
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(line, "ref: "); ok {
			target, _, _ := strings.Cut(rest, "\t")
			if b, ok := strings.CutPrefix(target, "refs/heads/"); ok {
				return b, nil
			}
		}
	}
	return "", nil
}

func (s *Service) isAncestor(ctx context.Context, repo, a, b string) (bool, error) {
	if _, err := s.git(ctx, repo, "merge-base", "--is-ancestor", a, b); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// OpenPR pushes the session branch and opens a pull request against the
// default branch, or updates title and body of the open one. It records the
// pull request (PullRequests) and publishes core.TopicPullRequest; no other
// code publishes that topic. sessionID is the checkout key
// (Session.Checkout()); the record names that session. Callers that know
// which session acts use OpenPRAs.
func (s *Service) OpenPR(ctx context.Context, projectID, sessionID, title, body string) (core.PullRequest, error) {
	return s.OpenPRAs(ctx, projectID, sessionID, "", title, body)
}

// OpenPRAs is OpenPR for a session that works in another session's checkout
// (after a handoff): checkoutID is Session.Checkout(), which names the
// working tree and branch, and actingSessionID is the ID of the session that
// opens the pull request, which the record and the bus event carry. An
// empty actingSessionID means the checkout's own session.
func (s *Service) OpenPRAs(ctx context.Context, projectID, checkoutID, actingSessionID, title, body string) (core.PullRequest, error) {
	p, err := s.activeProject(ctx, projectID)
	if err != nil {
		return core.PullRequest{}, err
	}
	if strings.TrimSpace(title) == "" {
		return core.PullRequest{}, invalid("pull request title is required")
	}
	if actingSessionID == "" {
		actingSessionID = checkoutID
	}
	var agent core.AgentKind
	if !tracesHidden(p) {
		// Only the note needs the agent; an unknown session gets a generic one.
		if sess, err := s.store.GetSession(ctx, actingSessionID); err == nil {
			agent = sess.Agent
		}
	}
	// Before the push, so that a refused text leaves nothing on GitHub.
	if body, err = prBody(p, agent, title, body); err != nil {
		return core.PullRequest{}, err
	}
	unlock := s.lock(p.ID)
	branch, err := s.push(ctx, p, checkoutID, actingSessionID, true)
	unlock()
	if err != nil {
		return core.PullRequest{}, err
	}
	gh, err := s.github(ctx, p.GitHubRepo)
	if err != nil {
		return core.PullRequest{}, err
	}
	pr, err := gh.upsertPR(ctx, p.GitHubRepo, branch, p.DefaultBranch, title, body)
	if err != nil {
		return core.PullRequest{}, err
	}
	rec := s.recordPR(ctx, core.PullRequestOpened{ProjectID: p.ID, SessionID: actingSessionID, PR: pr, OpenedAt: s.now().UTC()})
	s.publish(core.TopicPullRequest, rec)
	return pr, nil
}

// shortSHA is for messages.
func shortSHA(sha string) string {
	if len(sha) > 10 {
		return sha[:10]
	}
	return sha
}
