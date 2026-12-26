package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func TestBundle(t *testing.T) { bothFormats(t, testBundle) }

// What one Galactus has of a project arrives at another: finished work, the
// branches of others, and the commits of open sessions that are nowhere else.
func testBundle(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, nil)
	bare := e.remote("me/app", "trunk", map[string]string{"a.txt": "1\n"})
	gitT(t, bare, "tag", "v1", "trunk")
	theirs := e.commitTo("me/app", "trunk", map[string]string{"a.txt": "2\n"})
	gitT(t, bare, "branch", "feature", "trunk")
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "App", GitHubRepo: "me/app"})
	if err != nil {
		t.Fatal(err)
	}
	later := e.commitTo("me/app", "trunk", map[string]string{"a.txt": "3\n"})
	dir, branch, err := e.svc.Checkout(ctx, p.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	mine := commitIn(t, dir, "feat: mine", map[string]string{"mine.txt": "1\n"})
	gitT(t, dir, "branch", "try")
	gitT(t, dir, "checkout", "--quiet", "try")
	tried := commitIn(t, dir, "try", map[string]string{"try.txt": "1\n"})
	gitT(t, dir, "checkout", "--quiet", branch)
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("stashed\n"), 0o600)
	gitT(t, dir, "stash", "--quiet")
	os.WriteFile(filepath.Join(dir, "draft.txt"), []byte("draft\n"), 0o600)
	before := gitT(t, e.svc.repoDir(p), "for-each-ref")

	if u, err := e.svc.UnsavedFiles(ctx, p.ID); err != nil || !slices.Equal(u, []Unsaved{{"s1", 1}}) {
		t.Errorf("%+v %v", u, err)
	}
	file := filepath.Join(t.TempDir(), "code")
	branches, err := e.svc.Bundle(ctx, p.ID, file)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"feature", branch, "stash-s1", "trunk", "try"}; !slices.Equal(branches, sorted(want)) {
		t.Errorf("%q", branches)
	}
	if after := gitT(t, e.svc.repoDir(p), "for-each-ref"); after != before {
		t.Errorf("exporting changed the project:\n%s\n%s", before, after)
	}

	other := newEnv(t, nil)
	q, err := other.svc.CreateFromBundle(ctx, core.CreateProject{Name: "App"}, file, "trunk")
	if err != nil {
		t.Fatal(err)
	}
	repo := other.svc.repoDir(q)
	for ref, want := range map[string]string{"refs/heads/trunk": later, "refs/heads/feature": theirs, "refs/heads/" + branch: mine, "refs/heads/try": tried, "HEAD": later} {
		if got, _ := gitTErr(repo, "rev-parse", ref); strings.TrimSpace(got) != want {
			t.Errorf("%s is %s", ref, got)
		}
	}
	if got := gitT(t, repo, "show", "stash-s1:a.txt"); got != "stashed" {
		t.Errorf("the stash: %q", got)
	}
	gitT(t, repo, "rev-parse", "refs/tags/v1")
	if q.GitHubRepo != "" || q.DefaultBranch != "trunk" || gitT(t, repo, "remote") != "" {
		t.Errorf("%+v", q)
	}
	// It is a project like any other there, and a second one takes nothing away.
	dir2, _, err := other.svc.Checkout(ctx, q.ID, "n1")
	if err != nil {
		t.Fatal(err)
	}
	commitIn(t, dir2, "feat: go on", map[string]string{"on.txt": "1\n"})
	if _, err := other.svc.Deliver(ctx, q.ID, "n1", "", "", ""); err != nil {
		t.Fatal(err)
	}
	again, err := other.svc.CreateFromBundle(ctx, core.CreateProject{Name: "App"}, file, "trunk")
	if err != nil || again.Slug == q.Slug || again.ID == q.ID {
		t.Errorf("%+v %v", again, err)
	}

	for name, x := range map[string][2]string{
		"no such branch": {file, "main"},
		"an option":      {file, "--upload-pack=x"},
		"a session's":    {file, branch},
		"not a bundle":   {filepath.Join(dir, "a.txt"), "trunk"},
		"not there":      {file + "x", "trunk"},
	} {
		if _, err := other.svc.CreateFromBundle(ctx, core.CreateProject{Name: "Bad"}, x[0], x[1]); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	cut, _ := os.ReadFile(file)
	os.WriteFile(file, cut[:len(cut)-40], 0o600)
	if _, err := other.svc.CreateFromBundle(ctx, core.CreateProject{Name: "Bad"}, file, "trunk"); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("cut off: %v", err)
	}
	if _, err := os.Stat(filepath.Join(other.svc.cfg.ProjectsDir(), "bad")); !os.IsNotExist(err) {
		t.Error("a refused file left a folder")
	}
}

func sorted(s []string) []string { slices.Sort(s); return s }

// Linked again to the repository it had, an imported project still has what
// was delivered nowhere: a session finds it, and so does the next export.
func TestImportedAndLinked(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, nil)
	e.remote("me/app", "main", map[string]string{"a.txt": "1\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "App", GitHubRepo: "me/app"})
	if err != nil {
		t.Fatal(err)
	}
	dir, branch, err := e.svc.Checkout(ctx, p.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	mine := commitIn(t, dir, "feat: mine", map[string]string{"mine.txt": "1\n"})
	file := filepath.Join(t.TempDir(), "code")
	if _, err := e.svc.Bundle(ctx, p.ID, file); err != nil {
		t.Fatal(err)
	}
	q, err := e.svc.CreateFromBundle(ctx, core.CreateProject{Name: "Moved"}, file, "main")
	if err != nil {
		t.Fatal(err)
	}
	if q, err = e.svc.SetRepository(ctx, q.ID, "me/app"); err != nil {
		t.Fatal(err)
	}
	dir, _, err = e.svc.Checkout(ctx, q.ID, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if on, err := gitTErr(dir, "branch", "-a", "--contains", mine); err != nil || !strings.Contains(on, branch) {
		t.Errorf("a session finds the commit on %q, %v", on, err)
	}
	branches, err := e.svc.Bundle(ctx, q.ID, file+"2")
	if err != nil || !slices.Contains(branches, branch) {
		t.Errorf("exported again: %q %v", branches, err)
	}
}
