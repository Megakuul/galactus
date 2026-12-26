package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func TestGoBack(t *testing.T) { bothFormats(t, testGoBack) }

func testGoBack(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, nil)
	bare := e.remote("me/app", "main", map[string]string{"a.txt": "good\n"})
	good := gitT(t, bare, "rev-parse", "main")
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "App", GitHubRepo: "me/app"})
	if err != nil {
		t.Fatal(err)
	}
	dir, _, err := e.svc.Checkout(ctx, p.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	commitIn(t, dir, "wip", map[string]string{"mine.txt": "not delivered\n"})
	mine := gitT(t, dir, "rev-parse", "HEAD")
	e.commitTo("me/app", "main", map[string]string{"a.txt": "bad\n"})
	bad := e.commitTo("me/app", "main", map[string]string{"b.txt": "new\n"})

	look, err := e.svc.LookBack(ctx, p.ID, good)
	if err != nil {
		t.Fatal(err)
	}
	if look.To.Commit != good || look.Tip.Commit != bad || look.Count != 2 || len(look.Undone) != 2 || look.Files != 2 || look.PullRequest {
		t.Errorf("%+v", look)
	}
	if gitT(t, bare, "rev-parse", "main") != bad {
		t.Fatal("looking changed something")
	}

	// Somebody pushes after the user looked.
	newer := e.commitTo("me/app", "main", map[string]string{"c.txt": "unseen\n"})
	if _, err := e.svc.GoBack(ctx, p.ID, good, bad); !errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), "moved") {
		t.Errorf("%v", err)
	}
	if gitT(t, bare, "rev-parse", "main") != newer {
		t.Fatal("the refused one changed something")
	}

	d, err := e.svc.GoBack(ctx, p.ID, good, newer)
	if err != nil {
		t.Fatal(err)
	}
	tip := gitT(t, bare, "rev-parse", "main")
	if d.Commit != tip || d.Mode != core.DeliveryPush || gitT(t, bare, "rev-parse", "main^") != newer || gitT(t, bare, "rev-parse", "main^{tree}") != gitT(t, bare, "rev-parse", good+"^{tree}") {
		t.Errorf("%+v is not a new commit with the old files", d)
	}
	if ds, _ := e.svc.Deliveries(ctx, p.ID, 0); len(ds) != 1 || ds[0].Commit != tip {
		t.Errorf("deliveries: %+v", ds)
	}
	if gitT(t, dir, "rev-parse", "HEAD") != mine {
		t.Error("the session's work was touched")
	}
	if dir2, _, err := e.svc.Checkout(ctx, p.ID, "s2"); err != nil {
		t.Error(err)
	} else if b, _ := os.ReadFile(filepath.Join(dir2, "a.txt")); string(b) != "good\n" {
		t.Errorf("a new session starts with %q", b)
	}

	// There already; and forward again to a later state.
	if _, err := e.svc.GoBack(ctx, p.ID, good, tip); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("%v", err)
	}
	if _, err := e.svc.GoBack(ctx, p.ID, newer, tip); err != nil {
		t.Fatal(err)
	}
	if gitT(t, bare, "show", "main:c.txt") != "unseen" {
		t.Error("the later state did not come back")
	}
	states, err := e.svc.CodeStates(ctx, p.ID, "", 2)
	if err != nil || len(states) != 2 || states[1].Commit != tip {
		t.Fatalf("%+v %v", states, err)
	}
	if rest, err := e.svc.CodeStates(ctx, p.ID, tip, 50); err != nil || len(rest) != 4 || rest[3].Commit != good {
		t.Errorf("%+v %v", rest, err)
	}

	for _, c := range []string{mine, "main", "--all", strings.Repeat("0", 40), ""} {
		if _, err := e.svc.LookBack(ctx, p.ID, c); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%q: %v", c, err)
		}
	}
	e.noTokenOnDisk()
}

func TestGoBackLocal(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, nil)
	e.svc.FlakeLockTimeout = 0
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "Local"})
	if err != nil {
		t.Fatal(err)
	}
	repo := e.svc.repoDir(p)
	first := gitT(t, repo, "rev-parse", "main")
	dir, _, err := e.svc.Checkout(ctx, p.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	commitIn(t, dir, "feat: one", map[string]string{"one.txt": "1\n"})
	if _, err := e.svc.Deliver(ctx, p.ID, "s1", "", "", ""); err != nil {
		t.Fatal(err)
	}
	tip := gitT(t, repo, "rev-parse", "main")
	if _, err := e.svc.GoBack(ctx, p.ID, first, tip); err != nil {
		t.Fatal(err)
	}
	if gitT(t, repo, "rev-parse", "main^") != tip || gitT(t, repo, "ls-tree", "main", "one.txt") != "" {
		t.Error("not gone back")
	}
}

func TestGoBackAsPullRequest(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, nil)
	bare := e.remote("me/app", "main", map[string]string{"a.txt": "good\n"})
	good := gitT(t, bare, "rev-parse", "main")
	bad := e.commitTo("me/app", "main", map[string]string{"a.txt": "bad\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "App", GitHubRepo: "me/app", Delivery: core.DeliveryPullRequest})
	if err != nil {
		t.Fatal(err)
	}
	d, err := e.svc.GoBack(ctx, p.ID, good, bad)
	if err != nil {
		t.Fatal(err)
	}
	if d.PR == nil || gitT(t, bare, "rev-parse", "main") != bad || gitT(t, bare, "show", d.Branch+":a.txt") != "good" {
		t.Errorf("%+v", d)
	}
	if prs, _ := e.svc.PullRequests(ctx, p.ID, 0); len(prs) != 1 {
		t.Errorf("%+v", prs)
	}
}
