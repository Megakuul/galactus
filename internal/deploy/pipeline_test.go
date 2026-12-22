package deploy

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

func tarNames(t *testing.T, data []byte) map[string]string {
	t.Helper()
	out := map[string]string{}
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			b, _ := io.ReadAll(tr)
			out[h.Name] = string(b)
		}
	}
}

func (w *world) restart() {
	w.t.Helper()
	w.svc.Close()
	w.start()
}

// withBackup configures a backup repository and restarts the service.
func (w *world) withBackup() {
	w.t.Helper()
	pw := filepath.Join(w.cfg.DataDir, "restic-password")
	if err := os.WriteFile(pw, []byte("correct-horse-battery\n"), 0o600); err != nil {
		w.t.Fatal(err)
	}
	w.cfg.BackupProduction = config.Backup{Repository: "/srv/restic-prod", PasswordFile: pw, Schedule: "hourly"}
	w.restart()
}

func wantFailed(t *testing.T, d core.Deployment, outcome string, parts ...string) {
	t.Helper()
	if d.State != core.DeployFailed {
		t.Fatalf("state %s, want failed (error %q)", d.State, d.Error)
	}
	if d.Outcome != outcome {
		t.Errorf("outcome %q, want %q (error %q)", d.Outcome, outcome, d.Error)
	}
	for _, p := range parts {
		if !strings.Contains(d.Error, p) {
			t.Errorf("error %q lacks %q", d.Error, p)
		}
	}
	if d.EndedAt.IsZero() {
		t.Error("EndedAt not set")
	}
}

func TestDeploySuccess(t *testing.T) {
	w := newWorld(t)
	tg := w.target("staging", core.TargetTest)
	// Uncommitted work in the tree the commit came from must not travel.
	os.WriteFile(filepath.Join(w.work, "dirty.txt"), []byte("uncommitted"), 0o644)
	head := git(t, w.work, "rev-parse", "HEAD")
	base, _ := w.rem.state()

	d := w.deploy(core.DeployRequest{Target: "staging", SessionID: ""})
	if d.State != core.DeployLive {
		t.Fatalf("state %s: %s\n%s", d.State, d.Error, w.log(d.ID))
	}
	if d.Commit != head || d.FlakeAttr != "staging" || d.PreviousSystem != base || d.System == "" || d.TargetID != tg.ID {
		t.Errorf("deployment: %+v", d)
	}
	cur, prof := w.rem.state()
	if cur != d.System || prof != d.System {
		t.Errorf("target runs %s, boots %s, want %s", cur, prof, d.System)
	}
	got := w.bus.states(d.ID)
	want := []core.DeploymentState{core.DeployPending, core.DeployBuilding, core.DeployActivating, core.DeployLive}
	if len(got) != len(want) {
		t.Fatalf("published states %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("published states %v, want %v", got, want)
		}
	}
	files := tarNames(t, w.rem.uploads[head])
	if files["flake.nix"] != "{}" || files[DeclarationFile] == "" {
		t.Errorf("uploaded tree: %v", files)
	}
	if _, ok := files["dirty.txt"]; ok {
		t.Error("an uncommitted file was deployed")
	}
	if n := w.rem.called("backup"); n != 0 {
		t.Errorf("backup ran %d times on a test target", n)
	}
	log := w.log(d.ID)
	for _, part := range []string{"deploying commit " + head, "building staging", "health check passed", "done: live"} {
		if !strings.Contains(log, part) {
			t.Errorf("log lacks %q:\n%s", part, log)
		}
	}
	audit, _ := w.svc.Audit(context.Background(), tg.ID, 0)
	if len(audit) != 1 || audit[0].Action != "deploy" || audit[0].Result != "live" || !strings.Contains(audit[0].Detail, "project=proj1") {
		t.Errorf("audit: %+v", audit)
	}
	list, _ := w.svc.List(context.Background(), "proj1", tg.ID, 1)
	if len(list) != 1 || list[0].ID != d.ID {
		t.Errorf("List: %+v", list)
	}
}

// TestDeploySHA256 exports and deploys a commit of a SHA-256 project: the
// neutral repository the tree is read through has to be SHA-256 as well.
func TestDeploySHA256(t *testing.T) {
	w := newWorldFormat(t, "sha256")
	w.target("staging", core.TargetTest)
	head := w.commit(map[string]string{"app.txt": "v2"}, "second")
	if len(head) != 64 {
		t.Fatalf("commit %q is not a SHA-256 name", head)
	}
	d := w.deploy(core.DeployRequest{Target: "staging"})
	if d.State != core.DeployLive || d.Commit != head {
		t.Fatalf("state %s, commit %s: %s\n%s", d.State, d.Commit, d.Error, w.log(d.ID))
	}
	files := tarNames(t, w.rem.uploads[head])
	if files["flake.nix"] != "{}" || files["app.txt"] != "v2" || files[DeclarationFile] == "" {
		t.Errorf("uploaded tree: %v", files)
	}
	neutral := filepath.Join(w.svc.dir, "git-sha256")
	if got := git(t, neutral, "rev-parse", "--show-object-format"); got != "sha256" {
		t.Errorf("neutral repository is %s", got)
	}
	// An abbreviated ref of the first commit resolves too.
	first := git(t, w.work, "rev-parse", "HEAD~1")
	if d := w.deploy(core.DeployRequest{Target: "staging", Ref: first[:12]}); d.State != core.DeployLive || d.Commit != first {
		t.Fatalf("state %s, commit %s: %s", d.State, d.Commit, d.Error)
	}
}

func TestDeployCommitSelection(t *testing.T) {
	w := newWorld(t)
	w.target("staging", core.TargetTest)
	first := git(t, w.work, "rev-parse", "HEAD")
	second := w.commit(map[string]string{"app.txt": "v2"}, "second")

	// An explicit ref wins.
	d := w.deploy(core.DeployRequest{Target: "staging", Ref: first})
	if d.Commit != first {
		t.Errorf("explicit ref: deployed %s, want %s", d.Commit, first)
	}
	// Without a session: the default branch.
	d = w.deploy(core.DeployRequest{Target: "staging"})
	if d.Commit != second {
		t.Errorf("default branch: deployed %s, want %s", d.Commit, second)
	}

	// A session deploys the tip of its own branch: committed work only,
	// and nothing its repository configuration says gets executed.
	sess := filepath.Join(w.cfg.ProjectsDir(), "demo", "sessions", "s1")
	os.MkdirAll(filepath.Dir(sess), 0o755)
	git(t, w.work, "clone", "--quiet", filepath.Join(w.cfg.ProjectsDir(), "demo", "repo.git"), sess)
	git(t, sess, "checkout", "--quiet", "-b", "galactus/s1")
	marker := filepath.Join(w.cfg.DataDir, "pwned")
	git(t, sess, "config", "filter.evil.smudge", "sh -c 'touch "+marker+"; cat'")
	git(t, sess, "config", "filter.evil.clean", "cat")
	git(t, sess, "config", "filter.evil.required", "true")
	third := commitFiles(t, sess, map[string]string{"app.txt": "v3 from session", ".gitattributes": "* filter=evil\n"}, "session work")
	os.WriteFile(filepath.Join(sess, "app.txt"), []byte("not committed"), 0o644)
	w.projects.sessions["s1"] = [2]string{sess, "galactus/s1"}
	w.kv.sessions["s1"] = core.Session{ID: "s1", ProjectID: "proj1"}
	// After a handoff, s2 continues in the checkout of s1.
	w.kv.sessions["s2"] = core.Session{ID: "s2", ProjectID: "proj1", CheckoutID: "s1"}
	w.kv.sessions["foreign"] = core.Session{ID: "foreign", ProjectID: "other"}

	d = w.deploy(core.DeployRequest{Target: "staging", SessionID: "s1"})
	if d.State != core.DeployLive || d.Commit != third || d.SessionID != "s1" {
		t.Fatalf("session deploy: %+v\n%s", d, w.log(d.ID))
	}
	if got := tarNames(t, w.rem.uploads[third])["app.txt"]; got != "v3 from session" {
		t.Errorf("deployed app.txt = %q, want the committed content", got)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a filter from the session's git config ran on the control plane")
	}
	if d := w.deploy(core.DeployRequest{Target: "staging", SessionID: "s2"}); d.State != core.DeployLive || d.Commit != third || d.SessionID != "s2" {
		t.Errorf("deploy from a handed-over session: %+v", d)
	}
	if _, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Target: "staging", SessionID: "foreign"}); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("a session of another project deployed this one: %v", err)
	}
	if _, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Target: "staging", SessionID: "ghost"}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown session: %v", err)
	}

	for _, ref := range []string{"no-such-branch", "--upload-pack=x", "a b"} {
		if _, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Target: "staging", Ref: ref}); err == nil {
			t.Errorf("ref %q accepted", ref)
		}
	}
	if _, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "nope", Target: "staging"}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown project: %v", err)
	}
	if _, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Target: "nope"}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown target: %v", err)
	}
}

func TestDeployRejectsBadDeclaration(t *testing.T) {
	w := newWorld(t)
	tg := w.target("staging", core.TargetTest)
	w.target("other", core.TargetTest)
	ctx := context.Background()

	if _, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Target: "other"}); err == nil ||
		!strings.Contains(err.Error(), `declares no target "other"`) || !strings.Contains(err.Error(), "prod, staging") {
		t.Errorf("undeclared target: %v", err)
	}
	w.commit(map[string]string{DeclarationFile: `{"version":1,"targets":{"staging":{"state":{"dirs":["/x"]}}}}`}, "typo")
	_, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Target: "staging"})
	if err == nil || !strings.Contains(err.Error(), `unknown field "dirs"`) {
		t.Fatalf("invalid declaration: %v", err)
	}
	if n := w.rem.called("probe"); n != 0 {
		t.Errorf("the target was contacted %d times for a rejected deploy", n)
	}
	list, _ := w.svc.List(ctx, "", "", 0)
	if len(list) != 0 {
		t.Errorf("rejected deploys left records: %+v", list)
	}
	audit, _ := w.svc.Audit(ctx, tg.ID, 0)
	if len(audit) != 1 || !strings.HasPrefix(audit[0].Result, "rejected:") {
		t.Errorf("audit: %+v", audit)
	}
	// The target is free again, and a commit without the file deploys with
	// defaults.
	git(t, w.work, "rm", "--quiet", DeclarationFile)
	w.commit(nil, "no declaration")
	d := w.deploy(core.DeployRequest{Target: "staging"})
	if d.State != core.DeployLive || d.FlakeAttr != "staging" {
		t.Errorf("deploy without declaration: %+v", d)
	}
	// FlakeAttr of the request wins over everything.
	d = w.deploy(core.DeployRequest{Target: "staging", FlakeAttr: "custom"})
	if d.FlakeAttr != "custom" {
		t.Errorf("flake attr: %s", d.FlakeAttr)
	}
}

func TestUnpinnedTargetRefused(t *testing.T) {
	w := newWorld(t)
	tg := w.target("staging", core.TargetTest)
	tg.HostKey = ""
	if _, err := w.svc.PutTarget(context.Background(), tg); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Target: "staging"}); err == nil || !strings.Contains(err.Error(), "pin") {
		t.Errorf("deploy to an unpinned target: %v", err)
	}
	if _, err := w.svc.Exec(context.Background(), tg.ID, "", []string{"true"}, nil, io.Discard, io.Discard); err == nil {
		t.Error("exec on an unpinned target accepted")
	}
}

func TestProductionBackup(t *testing.T) {
	w := newWorld(t)
	tg := w.target("prod", core.TargetProduction)
	base, _ := w.rem.state()

	// State declared, no repository configured: refuse rather than deploy
	// to production without a way back for the data.
	d := w.deploy(core.DeployRequest{Target: "prod"})
	wantFailed(t, d, outcomeUnchanged, "backup before the production deploy is not possible", "skip_backup")
	if n := w.rem.called("upload") + w.rem.called("arm"); n != 0 {
		t.Error("the deploy went on without a backup")
	}

	d1 := w.deploy(core.DeployRequest{Target: "prod", SkipBackup: true})
	if d1.State != core.DeployLive || d1.FlakeAttr != "prodbox" {
		t.Fatalf("skip_backup deploy: %+v\n%s", d1, w.log(d1.ID))
	}
	if w.rem.called("backup") != 0 {
		t.Error("backup ran despite skip_backup")
	}

	w.withBackup()
	w.commit(map[string]string{"app.txt": "v2"}, "v2")
	d2 := w.deploy(core.DeployRequest{Target: "prod"})
	if d2.State != core.DeployLive {
		t.Fatalf("deploy with backup: %+v\n%s", d2, w.log(d2.ID))
	}
	states := w.bus.states(d2.ID)
	if len(states) < 3 || states[1] != core.DeployBackingUp || states[2] != core.DeployBuilding {
		t.Errorf("states %v: the backup must come before the build", states)
	}
	if len(w.rem.backups) != 1 {
		t.Fatalf("%d backups", len(w.rem.backups))
	}
	b := w.rem.backups[0]
	if b.Reason != "pre-deploy" || b.Commit != d1.Commit || b.AllowMissing || b.TargetID != tg.ID ||
		len(b.State.Directories) != 1 || b.Creds.Password != "correct-horse-battery" {
		t.Errorf("backup spec: %+v", b)
	}
	// The fake echoes the repository password into the log.
	if log := w.log(d2.ID); strings.Contains(log, "correct-horse-battery") || !strings.Contains(log, "[redacted]") {
		t.Errorf("the repository password reached the deployment log:\n%s", log)
	}
	if len(w.rem.installed) != 1 || w.rem.installed[0].Commit != d2.Commit {
		t.Errorf("scheduled backup not refreshed for the new commit: %+v", w.rem.installed)
	}

	// A failing backup fails the deploy before anything is touched.
	w.rem.set(func(f *fakeRemote) { f.backupErr = &exitError{what: "backup", code: 1}; f.calls = nil })
	w.commit(map[string]string{"app.txt": "v3"}, "v3")
	d3 := w.deploy(core.DeployRequest{Target: "prod"})
	wantFailed(t, d3, outcomeUnchanged, "backup before the production deploy failed", "nothing was changed")
	if n := w.rem.called("upload") + w.rem.called("build") + w.rem.called("arm") + w.rem.called("activate"); n != 0 {
		t.Error("the deploy went on after a failed backup")
	}
	if cur, _ := w.rem.state(); cur != d2.System || cur == base {
		t.Errorf("target changed: %s", cur)
	}
	st, err := w.svc.BackupStatus(context.Background(), "proj1", tg.ID)
	if err != nil || !st.Configured || st.LastSuccess.IsZero() {
		t.Errorf("status: %+v %v", st, err)
	}
}

func TestFirstProductionDeployToleratesMissingData(t *testing.T) {
	w := newWorld(t)
	w.target("prod", core.TargetProduction)
	w.withBackup()
	d := w.deploy(core.DeployRequest{Target: "prod"})
	if d.State != core.DeployLive {
		t.Fatalf("%+v\n%s", d, w.log(d.ID))
	}
	if len(w.rem.backups) != 1 || !w.rem.backups[0].AllowMissing || w.rem.backups[0].Commit != "" {
		t.Errorf("first backup: %+v", w.rem.backups)
	}
}

func TestBuildFails(t *testing.T) {
	w := newWorld(t)
	w.target("staging", core.TargetTest)
	base, _ := w.rem.state()
	w.rem.set(func(f *fakeRemote) { f.buildErr = &exitError{what: "building the system", code: 1} })
	d := w.deploy(core.DeployRequest{Target: "staging"})
	wantFailed(t, d, outcomeUnchanged, "build failed", "exit 1", "nothing was changed")
	if w.rem.called("arm") != 0 || w.rem.called("activate") != 0 {
		t.Error("activation started after a failed build")
	}
	if cur, prof := w.rem.state(); cur != base || prof != base {
		t.Error("target changed")
	}
	if d.System != "" || d.PreviousSystem != base {
		t.Errorf("%+v", d)
	}
}

func TestTargetChecksBeforeDeploy(t *testing.T) {
	w := newWorld(t)
	w.target("staging", core.TargetTest)
	w.rem.set(func(f *fakeRemote) { f.canActivate = false })
	wantFailed(t, w.deploy(core.DeployRequest{Target: "staging"}), outcomeUnchanged, "cannot activate")
	w.rem.set(func(f *fakeRemote) { f.canActivate = true; f.nixos = false })
	wantFailed(t, w.deploy(core.DeployRequest{Target: "staging"}), outcomeUnchanged, "not running NixOS")
	w.rem.set(func(f *fakeRemote) { f.nixos = true; f.unreachable = true })
	wantFailed(t, w.deploy(core.DeployRequest{Target: "staging"}), outcomeUnchanged, "cannot reach the target")
	if w.rem.called("upload") != 0 {
		t.Error("deploy went on")
	}
}

func TestActivationFails(t *testing.T) {
	w := newWorld(t)
	w.target("staging", core.TargetTest)
	base, _ := w.rem.state()
	w.rem.set(func(f *fakeRemote) { f.activateExit = 4 })
	d := w.deploy(core.DeployRequest{Target: "staging"})
	wantFailed(t, d, outcomeReverted, "activation failed", "exit 4", "runs the previous system "+base+" again")
	if cur, prof := w.rem.state(); cur != base || prof != base {
		t.Errorf("target runs %s boots %s after a failed activation", cur, prof)
	}
	if w.rem.called("revert") != 1 || w.rem.called("commit") != 0 {
		t.Errorf("revert %d, commit %d", w.rem.called("revert"), w.rem.called("commit"))
	}
}

// A deploy that cuts the control plane off (firewall, network, sshd): the
// activation itself succeeds, nobody can confirm it, the target's timer
// reverts, and the deployment ends as failed with the reason.
func TestLockoutIsRevertedByTheTarget(t *testing.T) {
	w := newWorld(t)
	w.target("staging", core.TargetTest)
	base, _ := w.rem.state()
	w.rem.set(func(f *fakeRemote) { f.lockout = true })
	start := time.Now()
	d := w.deploy(core.DeployRequest{Target: "staging"})
	wantFailed(t, d, outcomeReverted, "could not be confirmed within the confirm window", "runs the previous system "+base+" again")
	if took := time.Since(start); took < 350*time.Millisecond {
		t.Errorf("gave up after %v, before the confirm window (400ms) was nearly over", took)
	}
	if cur, prof := w.rem.state(); cur != base || prof != base {
		t.Errorf("target runs %s boots %s", cur, prof)
	}
	if w.rem.called("commit") != 0 {
		t.Error("an unconfirmed deployment was committed")
	}
	if !strings.Contains(w.log(d.ID), "lost contact during the activation") {
		t.Errorf("log:\n%s", w.log(d.ID))
	}
}

// The target never comes back: the deployment still ends, saying that the
// outcome is unknown.
func TestLockoutThatStaysDown(t *testing.T) {
	w := newWorld(t)
	w.tm.revertGrace = 100 * time.Millisecond
	w.restart()
	w.target("staging", core.TargetTest)
	w.rem.set(func(f *fakeRemote) { f.lockout = true; f.staysDown = true })
	d := w.deploy(core.DeployRequest{Target: "staging"})
	wantFailed(t, d, outcomeUnknown, "could not be reached to verify the revert", "timer was set to return it")
}

func TestHealthCheckFails(t *testing.T) {
	w := newWorld(t)
	w.target("staging", core.TargetTest)
	base, _ := w.rem.state()
	w.rem.set(func(f *fakeRemote) { f.hookErr["health"] = &exitError{what: "command", code: 1} })
	d := w.deploy(core.DeployRequest{Target: "staging"})
	wantFailed(t, d, outcomeReverted, "health check failed", "runs the previous system "+base+" again")
	if n := w.rem.called("hook:health"); n != 2 {
		t.Errorf("health check ran %d times, want 2 (retries)", n)
	}
	if cur, prof := w.rem.state(); cur != base || prof != base {
		t.Errorf("target runs %s boots %s", cur, prof)
	}
	if w.rem.called("commit") != 0 {
		t.Error("an unhealthy deployment was committed")
	}
}

func TestRevertThatFailsIsReportedLoudly(t *testing.T) {
	w := newWorld(t)
	w.target("staging", core.TargetTest)
	w.rem.set(func(f *fakeRemote) { f.hookErr["health"] = errors.New("unhealthy"); f.revertFail = true })
	d := w.deploy(core.DeployRequest{Target: "staging"})
	wantFailed(t, d, outcomeUnknown, "health check failed", "REVERT FAILED", "needs attention")
}

func TestHooks(t *testing.T) {
	w := newWorld(t)
	w.target("staging", core.TargetTest)
	base, _ := w.rem.state()
	w.commit(map[string]string{DeclarationFile: `{"version":1,"targets":{"staging":{"confirm_timeout_seconds":40,"pre_activate":["pre1","pre2"],"post_activate":["migrate"]}}}`}, "hooks")

	d := w.deploy(core.DeployRequest{Target: "staging"})
	if d.State != core.DeployLive {
		t.Fatalf("%+v\n%s", d, w.log(d.ID))
	}
	order := strings.Join(w.rem.calls, " ")
	for _, seq := range []string{"build hook:pre1 hook:pre2 arm activate", "hook:migrate commit"} {
		if !strings.Contains(order, seq) {
			t.Errorf("call order %q lacks %q", order, seq)
		}
	}

	w.rem.set(func(f *fakeRemote) { f.hookErr["pre2"] = &exitError{what: "command", code: 3}; f.calls = nil })
	d2 := w.deploy(core.DeployRequest{Target: "staging"})
	wantFailed(t, d2, outcomeUnchanged, `pre_activate command "pre2" failed`, "nothing was activated")
	if w.rem.called("arm") != 0 {
		t.Error("armed after a failed pre_activate")
	}

	w.rem.set(func(f *fakeRemote) {
		delete(f.hookErr, "pre2")
		f.hookErr["migrate"] = &exitError{what: "command", code: 1}
	})
	d3 := w.deploy(core.DeployRequest{Target: "staging"})
	wantFailed(t, d3, outcomeReverted, `post_activate command "migrate" failed`, "previous system")
	if cur, _ := w.rem.state(); cur != d.System || cur == base {
		t.Errorf("target runs %s, want the last good system %s", cur, d.System)
	}
}

func TestCommitFails(t *testing.T) {
	w := newWorld(t)
	w.target("staging", core.TargetTest)
	base, _ := w.rem.state()
	w.rem.set(func(f *fakeRemote) {
		f.commitErr = &exitError{what: "confirming the deployment", code: commitProfileFailed}
	})
	d := w.deploy(core.DeployRequest{Target: "staging"})
	wantFailed(t, d, outcomeReverted, "could not confirm the deployment", "previous system")
	if cur, prof := w.rem.state(); cur != base || prof != base {
		t.Errorf("target runs %s boots %s", cur, prof)
	}
}

func TestArmRefusedMeansNothingHappened(t *testing.T) {
	w := newWorld(t)
	w.target("staging", core.TargetTest)
	w.rem.set(func(f *fakeRemote) { f.armErr = &exitError{what: "arming the automatic revert", code: 1} })
	d := w.deploy(core.DeployRequest{Target: "staging"})
	wantFailed(t, d, outcomeUnchanged, "arming the automatic revert", "nothing was activated")
	if w.rem.called("activate") != 0 || w.rem.called("revert") != 0 {
		t.Error("went on without a revert armed")
	}
}

func TestOneDeploymentPerTarget(t *testing.T) {
	w := newWorld(t)
	tg := w.target("staging", core.TargetTest)
	ctx := context.Background()
	w.commit(map[string]string{DeclarationFile: `{"version":1,"targets":{"staging":{},"second":{}}}`}, "two targets")
	w.target("second", core.TargetTest)
	block := make(chan struct{})
	w.rem.set(func(f *fakeRemote) { f.blockBuild = block })

	first, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Target: "staging"})
	if err != nil || first.State != core.DeployPending {
		t.Fatalf("%+v %v", first, err)
	}
	// Many concurrent attempts: all must be refused.
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Target: "staging"})
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if !errors.Is(err, core.ErrConflict) {
			t.Errorf("concurrent deploy %d: %v, want ErrConflict", i, err)
		}
	}
	if _, err := w.svc.Rollback(ctx, "proj1", tg.ID, ""); !errors.Is(err, core.ErrConflict) {
		t.Errorf("rollback during a deploy: %v", err)
	}
	if err := w.svc.DeleteTarget(ctx, tg.ID); !errors.Is(err, core.ErrConflict) {
		t.Errorf("deleting a target during a deploy: %v", err)
	}
	// Another target is independent.
	other, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Target: "second"})
	if err != nil {
		t.Fatalf("deploy to another target: %v", err)
	}
	close(block)
	if d := w.wait(first.ID); d.State != core.DeployLive {
		t.Errorf("first: %+v", d)
	}
	if d := w.wait(other.ID); d.State != core.DeployLive {
		t.Errorf("other: %+v", d)
	}
	w.rem.set(func(f *fakeRemote) { f.blockBuild = nil })
	if d := w.deploy(core.DeployRequest{Target: "staging"}); d.State != core.DeployLive {
		t.Errorf("target not released: %+v", d)
	}
}

func TestLogsFollow(t *testing.T) {
	w := newWorld(t)
	w.target("staging", core.TargetTest)
	block := make(chan struct{})
	w.rem.set(func(f *fakeRemote) { f.blockBuild = block })
	d, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Target: "staging"})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- w.svc.Logs(context.Background(), d.ID, &buf, true) }()
	select {
	case err := <-done:
		t.Fatalf("follow returned while the deployment runs: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	close(block)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("follow did not end with the deployment")
	}
	if !strings.Contains(buf.String(), "done: live") {
		t.Errorf("followed log is incomplete:\n%s", buf.String())
	}
	w.wait(d.ID)
	// A cancelled follower returns.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := w.svc.Logs(ctx, d.ID, io.Discard, true); err != nil {
		t.Errorf("finished deployment: %v", err)
	}
	if err := w.svc.Logs(context.Background(), "nope", io.Discard, false); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown deployment: %v", err)
	}
}

func TestLogSizeCap(t *testing.T) {
	w := newWorld(t)
	lg, err := w.svc.openLog("capped")
	if err != nil {
		t.Fatal(err)
	}
	lg.max = 1000
	for i := 0; i < 100; i++ {
		lg.Write(bytes.Repeat([]byte("x"), 99))
		lg.Write([]byte("\n"))
	}
	lg.Close()
	b, _ := os.ReadFile(w.svc.logPath("capped"))
	if len(b) > 1100 || !strings.Contains(string(b), "log truncated") {
		t.Errorf("log is %d bytes, cap 1000", len(b))
	}
	fi, _ := os.Stat(w.svc.logPath("capped"))
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("log mode %o", fi.Mode().Perm())
	}
}

func TestRollback(t *testing.T) {
	w := newWorld(t)
	tg := w.target("staging", core.TargetTest)
	ctx := context.Background()
	if _, err := w.svc.Rollback(ctx, "proj1", tg.ID, ""); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("rollback without a deployment: %v", err)
	}
	a := w.deploy(core.DeployRequest{Target: "staging"})
	w.commit(map[string]string{"app.txt": "v2"}, "v2")
	b := w.deploy(core.DeployRequest{Target: "staging"})
	if a.State != core.DeployLive || b.State != core.DeployLive || b.PreviousSystem != a.System {
		t.Fatalf("setup: %+v %+v", a, b)
	}

	// A rollback whose health check fails leaves the newer system running.
	w.rem.set(func(f *fakeRemote) { f.hookErr["health"] = errors.New("down") })
	r0, err := w.svc.Rollback(ctx, "proj1", tg.ID, "s9")
	if err != nil {
		t.Fatal(err)
	}
	wantFailed(t, w.wait(r0.ID), outcomeReverted, "health check failed", "previous system "+b.System)
	if cur, prof := w.rem.state(); cur != b.System || prof != b.System {
		t.Errorf("after a failed rollback the target runs %s boots %s, want %s", cur, prof, b.System)
	}
	w.rem.set(func(f *fakeRemote) { delete(f.hookErr, "health") })

	r, err := w.svc.Rollback(ctx, "proj1", tg.ID, "s9")
	if err != nil {
		t.Fatal(err)
	}
	rb := w.wait(r.ID)
	if rb.State != core.DeployRolledBack || rb.System != a.System || rb.PreviousSystem != b.System || rb.Commit != a.Commit || rb.SessionID != "s9" {
		t.Fatalf("rollback: %+v\n%s", rb, w.log(r.ID))
	}
	if cur, prof := w.rem.state(); cur != a.System || prof != a.System {
		t.Errorf("target runs %s boots %s, want %s", cur, prof, a.System)
	}
	if n := w.rem.called("upload") + w.rem.called("build"); n != 4 {
		t.Errorf("a rollback must not build (uploads+builds = %d, want 4 from the two deploys)", n)
	}
	if _, err := w.svc.Rollback(ctx, "proj1", tg.ID, ""); !errors.Is(err, core.ErrConflict) {
		t.Errorf("second rollback in a row: %v", err)
	}
	audit, _ := w.svc.Audit(ctx, tg.ID, 1)
	if audit[0].Action != "rollback" || !strings.HasPrefix(audit[0].Result, "rejected") {
		t.Errorf("audit: %+v", audit[0])
	}
	// Deploying again makes a rollback possible again, back to a.
	c := w.deploy(core.DeployRequest{Target: "staging"})
	r2, err := w.svc.Rollback(ctx, "proj1", tg.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if rb2 := w.wait(r2.ID); rb2.State != core.DeployRolledBack || rb2.System != c.PreviousSystem {
		t.Errorf("%+v", rb2)
	}
}

// ---------------------------------------------------------------- restart

func (w *world) record(id string) record {
	w.t.Helper()
	var rec record
	if err := kvGetJSON(context.Background(), w.kv, nsDeployments, id, &rec); err != nil {
		w.t.Fatal(err)
	}
	return rec
}

func TestRestartBeforeActivation(t *testing.T) {
	w := newWorld(t)
	tg := w.target("staging", core.TargetTest)
	w.rem.set(func(f *fakeRemote) { f.blockBuild = make(chan struct{}) })
	d, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Target: "staging"})
	if err != nil {
		t.Fatal(err)
	}
	for w.record(d.ID).State != core.DeployBuilding {
		time.Sleep(time.Millisecond)
	}
	w.svc.Close() // galactusd stops mid-build
	if st := w.record(d.ID).State; st != core.DeployBuilding {
		t.Fatalf("a stopping service changed the state to %s", st)
	}
	w.rem.set(func(f *fakeRemote) { f.blockBuild = nil; f.calls = nil })
	w.start()
	got := w.wait(d.ID)
	wantFailed(t, got, outcomeUnchanged, "galactusd restarted while the deployment was building", "nothing had been activated")
	if len(w.rem.calls) != 0 {
		t.Errorf("an unarmed deployment needs no contact with the target, got %v", w.rem.calls)
	}
	audit, _ := w.svc.Audit(context.Background(), tg.ID, 0)
	if !strings.HasPrefix(audit[0].Result, "failed:") {
		t.Errorf("audit: %+v", audit[0])
	}
	if d := w.deploy(core.DeployRequest{Target: "staging"}); d.State != core.DeployLive {
		t.Errorf("target not usable after recovery: %+v", d)
	}
}

// interrupt starts a deployment and stops the service while the activation
// runs on the target. It returns the deployment and the target's base system.
func (w *world) interrupt() (core.Deployment, string) {
	w.t.Helper()
	base, _ := w.rem.state()
	w.rem.set(func(f *fakeRemote) { f.blockActivate = true })
	d, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Target: "staging"})
	if err != nil {
		w.t.Fatal(err)
	}
	for w.rem.called("activate") == 0 {
		time.Sleep(time.Millisecond)
	}
	w.svc.Close()
	rec := w.record(d.ID)
	if rec.State != core.DeployActivating || !rec.Armed {
		w.t.Fatalf("interrupted record: state %s armed %v", rec.State, rec.Armed)
	}
	w.rem.set(func(f *fakeRemote) { f.blockActivate = false })
	return rec.Deployment, base
}

func TestRestartDuringActivation(t *testing.T) {
	w := newWorld(t)
	w.target("staging", core.TargetTest)
	d, base := w.interrupt()
	// Meanwhile the activation finished on the target.
	w.rem.set(func(f *fakeRemote) { f.arms[d.ID].done = true; f.current = d.System })
	w.start()
	// While it is being resolved the target stays taken.
	if _, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Target: "staging"}); err != nil && !errors.Is(err, core.ErrConflict) {
		t.Errorf("deploy during recovery: %v", err)
	}
	got := w.wait(d.ID)
	wantFailed(t, got, outcomeReverted, "galactusd restarted before the deployment was confirmed", "runs the previous system "+base+" again")
	if cur, prof := w.rem.state(); cur != base || prof != base {
		t.Errorf("target runs %s boots %s", cur, prof)
	}
}

func TestRestartAfterTargetCommitted(t *testing.T) {
	w := newWorld(t)
	w.target("staging", core.TargetTest)
	d, _ := w.interrupt()
	// The commit reached the target but its result never reached the store.
	w.rem.set(func(f *fakeRemote) {
		a := f.arms[d.ID]
		a.done, a.committed = true, true
		a.timer.Stop()
		f.current = d.System
	})
	w.start()
	got := w.wait(d.ID)
	if got.State != core.DeployLive {
		t.Fatalf("%+v\n%s", got, w.log(d.ID))
	}
	if cur, prof := w.rem.state(); cur != d.System || prof != d.System {
		t.Errorf("target runs %s boots %s: the half-done commit was not completed", cur, prof)
	}
}

func TestRestartAfterTimerReverted(t *testing.T) {
	w := newWorld(t)
	w.target("staging", core.TargetTest)
	d, base := w.interrupt()
	w.rem.set(func(f *fakeRemote) { f.arms[d.ID].done = true; f.current = d.System })
	w.rem.fire(d.ID)
	w.start()
	wantFailed(t, w.wait(d.ID), outcomeReverted, "galactusd restarted", "revert timer returned the target to the previous system "+base)
	if w.rem.called("revert") != 0 {
		t.Error("reverted again although the timer had already done it")
	}
}

func TestRestartAfterTargetRebooted(t *testing.T) {
	w := newWorld(t)
	w.target("staging", core.TargetTest)
	d, base := w.interrupt()
	// A reboot clears /run and boots the old default.
	w.rem.set(func(f *fakeRemote) { f.arms[d.ID].known = false; f.arms[d.ID].timer.Stop(); f.current = base })
	w.start()
	wantFailed(t, w.wait(d.ID), outcomeReverted, "the target has restarted since and runs the previous system "+base)
}

func TestRestartWithUnreachableTarget(t *testing.T) {
	w := newWorld(t)
	w.tm.revertGrace = 100 * time.Millisecond
	w.restart()
	w.target("staging", core.TargetTest)
	d, _ := w.interrupt()
	w.rem.set(func(f *fakeRemote) { f.unreachable = true; f.staysDown = true })
	w.start()
	wantFailed(t, w.wait(d.ID), outcomeUnknown, "galactusd restarted", "could not be reached", "timer was set to return it")
}

// ------------------------------------------------------- exec and audit

func TestExecPermissionAndAudit(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	test := w.target("staging", core.TargetTest)
	prod := w.target("prod", core.TargetProduction)

	var out bytes.Buffer
	code, err := w.svc.Exec(ctx, test.ID, "sess1", []string{"journalctl", "-u", "it's app", "--since=$(reboot)"}, nil, &out, io.Discard)
	if err != nil || code != 0 || !strings.Contains(out.String(), "SECRET-OUTPUT") {
		t.Fatalf("session exec on a test target: %d %v %q", code, err, out.String())
	}
	if code, err := w.svc.Exec(ctx, test.ID, "sess1", []string{"false"}, nil, io.Discard, io.Discard); err != nil || code != 1 {
		t.Errorf("exit code: %d %v", code, err)
	}
	calls := w.rem.called("exec")
	_, err = w.svc.Exec(ctx, prod.ID, "sess1", []string{"cat", "/etc/shadow"}, nil, io.Discard, io.Discard)
	if !errors.Is(err, core.ErrForbidden) {
		t.Errorf("session exec on production: %v, want ErrForbidden", err)
	}
	if w.rem.called("exec") != calls {
		t.Error("a forbidden command reached the target")
	}
	if _, err := w.svc.Exec(ctx, prod.ID, "", []string{"uptime"}, nil, io.Discard, io.Discard); err != nil {
		t.Errorf("the user may run commands on production: %v", err)
	}
	if _, err := w.svc.Exec(ctx, test.ID, "sess1", nil, nil, io.Discard, io.Discard); err == nil {
		t.Error("empty command accepted")
	}
	if _, err := w.svc.Exec(ctx, test.ID, "sess1", []string{"a\x00b"}, nil, io.Discard, io.Discard); err == nil {
		t.Error("NUL in command accepted")
	}

	audit, _ := w.svc.Audit(ctx, "", 0)
	if len(audit) != 6 {
		t.Fatalf("%d audit entries, want one per call (6)", len(audit))
	}
	for _, e := range audit {
		if e.Action != "exec" || e.Result == "" || e.Result == "started" || e.Time.IsZero() {
			t.Errorf("entry: %+v", e)
		}
		if strings.Contains(e.Detail+e.Result, "SECRET-OUTPUT") {
			t.Errorf("command output in the audit log: %+v", e)
		}
	}
	first := audit[len(audit)-1]
	if first.Detail != `'journalctl' '-u' 'it'\''s app' '--since=$(reboot)'` || first.SessionID != "sess1" || first.Result != "exit 0" || first.TargetID != test.ID {
		t.Errorf("first entry: %+v", first)
	}
	forbidden, _ := w.svc.Audit(ctx, prod.ID, 0)
	if len(forbidden) != 2 || !strings.HasPrefix(forbidden[1].Result, "refused") || !strings.Contains(forbidden[1].Detail, "/etc/shadow") {
		t.Errorf("production audit: %+v", forbidden)
	}
	if limited, _ := w.svc.Audit(ctx, "", 2); len(limited) != 2 || !limited[0].Time.After(limited[1].Time) && limited[0].Time != limited[1].Time {
		t.Errorf("limit/order: %+v", limited)
	}
}

func TestBackupRestoreAndAudit(t *testing.T) {
	w := newWorld(t)
	tg := w.target("prod", core.TargetProduction)
	other := w.target("staging", core.TargetTest)
	ctx := context.Background()

	if _, err := w.svc.Backup(ctx, "proj1", tg.ID, ""); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("backup without a deployment: %v", err)
	}
	d := w.deploy(core.DeployRequest{Target: "prod", SkipBackup: true})
	if d.State != core.DeployLive {
		t.Fatal(d.Error)
	}
	if _, err := w.svc.Backup(ctx, "proj1", tg.ID, ""); err == nil || !strings.Contains(err.Error(), "backup_production.repository") {
		t.Errorf("backup without a repository: %v", err)
	}
	w.withBackup()

	snap, err := w.svc.Backup(ctx, "proj1", tg.ID, "sess1")
	if err != nil {
		t.Fatal(err)
	}
	if snap.Commit != d.Commit || snap.SizeBytes != 1234 || snap.ID == "" {
		t.Errorf("snapshot: %+v", snap)
	}
	list, err := w.svc.Snapshots(ctx, "proj1", tg.ID)
	if err != nil || len(list) != 1 || list[0].ID != snap.ID || list[0].Commit != d.Commit {
		t.Errorf("snapshots: %+v %v", list, err)
	}
	if l, _ := w.svc.Snapshots(ctx, "proj1", other.ID); len(l) != 0 {
		t.Errorf("snapshots of another target listed: %+v", l)
	}
	// staging declares no state.
	w.deploy(core.DeployRequest{Target: "staging"})
	if _, err := w.svc.Backup(ctx, "proj1", other.ID, ""); err == nil || !strings.Contains(err.Error(), "no persistent state") {
		t.Errorf("backup without declared state: %v", err)
	}

	if err := w.svc.Restore(ctx, "proj1", tg.ID, "ffffffff"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown snapshot: %v", err)
	}
	if err := w.svc.Restore(ctx, "proj1", tg.ID, "../../etc"); err == nil {
		t.Error("malformed snapshot id accepted")
	}
	// A snapshot of another project in the same repository is out of reach.
	w.rem.set(func(f *fakeRemote) {
		f.snaps = append(f.snaps, snapshotInfo{ID: strings.Repeat("ab", 32), Tags: []string{"project=other", "target=" + tg.ID}, Paths: []string{"/var/lib/app"}})
	})
	if err := w.svc.Restore(ctx, "proj1", tg.ID, "abababab"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("restoring another project's snapshot: %v", err)
	}
	// A snapshot that lacks a declared directory is refused untouched.
	w.rem.set(func(f *fakeRemote) {
		f.snaps = append(f.snaps, snapshotInfo{ID: strings.Repeat("cd", 32), Tags: []string{"project=proj1", "target=" + tg.ID}, Paths: []string{"/elsewhere"}})
	})
	if err := w.svc.Restore(ctx, "proj1", tg.ID, "cdcdcdcd"); err == nil || !strings.Contains(err.Error(), "does not contain the declared directory") {
		t.Errorf("incomplete snapshot: %v", err)
	}
	if len(w.rem.restored) != 0 {
		t.Fatal("something was restored by a refused request")
	}

	before := len(w.rem.backups)
	if err := w.svc.Restore(ctx, "proj1", tg.ID, snap.ID[:12]); err != nil {
		t.Fatal(err)
	}
	if len(w.rem.restored) != 1 || w.rem.restored[0] != snap.ID {
		t.Errorf("restored: %v", w.rem.restored)
	}
	if len(w.rem.backups) != before+1 || w.rem.backups[before].Reason != "pre-restore" {
		t.Errorf("the data was not saved before being replaced: %+v", w.rem.backups)
	}
	if w.rem.called("hook:health") == 0 {
		t.Error("no health check after the restore")
	}
	// Restore with a failing health check reports it.
	w.rem.set(func(f *fakeRemote) { f.hookErr["health"] = errors.New("down") })
	if err := w.svc.Restore(ctx, "proj1", tg.ID, snap.ID); err == nil || !strings.Contains(err.Error(), "health check failed") {
		t.Errorf("restore with failing health check: %v", err)
	}

	st, err := w.svc.BackupStatus(ctx, "proj1", tg.ID)
	if err != nil || !st.Configured || st.Snapshots != 4 || st.LastSuccess.IsZero() || st.LastError != "" {
		t.Errorf("status: %+v %v", st, err)
	}
	w.rem.set(func(f *fakeRemote) { f.unreachable = true })
	st, err = w.svc.BackupStatus(ctx, "proj1", tg.ID)
	if err != nil || st.Snapshots != 4 || st.LastSuccess.IsZero() || !strings.Contains(st.LastError, "cannot be reached") {
		t.Errorf("status of an unreachable target: %+v %v", st, err)
	}
	if st, _ := w.svc.BackupStatus(ctx, "proj1", other.ID); st.Configured {
		t.Errorf("status without declared state: %+v", st)
	}

	audit, _ := w.svc.Audit(ctx, tg.ID, 0)
	seen := map[string]string{}
	for i := len(audit) - 1; i >= 0; i-- {
		e := audit[i]
		if _, ok := seen[e.Action]; !ok {
			seen[e.Action] = e.Result
		}
		if strings.Contains(e.Detail+e.Result, "correct-horse-battery") {
			t.Errorf("repository password in the audit log: %+v", e)
		}
		if e.Action == "restore" && e.SessionID != "" {
			t.Errorf("restore attributed to a session: %+v", e)
		}
	}
	for _, a := range []string{"deploy", "backup", "restore"} {
		if seen[a] == "" || seen[a] == "started" {
			t.Errorf("no completed audit entry for %s: %v", a, seen)
		}
	}
	var restores int
	for _, e := range audit {
		if e.Action == "restore" {
			restores++
		}
	}
	if restores != 6 {
		t.Errorf("%d restore entries, want one per attempt (6)", restores)
	}
}

func TestBackupExcludedByRunningDeploy(t *testing.T) {
	w := newWorld(t)
	tg := w.target("prod", core.TargetProduction)
	w.deploy(core.DeployRequest{Target: "prod", SkipBackup: true})
	w.withBackup()
	block := make(chan struct{})
	w.rem.set(func(f *fakeRemote) { f.blockBuild = block })
	d, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Target: "prod", SkipBackup: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Backup(context.Background(), "proj1", tg.ID, ""); !errors.Is(err, core.ErrConflict) {
		t.Errorf("backup during a deploy: %v", err)
	}
	snaps, _ := w.svc.Snapshots(context.Background(), "proj1", tg.ID)
	if len(snaps) != 0 {
		t.Fatalf("setup: %v", snaps)
	}
	if err := w.svc.Restore(context.Background(), "proj1", tg.ID, "abcdef12"); err == nil {
		t.Error("restore during a deploy accepted")
	}
	close(block)
	w.wait(d.ID)
}

// Test and production targets have separate repositories, without fallback
// in either direction.
func TestBackupRepositoryPerKind(t *testing.T) {
	w := newWorld(t)
	pw := filepath.Join(w.cfg.DataDir, "test-pw")
	os.WriteFile(pw, []byte("test-kind-password\n"), 0o600)
	// Only the test kind is configured.
	w.cfg.Backup = config.Backup{Repository: "/srv/restic-test", PasswordFile: pw}
	w.restart()
	prod := w.target("prod", core.TargetProduction)
	ctx := context.Background()

	d := w.deploy(core.DeployRequest{Target: "prod"})
	wantFailed(t, d, outcomeUnchanged, "no backup repository is configured for production targets", "backup_production", "Nothing was changed")
	if n := w.rem.called("backup") + w.rem.called("upload") + w.rem.called("arm"); n != 0 {
		t.Error("a production deploy used the test repository or went on without a backup")
	}
	// Sessions cannot talk their way around it; the owner can.
	_, err := w.svc.Deploy(ctx, core.DeployRequest{ProjectID: "proj1", Target: "prod", SessionID: "s1", SkipBackup: true})
	if !errors.Is(err, core.ErrForbidden) {
		t.Fatalf("a session skipped the production backup: %v", err)
	}
	if n := w.rem.called("probe"); n != 1 {
		t.Errorf("the refused deploy contacted the target (%d probes)", n)
	}
	audit, _ := w.svc.Audit(ctx, prod.ID, 1)
	if !strings.HasPrefix(audit[0].Result, "rejected:") || audit[0].SessionID != "s1" {
		t.Errorf("audit: %+v", audit[0])
	}
	d = w.deploy(core.DeployRequest{Target: "prod", SkipBackup: true})
	if d.State != core.DeployLive {
		t.Fatalf("owner deploy with skip_backup: %+v", d)
	}
	// Live, but no production repository: nothing is delivered for the
	// scheduled job, and anything delivered earlier is removed.
	if len(w.rem.installed) != 0 || len(w.rem.removed) != 1 {
		t.Errorf("installed %d, removed %d", len(w.rem.installed), len(w.rem.removed))
	}
	if st, _ := w.svc.BackupStatus(ctx, "proj1", prod.ID); st.Configured || !strings.Contains(st.LastError, "production") {
		t.Errorf("status: %+v", st)
	}
	if _, err := w.svc.Backup(ctx, "proj1", prod.ID, ""); err == nil {
		t.Error("a production backup went to the test repository")
	}

	// Now the production kind has its own repository.
	w.withBackup()
	w.commit(map[string]string{"app.txt": "v2"}, "v2")
	d = w.deploy(core.DeployRequest{Target: "prod"})
	if d.State != core.DeployLive || len(w.rem.backups) != 1 || len(w.rem.installed) != 1 {
		t.Fatalf("%+v backups %d installed %d", d, len(w.rem.backups), len(w.rem.installed))
	}
	for _, spec := range []backupSpec{w.rem.backups[0], w.rem.installed[0]} {
		if spec.Creds.Repository != "/srv/restic-prod" || spec.Creds.Password != "correct-horse-battery" {
			t.Errorf("production target got other credentials: %+v", spec.Creds)
		}
	}

	// The target becomes a test target: it must get the test credentials,
	// never keep production's.
	prod.Kind = core.TargetTest
	if _, err := w.svc.PutTarget(ctx, prod); err != nil {
		t.Fatal(err)
	}
	d = w.deploy(core.DeployRequest{Target: "prod"})
	if d.State != core.DeployLive || len(w.rem.installed) != 2 {
		t.Fatalf("%+v installed %d", d, len(w.rem.installed))
	}
	if c := w.rem.installed[1].Creds; c.Repository != "/srv/restic-test" || c.Password != "test-kind-password" {
		t.Errorf("after the kind change the target got: %+v", c)
	}
	// And when its new kind has no repository, the old file is removed.
	w.cfg.Backup = config.Backup{}
	w.restart()
	removed := len(w.rem.removed)
	d = w.deploy(core.DeployRequest{Target: "prod"})
	if d.State != core.DeployLive || len(w.rem.installed) != 2 || len(w.rem.removed) != removed+1 {
		t.Errorf("%+v installed %d removed %d: production credentials stay on a test target", d, len(w.rem.installed), len(w.rem.removed))
	}
}

func TestDeployNeedsCommitResolver(t *testing.T) {
	w := newWorld(t)
	w.target("staging", core.TargetTest)
	w.svc.projects = struct{ core.Projects }{w.projects}
	_, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Target: "staging"})
	if err == nil || !strings.Contains(err.Error(), "ResolveCommit") {
		t.Errorf("without ResolveCommit: %v", err)
	}
	if w.rem.called("probe") != 0 {
		t.Error("deploy went on")
	}
}

func TestDeployRejectsForeignHealthURL(t *testing.T) {
	w := newWorld(t)
	w.target("staging", core.TargetTest)
	w.commit(map[string]string{DeclarationFile: `{"version":1,"targets":{"staging":{"health_check":{"url":"http://127.0.0.1:8420/api/v1/auth/state"}}}}`}, "ssrf")
	_, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Target: "staging"})
	if !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "192.0.2.1") || !strings.Contains(err.Error(), "health_check.command") {
		t.Errorf("%v", err)
	}
	if w.rem.called("probe") != 0 {
		t.Error("deploy went on")
	}
}

func TestPruning(t *testing.T) {
	w := newWorld(t)
	w.svc.keepDeployments, w.svc.keepAudit = 3, 4
	tg := w.target("staging", core.TargetTest)
	other := w.target("other", core.TargetTest)
	w.commit(map[string]string{DeclarationFile: `{"version":1,"targets":{"staging":{},"other":{}}}`}, "two targets")
	ctx := context.Background()

	first := w.deploy(core.DeployRequest{Target: "staging"})
	second := w.deploy(core.DeployRequest{Target: "staging"})
	keepOther := w.deploy(core.DeployRequest{Target: "other"})
	// Then a run of failures, more than the limit.
	w.rem.set(func(f *fakeRemote) { f.buildErr = &exitError{what: "building the system", code: 1} })
	var failed []core.Deployment
	for i := 0; i < 5; i++ {
		failed = append(failed, w.deploy(core.DeployRequest{Target: "staging"}))
	}
	list, _ := w.svc.List(ctx, "proj1", tg.ID, 0)
	ids := map[string]bool{}
	for _, d := range list {
		ids[d.ID] = true
	}
	// The newest three, plus two older ones the service still needs: the
	// live deployment and the one that produced the system a rollback
	// returns to.
	if len(list) != 5 || !ids[second.ID] || !ids[first.ID] || ids[failed[0].ID] || ids[failed[1].ID] || !ids[failed[4].ID] {
		t.Errorf("kept %d records: %v", len(list), ids)
	}
	if _, err := os.Stat(w.svc.logPath(failed[0].ID)); err == nil {
		t.Error("log of a pruned deployment still exists")
	}
	if _, err := w.svc.Get(ctx, failed[1].ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("pruned record: %v", err)
	}
	if _, err := os.Stat(w.svc.logPath(second.ID)); err != nil {
		t.Error("log of the live deployment was removed")
	}
	if l, _ := w.svc.List(ctx, "proj1", other.ID, 0); len(l) != 1 || l[0].ID != keepOther.ID {
		t.Errorf("another target's records were pruned: %v", l)
	}
	// What still works off the kept record.
	w.rem.set(func(f *fakeRemote) { f.buildErr = nil })
	if cur, _ := w.svc.current(ctx, "proj1", tg.ID); cur == nil || cur.ID != second.ID {
		t.Errorf("the record describing the running system was pruned: %+v", cur)
	}
	// A rollback still finds where to return to, with its commit.
	r, err := w.svc.Rollback(ctx, "proj1", tg.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if rb := w.wait(r.ID); rb.State != core.DeployRolledBack || rb.Commit != first.Commit {
		t.Errorf("rollback after pruning: %+v", rb)
	}

	// Audit: capped per target, oldest first.
	for i := 0; i < 6; i++ {
		w.svc.Exec(ctx, other.ID, "", []string{"true", strings.Repeat("x", i)}, nil, io.Discard, io.Discard)
	}
	w.svc.pruneAudit(ctx)
	a, _ := w.svc.Audit(ctx, other.ID, 0)
	if len(a) != 4 || a[0].Detail != "'true' 'xxxxx'" || a[3].Detail != "'true' 'xx'" {
		t.Errorf("audit of other: %d entries, newest %q", len(a), a[0].Detail)
	}
	if a, _ := w.svc.Audit(ctx, tg.ID, 0); len(a) != 4 {
		t.Errorf("audit of staging: %d entries, want the cap of 4", len(a))
	}
}

// Outcome and Rollback are what the CLI turns into exit codes. The failure
// branches assert their outcome through wantFailed; this covers the rest.
func TestOutcomeAndRollbackFields(t *testing.T) {
	w := newWorld(t)
	tg := w.target("staging", core.TargetTest)
	ctx := context.Background()
	base, _ := w.rem.state()

	// Success has no outcome.
	a := w.deploy(core.DeployRequest{Target: "staging"})
	if a.State != core.DeployLive || a.Outcome != "" || a.Rollback {
		t.Fatalf("live deployment: %+v", a)
	}

	// The connection breaks while the revert is being armed: nothing was
	// activated, and once the target answers that is established.
	w.rem.set(func(f *fakeRemote) { f.armErr = fmt.Errorf("arm: %w: connection reset", errConn) })
	d := w.deploy(core.DeployRequest{Target: "staging"})
	wantFailed(t, d, outcomeUnchanged, "could not arm the automatic revert")
	if w.rem.called("activate") != 1 {
		t.Errorf("activation ran %d times, want only the first deployment's", w.rem.called("activate"))
	}
	w.rem.set(func(f *fakeRemote) { f.armErr = nil })

	// The activation is reverted, but the target then runs something that
	// is neither the new nor the previous system: the user must look.
	w.commit(map[string]string{"app.txt": "v2"}, "v2")
	w.rem.set(func(f *fakeRemote) { f.activateExit = 4; f.revertFail = true })
	d = w.deploy(core.DeployRequest{Target: "staging"})
	wantFailed(t, d, outcomeUnknown, "activation failed", "REVERT FAILED")
	w.rem.set(func(f *fakeRemote) { f.activateExit = 0; f.revertFail = false; f.current = a.System })

	// Rollbacks are marked, whatever their end.
	b := w.deploy(core.DeployRequest{Target: "staging"})
	if b.State != core.DeployLive {
		t.Fatal(b.Error)
	}
	w.rem.set(func(f *fakeRemote) { f.unreachable = true })
	r, err := w.svc.Rollback(ctx, "proj1", tg.ID, "")
	if err != nil || !r.Rollback {
		t.Fatalf("rollback record: %+v %v", r, err)
	}
	failedRB := w.wait(r.ID)
	wantFailed(t, failedRB, outcomeUnchanged, "cannot reach the target")
	if !failedRB.Rollback {
		t.Error("a failed rollback lost its Rollback mark")
	}
	w.rem.set(func(f *fakeRemote) { f.unreachable = false })
	r, _ = w.svc.Rollback(ctx, "proj1", tg.ID, "")
	if rb := w.wait(r.ID); rb.State != core.DeployRolledBack || !rb.Rollback || rb.Outcome != "" {
		t.Errorf("rollback: %+v", rb)
	}
	list, _ := w.svc.List(ctx, "proj1", tg.ID, 0)
	for _, d := range list {
		if (d.State == core.DeployFailed) != (d.Outcome != "") {
			t.Errorf("state %s with outcome %q", d.State, d.Outcome)
		}
		if d.Rollback != (d.ID == r.ID || d.ID == failedRB.ID) {
			t.Errorf("Rollback=%v on %s", d.Rollback, d.ID)
		}
	}
	_ = base
}

// Restart with the revert armed but the activation never started: the timer
// fires on a target that never changed.
func TestRestartArmedButNotActivated(t *testing.T) {
	w := newWorld(t)
	tg := w.target("staging", core.TargetTest)
	base, _ := w.rem.state()
	w.svc.Close()
	rec := record{
		Deployment: core.Deployment{ID: "armedonly", ProjectID: "proj1", TargetID: tg.ID, State: core.DeployActivating,
			System: fakeSystem("new"), PreviousSystem: base, StartedAt: time.Now().UTC()},
		Kind: kindDeploy, TargetName: tg.Name, Decl: defaultTargetDecl(),
		Armed: true, ArmedAt: time.Now().UTC(), RevertAfter: 50 * time.Millisecond,
	}
	kvPutJSON(context.Background(), w.kv, nsDeployments, rec.ID, rec)
	w.rem.set(func(f *fakeRemote) {
		f.arms[rec.ID] = &fakeArm{prev: base, known: true, reverted: true, revDone: true, timer: time.NewTimer(time.Hour)}
	})
	w.start()
	wantFailed(t, w.wait(rec.ID), outcomeUnchanged, "galactusd restarted", "revert timer returned the target")
}
