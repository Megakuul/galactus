package project

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func TestDeliverPush(t *testing.T) { bothFormats(t, testDeliverPush) }

func testDeliverPush(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	remote := e.remote("acme/app", "main", map[string]string{"a.txt": "a\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Delivery != core.DeliveryPush {
		t.Fatalf("default delivery %q", p.Delivery)
	}
	dir, branch, err := e.svc.Checkout(ctx, p.ID, "sess0001")
	if err != nil {
		t.Fatal(err)
	}
	e.wantFormat(dir)

	// A fast-forward lands on the default branch, and only there.
	head := commitIn(t, dir, "Add b", map[string]string{"b.txt": "b\n"})
	d, err := e.svc.Deliver(ctx, p.ID, "sess0001", "sess0002", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != core.DeliveryPush || d.Commit != head || d.Branch != "main" || d.PR != nil || d.Unchanged {
		t.Errorf("delivery %+v", d)
	}
	if got := gitT(t, remote, "rev-parse", "main"); got != head {
		t.Fatalf("GitHub's main is %s, want %s", got, head)
	}
	if out := gitT(t, remote, "branch", "--list", branch); out != "" {
		t.Errorf("the session branch was pushed too: %q", out)
	}
	if len(e.gh.pulls) != 0 || len(e.bus.topic(core.TopicPullRequest)) != 0 {
		t.Error("push mode opened a pull request")
	}
	msgs := e.bus.topic(core.TopicDelivery)
	if len(msgs) != 1 {
		t.Fatalf("delivery events %+v", msgs)
	}
	if got := msgs[0].(core.Delivered); got.ProjectID != p.ID || got.SessionID != "sess0002" || got.Mode != core.DeliveryPush ||
		got.Commit != head || got.Branch != "main" || got.Title != "Add b" || got.DeliveredAt.IsZero() {
		t.Errorf("payload %+v", got)
	}
	if recs, err := e.svc.Deliveries(ctx, p.ID, 0); err != nil || len(recs) != 1 || recs[0].Commit != head {
		t.Errorf("records %+v %v", recs, err)
	}
	if recs, _ := e.svc.Deliveries(ctx, "other", 0); len(recs) != 0 {
		t.Errorf("records of another project: %+v", recs)
	}

	// Again with nothing new: nothing is pushed or announced.
	if d, err := e.svc.Deliver(ctx, p.ID, "sess0001", "", "", ""); err != nil || !d.Unchanged {
		t.Errorf("second delivery: %+v %v", d, err)
	}
	if len(e.bus.topic(core.TopicDelivery)) != 1 {
		t.Error("an unchanged delivery was announced")
	}

	// The default branch moved: refused, GitHub untouched; after sync and a
	// rebase in the clone the same command succeeds.
	foreign := e.commitTo("acme/app", "main", map[string]string{"c.txt": "c\n"})
	commitIn(t, dir, "Add d", map[string]string{"d.txt": "d\n"})
	_, err = e.svc.Deliver(ctx, p.ID, "sess0001", "", "Add d", "")
	if !errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), "galactus sync") || !strings.Contains(err.Error(), "origin/main") {
		t.Fatalf("delivery onto a moved default branch: %v", err)
	}
	if got := gitT(t, remote, "rev-parse", "main"); got != foreign {
		t.Fatalf("a refused delivery changed GitHub's main to %s", got)
	}
	if _, err := e.svc.SyncCheckout(ctx, p.ID, "sess0001"); err != nil {
		t.Fatal(err)
	}
	gitT(t, dir, "rebase", "--quiet", "origin/main")
	head = gitT(t, dir, "rev-parse", "HEAD")
	if d, err = e.svc.Deliver(ctx, p.ID, "sess0001", "", "Add d", ""); err != nil || d.Commit != head {
		t.Fatalf("delivery after the rebase: %+v %v", d, err)
	}
	if got := gitT(t, remote, "rev-parse", "main"); got != head {
		t.Fatalf("GitHub's main is %s, want %s", got, head)
	}
	if got := gitT(t, remote, "rev-parse", "main~1"); got != foreign {
		t.Error("the foreign commit is not the parent of what was delivered")
	}
	if recs, _ := e.svc.Deliveries(ctx, "", 0); len(recs) != 2 || recs[0].Title != "Add d" {
		t.Errorf("records %+v", recs)
	}

	// A rewrite of what is already on the default branch is never pushed.
	gitT(t, dir, "commit", "--quiet", "--amend", "-m", "Add d, reworded")
	if _, err := e.svc.Deliver(ctx, p.ID, "sess0001", "", "", ""); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("delivery of a rewritten commit: %v", err)
	}
	if got := gitT(t, remote, "rev-parse", "main"); got != head {
		t.Fatal("a rewrite reached GitHub's main")
	}
	gitT(t, dir, "reset", "--quiet", "--hard", head)

	// Hidden traces (the default) are checked on this path as well.
	sha := commitIn(t, dir, "Add e\n\nCo-Authored-By: Claude <noreply@anthropic.com>", map[string]string{"e.txt": "e\n"})
	_, err = e.svc.Deliver(ctx, p.ID, "sess0001", "", "", "")
	if !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), sha[:10]) || !strings.Contains(err.Error(), "galactus ship") {
		t.Fatalf("attributed commit: %v", err)
	}
	if got := gitT(t, remote, "rev-parse", "main"); got != head {
		t.Fatal("an attributed commit reached GitHub's main")
	}
	gitT(t, dir, "commit", "--quiet", "--amend", "-m", "Add e")
	head = gitT(t, dir, "rev-parse", "HEAD")

	// Every other path keeps refusing the default branch: Push sends the
	// session branch only, and its gate has no exception.
	if err := e.svc.Push(ctx, p.ID, "sess0001"); err != nil {
		t.Fatal(err)
	}
	if gitT(t, remote, "rev-parse", "main") == head || gitT(t, remote, "rev-parse", branch) != head {
		t.Fatal("Push did not send exactly the session branch")
	}
	if checkPushTarget("refs/heads/main", "main", "main", "main") == nil {
		t.Error("checkPushTarget allows the default branch")
	}
	for _, c := range []struct {
		ref, def, sess, head string
		remote               bool
	}{
		{"refs/heads/main", "main", "work/x", "trunk", true}, // GitHub's default is another branch
		{"refs/heads/main", "main", "work/x", "", true},      // GitHub names none
		{"refs/heads/trunk", "main", "work/x", "main", true}, // not the project's default
		{"refs/heads/work/x", "work/x", "work/y", "work/x", true},
		{"refs/heads/main", "main", "main", "main", true},
		{"refs/tags/main", "main", "work/x", "main", true},
		{"refs/heads/", "", "work/x", "", false},
	} {
		if checkDeliverTarget(c.ref, c.def, c.sess, c.head, c.remote) == nil {
			t.Errorf("checkDeliverTarget(%q, %q, %q, %q) allowed", c.ref, c.def, c.sess, c.head)
		}
	}

	// GitHub's default is another branch than ls-remote reports for ours:
	// nothing is delivered.
	gitT(t, remote, "symbolic-ref", "HEAD", "refs/heads/"+branch)
	if _, err := e.svc.Deliver(ctx, p.ID, "sess0001", "", "", ""); err == nil || !strings.Contains(err.Error(), "refusing to deliver") {
		t.Fatalf("delivery while GitHub's default is the session branch: %v", err)
	}
	gitT(t, remote, "symbolic-ref", "HEAD", "refs/heads/main")

	if _, err := e.svc.Deliver(ctx, p.ID, "sess0001", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.ReleaseCheckout(ctx, p.ID, "sess0001"); err != nil {
		t.Errorf("release after everything was delivered: %v", err)
	}
	e.noTokenOnDisk()
}

func TestDeliverPullRequestMode(t *testing.T) { bothFormats(t, testDeliverPullRequestMode) }

func testDeliverPullRequestMode(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	remote := e.remote("acme/app", "main", map[string]string{"a.txt": "a\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app", Delivery: core.DeliveryPullRequest})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Create(ctx, core.CreateProject{Name: "x", Delivery: "merge"}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("unknown delivery mode: %v", err)
	}
	mainBefore := gitT(t, remote, "rev-parse", "main")
	dir, branch, err := e.svc.Checkout(ctx, p.ID, "sess0001")
	if err != nil {
		t.Fatal(err)
	}
	head := commitIn(t, dir, "Add b", map[string]string{"b.txt": "b\n"})
	if _, err := e.svc.Deliver(ctx, p.ID, "sess0001", "", " ", ""); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("pull request without a title: %v", err)
	}
	d, err := e.svc.Deliver(ctx, p.ID, "sess0001", "", "Add b", "Does b.")
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != core.DeliveryPullRequest || d.PR == nil || d.PR.Number != 1 || d.Branch != branch || d.URL != d.PR.URL || d.Commit != head {
		t.Errorf("delivery %+v", d)
	}
	if gitT(t, remote, "rev-parse", "main") != mainBefore || gitT(t, remote, "rev-parse", branch) != head {
		t.Error("pull request mode did not push exactly the session branch")
	}
	if len(e.gh.pulls) != 1 || len(e.bus.topic(core.TopicPullRequest)) != 1 || len(e.bus.topic(core.TopicDelivery)) != 0 {
		t.Errorf("pulls %+v, bus %+v", e.gh.pulls, e.bus.msgs)
	}

	// The toggle: from now on the same call pushes.
	push := core.DeliveryPush
	if p, err = e.svc.Update(ctx, p.ID, core.UpdateProject{Delivery: &push}); err != nil || p.Delivery != push {
		t.Fatalf("update: %+v %v", p, err)
	}
	bad := "force"
	if _, err := e.svc.Update(ctx, p.ID, core.UpdateProject{Delivery: &bad}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("unknown delivery mode: %v", err)
	}
	if d, err = e.svc.Deliver(ctx, p.ID, "sess0001", "", "", ""); err != nil || d.Mode != push || gitT(t, remote, "rev-parse", "main") != head {
		t.Errorf("delivery after the switch: %+v %v", d, err)
	}
}

// A project without a GitHub repository: the default branch of repo.git is
// what gets fast-forwarded.
func TestDeliverWithoutGitHub(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	p, err := e.svc.Create(ctx, core.CreateProject{Name: "Local"})
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(e.cfg.ProjectsDir(), p.Slug, "repo.git")
	dir1, _, err := e.svc.Checkout(ctx, p.ID, "sess0001")
	if err != nil {
		t.Fatal(err)
	}
	dir2, _, err := e.svc.Checkout(ctx, p.ID, "sess0002")
	if err != nil {
		t.Fatal(err)
	}
	h1 := commitIn(t, dir1, "One", map[string]string{"one.txt": "1\n"})
	commitIn(t, dir2, "Two", map[string]string{"two.txt": "2\n"})
	if d, err := e.svc.Deliver(ctx, p.ID, "sess0001", "", "", ""); err != nil || d.Commit != h1 || d.URL != "" {
		t.Fatalf("delivery: %+v %v", d, err)
	}
	if got := gitT(t, repo, "rev-parse", p.DefaultBranch); got != h1 {
		t.Fatalf("default branch at %s, want %s", got, h1)
	}
	if _, err := e.svc.Deliver(ctx, p.ID, "sess0002", "", "", ""); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("second session onto the moved default branch: %v", err)
	}
	if got := gitT(t, repo, "rev-parse", p.DefaultBranch); got != h1 {
		t.Fatal("a refused delivery moved the default branch")
	}
	if _, err := e.svc.SyncCheckout(ctx, p.ID, "sess0002"); err != nil {
		t.Fatal(err)
	}
	gitT(t, dir2, "rebase", "--quiet", "origin/"+p.DefaultBranch)
	h2 := gitT(t, dir2, "rev-parse", "HEAD")
	if d, err := e.svc.Deliver(ctx, p.ID, "sess0002", "", "", ""); err != nil || d.Commit != h2 {
		t.Fatalf("delivery after the rebase: %+v %v", d, err)
	}
	if got := gitT(t, repo, "rev-parse", p.DefaultBranch); got != h2 {
		t.Fatalf("default branch at %s, want %s", got, h2)
	}
	if len(e.bus.topic(core.TopicDelivery)) != 2 {
		t.Errorf("delivery events %+v", e.bus.topic(core.TopicDelivery))
	}
}
