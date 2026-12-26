package project

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func TestFilesGitHubRefuses(t *testing.T) { bothFormats(t, testFilesGitHubRefuses) }

func testFilesGitHubRefuses(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	old := strings.Repeat("o", 2000)
	e.remote("acme/app", "main", map[string]string{"old.bin": old})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	dir, _, err := e.svc.Checkout(ctx, p.ID, "sess0001")
	if err != nil {
		t.Fatal(err)
	}
	commitIn(t, dir, "small", map[string]string{"a.txt": strings.Repeat("a", 1000)})
	repo := filepath.Join(dir, ".git")
	over := func() error { return e.svc.checkFilesOver(ctx, p, repo, gitT(t, dir, "rev-parse", "HEAD"), 1000) }
	if err := over(); err != nil {
		t.Errorf("a file of just the limit, and one GitHub has already: %v", err)
	}
	commitIn(t, dir, "model", map[string]string{"assets/iron golem.glb": strings.Repeat("g", 1001)})
	if err := os.Remove(filepath.Join(dir, "assets", "iron golem.glb")); err != nil {
		t.Fatal(err)
	}
	gitT(t, dir, "add", "-A")
	commitIn(t, dir, "without it again", map[string]string{"b.txt": "b"})
	if err := over(); err == nil || !strings.Contains(err.Error(), "assets/iron golem.glb in commit ") || !strings.Contains(err.Error(), "1001 bytes") {
		t.Errorf("a file that is only in an earlier commit: %v", err)
	}
}
