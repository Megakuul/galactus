package project

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// A snapshot holds only what the project's repository does not have, one from
// before that is brought there, and one that relied on something that is gone
// is made anew.
func TestSnapshotShares(t *testing.T) { bothFormats(t, testSnapshotShares) }

func testSnapshotShares(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	e.remote("acme/app", "main", map[string]string{"a": strings.Repeat("a\n", 1000)})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	dir, _, err := e.svc.Checkout(ctx, p.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	repo := e.svc.repoDir(p)
	snap := filepath.Join(e.svc.projectDir(p), "snapshots", "s1.git")
	objects := func() (n int) {
		for _, pattern := range []string{"??/*", "pack/*.pack"} {
			found, _ := filepath.Glob(filepath.Join(snap, "objects", pattern))
			n += len(found)
		}
		return n
	}
	status := func() {
		t.Helper()
		if _, err := e.svc.CheckoutStatus(ctx, p.ID, "s1"); err != nil {
			t.Fatal(err)
		}
	}
	tip := func(want string) {
		t.Helper()
		if _, c, err := e.svc.ResolveCommit(ctx, p.ID, "s1", ""); err != nil || c != want {
			t.Fatalf("tip %q: %v, want %s", c, err, want)
		}
	}
	status()
	if n := objects(); n != 0 {
		t.Errorf("a fresh checkout has %d objects of its own", n)
	}
	mine := commitIn(t, dir, "mine", map[string]string{"m": "m\n"})
	status()
	if n := objects(); n != 3 {
		t.Errorf("one commit has %d objects of its own", n)
	}
	tip(mine)
	status()
	if n := objects(); n != 0 {
		t.Errorf("%d objects are left although the repository has them", n)
	}

	// Names of packs change on both sides; the objects are the same.
	gitT(t, repo, "repack", "-adq")
	gitT(t, dir, "repack", "-adq")
	status()
	if n := objects(); n != 0 {
		t.Errorf("after a repack %d are copied", n)
	}

	// A pack with the whole history and one commit that was not delivered.
	next := commitIn(t, dir, "next", map[string]string{"x": "x\n"})
	gitT(t, dir, "repack", "-adq")
	lacking := func() {
		t.Helper()
		status()
		packs, _ := filepath.Glob(filepath.Join(snap, "objects", "pack", "*.idx"))
		if len(packs) != 1 {
			t.Fatalf("packs: %v", packs)
		}
		if n := strings.Count(gitT(t, snap, "verify-pack", "-v", packs[0])+"\n", "\n"); n > 8 {
			t.Errorf("it holds more than the three objects of the commit: %d lines", n)
		}
	}
	lacking()
	lacking() // nothing changed
	os.Remove(filepath.Join(snap, sharedFile))
	lacking()
	tip(next)

	// From before anything was shared.
	os.RemoveAll(filepath.Join(snap, "objects"))
	os.Remove(filepath.Join(snap, sharedFile))
	gitT(t, dir, "clone", "--quiet", "--bare", "--no-hardlinks", dir, snap+".full")
	os.Rename(filepath.Join(snap+".full", "objects"), filepath.Join(snap, "objects"))
	if objects() == 0 {
		t.Fatal("the full copy is empty")
	}
	if err := e.svc.ShareSnapshots(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if n := objects(); n != 0 {
		t.Errorf("%d objects of the full copy are left", n)
	}

	// It believes the repository has a pack that it does not have.
	more := commitIn(t, dir, "more", map[string]string{"n": "n\n"})
	gitT(t, dir, "repack", "-adq")
	packs, _ := filepath.Glob(filepath.Join(dir, ".git", "objects", "pack", "*.pack"))
	fi, err := os.Stat(packs[0])
	if err != nil {
		t.Fatal(err)
	}
	wrong := loadShared(snap)
	wrong.Repo[strings.TrimSuffix(filepath.Base(packs[0]), ".pack")] = fi.Size()
	if err := wrong.save(snap); err != nil {
		t.Fatal(err)
	}
	tip(more)
}
