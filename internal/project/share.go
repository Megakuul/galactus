package project

// What a snapshot shares with repo.git (decision D193).
//
// A checkout starts as a clone, so nearly all of its objects are in repo.git
// already, and more come there with each push. A snapshot therefore has
// repo.git/objects as its alternate and copies only what is not in it. Both
// are galactusd's own and of one project; the checkout itself still shares
// nothing (checkout.go), and its alternates are still never read.
//
// What a snapshot relies on must stay: galactusd's git never prunes
// unreachable objects (gc.pruneExpire in git.go keeps them in one pack). The
// checkout has every object as well, so a snapshot that lost one is made anew.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agentfile"
	"github.com/megakuul/galactus/internal/core"
)

const (
	sharedFile = "galactus-shared"
	// keptFor is how long a pack counts as not in repo.git before it is
	// compared again: a push may have brought the rest there.
	keptFor = 24 * time.Hour
	// maxPackIndex bounds the index of a pack that is read for comparing.
	maxPackIndex = 256 << 20
)

// shared is what a snapshot knows about the packs of its checkout.
type shared struct {
	Repo map[string]int64 `json:"repo"` // all objects are in repo.git; size of the pack
	Kept map[string]kept  `json:"kept"`
}

// kept is a pack of the checkout of which repo.git lacks something.
type kept struct {
	At time.Time `json:"at"` // when it was compared
	// Own is the snapshot's pack with what is lacking; the whole pack under
	// its own name if that could not be made.
	Own string `json:"own"`
}

func loadShared(snap string) shared {
	x := shared{}
	if b, err := os.ReadFile(filepath.Join(snap, sharedFile)); err == nil {
		_ = json.Unmarshal(b, &x) // unreadable: compared again
	}
	if x.Repo == nil {
		x.Repo = map[string]int64{}
	}
	if x.Kept == nil {
		x.Kept = map[string]kept{}
	}
	return x
}

func (x shared) save(snap string) error {
	b, err := json.Marshal(x)
	if err != nil {
		return err
	}
	tmp := filepath.Join(snap, sharedFile+".tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(snap, sharedFile))
}

// shareWithRepo makes repo.git's objects visible in the snapshot. The path is
// written each time: the project may have been moved.
func (s *Service) shareWithRepo(p core.Project, snap string) error {
	file := filepath.Join(snap, "objects", "info", "alternates")
	want := s.objectsDir(p) + "\n"
	if have, err := os.ReadFile(file); err == nil && string(have) == want {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	return os.WriteFile(file, []byte(want), 0o600)
}

// notInRepo returns which of the objects repo.git does not have.
func (s *Service) notInRepo(ctx context.Context, p core.Project, oids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(oids) == 0 {
		return out, nil
	}
	b, err := s.gitBytes(ctx, s.repoDir(p), gitOpts{stdin: []byte(strings.Join(oids, "\n") + "\n")},
		"cat-file", "--batch-check=%(objecttype)", "--buffer")
	if err != nil {
		return nil, err
	}
	lines := bufio.NewScanner(strings.NewReader(string(b)))
	for lines.Scan() {
		if oid, ok := strings.CutSuffix(lines.Text(), " missing"); ok {
			out[oid] = true
		}
	}
	return out, lines.Err()
}

// packMissing returns the objects of a pack of the checkout that repo.git does
// not have, by its index; the pack itself is not read, so nothing is copied
// first. all: it cannot be told, so all of them count. An index that lies
// costs the session its own objects only.
func (s *Service) packMissing(ctx context.Context, p core.Project, root *os.Root, format objectFormat, base, name string) (oids []string, all bool, err error) {
	if a, err := os.Stat(filepath.Join(s.objectsDir(p), "pack", base+".pack")); err == nil {
		if b, err := root.Lstat(name + ".pack"); err == nil && a.Size() == b.Size() {
			return nil, false, nil
		}
	}
	idx, err := agentfile.Read(root, name+".idx", maxPackIndex)
	if err != nil {
		return nil, true, nil
	}
	list, err := s.gitBytes(ctx, s.repoDir(p), gitOpts{stdin: idx, memory: viewMemory, waitDelay: 5 * time.Second}, "show-index", "--object-format="+string(format))
	if err != nil {
		return nil, true, ctx.Err()
	}
	lines := bufio.NewScanner(strings.NewReader(string(list)))
	for lines.Scan() {
		if f := strings.Fields(lines.Text()); len(f) >= 2 && format.isOID(f[1]) {
			oids = append(oids, f[1])
		}
	}
	if err := lines.Err(); err != nil || len(oids) == 0 {
		return nil, true, err
	}
	missing, err := s.notInRepo(ctx, p, oids)
	return slices.DeleteFunc(oids, func(oid string) bool { return !missing[oid] }), false, err
}

// packOnly makes a pack of these objects, which are in a pack the snapshot has
// a copy of, and returns its name.
func (s *Service) packOnly(ctx context.Context, snap string, oids []string) (string, error) {
	o := gitOpts{stdin: []byte(strings.Join(oids, "\n") + "\n"), memory: viewMemory, waitDelay: 5 * time.Second}
	// Without a search for new deltas; those that are there are kept.
	id, err := s.gitWith(ctx, snap, o, "pack-objects", "-q", "--window=0", filepath.Join("objects", "pack", "pack"))
	return "pack-" + id, err
}

// ShareSnapshots brings the snapshots made before they shared anything up to
// date, so that they take their space only once. It goes on where it stopped.
func (s *Service) ShareSnapshots(ctx context.Context, projectID string) error {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return err
	}
	snaps, _ := filepath.Glob(filepath.Join(s.projectDir(p), "snapshots", "*.git"))
	var errs []error
	for _, snap := range snaps {
		if _, err := os.Lstat(filepath.Join(snap, sharedFile)); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		dir := filepath.Join(s.projectDir(p), "sessions", strings.TrimSuffix(filepath.Base(snap), ".git"))
		errs = append(errs, func() error {
			unlock := s.lock(projectID) // for each anew: others need the project as well
			defer unlock()
			root, err := openCheckout(dir)
			if err != nil {
				return nil // on a disk that is away, or deleted just now
			}
			defer root.Close()
			_, err = s.snapshot(ctx, p, root, dir)
			return err
		}())
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return errors.Join(errs...)
}

// forgetShared makes every snapshot compare anew: repo.git is another one.
func (s *Service) forgetShared(p core.Project) {
	files, _ := filepath.Glob(filepath.Join(s.projectDir(p), "snapshots", "*.git", sharedFile))
	for _, f := range files {
		os.Remove(f)
	}
}
