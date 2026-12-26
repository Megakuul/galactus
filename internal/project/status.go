package project

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// CheckoutStatus describes a session checkout as git sees it.
type CheckoutStatus struct {
	// Branch is the checked-out branch, "(detached)" or "(unknown)".
	Branch        string `json:"branch"`
	DefaultBranch string `json:"default_branch"`
	// Ahead and Behind count commits of HEAD that the default branch does
	// not have and the other way round (repo.git's default branch, which
	// follows GitHub's as of the last fetch).
	Ahead  int `json:"ahead"`
	Behind int `json:"behind"`
	// Uncommitted is the number of changed, staged, deleted or untracked
	// files (ignored files and the generated instruction block excluded).
	Uncommitted int `json:"uncommitted"`
	// Unpushed is the number of commits on the checkout's local branches,
	// stash and HEAD that are not on GitHub (for a project without GitHub:
	// not in the project repository).
	Unpushed          int       `json:"unpushed"`
	LastCommitSubject string    `json:"last_commit_subject"`
	LastCommitTime    time.Time `json:"last_commit_time"`
}

// CheckoutStatus reports the state of a session's checkout without running
// git with anything from the checkout's .git except objects and index. It
// returns an error wrapping core.ErrNotFound if the checkout does not exist.
func (s *Service) CheckoutStatus(ctx context.Context, projectID, sessionID string) (CheckoutStatus, error) {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return CheckoutStatus{}, err
	}
	dir, err := s.existingCheckout(p, sessionID)
	if err != nil {
		return CheckoutStatus{}, err
	}
	unlock := s.lock(p.ID)
	defer unlock()
	st, err := s.inspect(ctx, p, dir)
	if err != nil {
		return CheckoutStatus{}, err
	}
	return st.CheckoutStatus, nil
}

// inspection is CheckoutStatus plus the details ReleaseCheckout reports.
type inspection struct {
	CheckoutStatus
	files       []string       // uncommitted paths
	unpushedRef map[string]int // local ref -> commits not published
}

// wouldLose describes what removing the checkout would lose, "" if nothing.
func (in inspection) wouldLose(p core.Project) string {
	var parts []string
	if in.Uncommitted > 0 {
		shown := in.files
		if len(shown) > 5 {
			shown = shown[:5]
		}
		more := ""
		if len(in.files) > len(shown) {
			more = fmt.Sprintf(", and %d more", len(in.files)-len(shown))
		}
		parts = append(parts, fmt.Sprintf("%d uncommitted file(s) (%s%s)", in.Uncommitted, strings.Join(shown, ", "), more))
	}
	if in.Unpushed > 0 {
		where := "GitHub"
		if p.GitHubRepo == "" {
			where = "the project repository"
		}
		refs := make([]string, 0, len(in.unpushedRef))
		for r, n := range in.unpushedRef {
			refs = append(refs, fmt.Sprintf("%s: %d", strings.TrimPrefix(r, "refs/heads/"), n))
		}
		sort.Strings(refs)
		parts = append(parts, fmt.Sprintf("%d commit(s) not on %s (%s)", in.Unpushed, where, strings.Join(refs, ", ")))
	}
	return strings.Join(parts, " and ")
}

// inspect gathers the status. Callers hold the project lock.
func (s *Service) inspect(ctx context.Context, p core.Project, dir string) (inspection, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, inspectTimeout, errViewTimeout)
	defer cancel()
	in := inspection{unpushedRef: map[string]int{}}
	in.DefaultBranch = p.DefaultBranch
	refs, err := s.sessionRefs(ctx, p, dir)
	if err != nil {
		return in, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return in, err
	}
	defer root.Close()
	in.Branch = readBranch(root)
	head := refs["HEAD"]
	repo := s.repoDir(p)
	// Objects only from the snapshot (the checkout's own object files) and
	// repo.git: a HEAD or branch naming a commit the checkout does not hold
	// itself (alternates into another project) resolves to nothing.
	snap, err := s.snapshot(ctx, p, root, dir)
	if err != nil {
		return in, err
	}
	view, err := s.openView(ctx, p, root, dir, viewOpts{head: head, objects: filepath.Join(snap, "objects"), alternates: s.objectsDir(p), exclude: true})
	if err != nil {
		return in, err
	}
	defer view.close()

	// -z output: "XY path\0", renames and copies add "orig\0".
	out, err := view.gitRaw(ctx, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignore-submodules=all", "--no-renames")
	if err != nil {
		return in, fmt.Errorf("status: %w", err)
	}
	for _, rec := range strings.Split(out, "\x00") {
		if len(rec) > 3 {
			in.files = append(in.files, rec[3:])
		}
	}
	in.Uncommitted = len(in.files)

	if head != "" {
		log, err := view.git(ctx, "log", "-1", "--format=%ct%x00%s", head)
		if err != nil {
			return in, fmt.Errorf("last commit: %w", err)
		}
		if ts, subj, ok := strings.Cut(log, "\x00"); ok {
			if sec, err := strconv.ParseInt(ts, 10, 64); err == nil {
				in.LastCommitTime = time.Unix(sec, 0).UTC()
			}
			in.LastCommitSubject = subj
		}
		if def, _ := s.revParse(ctx, repo, "refs/heads/"+p.DefaultBranch); def != "" {
			lr, err := view.git(ctx, "rev-list", "--left-right", "--count", head+"..."+def)
			if err != nil {
				return in, fmt.Errorf("ahead/behind: %w", err)
			}
			f := strings.Fields(lr)
			if len(f) == 2 {
				in.Ahead, _ = strconv.Atoi(f[0])
				in.Behind, _ = strconv.Atoi(f[1])
			}
		}
	}

	// Published: GitHub's branches as of the last fetch, or for a local
	// project the branches of repo.git.
	pattern := "refs/remotes/origin/"
	if p.GitHubRepo == "" {
		pattern = "refs/heads/"
	}
	pub, err := s.git(ctx, repo, "for-each-ref", "--format=%(objectname)", pattern)
	if err != nil {
		return in, err
	}
	var not strings.Builder
	for _, sha := range strings.Fields(pub) {
		not.WriteString("^" + sha + "\n")
	}
	local := map[string]string{}
	for name, sha := range refs {
		if name == "HEAD" || name == "refs/stash" || strings.HasPrefix(name, "refs/heads/") {
			local[name] = sha
		}
	}
	var all strings.Builder
	for name, sha := range local {
		n, err := view.countNotIn(ctx, sha+"\n", not.String())
		if err != nil {
			return in, fmt.Errorf("unpushed commits of %s: %w", name, err)
		}
		if n > 0 && name != "HEAD" {
			in.unpushedRef[name] = n
		}
		all.WriteString(sha + "\n")
	}
	if len(local) > 0 {
		if in.Unpushed, err = view.countNotIn(ctx, all.String(), not.String()); err != nil {
			return in, err
		}
	}
	if in.Unpushed > 0 && len(in.unpushedRef) == 0 {
		in.unpushedRef["HEAD (detached)"] = in.Unpushed
	}
	return in, nil
}

func (s *Service) objectsDir(p core.Project) string { return s.repoDir(p) + "/objects" }

// countNotIn counts the commits reachable from the revisions in tips
// (newline separated) and not from those in not ("^sha" lines). Objects the
// checkout claims but does not have are ignored rather than fatal.
func (v *indexView) countNotIn(ctx context.Context, tips, not string) (int, error) {
	out, err := v.gitWith(ctx, []byte(tips+not),
		"rev-list", "--count", "--ignore-missing", "--stdin")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(out))
}

// gitRaw is git without trimming, for -z output.
func (v *indexView) gitRaw(ctx context.Context, args ...string) (string, error) {
	b, err := v.gitBytes(ctx, nil, args...)
	return string(b), err
}
