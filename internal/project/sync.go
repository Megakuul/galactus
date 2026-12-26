package project

// SyncCheckout: bringing the default branch into a running session.
//
// The checkout's .git is the agent's. Pushing into it (`git push <checkout>`)
// would run receive-pack there, which reads the checkout's config and runs
// its hooks (pre-receive, update, reference-transaction, proc-receive) and
// core.alternateRefsCommand outside the sandbox. Fetching from inside the
// checkout would need repo.git in the sandbox. Instead galactusd
//
//  1. fetches GitHub into repo.git (its own repository, token in env only),
//  2. builds a pack of the default branch's new objects in repo.git with
//     `git pack-objects`, minus what the checkout is known to have (its
//     session branch, collected through the snapshot, and its previous
//     origin/<default>), and indexes it in a private directory,
//  3. copies pack and index into .git/objects/pack and writes
//     .git/refs/remotes/origin/<default> as a loose ref, all through
//     os.Root, so a symlink in the checkout cannot redirect a write outside
//     it, and with temporary names renamed into place so git in the session
//     never sees half a file.
//
// No git process ever runs with the checkout as its repository here. The
// exclusion trusts that the checkout still has the objects of its own refs;
// an agent that deletes object files by hand only damages its own checkout.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/megakuul/galactus/internal/agentfile"
)

// SyncResult is what SyncCheckout did, for the agent.
type SyncResult struct {
	DefaultBranch string `json:"default_branch"`
	// Fetched is false when GitHub could not be reached (or the project has
	// no GitHub repository) and the last fetched state was used.
	Fetched bool `json:"fetched"`
	// NewCommits counts commits on the default branch that the session
	// branch does not contain yet.
	NewCommits int `json:"new_commits"`
	// Message says in a sentence or two what happened and what to run next.
	Message string `json:"message"`
}

// SyncCheckout fetches GitHub into repo.git and makes the default branch's
// tip available in the session's checkout as refs/remotes/origin/<default>.
// The agent merges or rebases itself. sessionID is Session.Checkout().
func (s *Service) SyncCheckout(ctx context.Context, projectID, sessionID string) (SyncResult, error) {
	p, err := s.activeProject(ctx, projectID)
	if err != nil {
		return SyncResult{}, err
	}
	branch, err := s.sessionBranch(ctx, p, sessionID)
	if err != nil {
		return SyncResult{}, err
	}
	dir, err := s.existingCheckout(p, sessionID)
	if err != nil {
		return SyncResult{}, err
	}
	unlock := s.lock(p.ID)
	defer unlock()

	var warning string
	res := SyncResult{}
	if p.GitHubRepo != "" {
		if err := s.refreshBounded(ctx, &p); err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			s.warn("project: GitHub unreachable, syncing the last fetched state", "project", p.Slug, "err", err)
			warning = "GitHub could not be reached, so this is the last fetched state, not necessarily GitHub's current one. "
		} else {
			res.Fetched = true
		}
	}
	res.DefaultBranch = p.DefaultBranch
	repo := s.repoDir(p)
	tip, err := s.revParse(ctx, repo, "refs/heads/"+p.DefaultBranch)
	if err != nil {
		return res, err
	}
	if tip == "" {
		return res, fmt.Errorf("default branch %s has no commits", p.DefaultBranch)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return res, err
	}
	defer root.Close()
	if err := checkLooseRefs(root); err != nil {
		return res, err
	}
	format, err := s.objectFormat(ctx, p)
	if err != nil {
		return res, err
	}
	// The pack and the ref written below are in the project's format.
	if err := checkCloneFormat(root, format); err != nil {
		return res, err
	}
	trackRef := "refs/remotes/origin/" + p.DefaultBranch

	// What the checkout is known to have.
	var haves []string
	sessionTip := ""
	if has, err := s.sessionHasBranch(ctx, p, dir, branch); err == nil && has {
		if sessionTip, err = s.collect(ctx, p, dir, branch); err != nil {
			return res, err
		}
	}
	if sessionTip != "" {
		haves = append(haves, sessionTip)
	}
	if old, err := readRef(root, trackRef, format); err != nil {
		return res, err
	} else if old != "" {
		if known, _ := s.revParse(ctx, repo, old); known != "" {
			haves = append(haves, known)
		}
	}

	if err := s.sendObjects(ctx, repo, format, root, tip, haves); err != nil {
		return res, fmt.Errorf("copy %s into the session: %w", p.DefaultBranch, err)
	}
	if err := writeLooseRef(root, trackRef, tip); err != nil {
		return res, fmt.Errorf("update origin/%s in the session: %w", p.DefaultBranch, err)
	}

	if sessionTip != "" {
		n, err := s.git(ctx, repo, "rev-list", "--count", tip, "^"+sessionTip)
		if err != nil {
			return res, err
		}
		res.NewCommits, _ = strconv.Atoi(n)
	}
	subject, _ := s.git(ctx, repo, "log", "-1", "--format=%s", tip)
	where := "GitHub's " + p.DefaultBranch
	if p.GitHubRepo == "" {
		where = "the project's " + p.DefaultBranch + " (the project has no GitHub repository)"
	}
	switch {
	case sessionTip != "" && res.NewCommits == 0:
		res.Message = fmt.Sprintf("%sorigin/%s is %s, now at %s (%q); your branch %s already contains it.",
			warning, p.DefaultBranch, where, shortSHA(tip), subject, branch)
	case sessionTip != "":
		res.Message = fmt.Sprintf("%sorigin/%s is %s, now at %s (%q). %d commit(s) are not on your branch %s yet: run `git merge origin/%s` or `git rebase origin/%s`.",
			warning, p.DefaultBranch, where, shortSHA(tip), subject, res.NewCommits, branch, p.DefaultBranch, p.DefaultBranch)
	default:
		res.Message = fmt.Sprintf("%sorigin/%s is %s, now at %s (%q). Your branch %s does not exist in the checkout; compare with `git log HEAD..origin/%s`.",
			warning, p.DefaultBranch, where, shortSHA(tip), subject, branch, p.DefaultBranch)
	}
	return res, nil
}

// checkLooseRefs refuses checkouts whose refs a loose ref file would not
// update (reftable storage).
func checkLooseRefs(root *os.Root) error {
	if !isRealDir(root, ".git") || !isRealDir(root, ".git/objects") {
		return errors.New("the session checkout has no regular .git directory")
	}
	if _, err := root.Lstat(".git/reftable"); err == nil {
		return errors.New("the session checkout uses reftable ref storage, which sync does not support")
	}
	cfg, err := readRootFile(root, ".git/config", maxGitConfig)
	if agentfile.Planted(err) {
		return err
	}
	if strings.Contains(strings.ToLower(cfg), "refstorage") {
		return errors.New("the session checkout sets extensions.refStorage, which sync does not support")
	}
	return nil
}

// readRef reads a ref from the checkout's files: the loose ref, else
// packed-refs. It returns "" when absent or not a plain object ID of the
// project's format. A file that is there and cannot be a ref is an error: a
// session whose branch seems to be missing would count as one without work,
// and its checkout would be deleted.
func readRef(root *os.Root, name string, format objectFormat) (string, error) {
	c, err := readRootFile(root, ".git/"+name, maxRefFile)
	if agentfile.Planted(err) {
		return "", err
	}
	if err == nil && c != "" {
		if sha := strings.TrimSpace(c); format.isOID(sha) {
			return sha, nil
		}
		return "", nil
	}
	found := ""
	err = eachPackedRef(root, format, func(ref, sha string) bool {
		if ref == name {
			found = sha
		}
		return found == ""
	})
	return found, err
}

// eachPackedRef calls yield for the refs in packed-refs until it returns
// false. The file can be large, so it is never in memory as a whole.
func eachPackedRef(root *os.Root, format objectFormat, yield func(name, sha string) bool) error {
	f, err := agentfile.OpenMax(root, ".git/packed-refs", maxPackedRefs)
	if err != nil {
		if agentfile.Planted(err) {
			return err
		}
		return nil // none, or a link out of the checkout
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, maxRefFile)
	for sc.Scan() {
		sha, name, ok := strings.Cut(strings.TrimSpace(sc.Text()), " ")
		if ok && format.isOID(sha) && !yield(name, sha) {
			return nil
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("the checkout's packed-refs cannot be read: %w", err)
	}
	return nil
}

// writeLooseRef points name at sha in the checkout. The loose file wins over
// any packed-refs entry.
func writeLooseRef(root *os.Root, name, sha string) error {
	p := ".git/" + name
	if err := root.MkdirAll(path.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := path.Join(path.Dir(p), ".galactus-"+path.Base(p)+".tmp")
	if err := agentfile.Write(root, tmp, []byte(sha+"\n"), 0o644); err != nil {
		return err
	}
	if fi, err := root.Lstat(p); err == nil && fi.IsDir() {
		root.Remove(tmp)
		return fmt.Errorf("%s is a directory", p)
	}
	return root.Rename(tmp, p)
}

// sendObjects copies the objects reachable from tip and not from haves into
// the checkout as one pack. Nothing is written when there are none.
func (s *Service) sendObjects(ctx context.Context, repo string, format objectFormat, root *os.Root, tip string, haves []string) error {
	for _, h := range haves {
		if anc, err := s.isAncestor(ctx, repo, tip, h); err != nil {
			return err
		} else if anc {
			return nil // the checkout has every object already
		}
	}
	tmp, err := os.MkdirTemp(s.cfg.DataDir, ".sync-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	packPath := filepath.Join(tmp, "p.pack")
	f, err := os.Create(packPath)
	if err != nil {
		return err
	}
	in := tip + "\n"
	for _, h := range haves {
		in += "^" + h + "\n"
	}
	_, err = s.gitBytes(ctx, repo, gitOpts{stdin: []byte(in), stdout: f}, "pack-objects", "--revs", "--stdout", "-q")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if n, err := packObjectCount(packPath); err != nil {
		return err
	} else if n == 0 {
		return nil
	}
	idxPath := filepath.Join(tmp, "p.idx")
	out, err := s.git(ctx, repo, "index-pack", "-o", idxPath, packPath)
	if err != nil {
		return err
	}
	hash := strings.TrimSpace(strings.TrimPrefix(out, "pack\t"))
	if !format.isOID(hash) {
		return fmt.Errorf("index-pack printed %q", out)
	}
	dst := ".git/objects/pack/pack-" + hash
	if err := root.MkdirAll(".git/objects/pack", 0o755); err != nil {
		return err
	}
	if _, err := root.Lstat(dst + ".idx"); err == nil {
		return nil // the same pack is already there
	}
	// The pack first: git only looks at packs that have an index.
	if err := copyIntoRoot(root, packPath, dst+".pack", 0o444); err != nil {
		return err
	}
	return copyIntoRoot(root, idxPath, dst+".idx", 0o444)
}

// packObjectCount reads the object count from a pack header.
func packObjectCount(p string) (uint32, error) {
	f, err := os.Open(p)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var h [12]byte
	if _, err := io.ReadFull(f, h[:]); err != nil {
		return 0, fmt.Errorf("pack header: %w", err)
	}
	if string(h[:4]) != "PACK" {
		return 0, errors.New("not a pack")
	}
	return uint32(h[8])<<24 | uint32(h[9])<<16 | uint32(h[10])<<8 | uint32(h[11]), nil
}

// copyIntoRoot writes src to dst inside root under a temporary name and
// renames it into place.
func copyIntoRoot(root *os.Root, src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := path.Join(path.Dir(dst), ".galactus-"+path.Base(dst)+".tmp")
	root.Remove(tmp)
	out, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tmp, dst)
	}
	if err != nil {
		root.Remove(tmp)
		if errors.Is(err, fs.ErrExist) {
			return nil
		}
	}
	return err
}
