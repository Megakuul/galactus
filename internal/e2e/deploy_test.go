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

// sshServer is a server of the user as far as SSH goes: it accepts one public
// key, runs exec requests with /bin/sh on this machine, and records them.
type sshServer struct {
	t       testing.TB
	ln      net.Listener
	hostKey ssh.Signer

	mu       sync.Mutex
	allowed  ssh.PublicKey
	commands []string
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
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	host, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	s := &sshServer{t: t, ln: ln, hostKey: host, conns: map[net.Conn]struct{}{}}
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
		s.mu.Unlock()
		go s.serve(c, s.hostKey)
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

// Scenario 16: clusters, as far as they go without a NixOS VM (the rest is
// nix/tests/cluster.nix).
func TestClusters(t *testing.T) {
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

	// Several clusters, each with a name of its own.
	var stage, prod core.Cluster
	c.call("POST", "/clusters", map[string]string{"name": "stage"}, &stage)
	c.call("POST", "/clusters", map[string]string{"name": "production"}, &prod)
	c.want(409, "POST", "/clusters", map[string]string{"name": "stage"})
	c.want(409, "PUT", "/clusters/"+prod.ID, map[string]string{"name": "stage"})
	c.call("PUT", "/clusters/"+prod.ID, map[string]string{"name": "prod"}, &prod)
	views := func() []core.ClusterView {
		t.Helper()
		var vs []core.ClusterView
		c.call("GET", "/clusters", nil, &vs)
		return vs
	}
	if vs := views(); len(vs) != 2 || vs[0].Name != "prod" || vs[0].ID != prod.ID || vs[1].Name != "stage" {
		t.Fatalf("clusters: %s", mustJSON(vs))
	}

	// A server that is not installed as a cluster machine is looked at and
	// refused, and one that does not take the key is told apart from it.
	join := func(keyID string) string {
		t.Helper()
		code, body := c.try("POST", "/clusters/"+stage.ID+"/machines", core.ClusterJoin{
			MachineLogin: core.MachineLogin{Host: "127.0.0.1", Port: server.port(), KeyID: keyID}, Name: "alpha",
		}, nil)
		if code != 400 {
			t.Errorf("adding this server: status %d: %s", code, body)
		}
		return strings.ToLower(body)
	}
	if body := join(key.ID); !strings.Contains(body, "not a cluster machine") {
		t.Errorf("adding a server without the module does not say so: %s", body)
	}
	if len(server.ran()) == 0 {
		t.Error("the server was not looked at")
	}
	var other core.SSHKey
	c.call("POST", "/deploy/keys", map[string]string{"name": "other"}, &other)
	if body := join(other.ID); !strings.Contains(body, "permission denied") && !strings.Contains(body, "key") {
		t.Errorf("a refused key is not named: %s", body)
	}
	if vs := views(); len(vs[1].Machines) != 0 {
		t.Errorf("a refused server is in the cluster: %s", mustJSON(vs))
	}
	var audit []core.AuditEntry
	c.call("GET", "/clusters/"+stage.ID+"/audit", nil, &audit)
	if len(audit) == 0 || !strings.Contains(mustJSON(audit), "add machine") {
		t.Errorf("the attempts are not in the audit log: %s", mustJSON(audit))
	}

	// From a session: the agent sees the clusters, cannot change them, and
	// is told why it cannot deploy there yet.
	se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
	c.waitSettled(se.ID, 0, turnTimeout)
	out := c.agentSh(se.ID, `
galactus clusters > t.out 2> t.err; echo clusters_rc=$?
grep -c '^stage ' t.out | sed 's/^/lists_stage=/'
grep -c '^prod ' t.out | sed 's/^/lists_prod=/'
rm -f t.out t.err
galactus deploy stage > d.out 2> d.err; echo deploy_rc=$?
echo "deploy_err=$(cat d.err | tr '\n' ' ')"
galactus deploy nowhere > d.out 2> d.err; echo nowhere_rc=$?
rm -f d.out d.err
`)
	if field(out, "clusters_rc") != "0" || field(out, "lists_stage") != "1" || field(out, "lists_prod") != "1" {
		t.Errorf("`galactus clusters` in the session: %s", out)
	}
	if rc := field(out, "deploy_rc"); rc == "0" || rc == "" || field(out, "deploy_err") == "" {
		t.Errorf("`galactus deploy` to a cluster without machines: %s", out)
	}
	if rc := field(out, "nowhere_rc"); rc == "0" || rc == "" {
		t.Errorf("`galactus deploy` to an unknown cluster: %s", out)
	}
	// Private keys are nowhere the session can read.
	out = c.agentSh(se.ID, fmt.Sprintf(`ls %[1]s/deploy 2>&1 | head -3; grep -rl "PRIVATE KEY" %[1]s 2>/dev/null | head -3 | sed 's/^/found=/'; echo done=1`, s.cfg.DataDir))
	if haveBwrap && (strings.Contains(out, "found=") || field(out, "done") != "1") {
		t.Errorf("the session can read SSH private keys under the data directory: %s", out)
	}

	// An empty cluster can go.
	c.call("DELETE", "/clusters/"+prod.ID, nil, nil)
	if vs := views(); len(vs) != 1 || vs[0].ID != stage.ID {
		t.Errorf("after deleting prod: %s", mustJSON(vs))
	}
}
