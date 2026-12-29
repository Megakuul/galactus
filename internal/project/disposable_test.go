package project

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// Only what git ignores goes, and of that only what tools make again or, when
// asked for, pictures and the like.
func TestDispose(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	e.remote("acme/app", "main", map[string]string{".gitignore": "node_modules/\n.env\n/art/\n*.log\n/build/\n", "logo.png": "committed"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	dir, _, err := e.svc.Checkout(ctx, p.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(t.TempDir(), "secret.png")
	for _, f := range []string{"node_modules/a/x.js", "web/node_modules/b.js", "build/app", "run.log", ".env", "art/notes.txt", "art/deep/tank.glb", "new.png", secret} {
		if !filepath.IsAbs(f) {
			f = filepath.Join(dir, f)
		}
		os.MkdirAll(filepath.Dir(f), 0o755)
		if err := os.WriteFile(f, make([]byte, 8192), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	os.Symlink(filepath.Dir(secret), filepath.Join(dir, "art", "out"))
	want := func(gone, kept []string) {
		t.Helper()
		for _, f := range gone {
			if _, err := os.Lstat(filepath.Join(dir, f)); !os.IsNotExist(err) {
				t.Errorf("%s is still there", f)
			}
		}
		for _, f := range kept {
			if _, err := os.Lstat(filepath.Join(dir, f)); err != nil {
				t.Errorf("%s: %v", f, err)
			}
		}
	}
	temp, assets, err := e.svc.Disposable(ctx, p.ID, "s1")
	if err != nil || temp == 0 || assets == 0 {
		t.Fatalf("%d, %d, %v", temp, assets, err)
	}
	rest := []string{".env", "art/notes.txt", "new.png", "logo.png", ".gitignore"}
	if n, err := e.svc.Dispose(ctx, p.ID, "s1", false); err != nil || n != temp {
		t.Errorf("freed %d of %d: %v", n, temp, err)
	}
	want([]string{"node_modules", "web/node_modules", "build", "run.log"}, append(rest, "art/deep/tank.glb"))
	if n, err := e.svc.Dispose(ctx, p.ID, "s1", true); err != nil || n != assets {
		t.Errorf("freed %d of %d: %v", n, assets, err)
	}
	want([]string{"art/deep/tank.glb"}, rest)
	if _, err := os.Stat(secret); err != nil {
		t.Error("followed a link out of the tree")
	}
}
