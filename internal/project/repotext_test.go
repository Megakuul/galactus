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
