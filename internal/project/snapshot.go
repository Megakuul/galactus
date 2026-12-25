package project

// Reading a session checkout's git data (security review M1).
//
// The checkout's .git belongs to the agent, and the sandbox may be changing
// it while galactusd reads. Any git process that opens that directory as a
// repository, or as its object directory (GIT_OBJECT_DIRECTORY), honours
// objects/info/alternates, and git has no switch to turn the alternates file
// off. Refs may be symlinks; so may packed-refs, objects/ and everything
// below. Resolved on the host, all of these reach other projects' repo.git
// and checkouts. The first wave fetched from the checkout with upload-pack;
// a test (TestSessionCannotPullOtherProjects) showed that this copied
// another project's private commits into repo.git and on to GitHub.
//
// A structural check before the fetch would race with the running sandbox,
// so nothing here checks and then trusts. Instead:
//
//   - Refs are read in Go through os.Root (readRef, sessionRefs): a symlink
//     that leaves the checkout is an error, one inside it yields data the
//     agent controls anyway. Only object IDs come out.
//   - Objects are copied, through os.Root, into a snapshot: a bare
//     repository galactusd owns at <project>/snapshots/<session>.git, which
//     no sandbox mounts and which has the object format of repo.git
//     (objfmt.go). Only regular files named like loose objects of that format
//     (objects/xx/<hash>) and packs (objects/pack/pack-<hash>.pack + .idx)
//     are copied; objects/info (alternates, http-alternates, commit-graph,
//     multi-pack-index), .keep, .promisor and temporary files never are. The
//     snapshot is kept between calls and only new files are copied, so a
//     push costs what changed, not the whole history; files that vanished
//     from the checkout are dropped from it.
//   - git then works on the snapshot only: update-ref there verifies the
//     claimed commit exists in the copy, and repo.git fetches from the
//     snapshot. Its upload-pack and the connectivity check see nothing but
//     objects that were in the checkout's own files, so whatever the agent
//     planted, the most it can make Galactus collect is data it already had.
//
// The same snapshot is the object store of CheckoutStatus's view, together
// with repo.git's objects (ours) as alternate.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

func (s *Service) snapshotDir(p core.Project, dir string) string {
	return filepath.Join(s.projectDir(p), "snapshots", filepath.Base(dir)+".git")
}

// snapshot brings the snapshot of the checkout's objects up to date and
// returns its path. Callers hold the project lock.
func (s *Service) snapshot(ctx context.Context, p core.Project, root *os.Root, dir string) (string, error) {
	format, err := s.objectFormat(ctx, p)
	if err != nil {
		return "", err
	}
	if fi, err := root.Lstat(".git"); err != nil || !fi.IsDir() {
		return "", errors.New("the session checkout has no regular .git directory")
	}
	if err := checkCloneFormat(root, format); err != nil {
		return "", err
	}
	snap := s.snapshotDir(p, dir)
	if _, err := os.Stat(filepath.Join(snap, "objects")); err == nil {
		// A snapshot of another format (made before the project's format was
		// honoured) cannot hold this checkout's objects: start over.
		if have, err := s.repoFormat(ctx, snap); err != nil || have != format {
			if err := os.RemoveAll(snap); err != nil {
				return "", err
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(snap, "objects")); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(snap), 0o700); err != nil {
			return "", err
		}
		if _, err := s.git(ctx, filepath.Dir(snap), "init", "--bare", "--quiet", format.initArg(), snap); err != nil {
			return "", err
		}
		os.RemoveAll(filepath.Join(snap, "hooks"))
	} else if err != nil {
		return "", err
	}
	src, err := root.OpenRoot(".git/objects")
	if err != nil {
		return "", fmt.Errorf("session objects: %w", err)
	}
	defer src.Close()
	dst := filepath.Join(snap, "objects")

	top, err := readDirNames(src, ".")
	if err != nil {
		return "", err
	}
	// Packs last: git in the session may be repacking, and an object that is
	// gone as a file by then is in a pack.
	slices.SortFunc(top, func(a, b string) int { return cmp.Compare(len(a), len(b)) })
	for _, d := range top {
		switch {
		case len(d) == 2 && isHexStr(d):
			names, err := readDirNames(src, d)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return "", err
			}
			keep := map[string]bool{}
			for _, n := range names {
				if len(n) == format.hexLen()-2 && isHexStr(n) {
					keep[n] = true
					if err := copyObjectFile(src, d+"/"+n, filepath.Join(dst, d, n), false); err != nil {
						return "", err
					}
				}
			}
			pruneExcept(filepath.Join(dst, d), keep)
		case d == "pack":
			names, err := readDirNames(src, "pack")
			if err != nil {
				return "", err
			}
			keep := map[string]bool{}
			for _, n := range names {
				base, ok := strings.CutSuffix(n, ".pack")
				if !ok || !strings.HasPrefix(base, "pack-") || !format.isOID(base[5:]) {
					continue
				}
				// The pack before its index: git ignores a pack without one.
				if err := copyObjectFile(src, "pack/"+base+".pack", filepath.Join(dst, "pack", base+".pack"), true); err != nil {
					return "", err
				}
				if err := copyObjectFile(src, "pack/"+base+".idx", filepath.Join(dst, "pack", base+".idx"), true); err != nil {
					return "", err
				}
				keep[base+".pack"], keep[base+".idx"] = true, true
			}
			pruneExcept(filepath.Join(dst, "pack"), keep)
		}
	}
	return snap, nil
}

func readDirNames(r *os.Root, name string) ([]string, error) {
	f, err := r.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Readdirnames(-1)
}

// copyObjectFile copies one regular file out of the checkout unless the
// snapshot has it already (same size for packs, whose names are their
// checksum; loose objects are named by their hash). A missing source (git
// in the session repacked meanwhile) is skipped.
func copyObjectFile(src *os.Root, name, dst string, sizeCheck bool) error {
	fi, err := src.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return nil
	}
	if have, err := os.Lstat(dst); err == nil && (!sizeCheck || have.Size() == fi.Size()) {
		return nil
	}
	in, err := src.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer in.Close()
	if st, err := in.Stat(); err != nil || !st.Mode().IsRegular() {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(dst), ".tmp-"+filepath.Base(dst))
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o400)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

func pruneExcept(dir string, keep map[string]bool) {
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if !keep[e.Name()] {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func isHexStr(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

// openCheckout opens a checkout whose .git is a real directory.
func openCheckout(dir string) (*os.Root, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	if !isRealDir(root, ".git") {
		root.Close()
		return nil, fmt.Errorf("session checkout %s: .git is not a directory", dir)
	}
	return root, nil
}

// sessionRefs lists the checkout's local branches, stash and HEAD
// (name -> object ID), read through os.Root.
func (s *Service) sessionRefs(ctx context.Context, p core.Project, dir string) (map[string]string, error) {
	format, err := s.objectFormat(ctx, p)
	if err != nil {
		return nil, err
	}
	root, err := openCheckout(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := checkCloneFormat(root, format); err != nil {
		return nil, err
	}
	isHex := format.isOID
	readRef := func(root *os.Root, name string) string { return readRef(root, name, format) }
	refs := map[string]string{}
	if packed, err := readRootFile(root, ".git/packed-refs"); err == nil {
		for _, line := range strings.Split(packed, "\n") {
			sha, name, ok := strings.Cut(strings.TrimSpace(line), " ")
			if ok && isHex(sha) && (strings.HasPrefix(name, "refs/heads/") || name == "refs/stash") {
				refs[name] = sha
			}
		}
	}
	_ = fs.WalkDir(root.FS(), ".git/refs/heads", func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if c, err := readRootFile(root, p); err == nil && isHex(strings.TrimSpace(c)) {
			refs[strings.TrimPrefix(p, ".git/")] = strings.TrimSpace(c)
		}
		return nil
	})
	if sha := readRef(root, "refs/stash"); sha != "" {
		refs["refs/stash"] = sha
	}
	head, _ := readRootFile(root, ".git/HEAD")
	head = strings.TrimSpace(head)
	if target, ok := strings.CutPrefix(head, "ref: "); ok {
		if sha := readRef(root, path.Clean(target)); sha != "" && strings.HasPrefix(target, "refs/") {
			refs["HEAD"] = sha
		}
	} else if isHex(head) {
		refs["HEAD"] = head
	}
	return refs, nil
}

// sessionHasBranch reports whether the checkout has the branch.
func (s *Service) sessionHasBranch(ctx context.Context, p core.Project, dir, branch string) (bool, error) {
	format, err := s.objectFormat(ctx, p)
	if err != nil {
		return false, err
	}
	root, err := openCheckout(dir)
	if err != nil {
		return false, err
	}
	defer root.Close()
	if err := checkCloneFormat(root, format); err != nil {
		return false, err
	}
	return readRef(root, "refs/heads/"+branch, format) != "", nil
}

// collect copies the session branch from the checkout into repo.git and
// returns its commit ("" if the checkout has no such branch). Only this
// exact ref is collected, through the snapshot; see the top of this file.
// Every caller (Push, OpenPR, release, ResolveCommit, SyncCheckout) goes
// through here.
func (s *Service) collect(ctx context.Context, p core.Project, dir, branch string) (string, error) {
	format, err := s.objectFormat(ctx, p)
	if err != nil {
		return "", err
	}
	root, err := openCheckout(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := checkCloneFormat(root, format); err != nil {
		return "", err
	}
	ref := "refs/heads/" + branch
	sha := readRef(root, ref, format)
	if sha == "" {
		return "", nil
	}
	snap, err := s.snapshot(ctx, p, root, dir)
	if err != nil {
		return "", fmt.Errorf("collect %s from session: %w", branch, err)
	}
	if _, err := s.git(ctx, snap, "update-ref", "refs/heads/session", sha); err != nil {
		return "", fmt.Errorf("collect %s from session: the branch points at %s, which the checkout's own objects do not contain", branch, shortSHA(sha))
	}
	repo := s.repoDir(p)
	if _, err := s.git(ctx, repo, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", snap, "+refs/heads/session:"+ref); err != nil {
		return "", fmt.Errorf("collect %s from session: %w", branch, err)
	}
	return s.revParse(ctx, repo, ref)
}
