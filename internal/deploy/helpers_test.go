package deploy

import (
	"bytes"
	"cmp"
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
	"slices"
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

func (b *fakeBus) all() []core.Message {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.msgs)
}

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

const testDecl = `{"version": 1, "cluster": {"services": {
  "web": {"memory_mb": 300, "domains": ["app.example.org"], "health_path": "/healthz", "env": {"GREETING": "50% \"off\""}},
  "db": {"memory_mb": 500, "persistent": true, "command": ["bin/dbd", "--cost", "$5"]}
}}}`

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
	nodes    core.Nodes
}

func testTimings() timings {
	return timings{
		poll:         10 * time.Millisecond,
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
	svc, err := newService(w.cfg, w.kv, w.projects, w.nodes, w.bus, w.rem, w.tm)
	if err != nil {
		w.t.Fatal(err)
	}
	w.svc = svc
	svc.Begin()
	w.t.Cleanup(func() { svc.Close() })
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

// ----------------------------------------------------------- fake remote

func fakeSystem(tag string) string {
	h := strings.Repeat("0", 32) + fmt.Sprintf("%x", []byte(tag))
	return "/nix/store/" + h[len(h)-32:] + "-nixos-system-" + tag
}

// fakeRemote stands in for the machines. What they run is in cluster
// (cluster_test.go); failures are injected through its fields.
type fakeRemote struct {
	mu        sync.Mutex
	calls     []string
	uploads   map[string][]byte
	backups   []backupSpec
	installed []backupSpec
	opened    []string
	snaps     []snapshotInfo
	restored  []string // host/snapshot
	// restoreHold keeps a restore copying until it is closed.
	restoreHold chan struct{}
	restoreErr  error
	restoreSaid string
	removed     []string // service IDs
	// scheduled has host/service of those with a scheduled backup.
	scheduled map[string]bool

	backupErr error
	stopErr   error

	// hang is the step that lasts until its connection ends, hangs counts how
	// often one did.
	hang  string
	hangs int

	cluster fakeCluster
	// agents, if set, has the failover agent of each host (guard_test.go).
	agents map[string]*fakeAgent
}

// pause is where a step hangs. what it was at may be done by then or not.
func (f *fakeRemote) pause(ctx context.Context, step string) error {
	f.mu.Lock()
	hang := f.hang == step
	if hang {
		f.hangs++
	}
	f.mu.Unlock()
	if !hang {
		return nil
	}
	<-ctx.Done()
	return ctx.Err()
}

func newFakeRemote() *fakeRemote {
	return &fakeRemote{
		cluster: fakeCluster{down: map[string]bool{}, specs: map[string]syncSpec{}, stopped: map[string]bool{}, data: map[string]string{}, sick: map[string]bool{}, memory: 4096, updates: map[string]machineReport{}},
		uploads: map[string][]byte{},
	}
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

func (f *fakeRemote) set(fn func(*fakeRemote)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeRemote) pin(_ context.Context, t clusterMachine) (string, error) {
	f.cluster.mu.Lock()
	defer f.cluster.mu.Unlock()
	return f.cluster.hostKey, f.cluster.reach(t)
}

func (f *fakeRemote) disconnect(clusterMachine) {}

func (f *fakeRemote) close() {
	f.cluster.mu.Lock()
	defer f.cluster.mu.Unlock()
	if f.cluster.cut != nil {
		close(f.cluster.cut)
		f.cluster.cut = nil
	}
}

// dial answers with where it was asked to connect to.
func (f *fakeRemote) dial(_ context.Context, t clusterMachine, addr string) (net.Conn, error) {
	here, there := net.Pipe()
	go func() {
		fmt.Fprintf(there, "%s %s", t.Host, addr)
		there.Close()
	}()
	return here, nil
}

func (f *fakeRemote) upload(_ context.Context, _ clusterMachine, projectID, commit string, tar io.Reader, _ io.Writer) (string, error) {
	data, _ := io.ReadAll(tar)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "upload")
	f.uploads[commit] = data
	return remoteBase + "/projects/" + projectID + "/src/" + commit, nil
}

func (f *fakeRemote) stop(context.Context, clusterMachine, string, io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "stop")
	return f.stopErr
}

func (f *fakeRemote) cleanup(context.Context, clusterMachine, string, string) {}

func (f *fakeRemote) backup(ctx context.Context, _ clusterMachine, spec backupSpec, log io.Writer) (string, uint64, error) {
	if err := f.pause(ctx, "backup"); err != nil {
		return "", 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	// A real backup tool might echo what it was given.
	fmt.Fprintf(log, "repository %s opened with %s\n", spec.Creds.Repository, spec.Creds.Password)
	if f.backupErr != nil {
		return "", 0, f.backupErr
	}
	f.backups = append(f.backups, spec)
	id := fmt.Sprintf("%064x", len(f.snaps)+1)
	f.snaps = append(f.snaps, snapshotInfo{
		ID: id, Time: time.Now().UTC(), Size: 1234, Paths: []string{spec.Dir},
		Tags: []string{"galactus", "project=" + spec.ServiceID, "target=" + spec.ClusterID, "commit=" + tagValue(spec.Commit), "reason=" + spec.Reason, "machine=" + spec.MachineID},
	})
	return id, 1234, nil
}

func (f *fakeRemote) installBackup(_ context.Context, m clusterMachine, spec backupSpec, _ string, _ io.Writer) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.installed = append(f.installed, spec)
	if f.scheduled == nil {
		f.scheduled = map[string]bool{}
	}
	f.scheduled[m.Host+"/"+spec.ServiceID] = true
	return true, nil
}

func (f *fakeRemote) removeBackup(_ context.Context, m clusterMachine, serviceID string, _ io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, serviceID)
	delete(f.scheduled, m.Host+"/"+serviceID)
	return nil
}

func (f *fakeRemote) snapshots(_ context.Context, _ clusterMachine, _ backupCreds, serviceID, clusterID string) ([]snapshotInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []snapshotInfo
	for _, s := range f.snaps {
		if s.tag("project") == serviceID && s.tag("target") == clusterID {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeRemote) restore(ctx context.Context, t clusterMachine, _ backupSpec, snapshotID, _ string, step func(string), log io.Writer) error {
	if step != nil {
		step(core.RestoreCopy)
	}
	f.mu.Lock()
	f.restored = append(f.restored, t.Host+"/"+snapshotID)
	hold, err := f.restoreHold, f.restoreErr
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err != nil {
		fmt.Fprintln(log, cmp.Or(f.restoreSaid, "the restore stopped halfway, prod-password"))
	}
	return err
}

func (f *fakeRemote) openRepository(_ context.Context, _ clusterMachine, creds backupCreds) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened = append(f.opened, creds.Repository)
	return true, f.backupErr
}

func (f *fakeRemote) backupState(_ context.Context, m clusterMachine, _ string) (remoteBackupState, error) {
	f.cluster.mu.Lock()
	defer f.cluster.mu.Unlock()
	if err := f.cluster.reach(m); err != nil {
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
		if nc.ChannelType() == "direct-tcpip" {
			go forward(nc)
			continue
		}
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

// forward connects a channel to the address it asks for, as sshd does.
func forward(nc ssh.NewChannel) {
	var to struct {
		Host     string
		Port     uint32
		From     string
		FromPort uint32
	}
	if err := ssh.Unmarshal(nc.ExtraData(), &to); err != nil {
		nc.Reject(ssh.ConnectionFailed, "bad request")
		return
	}
	c, err := net.Dial("tcp", net.JoinHostPort(to.Host, fmt.Sprint(to.Port)))
	if err != nil {
		nc.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	defer c.Close()
	ch, reqs, err := nc.Accept()
	if err != nil {
		return
	}
	defer ch.Close()
	go ssh.DiscardRequests(reqs)
	go io.Copy(c, ch)
	io.Copy(ch, c)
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
	target clusterMachine
}

func needSSH(t testing.TB) {
	for _, bin := range []string{"ssh", "bash"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s is not installed", bin)
		}
	}
}

// newSSHWorld builds a service on the real ssh client and a machine, whose
// host key is not pinned yet, that is the in-process server.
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
	// It runs the scripts as the user running the tests.
	tg := clusterMachine{ID: core.NewID(), Name: "local", Host: "127.0.0.1", Port: srv.port(), KeyID: key.ID}
	t.Cleanup(func() { x.closeMaster(tg) })
	return &sshWorld{srv: srv, x: x, rem: rem, svc: svc, kv: kv, target: tg}
}

// pinned makes the first contact, which pins the server's host key.
func (w *sshWorld) pinned(t testing.TB) clusterMachine {
	t.Helper()
	hk, err := w.rem.pin(context.Background(), w.target)
	if err != nil {
		t.Fatal(err)
	}
	w.target.HostKey = hk
	t.Cleanup(func() { w.x.closeMaster(w.target) })
	return w.target
}
