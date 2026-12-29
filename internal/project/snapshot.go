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
//     from the checkout are dropped from it. What repo.git has is not copied
//     but seen through it (share.go).
//   - git then works on the snapshot only: update-ref there verifies the
//     claimed commit exists in the copy, and repo.git fetches from the
//     snapshot. Its upload-pack and the connectivity check see nothing but
//     objects that were in the checkout's own files or are in repo.git, so whatever the agent
//     planted, the most it can make Galactus collect is data it or its project already had.
//
// The same snapshot is the object store of CheckoutStatus's view, together
// with repo.git's objects (ours) as alternate.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agentfile"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/storage"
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
			if _, err := s.disks.Remove(ctx, snap); err != nil {
				return "", err
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(snap, "objects")); errors.Is(err, fs.ErrNotExist) {
		// Also a link whose disk is not there: it is only a copy.
		if storage.Check(snap) != nil {
			if _, err := s.disks.Remove(ctx, snap); err != nil {
				return "", err
			}
		}
		if err := s.disks.Mkdir(snap); err != nil {
			return "", err
		}
		if _, err := s.git(ctx, filepath.Dir(snap), "init", "--bare", "--quiet", format.initArg(), snap); err != nil {
			return "", err
		}
		os.RemoveAll(filepath.Join(snap, "hooks"))
	} else if err != nil {
		return "", err
	}
	// Not through a Root of its own: opening one blocks on a FIFO.
	const src = ".git/objects"
	dst := filepath.Join(snap, "objects")

	top, err := agentfile.Names(root, src, maxDirEntries)
	if err != nil {
		return "", fmt.Errorf("session objects: %w", err)
	}
	if err := s.shareWithRepo(p, snap); err != nil {
		return "", err
	}
	known, now := loadShared(snap), shared{Repo: map[string]int64{}, Kept: map[string]kept{}}
	// Packs last: git in the session may be repacking, and an object that is
	// gone as a file by then is in a pack.
	slices.SortFunc(top, func(a, b string) int { return cmp.Compare(len(a), len(b)) })
	loose := map[string][]string{}
	var oids []string
	for _, d := range top {
		if len(d) != 2 || !isHexStr(d) {
			continue
		}
		names, err := agentfile.Names(root, src+"/"+d, maxDirEntries)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		for _, n := range names {
			if format.isOID(d + n) {
				loose[d] = append(loose[d], n)
				oids = append(oids, d+n)
			}
		}
	}
	missing, err := s.notInRepo(ctx, p, oids)
	if err != nil {
		return "", err
	}
	for _, d := range top {
		switch {
		case len(d) == 2 && isHexStr(d):
			keep := map[string]bool{}
			for _, n := range loose[d] {
				if missing[d+n] {
					keep[n] = true
					if err := copyObjectFile(ctx, root, src+"/"+d+"/"+n, filepath.Join(dst, d, n), false); err != nil {
						return "", err
					}
				}
			}
			pruneExcept(filepath.Join(dst, d), keep)
		case d == "pack":
			names, err := agentfile.Names(root, src+"/pack", maxDirEntries)
			if err != nil {
				return "", err
			}
			keep := map[string]bool{}
			for _, n := range names {
				base, ok := strings.CutSuffix(n, ".pack")
				if !ok || !strings.HasPrefix(base, "pack-") || !format.isOID(base[5:]) {
					continue
				}
				name := src + "/pack/" + base
				fi, err := root.Lstat(name + ".pack")
				if err != nil || !fi.Mode().IsRegular() {
					continue // repacked meanwhile, or not git's
				}
				if size, ok := known.Repo[base]; ok && size == fi.Size() {
					now.Repo[base] = size
					continue
				}
				have := known.Kept[base]
				if _, err := os.Stat(filepath.Join(dst, "pack", have.Own+".pack")); err != nil {
					have = kept{}
				}
				var lacks []string
				if time.Since(have.At) > keptFor {
					var all bool
					if lacks, all, err = s.packMissing(ctx, p, root, format, base, name); err != nil {
						return "", err
					}
					if len(lacks) == 0 && !all {
						now.Repo[base] = fi.Size()
						continue
					}
					have.At = time.Now()
				}
				if have.Own != "" && have.Own != base {
					now.Kept[base] = have
					keep[have.Own+".pack"], keep[have.Own+".idx"] = true, true
					continue
				}
				// The pack before its index: git ignores a pack without one.
				if err := copyObjectFile(ctx, root, src+"/pack/"+base+".pack", filepath.Join(dst, "pack", base+".pack"), true); err != nil {
					return "", err
				}
				if err := copyObjectFile(ctx, root, src+"/pack/"+base+".idx", filepath.Join(dst, "pack", base+".idx"), true); err != nil {
					return "", err
				}
				have.Own = base
				if len(lacks) > 0 {
					if own, err := s.packOnly(ctx, snap, lacks); err == nil {
						have.Own = own
					} else if ctx.Err() != nil {
						return "", err
					} else {
						s.warn("project: a saved state keeps a whole pack", "snapshot", snap, "err", err)
					}
				}
				now.Kept[base] = have
				keep[have.Own+".pack"], keep[have.Own+".idx"] = true, true
			}
			pruneExcept(filepath.Join(dst, "pack"), keep)
		}
	}
	if err := now.save(snap); err != nil {
		return "", err
	}
	return snap, nil
}

// copyObjectFile copies one regular file out of the checkout unless the
// snapshot has it already (same size for packs, whose names are their
// checksum; loose objects are named by their hash). A missing source (git
// in the session repacked meanwhile) is skipped.
func copyObjectFile(ctx context.Context, src *os.Root, name, dst string, sizeCheck bool) error {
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
	in, fi, err := agentfile.Open(src, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer in.Close()
	if agentfile.Hollow(in, fi) {
		return fmt.Errorf("%s is not something git wrote: it is almost empty and claims to have %d MiB", name, fi.Size()>>20)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(dst), ".tmp-"+filepath.Base(dst))
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o400)
	if err != nil {
		return err
	}
	err = agentfile.Copy(ctx, out, in, fi.Size())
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
	refs := map[string]string{}
	err = eachPackedRef(root, format, func(name, sha string) bool {
		if strings.HasPrefix(name, "refs/heads/") || name == "refs/stash" {
			refs[name] = sha
		}
		return len(refs) <= maxBranches
	})
	if err != nil {
		return nil, err
	}
	if err := looseRefs(ctx, root, format, "refs/heads", refs); err != nil {
		return nil, err
	}
	if len(refs) > maxBranches {
		return nil, errTooManyBranches
	}
	if sha, err := readRef(root, "refs/stash", format); err != nil {
		return nil, err
	} else if sha != "" {
		refs["refs/stash"] = sha
	}
	head, err := readRootFile(root, ".git/HEAD", maxRefFile)
	if agentfile.Planted(err) {
		return nil, err
	}
	head = strings.TrimSpace(head)
	if target, ok := strings.CutPrefix(head, "ref: "); ok {
		sha, err := readRef(root, path.Clean(target), format)
		if err != nil {
			return nil, err
		}
		if sha != "" && strings.HasPrefix(target, "refs/") {
			refs["HEAD"] = sha
		}
	} else if isHex(head) {
		refs["HEAD"] = head
	}
	return refs, nil
}

var errTooManyBranches = fmt.Errorf("the session checkout has more than %d branches: %w", maxBranches, agentfile.ErrTooLarge)

// looseRefs adds the refs below dir that have a file of their own.
func looseRefs(ctx context.Context, root *os.Root, format objectFormat, dir string, refs map[string]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Git's own refs stay far below this; directories in directories without
	// end do not.
	if len(dir) > 4096 {
		return fmt.Errorf("the session checkout has a branch with a name of more than 4096 bytes: %w", agentfile.ErrTooLarge)
	}
	fi, err := root.Lstat(".git/" + dir)
	if err != nil || !fi.IsDir() {
		if err == nil && fi.Mode()&fs.ModeSymlink == 0 {
			return fmt.Errorf("%s should be a directory: %w", dir, agentfile.ErrNotRegular)
		}
		return nil
	}
	names, err := agentfile.Names(root, ".git/"+dir, maxBranches)
	if err != nil {
		if agentfile.Planted(err) {
			return err
		}
		return nil // gone meanwhile
	}
	for _, n := range names {
		name := dir + "/" + n
		fi, err := root.Lstat(".git/" + name)
		switch {
		case err != nil || fi.Mode()&fs.ModeSymlink != 0:
			continue
		case fi.IsDir():
			if err := looseRefs(ctx, root, format, name, refs); err != nil {
				return err
			}
			continue
		}
		c, err := readRootFile(root, ".git/"+name, maxRefFile)
		if agentfile.Planted(err) {
			return err
		}
		if sha := strings.TrimSpace(c); err == nil && format.isOID(sha) {
			refs[name] = sha
			if len(refs) > maxBranches {
				return errTooManyBranches
			}
		}
	}
	return nil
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
	sha, err := readRef(root, "refs/heads/"+branch, format)
	return sha != "", err
}

// collect copies the session branch from the checkout into repo.git and
// returns its commit ("" if the checkout has no such branch). Only this
// exact ref is collected, through the snapshot; see the top of this file.
// Every caller (Push, OpenPR, release, ResolveCommit, SyncCheckout) goes
// through here.
func (s *Service) collect(ctx context.Context, p core.Project, dir, branch string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, collectTimeout)
	defer cancel()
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
	sha, err := readRef(root, ref, format)
	if err != nil || sha == "" {
		return "", err
	}
	snap, err := s.snapshot(ctx, p, root, dir)
	if err != nil {
		return "", fmt.Errorf("collect %s from session: %w", branch, err)
	}
	// The objects are the agent's: a small one can unpack to any size.
	opts := gitOpts{memory: viewMemory, waitDelay: 5 * time.Second}
	_, err = s.gitWith(ctx, snap, opts, "update-ref", "refs/heads/session", sha)
	if err != nil && ctx.Err() == nil {
		// Something it shared may be gone from repo.git; the checkout has it.
		os.Remove(filepath.Join(snap, sharedFile))
		if snap, err = s.snapshot(ctx, p, root, dir); err == nil {
			_, err = s.gitWith(ctx, snap, opts, "update-ref", "refs/heads/session", sha)
		}
	}
	if err != nil {
		return "", fmt.Errorf("collect %s from session: the branch points at %s, which the checkout's own objects do not contain", branch, shortSHA(sha))
	}
	repo := s.repoDir(p)
	if _, err := s.gitWith(ctx, repo, opts, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", snap, "+refs/heads/session:"+ref); err != nil {
		return "", fmt.Errorf("collect %s from session: %w", branch, err)
	}
	return s.revParse(ctx, repo, ref)
}
