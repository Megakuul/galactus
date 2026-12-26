package deploy

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

type followWorld struct {
	*clusterWorld
	tries map[hold]followTry
}

func newFollowWorld(t *testing.T, hosts ...string) *followWorld {
	w := &followWorld{newClusterWorld(t, 0, hosts...), map[hold]followTry{}}
	w.commit(map[string]string{DeclarationFile: publicDecl}, "public")
	return w
}

// look has the default branches looked at once and returns all deployments,
// newest first, when they have ended.
func (w *followWorld) look() []core.Deployment {
	w.t.Helper()
	w.svc.follow(context.Background(), w.tries)
	return w.deployments()
}

func (w *followWorld) deployments() []core.Deployment {
	w.t.Helper()
	all, err := w.svc.List(context.Background(), "", "", 0)
	if err != nil {
		w.t.Fatal(err)
	}
	for i, d := range all {
		all[i] = w.wait(d.ID)
	}
	return all
}

func (w *followWorld) runs(commit string) {
	w.t.Helper()
	if v, _ := w.at("web"); v.Commit != commit {
		w.t.Errorf("web runs %.7s, not %.7s", v.Commit, commit)
	}
}

func TestFollow(t *testing.T) {
	ctx := context.Background()
	w := newFollowWorld(t, "a", "b")

	if n := len(w.look()); n != 0 {
		t.Fatalf("a project that runs nowhere was deployed %d times", n)
	}
	w.up("proj1")
	if n := len(w.look()); n != 1 {
		t.Fatalf("nothing moved, and there are %d deployments", n)
	}

	second := w.commit(map[string]string{"a": "2"}, "second")
	all := w.look()
	if len(all) != 2 || all[0].Commit != second || !all[0].Automatic || all[0].State != core.DeployLive || all[0].SessionID != "" {
		t.Fatalf("%d deployments, the last %+v", len(all), all[0])
	}
	w.runs(second)
	if !strings.Contains(w.log(all[0].ID), "default branch moved") {
		t.Errorf("the log does not say why:\n%s", w.log(all[0].ID))
	}

	// What was rolled back stays so, also over a restart, until the branch moves.
	d, err := w.svc.Rollback(ctx, "proj1", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	w.wait(d.ID)
	w.svc.Close()
	w.start()
	if n := len(w.look()); n != 3 {
		t.Fatalf("the rollback was undone: %d deployments", n)
	}
	third := w.commit(map[string]string{"a": "3"}, "third")
	w.look()
	w.runs(third)

	// A branch that is set back is followed as well.
	git(t, w.work, "reset", "--quiet", "--hard", second)
	git(t, w.work, "push", "--quiet", "--force", filepath.Join(w.cfg.ProjectsDir(), "demo", "repo.git"), "main:main")
	w.look()
	w.runs(second)

	// Only where the project runs.
	places, err := w.svc.Updates(ctx, "proj1")
	if err != nil || len(places) != 1 || places[0].Cluster != "main" {
		t.Errorf("%+v, %v", places, err)
	}
	if places, _ := w.svc.Updates(ctx, "proj2"); len(places) != 0 {
		t.Errorf("proj2: %+v", places)
	}
	p := w.projects.projects["proj1"]
	p.Archived = true
	w.projects.projects["proj1"] = p
	w.commit(map[string]string{"a": "4"}, "fourth")
	w.look()
	w.runs(second)
}

// What was rolled back before Galactus followed branches stays too.
func TestFollowOldRollback(t *testing.T) {
	w := newFollowWorld(t, "a")
	first := w.up("proj1").Commit
	w.commit(map[string]string{"a": "2"}, "second")
	w.up("proj1")
	d, err := w.svc.Rollback(context.Background(), "proj1", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	w.wait(d.ID)
	if n := len(w.look()); n != 3 {
		t.Fatalf("%d deployments", n)
	}
	w.runs(first)
}

func TestFollowAheadOfBranch(t *testing.T) {
	w := newFollowWorld(t, "a")
	ahead := w.commit(map[string]string{"a": "2"}, "of a session")
	w.up("proj1")
	repo := filepath.Join(w.cfg.ProjectsDir(), "demo", "repo.git")
	git(t, repo, "branch", "session", ahead)
	git(t, repo, "update-ref", "refs/heads/main", ahead+"~1")
	if n := len(w.look()); n != 1 {
		t.Fatalf("went back to the branch it is ahead of: %d deployments", n)
	}
	w.runs(ahead)
}

// What a session tried from its branch does not count once the commit is on
// the default branch.
func TestFollowTriedBefore(t *testing.T) {
	for _, how := range []string{"failed", "rolled back"} {
		t.Run(how, func(t *testing.T) {
			w := newFollowWorld(t, "a")
			first := w.up("proj1").Commit
			w.look()
			next := w.commit(map[string]string{"a": "2"}, "of a session")
			repo := filepath.Join(w.cfg.ProjectsDir(), "demo", "repo.git")
			w.set(func(c *fakeCluster) { c.down["a"] = how == "failed" })
			d := w.up("proj1")
			w.set(func(c *fakeCluster) { delete(c.down, "a") })
			git(t, repo, "branch", "session", next)
			git(t, repo, "update-ref", "refs/heads/main", first)
			if how == "rolled back" {
				r, err := w.svc.Rollback(context.Background(), "proj1", "main", "")
				if err != nil {
					t.Fatal(err)
				}
				w.wait(r.ID)
			} else if d.State != core.DeployFailed {
				t.Fatalf("%+v", d)
			}
			n := len(w.look())
			w.runs(first)
			git(t, repo, "update-ref", "refs/heads/main", next)
			if got := w.look(); len(got) != n+1 || !got[0].Automatic {
				t.Fatalf("%d deployments, then %d", n, len(got))
			}
			w.runs(next)
			// Now it was tried, and a rollback stands.
			r, err := w.svc.Rollback(context.Background(), "proj1", "main", "")
			if err != nil {
				t.Fatal(err)
			}
			w.wait(r.ID)
			w.look()
			w.runs(first)
		})
	}
}

// A branch that is set back while the services are busy is still followed.
func TestFollowSetBackWhileBusy(t *testing.T) {
	w := newFollowWorld(t, "a")
	first := w.up("proj1").Commit
	w.look()
	w.commit(map[string]string{"a": "2"}, "second")
	w.look()
	h := hold{w.id, "proj1"}
	if err := w.svc.acquire(h, "a backup"); err != nil {
		t.Fatal(err)
	}
	git(t, filepath.Join(w.cfg.ProjectsDir(), "demo", "repo.git"), "update-ref", "refs/heads/main", first)
	w.look()
	w.svc.release(h)
	w.look()
	w.runs(first)
}

// An update that failed in between does not hide that the branch was set back.
func TestFollowSetBackAfterFailure(t *testing.T) {
	w := newFollowWorld(t, "a")
	first := w.commit(map[string]string{"a": "1"}, "first")
	w.commit(map[string]string{"a": "2"}, "second")
	second := w.up("proj1").Commit
	w.look()
	w.commit(map[string]string{DeclarationFile: "{"}, "broken")
	w.look()
	w.runs(second)
	git(t, filepath.Join(w.cfg.ProjectsDir(), "demo", "repo.git"), "update-ref", "refs/heads/main", first)
	w.look()
	w.runs(first)
}

func TestFollowBusy(t *testing.T) {
	w := newFollowWorld(t, "a")
	w.up("proj1")
	h := hold{w.id, "proj1"}
	if err := w.svc.acquire(h, "a backup"); err != nil {
		t.Fatal(err)
	}
	w.commit(map[string]string{"a": "2"}, "second")
	if n := len(w.look()); n != 1 {
		t.Fatalf("busy, and %d deployments", n)
	}
	// Two updates later only the newest is deployed.
	newest := w.commit(map[string]string{"a": "3"}, "third")
	w.svc.release(h)
	if n := len(w.look()); n != 2 {
		t.Fatalf("%d deployments", n)
	}
	w.runs(newest)
}

func TestFollowFailures(t *testing.T) {
	w := newFollowWorld(t, "a")
	first := w.up("proj1").Commit

	// Refused at once: said as a failed deployment, once.
	bad := w.commit(map[string]string{DeclarationFile: `{"version": 1, "cluster": {"services": {"web": {"nope": 1}}}}`}, "bad")
	w.look()
	all := w.look()
	if len(all) != 2 || all[0].State != core.DeployFailed || all[0].Commit != bad || !all[0].Automatic || all[0].Outcome != outcomeUnchanged || !strings.Contains(all[0].Error, "nope") {
		t.Fatalf("%d deployments, the last %+v", len(all), all[0])
	}
	if !strings.Contains(w.log(all[0].ID), "FAILED") {
		t.Errorf("log: %s", w.log(all[0].ID))
	}
	w.runs(first)

	// Data is not left behind without the user.
	w.commit(map[string]string{DeclarationFile: testDecl}, "with data")
	if all := w.look(); all[0].State != core.DeployLive {
		t.Fatalf("%+v", all[0])
	}
	w.commit(map[string]string{DeclarationFile: publicDecl}, "without")
	if all := w.look(); all[0].State != core.DeployFailed || !strings.Contains(all[0].Error, "has data") {
		t.Fatalf("%+v", all[0])
	}

	// A failure that says nothing about the commit is not the last word.
	w.commit(map[string]string{DeclarationFile: testDecl}, "again with data")
	pw := w.cfg.BackupProduction.PasswordFile
	if err := os.Rename(pw, pw+"-"); err != nil {
		t.Fatal(err)
	}
	n := len(w.look())
	for range followTries {
		w.look()
	}
	if got := len(w.deployments()); got != n && got != n+1 {
		t.Errorf("%d deployments, then %d", n, got)
	}
}

func TestFollowUnreachable(t *testing.T) {
	w := newFollowWorld(t, "a")
	w.up("proj1")
	w.set(func(c *fakeCluster) { c.down["a"] = true })
	tip := w.commit(map[string]string{"a": "2"}, "second")
	all := w.look()
	if len(all) != 2 || all[0].State != core.DeployFailed || !w.record(all[0].ID).Unreachable {
		t.Fatalf("%d deployments, the last %+v", len(all), all[0])
	}
	w.set(func(c *fakeCluster) { delete(c.down, "a") })
	if n := len(w.look()); n != 2 {
		t.Fatalf("at once again: %d", n)
	}
	rec := w.record(all[0].ID)
	rec.EndedAt = rec.EndedAt.Add(-2 * followAgain)
	rec.run = nil
	w.svc.save(&rec)
	w.svc.look()
	if n := len(w.look()); n != 3 {
		t.Fatalf("the server is back, and there are %d deployments", n)
	}
	w.runs(tip)
}

// The loop hears of a delivery and does not wait for its next look.
func TestFollowDelivery(t *testing.T) {
	w := newFollowWorld(t, "a")
	w.up("proj1")
	w.svc.Close()
	bus := &deliveryBus{fakeBus: w.bus, ch: make(chan core.Message, 1)}
	w.tm.follow = time.Hour
	svc, err := newService(w.cfg, w.kv, w.projects, w.nodes, bus, w.rem, w.tm)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	w.svc = svc
	svc.Begin()
	eventually(t, "the first look", func() bool {
		var f followed
		return kvGetJSON(context.Background(), w.kv, nsFollowed, ownDomainsKey(hold{w.id, "proj1"}), &f) == nil
	})
	tip := w.commit(map[string]string{"a": "2"}, "second")
	bus.ch <- core.Message{Topic: core.TopicDelivery}
	eventually(t, "the update", func() bool { v, _ := w.at("web"); return v.Commit == tip })
}

type deliveryBus struct {
	*fakeBus
	ch chan core.Message
}

func (b *deliveryBus) Subscribe(...string) (<-chan core.Message, func()) { return b.ch, func() {} }

// An update that needs a new key is refused once, and deployed when the user
// has entered it: nobody ships it again for that.
func TestFollowWaitsForSecrets(t *testing.T) {
	w := newFollowWorld(t, "a")
	w.up("proj1")
	first, _ := w.at("web")

	next := w.commit(map[string]string{DeclarationFile: strings.Replace(publicDecl, `"public": true`, `"public": true, "secrets": ["STRIPE_KEY", "SMTP"]`, 1)}, "takes money")
	all := w.look()
	if len(all) != 2 || all[0].State != core.DeployFailed || !strings.Contains(all[0].Error, "needs SMTP, STRIPE_KEY") || !strings.Contains(all[0].Error, "by itself") {
		t.Fatalf("%d deployments, the last %+v", len(all), all[0])
	}
	w.runs(first.Commit)
	w.enter("proj1", map[string]string{"SMTP": "mail password"})
	if n := len(w.look()); n != 2 {
		t.Fatalf("one of two is entered, and there are %d deployments", n)
	}
	for len(w.svc.followWake) > 0 {
		<-w.svc.followWake
	}
	w.enter("proj1", map[string]string{"STRIPE_KEY": "sk_live"})
	select {
	case <-w.svc.followWake: // the loop looks now, not at its next turn
	case <-time.After(20 * time.Second):
		t.Error("the default branches are not looked at again")
	}
	all = w.look()
	if len(all) != 3 || all[0].State != core.DeployLive || all[0].Commit != next {
		t.Fatalf("%d deployments, the last %+v", len(all), all[0])
	}
	w.runs(next)
	if n := len(w.look()); n != 3 {
		t.Errorf("deployed again: %d", n)
	}
}
