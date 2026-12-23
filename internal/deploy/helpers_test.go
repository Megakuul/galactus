package deploy

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// The test binary is also the runner of installations (installrun.go).
func TestMain(m *testing.M) {
	MaybeRunInstall()
	os.Exit(m.Run())
}

// ------------------------------------------------------------ fake store

// kvStore implements the KV part of core.Store, which is all this package
// uses. Any other method panics through the nil embedded interface.
type kvStore struct {
	core.Store
	mu sync.Mutex
	m  map[string]map[string][]byte
	// sessions answers GetSession, the one other store method used.
	sessions map[string]core.Session
}

func newKV() *kvStore {
	return &kvStore{m: map[string]map[string][]byte{}, sessions: map[string]core.Session{}}
}

func (k *kvStore) KVGet(_ context.Context, ns, key string) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	v, ok := k.m[ns][key]
	if !ok {
		return nil, fmt.Errorf("kv %s/%s: %w", ns, key, core.ErrNotFound)
	}
	return append([]byte{}, v...), nil
}

func (k *kvStore) KVPut(_ context.Context, ns, key string, value []byte) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.m[ns] == nil {
		k.m[ns] = map[string][]byte{}
	}
	k.m[ns][key] = append([]byte{}, value...)
	return nil
}

func (k *kvStore) KVDelete(_ context.Context, ns, key string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.m[ns], key)
	return nil
}

func (k *kvStore) KVList(_ context.Context, ns string) (map[string][]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := map[string][]byte{}
	for key, v := range k.m[ns] {
		out[key] = append([]byte{}, v...)
	}
	return out, nil
}

func (k *kvStore) GetSession(_ context.Context, id string) (core.Session, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	s, ok := k.sessions[id]
	if !ok {
		return s, fmt.Errorf("session %s: %w", id, core.ErrNotFound)
	}
	return s, nil
}

// dump is every byte the store holds, for secrecy checks.
func (k *kvStore) dump() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	var b strings.Builder
	for ns, m := range k.m {
		for key, v := range m {
			b.WriteString(ns + "/" + key + "=" + string(v) + "\n")
		}
	}
	return b.String()
}

// ---------------------------------------------------------- fake projects

type fakeProjects struct {
	core.Projects
	projects map[string]core.Project
	sessions map[string][2]string // checkout ID -> dir, branch
	root     string               // projects directory
	resolved []string             // checkout IDs asked for
}

func (f *fakeProjects) Get(_ context.Context, id string) (core.Project, error) {
	p, ok := f.projects[id]
	if !ok {
		return p, core.ErrNotFound
	}
	return p, nil
}

// ResolveCommit is the optional method of the real projects service that
// internal/deploy relies on. sessionID is a checkout ID.
func (f *fakeProjects) ResolveCommit(ctx context.Context, projectID, sessionID, ref string) (string, string, error) {
	p, ok := f.projects[projectID]
	if !ok {
		return "", "", core.ErrNotFound
	}
	dir := filepath.Join(f.root, p.Slug, "repo.git")
	branch := p.DefaultBranch
	if sessionID != "" {
		s, ok := f.sessions[sessionID]
		if !ok {
			return "", "", fmt.Errorf("checkout %s: %w", sessionID, core.ErrNotFound)
		}
		dir, branch = filepath.Join(s[0], ".git"), s[1]
	}
	if ref == "" {
		ref = "refs/heads/" + branch
	}
	f.resolved = append(f.resolved, sessionID)
	out, err := runGit(ctx, gitEnv(), "--git-dir="+dir, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return "", "", fmt.Errorf("%w: ref %q does not name a commit", core.ErrInvalid, ref)
	}
	return dir, strings.TrimSpace(string(out)), nil
}

type fakeBus struct {
	mu   sync.Mutex
	msgs []core.Message
}

func (b *fakeBus) Publish(topic string, payload any) {
	b.mu.Lock()
	b.msgs = append(b.msgs, core.Message{Topic: topic, Payload: payload})
	b.mu.Unlock()
}

func (b *fakeBus) Subscribe(...string) (<-chan core.Message, func()) { return nil, func() {} }

func (b *fakeBus) states(id string) []core.DeploymentState {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []core.DeploymentState
	for _, m := range b.msgs {
		if d, ok := m.Payload.(core.Deployment); ok && m.Topic == core.TopicDeployment && d.ID == id {
			if len(out) == 0 || out[len(out)-1] != d.State {
				out = append(out, d.State)
			}
		}
	}
	return out
}

// ------------------------------------------------------------------- git

func git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = gitEnv("GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func needGit(t testing.TB) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
}

// commitFiles writes files into a work tree and commits them.
func commitFiles(t testing.TB, dir string, files map[string]string, msg string) string {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "--quiet", "--allow-empty", "-m", msg)
	return git(t, dir, "rev-parse", "HEAD")
}

// ----------------------------------------------------------------- world

const testDecl = `{
  "version": 1,
  "targets": {
    "staging": {"confirm_timeout_seconds": 40, "health_check": {"command": "health", "timeout_seconds": 1, "retries": 2, "interval_seconds": 1}},
    "prod": {
      "flake_attr": "prodbox",
      "state": {"directories": ["/var/lib/app"], "services": ["app"]},
      "confirm_timeout_seconds": 40,
      "health_check": {"command": "health", "timeout_seconds": 1, "retries": 2, "interval_seconds": 1}
    }
  }
}`

// world is a service wired to fakes, with one project in a real git
// repository.
type world struct {
	t        testing.TB
	cfg      config.Config
	kv       *kvStore
	bus      *fakeBus
	projects *fakeProjects
	rem      *fakeRemote
	svc      *Service
	work     string // work tree whose commits are pushed into repo.git
	tm       timings
}

func testTimings() timings {
	return timings{
		unit:         10 * time.Millisecond,
		poll:         10 * time.Millisecond,
		commitMargin: 50 * time.Millisecond,
		revertGrace:  time.Second,
		probe:        5 * time.Second,
		backup:       5 * time.Second,
		upload:       5 * time.Second,
		build:        5 * time.Second,
		hook:         5 * time.Second,
		installStart: 10 * time.Second,
		rejoin:       time.Second,
	}
}

func newWorld(t testing.TB) *world {
	t.Helper()
	return newWorldFormat(t, "sha1")
}

// newWorldFormat is newWorld with a project repository of the given git
// object format.
func newWorldFormat(t testing.TB, format string) *world {
	t.Helper()
	needGit(t)
	data := t.TempDir()
	w := &world{
		t:   t,
		cfg: config.Config{DataDir: data},
		kv:  newKV(),
		bus: &fakeBus{},
		projects: &fakeProjects{
			projects: map[string]core.Project{"proj1": {ID: "proj1", Slug: "demo", DefaultBranch: "main"}},
			sessions: map[string][2]string{},
			root:     filepath.Join(data, "projects"),
		},
		rem: newFakeRemote(),
		tm:  testTimings(),
	}
	w.work = filepath.Join(data, "work")
	if err := os.MkdirAll(w.work, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, w.work, "init", "--quiet", "--object-format="+format, "-b", "main")
	w.commit(map[string]string{"flake.nix": "{}", DeclarationFile: testDecl}, "initial")
	w.start()
	return w
}

// commit adds a commit to the default branch of the project's repository.
func (w *world) commit(files map[string]string, msg string) string {
	w.t.Helper()
	sha := commitFiles(w.t, w.work, files, msg)
	repo := filepath.Join(w.cfg.ProjectsDir(), "demo", "repo.git")
	if _, err := os.Stat(repo); err != nil {
		if err := os.MkdirAll(filepath.Dir(repo), 0o755); err != nil {
			w.t.Fatal(err)
		}
		git(w.t, w.work, "clone", "--quiet", "--bare", w.work, repo)
	} else {
		git(w.t, w.work, "push", "--quiet", "--force", repo, "main:main")
	}
	return sha
}

func (w *world) start() {
	w.t.Helper()
	svc, err := newService(w.cfg, w.kv, w.projects, nil, w.bus, w.rem, w.tm)
	if err != nil {
		w.t.Fatal(err)
	}
	w.svc = svc
	w.t.Cleanup(func() { svc.Close() })
}

// target registers a target whose host key is already pinned.
func (w *world) target(name string, kind core.TargetKind) core.DeployTarget {
	w.t.Helper()
	ctx := context.Background()
	keys, _ := w.svc.ListKeys(ctx)
	var key core.SSHKey
	if len(keys) > 0 {
		key = keys[0]
	} else {
		var err error
		if key, err = w.svc.GenerateKey(ctx, "deploy"); err != nil {
			w.t.Fatal(err)
		}
	}
	tg, err := w.svc.PutTarget(ctx, core.DeployTarget{Name: name, Kind: kind, Host: "192.0.2.1", User: "root", KeyID: key.ID, HostKey: testHostKey(w.t)})
	if err != nil {
		w.t.Fatal(err)
	}
	return tg
}

func testHostKey(t testing.TB) string {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pk, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pk)))
}

// wait blocks until the deployment reached a final state.
func (w *world) wait(id string) core.Deployment {
	w.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		d, err := w.svc.Get(context.Background(), id)
		if err != nil {
			w.t.Fatal(err)
		}
		w.svc.mu.Lock()
		_, running := w.svc.active[id]
		w.svc.mu.Unlock()
		if terminal(d.State) && !running {
			return d
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("deployment %s still %s after 20s\n%s", id, d.State, w.log(id))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (w *world) log(id string) string {
	var b bytes.Buffer
	_ = w.svc.Logs(context.Background(), id, &b, false)
	return b.String()
}

func (w *world) deploy(req core.DeployRequest) core.Deployment {
	w.t.Helper()
	if req.ProjectID == "" {
		req.ProjectID = "proj1"
	}
	d, err := w.svc.Deploy(context.Background(), req)
	if err != nil {
		w.t.Fatalf("Deploy: %v", err)
	}
	return w.wait(d.ID)
}

// ----------------------------------------------------------- fake remote

func fakeSystem(tag string) string {
	h := strings.Repeat("0", 32) + fmt.Sprintf("%x", []byte(tag))
	return "/nix/store/" + h[len(h)-32:] + "-nixos-system-" + tag
}

type fakeArm struct {
	prev      string
	timer     *time.Timer
	known     bool
	done      bool
	exit      int
	reverted  bool
	revDone   bool
	committed bool
}

// fakeRemote models a target: a running system, a boot default, and the
// revert timer with its markers. Failures are injected through its fields.
type fakeRemote struct {
	mu          sync.Mutex
	current     string
	profile     string
	nixos       bool
	canActivate bool
	calls       []string
	arms        map[string]*fakeArm
	uploads     map[string][]byte
	backups     []backupSpec
	installed   []backupSpec
	snaps       []snapshotInfo
	restored    []string
	removed     []string

	probeErr    error
	backupErr   error
	buildErr    error
	armErr      error
	activateErr error // returned instead of activating
	// activateExit is the exit status of switch-to-configuration.
	activateExit int
	// lockout: the activation works but the target becomes unreachable
	// until its timer reverts it (a deploy that breaks the network).
	lockout bool
	// unreachable makes every call fail with errConn.
	unreachable bool
	// staysDown keeps the target unreachable even after the revert.
	staysDown  bool
	hookErr    map[string]error
	commitErr  error
	revertFail bool // the revert does not restore the previous system
	// blockBuild, if set, makes build wait until it is closed or ctx ends.
	blockBuild chan struct{}
	// blockActivate makes activate wait for ctx to end, like an
	// activation that is still running when galactusd stops.
	blockActivate bool
	hookStarted   chan string
	// blockHook makes the hook with this command wait for ctx to end.
	blockHook string
	stopErr   error

	cluster fakeCluster // cluster_test.go
}

func newFakeRemote() *fakeRemote {
	base := fakeSystem("base")
	return &fakeRemote{
		current: base, profile: base, nixos: true, canActivate: true,
		cluster: fakeCluster{down: map[string]bool{}, specs: map[string]syncSpec{}, stopped: map[string]bool{}, data: map[string]string{}, sick: map[string]bool{}, memory: 4096},
		arms:    map[string]*fakeArm{}, uploads: map[string][]byte{}, hookErr: map[string]error{},
	}
}

func (f *fakeRemote) call(name string) error {
	f.calls = append(f.calls, name)
	if f.unreachable {
		return fmt.Errorf("%s: %w: connection refused", name, errConn)
	}
	return nil
}

func (f *fakeRemote) called(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == name {
			n++
		}
	}
	return n
}

func (f *fakeRemote) state() (current, profile string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.current, f.profile
}

func (f *fakeRemote) set(fn func(*fakeRemote)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeRemote) pin(_ context.Context, t core.DeployTarget) (string, error) {
	if f.cluster.hostKey != "" {
		return f.cluster.hostKey, f.cluster.reach(t)
	}
	return "", errors.New("not used")
}

func (f *fakeRemote) disconnect(core.DeployTarget) {}

func (f *fakeRemote) probe(context.Context, core.DeployTarget) (probeInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("probe"); err != nil {
		return probeInfo{}, err
	}
	if f.probeErr != nil {
		return probeInfo{}, f.probeErr
	}
	return probeInfo{User: "root", NixOS: f.nixos, Version: "26.11", System: "x86_64-linux", Current: f.current, Profile: f.profile, CanActivate: f.canActivate}, nil
}

func (f *fakeRemote) exec(_ context.Context, _ core.DeployTarget, argv []string, stdin io.Reader, stdout, _ io.Writer) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("exec"); err != nil {
		return -1, err
	}
	fmt.Fprintf(stdout, "SECRET-OUTPUT of %s", argv[0])
	if argv[0] == "false" {
		return 1, nil
	}
	return 0, nil
}

func (f *fakeRemote) upload(_ context.Context, _ core.DeployTarget, projectID, commit string, tar io.Reader, _ io.Writer) (string, error) {
	data, _ := io.ReadAll(tar)
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("upload"); err != nil {
		return "", err
	}
	f.uploads[commit] = data
	return remoteBase + "/projects/" + projectID + "/src/" + commit, nil
}

func (f *fakeRemote) build(ctx context.Context, _ core.DeployTarget, _, srcDir, attr string, log io.Writer) (string, error) {
	f.mu.Lock()
	block := f.blockBuild
	f.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("build"); err != nil {
		return "", err
	}
	fmt.Fprintf(log, "building %s\n", attr)
	if f.buildErr != nil {
		return "", f.buildErr
	}
	return fakeSystem(attr + "-" + filepath.Base(srcDir)[:8]), nil
}

func (f *fakeRemote) stop(_ context.Context, _ core.DeployTarget, _ string, _ io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("stop"); err != nil {
		return err
	}
	return f.stopErr
}

func (f *fakeRemote) hook(ctx context.Context, _ core.DeployTarget, command string, _ time.Duration, _ bool, _ io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("hook:" + command); err != nil {
		return err
	}
	if f.hookStarted != nil {
		select {
		case f.hookStarted <- command:
		default:
		}
	}
	if command == f.blockHook {
		f.mu.Unlock()
		<-ctx.Done()
		f.mu.Lock()
		return ctx.Err()
	}
	return f.hookErr[command]
}

// fire is the revert timer going off on the target.
func (f *fakeRemote) fire(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revertLocked(id)
}

func (f *fakeRemote) revertLocked(id string) {
	a := f.arms[id]
	if a == nil || a.committed || a.reverted {
		return
	}
	a.reverted, a.revDone = true, true
	if !f.revertFail {
		f.current = a.prev
	}
	if !f.staysDown {
		f.unreachable = false
	}
}

func (f *fakeRemote) arm(_ context.Context, _ core.DeployTarget, id, prev string, after time.Duration, _ io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("arm"); err != nil {
		return err
	}
	if f.armErr != nil {
		return f.armErr
	}
	a := &fakeArm{prev: prev, known: true}
	a.timer = time.AfterFunc(after, func() { f.fire(id) })
	f.arms[id] = a
	return nil
}

func (f *fakeRemote) activate(ctx context.Context, _ core.DeployTarget, id, system string, _ io.Writer) error {
	f.mu.Lock()
	if err := f.call("activate"); err != nil {
		f.mu.Unlock()
		return err
	}
	if f.blockActivate {
		f.mu.Unlock()
		<-ctx.Done()
		return ctx.Err()
	}
	defer f.mu.Unlock()
	if f.activateErr != nil {
		return f.activateErr
	}
	a := f.arms[id]
	if a == nil {
		return &exitError{what: "activate", code: 1}
	}
	a.done, a.exit = true, f.activateExit
	f.current = system
	if f.lockout {
		f.unreachable = true
		return fmt.Errorf("%w: connection reset", errConn)
	}
	if f.activateExit != 0 {
		return &exitError{what: "switch-to-configuration test", code: f.activateExit}
	}
	return nil
}

func (f *fakeRemote) activation(_ context.Context, _ core.DeployTarget, id string) (activationState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("activation"); err != nil {
		return activationState{}, err
	}
	st := activationState{Current: f.current, Profile: f.profile}
	if a := f.arms[id]; a != nil && a.known {
		st.Known, st.ActivateDone, st.ActivateExit = true, a.done, a.exit
		st.Reverted, st.RevertDone, st.Committed = a.reverted, a.revDone, a.committed
		st.TimerActive = !a.reverted && !a.committed
	}
	return st, nil
}

func (f *fakeRemote) commit(_ context.Context, _ core.DeployTarget, id, system string, _ io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("commit"); err != nil {
		return err
	}
	a := f.arms[id]
	if a == nil || a.reverted {
		return &exitError{what: "commit", code: commitAlreadyReverted}
	}
	if f.commitErr != nil {
		return f.commitErr
	}
	if f.current != system {
		return &exitError{what: "commit", code: commitNotRunning}
	}
	a.committed = true
	a.timer.Stop()
	f.profile = system
	return nil
}

func (f *fakeRemote) revert(_ context.Context, _ core.DeployTarget, id string, _ io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("revert"); err != nil {
		return err
	}
	a := f.arms[id]
	if a == nil || !a.known {
		return &exitError{what: "revert", code: 6}
	}
	a.timer.Stop()
	f.revertLocked(id)
	if f.revertFail {
		return &exitError{what: "revert", code: 1}
	}
	return nil
}

func (f *fakeRemote) cleanup(context.Context, core.DeployTarget, string, string) {}

func (f *fakeRemote) backup(_ context.Context, t core.DeployTarget, spec backupSpec, log io.Writer) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("backup"); err != nil {
		return "", err
	}
	// A real backup tool might echo what it was given.
	fmt.Fprintf(log, "repository %s opened with %s\n", spec.Creds.Repository, spec.Creds.Password)
	if f.backupErr != nil {
		return "", f.backupErr
	}
	f.backups = append(f.backups, spec)
	id := fmt.Sprintf("%064x", len(f.snaps)+1)
	f.snaps = append(f.snaps, snapshotInfo{
		ID: id, Time: time.Now().UTC(), Size: 1234, Paths: append([]string{}, spec.State.Directories...),
		Tags: []string{"galactus", "project=" + spec.ProjectID, "target=" + spec.TargetID, "commit=" + tagValue(spec.Commit), "reason=" + spec.Reason},
	})
	return id, nil
}

func (f *fakeRemote) installBackup(_ context.Context, _ core.DeployTarget, spec backupSpec, _ string, _ io.Writer) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("installBackup"); err != nil {
		return false, err
	}
	f.installed = append(f.installed, spec)
	return true, nil
}

func (f *fakeRemote) snapshots(_ context.Context, t core.DeployTarget, _ backupCreds, projectID, targetID string) ([]snapshotInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("snapshots"); err != nil {
		return nil, err
	}
	var out []snapshotInfo
	for _, s := range f.snaps {
		if s.tag("project") == projectID && s.tag("target") == targetID {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeRemote) restore(_ context.Context, _ core.DeployTarget, _ backupSpec, snapshotID string, _ io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("restore"); err != nil {
		return err
	}
	f.restored = append(f.restored, snapshotID)
	return nil
}

func (f *fakeRemote) backupState(context.Context, core.DeployTarget, string) (remoteBackupState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("backupState"); err != nil {
		return remoteBackupState{}, err
	}
	return remoteBackupState{Timer: true}, nil
}

// ------------------------------------------------------------ ssh server

// sshServer is an SSH server in this process. It authenticates one public
// key and runs every exec request with the local shell, as sshd would.
type sshServer struct {
	t    testing.TB
	ln   net.Listener
	mu   sync.Mutex
	host ssh.Signer
	auth ssh.PublicKey
	// execs counts exec requests; conns counts TCP connections.
	execs, conns int
	wg           sync.WaitGroup
}

func newSigner(t testing.TB) ssh.Signer {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func startSSHServer(t testing.TB, authorized string) *sshServer {
	t.Helper()
	pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(authorized))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot listen on loopback: %v", err)
	}
	s := &sshServer{t: t, ln: ln, host: newSigner(t), auth: pk}
	go s.serve()
	t.Cleanup(func() { ln.Close() })
	return s
}

func (s *sshServer) port() int { return s.ln.Addr().(*net.TCPAddr).Port }

func (s *sshServer) rotateHostKey() {
	s.mu.Lock()
	s.host = newSigner(s.t)
	s.mu.Unlock()
}

func (s *sshServer) counts() (execs, conns int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.execs, s.conns
}

func (s *sshServer) serve() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handle(c)
	}
}

func (s *sshServer) handle(c net.Conn) {
	defer c.Close()
	s.mu.Lock()
	s.conns++
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if bytes.Equal(key.Marshal(), s.auth.Marshal()) {
				return nil, nil
			}
			return nil, errors.New("unknown key")
		},
	}
	cfg.AddHostKey(s.host)
	s.mu.Unlock()
	conn, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	defer conn.Close()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.UnknownChannelType, "sessions only")
			continue
		}
		ch, creqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go s.session(ch, creqs)
	}
}

func (s *sshServer) session(ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer ch.Close()
	for req := range reqs {
		if req.Type != "exec" {
			// env, agent forwarding, pty: nothing a session here may have.
			req.Reply(false, nil)
			continue
		}
		var payload struct{ Command string }
		if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
			req.Reply(false, nil)
			return
		}
		req.Reply(true, nil)
		s.mu.Lock()
		s.execs++
		s.mu.Unlock()
		// sshd hands the command line to the user's shell.
		cmd := exec.Command("sh", "-c", payload.Command)
		cmd.Stdout, cmd.Stderr = ch, ch.Stderr()
		in, err := cmd.StdinPipe()
		if err != nil {
			return
		}
		go func() {
			io.Copy(in, ch)
			in.Close()
		}()
		code := 0
		if err := cmd.Run(); err != nil {
			code = 127
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				code = ee.ExitCode()
			}
		}
		ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(code)}))
		return
	}
}

// sshWorld is a real sshExec/sshRemote talking to the in-process server.
type sshWorld struct {
	srv    *sshServer
	x      *sshExec
	rem    *sshRemote
	svc    *Service
	kv     *kvStore
	target core.DeployTarget
}

func needSSH(t testing.TB) {
	for _, bin := range []string{"ssh", "bash"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s is not installed", bin)
		}
	}
}

// newSSHWorld builds a service on the real ssh client with a registered,
// not yet pinned target that points at the in-process server.
func newSSHWorld(t testing.TB) *sshWorld {
	t.Helper()
	needSSH(t)
	data := t.TempDir()
	cfg := config.Config{DataDir: data}
	dir := filepath.Join(data, "deploy")
	if err := mkPrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	x, err := newSSHExec(dir)
	if err != nil {
		t.Fatal(err)
	}
	rem := newSSHRemote(x)
	rem.base = filepath.Join(data, "remote-base")
	rem.run = filepath.Join(data, "remote-run")
	kv := newKV()
	svc, err := newService(cfg, kv, &fakeProjects{}, nil, &fakeBus{}, rem, testTimings())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	ctx := context.Background()
	key, err := svc.GenerateKey(ctx, "k")
	if err != nil {
		t.Fatal(err)
	}
	srv := startSSHServer(t, key.PublicKey)
	// User root: scripts that want root then run directly instead of
	// through sudo. The server runs them as the user running the tests.
	tg, err := svc.PutTarget(ctx, core.DeployTarget{Name: "local", Kind: core.TargetTest, Host: "127.0.0.1", Port: srv.port(), User: "root", KeyID: key.ID})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { x.closeMaster(tg) })
	return &sshWorld{srv: srv, x: x, rem: rem, svc: svc, kv: kv, target: tg}
}

// pinned checks the target once, which pins the server's host key.
func (w *sshWorld) pinned(t testing.TB) core.DeployTarget {
	t.Helper()
	info, err := w.svc.CheckTarget(context.Background(), w.target.ID)
	if err != nil || !info.Reachable {
		t.Fatalf("CheckTarget: %v %+v", err, info)
	}
	tg, err := w.svc.GetTarget(context.Background(), w.target.ID)
	if err != nil {
		t.Fatal(err)
	}
	w.target = tg
	return tg
}

func (f *fakeRemote) removeBackup(_ context.Context, _ core.DeployTarget, projectID string, _ io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("removeBackup"); err != nil {
		return err
	}
	f.removed = append(f.removed, projectID)
	return nil
}
