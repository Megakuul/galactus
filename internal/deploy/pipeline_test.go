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
	"testing"
	"time"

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

// TestDeploySHA256 exports and deploys a commit of a SHA-256 project: the
// neutral repository the tree is read through has to be SHA-256 as well.
func TestDeploySHA256(t *testing.T) {
	w := newClusterWorldFormat(t, "sha256", 0, "a")
	head := w.commit(map[string]string{"app.txt": "v2"}, "second")
	if len(head) != 64 {
		t.Fatalf("commit %q is not a SHA-256 name", head)
	}
	d := w.deploy(core.DeployRequest{})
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
	if d := w.deploy(core.DeployRequest{Ref: first[:12]}); d.State != core.DeployLive || d.Commit != first {
		t.Fatalf("state %s, commit %s: %s", d.State, d.Commit, d.Error)
	}
}

func TestDeployCommitSelection(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	first := git(t, w.work, "rev-parse", "HEAD")
	second := w.commit(map[string]string{"app.txt": "v2"}, "second")

	// An explicit ref wins.
	d := w.deploy(core.DeployRequest{Ref: first})
	if d.Commit != first {
		t.Errorf("explicit ref: deployed %s, want %s", d.Commit, first)
	}
	// Without a session: the default branch.
	d = w.deploy(core.DeployRequest{})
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

	d = w.deploy(core.DeployRequest{SessionID: "s1"})
	if d.State != core.DeployLive || d.Commit != third || d.SessionID != "s1" {
		t.Fatalf("session deploy: %+v\n%s", d, w.log(d.ID))
	}
	if got := tarNames(t, w.rem.uploads[third])["app.txt"]; got != "v3 from session" {
		t.Errorf("deployed app.txt = %q, want the committed content", got)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a filter from the session's git config ran on the control plane")
	}
	if d := w.deploy(core.DeployRequest{SessionID: "s2"}); d.State != core.DeployLive || d.Commit != third || d.SessionID != "s2" {
		t.Errorf("deploy from a handed-over session: %+v", d)
	}
	if _, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Cluster: "main", SessionID: "foreign"}); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("a session of another project deployed this one: %v", err)
	}
	if _, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Cluster: "main", SessionID: "ghost"}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown session: %v", err)
	}

	for _, ref := range []string{"no-such-branch", "--upload-pack=x", "a b"} {
		if _, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Cluster: "main", Ref: ref}); err == nil {
			t.Errorf("ref %q accepted", ref)
		}
	}
	if _, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "nope", Cluster: "main"}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown project: %v", err)
	}
	if _, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Cluster: "nope"}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown cluster: %v", err)
	}
}

func TestLogsFollow(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	block := make(chan struct{})
	w.set(func(c *fakeCluster) { c.block = block })
	d, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Cluster: "main"})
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
	w := newClusterWorld(t, 0, "a")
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

func (w *world) record(id string) record {
	w.t.Helper()
	var rec record
	if err := kvGetJSON(context.Background(), w.kv, nsDeployments, id, &rec); err != nil {
		w.t.Fatal(err)
	}
	return rec
}

func TestDeployNeedsCommitResolver(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	w.svc.projects = struct{ core.Projects }{w.projects}
	_, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Cluster: "main"})
	if err == nil || !strings.Contains(err.Error(), "ResolveCommit") {
		t.Errorf("without ResolveCommit: %v", err)
	}
	if w.rem.called("upload") != 0 {
		t.Error("deploy went on")
	}
}

func TestDeployRejectsBadDeclaration(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	ctx := context.Background()
	req := core.DeployRequest{ProjectID: "proj1", Cluster: "main"}
	w.commit(map[string]string{DeclarationFile: `{"version":1,"cluster":{"services":{"web":{"dirs":["/x"]}}}}`}, "typo")
	if _, err := w.svc.Deploy(ctx, req); !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), `unknown field "dirs"`) {
		t.Fatalf("invalid declaration: %v", err)
	}
	git(t, w.work, "rm", "--quiet", DeclarationFile)
	w.commit(nil, "no declaration")
	if _, err := w.svc.Deploy(ctx, req); !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "does not say what the project runs") {
		t.Fatalf("no declaration: %v", err)
	}
	if n := w.rem.called("upload"); n != 0 {
		t.Errorf("the machine was contacted %d times for a rejected deploy", n)
	}
	if list, _ := w.svc.List(ctx, "", "", 0); len(list) != 0 {
		t.Errorf("rejected deploys left records: %+v", list)
	}
	audit, _ := w.svc.Audit(ctx, w.id, 0)
	if len(audit) < 2 || !strings.HasPrefix(audit[0].Result, "rejected:") || !strings.HasPrefix(audit[1].Result, "rejected:") {
		t.Errorf("audit: %+v", audit)
	}
	// The project is not held by what was refused.
	w.commit(map[string]string{DeclarationFile: testDecl}, "again")
	if d := w.deploy(core.DeployRequest{}); d.State != core.DeployLive {
		t.Errorf("%+v", d)
	}
}

// The states a deployment goes through, as the console shows them.
func TestDeployStates(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	first := w.up("proj1")
	want := fmt.Sprint([]core.DeploymentState{core.DeployPending, core.DeployBuilding, core.DeployActivating, core.DeployLive})
	if got := fmt.Sprint(w.bus.states(first.ID)); got != want {
		t.Errorf("states %s, want %s", got, want)
	}
	second := w.up("proj1")
	want = fmt.Sprint([]core.DeploymentState{core.DeployPending, core.DeployBackingUp, core.DeployBuilding, core.DeployActivating, core.DeployLive})
	if got := fmt.Sprint(w.bus.states(second.ID)); got != want {
		t.Errorf("states with data %s, want %s", got, want)
	}
}

// Without its backup nothing changes, and only the owner can do without one.
func TestBackupBeforeDeploy(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	w.up("proj1")
	before, _ := w.at("db")
	w.commit(map[string]string{"x": "2"}, "second")
	w.rem.set(func(f *fakeRemote) { f.backupErr = &exitError{what: "backup", code: 1} })
	d := w.up("proj1")
	if d.State != core.DeployFailed || d.Outcome != outcomeUnchanged || !strings.Contains(d.Error, "the backup of db before the deploy failed") || strings.Contains(w.log(d.ID)+d.Error, "prod-password") {
		t.Errorf("%+v\n%s", d, w.log(d.ID))
	}
	if v, _ := w.at("db"); v.Commit != before.Commit {
		t.Error("it was deployed all the same")
	}
	if d = w.deploy(core.DeployRequest{SkipBackup: true}); d.State != core.DeployLive || !strings.Contains(w.log(d.ID), "skipped on request") {
		t.Errorf("%+v\n%s", d, w.log(d.ID))
	}
	// Data needs a repository.
	w.svc.cfg.BackupProduction.Repository = ""
	if _, err := w.svc.Deploy(context.Background(), core.DeployRequest{ProjectID: "proj1", Cluster: "main"}); err == nil || !strings.Contains(err.Error(), "needs backups") {
		t.Errorf("without a repository: %v", err)
	}
}

func TestBackupRestoreAndAudit(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	ctx := context.Background()
	if _, err := w.svc.Backup(ctx, "proj1", "main", ""); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("backup without a deployment: %v", err)
	}
	d := w.up("proj1")
	db, _ := w.at("db")
	web, _ := w.at("web")
	snap, err := w.svc.Backup(ctx, "proj1", "main", "sess1")
	if err != nil || snap.Commit != d.Commit || snap.ID == "" {
		t.Fatalf("snapshot: %+v %v", snap, err)
	}
	if list, err := w.svc.Snapshots(ctx, "proj1", w.id); err != nil || len(list) != 1 || list[0].ID != snap.ID || list[0].SizeBytes != 1234 {
		t.Errorf("snapshots: %+v %v", list, err)
	}
	// What is somebody else's in the same repository is out of reach.
	w.rem.set(func(f *fakeRemote) {
		f.snaps = append(f.snaps, snapshotInfo{ID: strings.Repeat("ab", 32), Tags: []string{"project=other", "target=" + w.id}})
	})
	for id, want := range map[string]error{"ffffffff": core.ErrNotFound, "abababab": core.ErrNotFound, "../../etc": core.ErrInvalid} {
		if err := w.svc.RestoreService(ctx, db.ID, id); !errors.Is(err, want) {
			t.Errorf("restoring %s: %v", id, err)
		}
	}
	if err := w.svc.RestoreService(ctx, web.ID, snap.ID); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("restoring what has no data: %v", err)
	}
	if len(w.rem.restored) != 0 {
		t.Fatal("something was restored by a refused request")
	}
	if err := w.svc.RestoreService(ctx, db.ID, snap.ID); err != nil {
		t.Fatal(err)
	}
	if r := w.restored("db"); r.Error != "" || r.Snapshot != snap.ID || r.Step != core.RestoreCheck || r.SavedAt.IsZero() {
		t.Errorf("%+v", r)
	}
	if len(w.rem.restored) != 1 || w.rem.restored[0] != "a/"+snap.ID || w.rem.backups[len(w.rem.backups)-1].Reason != "pre-restore" {
		t.Errorf("restored %v after %+v", w.rem.restored, w.rem.backups)
	}
	if st, err := w.svc.BackupStatus(ctx, "proj1", "main"); err != nil || !st.Configured || st.ClusterID != w.id || st.LastSuccess.IsZero() || st.LastError != "" {
		t.Errorf("status: %+v %v", st, err)
	}
	audit, _ := w.svc.Audit(ctx, w.id, 0)
	seen := map[string]string{}
	for _, e := range audit {
		seen[e.Action] = e.Result
		if strings.Contains(e.Detail+e.Result, "prod-password") {
			t.Errorf("repository password in the audit log: %+v", e)
		}
	}
	for _, a := range []string{"create cluster", "add machine", "deploy", "backup", "restore"} {
		if seen[a] == "" || seen[a] == "started" {
			t.Errorf("no completed audit entry for %s: %v", a, seen)
		}
	}
}

func TestPruning(t *testing.T) {
	w := newClusterWorld(t, 0, "a")
	w.create("other")
	w.join("other", "z")
	w.svc.keepDeployments, w.svc.keepAudit = 3, 4
	ctx := context.Background()
	req := core.DeployRequest{SkipBackup: true}
	first := w.deploy(req)
	w.commit(map[string]string{"x": "2"}, "second")
	second := w.deploy(req)
	keepOther := w.deploy(core.DeployRequest{Cluster: "other"})
	// Then a run of failures, more than the limit.
	commit := w.commit(map[string]string{"x": "bad"}, "bad")
	w.set(func(c *fakeCluster) { c.sick[fakePackage("web", commit)] = true })
	var failed []core.Deployment
	for range 5 {
		failed = append(failed, w.deploy(req))
	}
	list, _ := w.svc.List(ctx, "proj1", w.id, 0)
	ids := map[string]bool{}
	for _, d := range list {
		ids[d.ID] = true
	}
	// The newest three, and the two versions a rollback is about.
	if len(list) != 5 || !ids[second.ID] || !ids[first.ID] || ids[failed[0].ID] || ids[failed[1].ID] || !ids[failed[4].ID] {
		t.Errorf("kept %d records: %v", len(list), ids)
	}
	if _, err := os.Stat(w.svc.logPath(failed[0].ID)); err == nil {
		t.Error("log of a pruned deployment still exists")
	}
	if _, err := w.svc.Get(ctx, failed[1].ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("pruned record: %v", err)
	}
	if l, _ := w.svc.List(ctx, "proj1", keepOther.ClusterID, 0); len(l) != 1 || l[0].ID != keepOther.ID {
		t.Errorf("another cluster's records were pruned: %v", l)
	}
	r, err := w.svc.Rollback(ctx, "proj1", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if rb := w.wait(r.ID); rb.State != core.DeployRolledBack || rb.Commit != first.Commit {
		t.Errorf("rollback after pruning: %+v", rb)
	}
	w.svc.pruneAudit(ctx)
	if a, _ := w.svc.Audit(ctx, w.id, 0); len(a) != 4 || a[0].Action != "rollback" {
		t.Errorf("audit: %+v, want the newest 4", a)
	}
	if a, _ := w.svc.Audit(ctx, keepOther.ClusterID, 0); len(a) == 0 {
		t.Error("the audit log of the other cluster is gone")
	}
}
