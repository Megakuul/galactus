package project

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func TestWorkSize(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	remote := e.remote("acme/app", "main", map[string]string{"a.txt": "a\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	sid := core.NewID()
	dir, _, err := e.svc.Checkout(ctx, p.ID, sid)
	if err != nil {
		t.Fatal(err)
	}
	look := func(since string, files, lines, after int) core.WorkSize {
		t.Helper()
		u, err := e.svc.WorkSize(ctx, p.ID, sid, since)
		if err != nil {
			t.Fatal(err)
		}
		if u.Files != files || u.Lines != lines || u.Since != after {
			t.Errorf("%+v, want %d files, %d lines, %d since", u, files, lines, after)
		}
		return u
	}
	commit := func(name, text string) {
		t.Helper()
		writeFile(t, filepath.Join(dir, name), text)
		gitT(t, dir, "add", "-A")
		gitT(t, dir, "commit", "--quiet", "-m", "change "+name)
	}
	look("", 0, 0, 0)
	commit("b c.txt", "one\n\n--- two\nthree\n")
	first := look("", 1, 3, 3).Head
	look(first, 1, 3, 0)
	commit("b_test.go", "x\n")
	commit("docs/STATUS.md", "x\n")
	commit("go.sum", "x\n")
	look(first, 4, 3, 0)

	// The default branch moves on: what came in is not the session's.
	other := filepath.Join(t.TempDir(), "o")
	gitT(t, t.TempDir(), "clone", "--quiet", remote, other)
	writeFile(t, filepath.Join(other, "big.txt"), strings.Repeat("theirs\n", 50))
	gitT(t, other, "add", "-A")
	gitT(t, other, "commit", "--quiet", "-m", "theirs")
	gitT(t, other, "push", "--quiet", "origin", "HEAD:main")
	if _, err := e.svc.SyncCheckout(ctx, p.ID, sid); err != nil {
		t.Fatal(err)
	}
	gitT(t, dir, "rebase", "--quiet", "origin/main")
	look(first, 4, 3, 0)
	commit("a.txt", "b\n")
	look(first, 5, 5, 2)
	look("0123456789012345678901234567890123456789", 5, 5, 5)
	// Tests and documents are counted on the side, office files by weight.
	commit("docs/REQUIREMENTS.md", strings.Repeat("a paragraph ", 60)+"\n")
	if u := look(first, 6, 5, 2); u.Side != 1+4 { // b_test.go, the paragraph
		t.Errorf("%d on the side", u.Side)
	}
	commit("contract.docx", "PK\x00\x01")
	look(first, 7, 5+officeFile, 2+officeFile)
	gitT(t, dir, "reset", "--quiet", "--hard", "HEAD~2")
	writeFile(t, filepath.Join(dir, "new.txt"), "x")
	if u := look("", 5, 5, 5); u.Uncommitted != 1 {
		t.Errorf("%d uncommitted", u.Uncommitted)
	}
}

func TestDiffLinesOfDocuments(t *testing.T) {
	long := strings.Repeat("word ", 400)
	for name, c := range map[string]struct {
		diff string
		want int
	}{
		"a typo in a long paragraph": {"-" + long + "teh end\n+" + long + "the end\n", 2},
		"a paragraph rewritten":      {"-" + long + "\n+" + strings.Repeat("text ", 400) + "\n", 20},
		"a paragraph added":          {"+" + long + "\n", 11},
		"lines":                      {"-a\n-b\n+c\n", 3},
	} {
		lines, _, _ := diffLines("diff --git a/x.txt b/x.txt\n--- a/x.txt\n+++ b/x.txt\n@@ -1 +1 @@\n" + c.diff)
		n := 0
		for _, k := range lines {
			n += k
		}
		if n != c.want {
			t.Errorf("%s: %d lines, want %d", name, n, c.want)
		}
	}
}
