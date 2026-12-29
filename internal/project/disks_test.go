package project

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/storage"
)

// The repository of a project goes to another disk and back while git reads
// it, new copies are made where there is room, and all of it goes in the end.
func TestRepositoryMoves(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	e.remote("me/app", "main", map[string]string{"a.txt": "a"})
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "App", GitHubRepo: "me/app"})
	if err != nil {
		t.Fatal(err)
	}
	disks := filepath.Join(t.TempDir(), "disks")
	extra := filepath.Join(disks, "one", "galactus")
	if err := os.MkdirAll(extra, 0o700); err != nil {
		t.Fatal(err)
	}
	if s, err := storage.Stat(extra); err != nil || s.Free < 5<<30 {
		t.Skip("too little room to pass for a disk")
	}
	e.svc.disks = storage.New(e.svc.cfg.DataDir, disks)
	repo := e.svc.repoDir(p)
	want, err := e.svc.revParse(ctx, repo, "HEAD")
	if err != nil || want == "" {
		t.Fatal(want, err)
	}
	stop, readers := make(chan struct{}), make(chan error, 4)
	for range cap(readers) {
		go func() {
			for {
				select {
				case <-stop:
					readers <- nil
					return
				default:
				}
				if got, err := e.svc.revParse(ctx, repo, "HEAD"); err != nil || got != want {
					readers <- err
					return
				}
			}
		}()
	}
	for _, to := range []string{extra, ""} {
		m, err := e.svc.disks.Begin(ctx, repo, to, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Copy(ctx); err != nil {
			t.Fatal(err)
		}
		if err := e.svc.WhileRepoRests(ctx, p.ID, func() error { return m.Swap(ctx) }); err != nil {
			t.Fatal(err)
		}
		if _, err := m.End(ctx); err != nil {
			t.Fatal(err)
		}
		if on := e.svc.disks.On(repo); on != to {
			t.Errorf("it is on %q, want %q", on, to)
		}
	}
	close(stop)
	for range cap(readers) {
		if err := <-readers; err != nil {
			t.Error(err)
		}
	}

	// Copies of it are made on the other disk, which has more room.
	dir, _, err := e.svc.Checkout(ctx, p.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CheckoutStatus(ctx, p.ID, "s1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.LookCopy(ctx, p.ID, "u"); err != nil {
		t.Fatal(err)
	}
	d := e.svc.DataDirs(p)
	for _, path := range []string{dir, d.Snapshots["s1"], d.Looks["u"]} {
		if e.svc.disks.On(path) != extra {
			t.Errorf("%q is on %q", path, e.svc.disks.On(path))
		}
	}
	if _, err := e.svc.DropCopy(ctx, p.ID, d.Snapshots["s1"]); err != nil {
		t.Error(err)
	}
	if _, err := e.svc.CheckoutStatus(ctx, p.ID, "s1"); err != nil {
		t.Errorf("after its copy was deleted: %v", err)
	}
	if err := e.svc.Archive(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.DropProject(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(extra, "*", "*")); len(left) > 0 {
		t.Errorf("left: %v", left)
	}
}
