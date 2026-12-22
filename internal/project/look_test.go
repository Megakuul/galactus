package project

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func TestLookCopy(t *testing.T) { bothFormats(t, testLookCopy) }

func testLookCopy(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	e.remote("acme/app", "main", map[string]string{"a.txt": "a\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	dir, first, err := e.svc.LookCopy(ctx, p.ID, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if got := gitT(t, dir, "rev-parse", "HEAD"); got != first {
		t.Errorf("copy at %s, reported %s", got, first)
	}
	// Whatever happened to the copy, news replace it at the same path.
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("changed\n"), 0o644)
	tip := e.commitTo("acme/app", "main", map[string]string{"b.txt": "b\n"})
	again, second, err := e.svc.LookCopy(ctx, p.ID, "bob")
	if err != nil || again != dir || second != tip {
		t.Fatalf("%s %s %v, want %s %s", again, second, err, dir, tip)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(b) != "a\n" {
		t.Errorf("a.txt %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "b.txt")); string(b) != "b\n" {
		t.Errorf("b.txt %q", b)
	}
	if _, _, err := e.svc.LookCopy(ctx, p.ID, "../x"); err == nil {
		t.Error("a key with a path was accepted")
	}
}
