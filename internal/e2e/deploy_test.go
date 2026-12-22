package e2e

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/megakuul/galactus/internal/core"
)

// sshServer is a deployment target as far as SSH goes: it accepts one public
// key, runs exec requests with /bin/sh on this machine, and records them.
type sshServer struct {
	t  testing.TB
	ln net.Listener

	mu       sync.Mutex
	allowed  ssh.PublicKey
	hostKey  ssh.Signer
	commands []string
	logins   int
	conns    map[net.Conn]struct{}
}

func newSSHServer(t testing.TB, addr string) *sshServer {
	t.Helper()
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	s := &sshServer{t: t, ln: ln, conns: map[net.Conn]struct{}{}}
	s.newHostKey()
	go s.accept()
	t.Cleanup(s.close)
	return s
}

func (s *sshServer) close() {
	s.ln.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		c.Close()
	}
}

func (s *sshServer) port() int { return s.ln.Addr().(*net.TCPAddr).Port }

// newHostKey replaces the host key, as a reinstalled or impersonated server
// would present another one.
func (s *sshServer) newHostKey() {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		s.t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		s.t.Fatal(err)
	}
	s.mu.Lock()
	s.hostKey = signer
	// Another machine answers now: connections to the old one are gone.
	for c := range s.conns {
		c.Close()
	}
	s.mu.Unlock()
}

// hostKeyLine is the host key the way a pinned key is stored.
func (s *sshServer) hostKeyLine() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.hostKey.PublicKey())))
}

func (s *sshServer) allow(authorizedKey string) {
	s.t.Helper()
	pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(authorizedKey))
	if err != nil {
		s.t.Fatalf("public key %q: %v", authorizedKey, err)
	}
	s.mu.Lock()
	s.allowed = pk
	s.mu.Unlock()
}

func (s *sshServer) ran() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.commands...)
}

func (s *sshServer) accept() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns[c] = struct{}{}
		host := s.hostKey
		s.mu.Unlock()
		go s.serve(c, host)
	}
}

func (s *sshServer) serve(c net.Conn, host ssh.Signer) {
	defer func() {
		c.Close()
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
	}()
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.allowed != nil && bytes.Equal(key.Marshal(), s.allowed.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, fmt.Errorf("unknown key")
		},
	}
	cfg.AddHostKey(host)
	conn, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	defer conn.Close()
	s.mu.Lock()
	s.logins++
	s.mu.Unlock()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.UnknownChannelType, "only sessions")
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
		switch req.Type {
		case "env":
			req.Reply(true, nil)
		case "exec":
			var payload struct{ Command string }
			if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
				req.Reply(false, nil)
				return
			}
			req.Reply(true, nil)
			s.mu.Lock()
			s.commands = append(s.commands, payload.Command)
			s.mu.Unlock()
			cmd := exec.Command("/bin/sh", "-c", payload.Command)
			cmd.Stdout, cmd.Stderr = ch, ch.Stderr()
			stdin, _ := cmd.StdinPipe()
			go func() { io.Copy(stdin, ch); stdin.Close() }()
			code := 0
			if err := cmd.Run(); err != nil {
				code = 1
				if ee, ok := err.(*exec.ExitError); ok {
					code = ee.ExitCode()
				}
			}
			status := make([]byte, 4)
			binary.BigEndian.PutUint32(status, uint32(code))
			ch.SendRequest("exit-status", false, status)
			return
		default:
			req.Reply(false, nil)
		}
	}
}

// Scenario 16: deployment targets, as far as they go without a NixOS VM.
func TestDeployTargets(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh client on PATH")
	}
	s := newStack(t, Opts{Sandbox: haveBwrap})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "Deploy"})
	server := newSSHServer(t, "")

	// The user has the control plane generate a key and puts its public
	// half on the server.
	var key core.SSHKey
	c.call("POST", "/deploy/keys", map[string]string{"name": "deploy"}, &key)
	if key.ID == "" || !strings.HasPrefix(key.PublicKey, "ssh-") {
		t.Fatalf("generated key: %s", mustJSON(key))
	}
	if strings.Contains(mustJSON(key), "PRIVATE") {
		t.Fatalf("the API returned private key material: %s", mustJSON(key))
	}
	server.allow(key.PublicKey)

	mk := func(name string, kind core.TargetKind) core.DeployTarget {
		t.Helper()
		var tg core.DeployTarget
		c.call("POST", "/deploy/targets", core.DeployTarget{Name: name, Kind: kind, Host: "127.0.0.1", Port: server.port(), User: "root", KeyID: key.ID}, &tg)
		return tg
	}
	stage := mk("stage", core.TargetTest)
	prod := mk("prod", core.TargetProduction)
	if !stage.AllowExec || prod.AllowExec {
		t.Errorf("allow_exec defaults: stage %v (want true), prod %v (want false)", stage.AllowExec, prod.AllowExec)
	}
	if stage.HostKey != "" {
		t.Errorf("a new target already has a host key: %q", stage.HostKey)
	}

	// First check: connects and pins the host key.
	var info core.TargetInfo
	c.call("POST", "/deploy/targets/"+stage.ID+"/check", nil, &info)
	if !info.Reachable {
		t.Fatalf("check of a reachable target: %s", mustJSON(info))
	}
	pinned := server.hostKeyLine()
	if info.HostKey != pinned {
		t.Errorf("check reports host key %q, the server's is %q", info.HostKey, pinned)
	}
	var targets []core.DeployTarget
	c.call("GET", "/deploy/targets", nil, &targets)
	for _, tg := range targets {
		if tg.ID == stage.ID && tg.HostKey != pinned {
			t.Errorf("the target's pinned host key after the first check: %q, want %q", tg.HostKey, pinned)
		}
	}
	if len(server.ran()) == 0 {
		t.Errorf("the check ran no command on the target")
	}
	t.Logf("check: %s", mustJSON(info))

	// A key the server does not know is told apart from an unreachable one.
	var other core.SSHKey
	c.call("POST", "/deploy/keys", map[string]string{"name": "other"}, &other)
	var bad core.DeployTarget
	c.call("POST", "/deploy/targets", core.DeployTarget{Name: "wrongkey", Kind: core.TargetTest, Host: "127.0.0.1", Port: server.port(), User: "root", KeyID: other.ID}, &bad)
	if code, body := c.try("POST", "/deploy/targets/"+bad.ID+"/check", nil, &info); code == 200 && info.Reachable {
		t.Errorf("check with a key the server does not accept reports reachable: %s", body)
	} else if !strings.Contains(strings.ToLower(body), "permission denied") && !strings.Contains(strings.ToLower(body), "publickey") && !strings.Contains(strings.ToLower(body), "key") {
		t.Errorf("check with a refused key does not say so: status %d: %s", code, body)
	}
	// A key in use cannot be deleted.
	c.want(409, "DELETE", "/deploy/keys/"+key.ID, nil)

	// From a session: the agent sees the targets and may run commands on
	// the test target, not on production.
	se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
	c.waitSettled(se.ID, 0, turnTimeout)
	out := c.agentSh(se.ID, `
galactus targets > t.out 2> t.err; echo targets_rc=$?
grep -c stage t.out | sed 's/^/lists_stage=/'
grep -c prod t.out | sed 's/^/lists_prod=/'
galactus targets --json | grep -c '"host_key"\|PRIVATE' | sed 's/^/json_lines=/'
galactus exec stage -- sh -c 'echo on-target-$((6*7)); exit 5' > e.out 2> e.err; echo exec_rc=$?
echo "exec_out=$(cat e.out)"
galactus exec prod -- echo should-not-run > p.out 2> p.err; echo prod_rc=$?
echo "prod_out=$(cat p.out)"
echo "prod_err=$(cat p.err | tr '\n' ' ')"
rm -f t.out t.err e.out e.err p.out p.err
`)
	if field(out, "targets_rc") != "0" || field(out, "lists_stage") == "0" || field(out, "lists_prod") == "0" {
		t.Errorf("`galactus targets` in the session: %s", out)
	}
	if field(out, "exec_rc") != "5" || field(out, "exec_out") != "on-target-42" {
		t.Errorf("`galactus exec` on the test target: %s", out)
	}
	if field(out, "prod_rc") != "126" || field(out, "prod_out") != "" {
		t.Errorf("`galactus exec` on the production target: exit %q output %q, want 126 and nothing\n%s", field(out, "prod_rc"), field(out, "prod_out"), out)
	}
	for _, cmd := range server.ran() {
		if strings.Contains(cmd, "should-not-run") {
			t.Errorf("the refused command reached the production target: %q", cmd)
		}
	}
	// Private keys are nowhere the session can read.
	out = c.agentSh(se.ID, fmt.Sprintf(`ls %[1]s/deploy 2>&1 | head -3; grep -rl "PRIVATE KEY" %[1]s 2>/dev/null | head -3 | sed 's/^/found=/'; echo done=1`, s.cfg.DataDir))
	if haveBwrap && (strings.Contains(out, "found=") || field(out, "done") != "1") {
		t.Errorf("the session can read SSH private keys under the data directory: %s", out)
	}

	// Everything the agent did on a target is in the audit log.
	var audit []core.AuditEntry
	c.call("GET", "/deploy/targets/"+stage.ID+"/audit", nil, &audit)
	found := false
	for _, a := range audit {
		if a.Action == "exec" && a.SessionID == se.ID && strings.Contains(a.Detail, "on-target") {
			found = true
		}
	}
	if !found {
		t.Errorf("the audit log of the test target lacks the agent's command: %s", mustJSON(audit))
	}
	c.call("GET", "/deploy/targets/"+prod.ID+"/audit", nil, &audit)
	refused := false
	for _, a := range audit {
		if a.Action == "exec" && a.SessionID == se.ID {
			refused = true
		}
	}
	if !refused {
		t.Errorf("the refused command on production is not in its audit log: %s", mustJSON(audit))
	}

	// The server's host key changes: every later connection is refused and
	// the pin stays.
	server.newHostKey()
	code, body := c.try("POST", "/deploy/targets/"+stage.ID+"/check", nil, &info)
	if code == 200 && info.Reachable && info.Error == "" {
		t.Errorf("check after the host key changed still succeeds: %s", body)
	}
	if !strings.Contains(strings.ToLower(body), "host key") {
		t.Errorf("check after the host key changed does not say so: status %d: %s", code, body)
	}
	c.call("GET", "/deploy/targets", nil, &targets)
	for _, tg := range targets {
		if tg.ID == stage.ID && tg.HostKey != pinned {
			t.Errorf("the pinned host key changed by itself: %q -> %q", pinned, tg.HostKey)
		}
	}
	out = c.agentSh(se.ID, `galactus exec stage -- echo after-key-change > e.out 2> e.err; echo exec_rc=$?; echo "exec_out=$(cat e.out)"; echo "exec_err=$(cat e.err | tr '\n' ' ')"; rm -f e.out e.err`)
	if field(out, "exec_rc") == "0" || field(out, "exec_out") != "" {
		t.Errorf("`galactus exec` after the target's host key changed: %s", out)
	}
	// Only the user re-pins: clearing host_key and checking again.
	stage.HostKey = ""
	c.call("PUT", "/deploy/targets/"+stage.ID, stage, &stage)
	c.call("POST", "/deploy/targets/"+stage.ID+"/check", nil, &info)
	if !info.Reachable || info.HostKey != server.hostKeyLine() {
		t.Errorf("check after the user cleared the pin: %s; want the new key %s", mustJSON(info), server.hostKeyLine())
	}
}
