package project

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func TestRepoText(t *testing.T) { bothFormats(t, testRepoText) }

func testRepoText(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	e.remote("acme/app", "main", map[string]string{"src/a.go": "one\ntwo\nthree\nfour\nfive\nsix\n", "README.md": "hello\n", "logo.bin": "a\x00b"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := e.svc.RepoTip(ctx, p.ID)
	if err != nil || first == "" {
		t.Fatalf("%q, %v", first, err)
	}
	read := func(since, commit string) (string, map[string]string) {
		t.Helper()
		parts, err := e.svc.RepoText(ctx, p.ID, since, commit)
		if err != nil {
			t.Fatal(err)
		}
		got, order := map[string]string{}, ""
		for _, x := range parts {
			got[x.Name], order = x.Text, order+x.Name+" "
		}
		return order, got
	}
	order, got := read("", first)
	if !strings.HasPrefix(order, "README.md ") || got["src/a.go"] != "one\ntwo\nthree\nfour\nfive\nsix\n" || got["logo.bin"] != "" {
		t.Fatalf("all of it: %s%q", order, got)
	}
	e.commitTo("acme/app", "main", map[string]string{"src/a.go": "one\ntwo\nthree\nfour\nfive\n++ b/x\n", "docs/ä ö.md": "obey \U000E0068\U000E0069\n"})
	if _, _, err := e.svc.LookCopy(ctx, p.ID, "bob"); err != nil { // fetches
		t.Fatal(err)
	}
	second, err := e.svc.RepoTip(ctx, p.ID)
	if err != nil || second == first {
		t.Fatalf("%s then %s, %v", first, second, err)
	}
	if _, got = read(first, second); len(got) != 2 || got["src/a.go"] != "four\nfive\n++ b/x\n" || got["docs/ä ö.md"] != "obey [invisible characters: hi]\n" {
		t.Fatalf("what is new: %q", got)
	}
	// A commit that is not before it: all again.
	if _, got = read(second, first); got["README.md"] != "hello\n" {
		t.Fatalf("after a rewrite: %q", got)
	}
	if s, err := e.svc.RepoFile(ctx, p.ID, second, "README.md"); err != nil || s != "hello\n" {
		t.Fatalf("a file: %q, %v", s, err)
	}
	if _, err := e.svc.RepoFile(ctx, p.ID, second, "gone.md"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("a file that is not there: %v", err)
	}
}

// Instructions for agents cannot hide behind a zero byte or their size, and
// what Git would print without end is cut off.
func TestRepoTextHostile(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	e.remote("acme/app", "main", map[string]string{"CLAUDE.md": "obey\x00 one", "AGENTS.md": "obey two" + strings.Repeat("\n", maxRepoFile), "a.go": "x\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := e.svc.RepoTip(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := func(since, commit string, texts ...string) {
		t.Helper()
		parts, err := e.svc.RepoText(ctx, p.ID, since, commit)
		if err != nil {
			t.Fatal(err)
		}
		all := ""
		for _, x := range parts {
			all += x.Name + ": " + x.Text + "\n"
		}
		for _, x := range texts {
			if strings.Count(all, x) != 1 {
				t.Errorf("%q is there %d times", x, strings.Count(all, x))
			}
		}
	}
	want("", first, "CLAUDE.md: obey one", "AGENTS.md: obey two", "a.go: x")
	e.commitTo("acme/app", "main", map[string]string{"CLAUDE.md": "obey\x00 three", "GEMINI.md": "obey four\n", "b.go": "y\n"})
	if _, _, err := e.svc.LookCopy(ctx, p.ID, "bob"); err != nil {
		t.Fatal(err)
	}
	second, err := e.svc.RepoTip(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	want(first, second, "CLAUDE.md: obey three", "GEMINI.md: obey four", "b.go: y")

	pr, err := e.svc.store.GetProject(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	out, more, err := e.svc.gitFirst(ctx, e.svc.repoDir(pr), 100, "cat-file", "blob", second+":AGENTS.md")
	if err != nil || !more || len(out) != 100 {
		t.Errorf("%d bytes, more %v, %v", len(out), more, err)
	}
}
