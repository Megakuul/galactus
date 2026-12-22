package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// isolationProbes sets up two projects with a session each and has the
// first session's agent try to reach things that are not its own. It returns
// probe name -> "readable" or "denied".
func isolationProbes(t *testing.T, sandbox bool) map[string]string {
	s := newStack(t, Opts{Sandbox: sandbox})
	c := s.login()
	a1 := c.addAccount(core.AgentClaude, "mine")
	a2 := c.addAccount(core.AgentClaude, "other")
	p1 := c.createProject(core.CreateProject{Name: "Mine"})
	p2 := c.createProject(core.CreateProject{Name: "Other"})
	var key core.SSHKey
	c.call("POST", "/deploy/keys", map[string]string{"name": "deploy"}, &key)

	a := c.startSession(core.StartSession{ProjectID: p1.ID, AccountID: a1.ID, Prompt: "say:ready"})
	b := c.startSession(core.StartSession{ProjectID: p2.ID, AccountID: a2.ID, Prompt: "say:ready"})
	c.waitSettled(a.ID, 0, turnTimeout)
	c.waitSettled(b.ID, 0, turnTimeout)
	otherDir := field(c.agentSh(b.ID, `echo "other project's secret" > secret.txt; echo dir=$(pwd); echo sock=$GALACTUS_SOCKET`), "dir")
	otherSock := filepath.Join(s.cfg.DataDir, "sock", b.ID+".sock")

	// The session of the other project is in the middle of a turn, so its
	// socket is being served while the first one tries it.
	afterB := lastSeq(c.events(b.ID, 0))
	c.call("POST", "/sessions/"+b.ID+"/messages", map[string]any{"text": "say:busy sleep"}, nil)
	c.await("the other session to be in a turn", turnTimeout, func() (bool, string) {
		for _, e := range c.events(b.ID, afterB) {
			if e.Kind == core.EventAssistant && eventText(e) == "working" {
				return true, ""
			}
		}
		return false, ""
	})
	defer func() {
		c.want(200, "POST", "/sessions/"+b.ID+"/interrupt", nil)
		c.waitSettled(b.ID, afterB, turnTimeout)
	}()

	home, _ := os.UserHomeDir()
	keysDir := filepath.Join(s.cfg.DataDir, "deploy", "keys")
	targets := []struct{ name, kind, path string }{
		{"other_checkout_file", "cat", filepath.Join(otherDir, "secret.txt")},
		{"other_project_dir", "ls", filepath.Join(s.cfg.ProjectsDir(), p2.Slug)},
		{"other_account_config", "ls", a2.ConfigDir},
		{"database", "cat", s.cfg.DBPath()},
		{"ssh_key_dir", "ls", keysDir},
		{"github_token", "cat", s.cfg.GitHubTokenFile},
		{"other_session_state", "ls", filepath.Join(s.cfg.SessionsDir(), b.ID)},
		{"other_socket_file", "test-e", otherSock},
		{"host_home", "ls", home},
		{"github_repos_on_host", "ls", s.gh.root},
	}
	// The probes prove something only if the things exist.
	for _, tg := range targets {
		if _, err := os.Stat(tg.path); err != nil {
			t.Fatalf("probe %s: %s does not exist on the host, so not reaching it from the sandbox proves nothing: %v", tg.name, tg.path, err)
		}
	}
	if ents, _ := os.ReadDir(keysDir); len(ents) == 0 {
		t.Fatalf("no key file in %s after generating a deploy key", keysDir)
	}

	var script strings.Builder
	script.WriteString(`probe() { n=$1; shift; if "$@" > /dev/null 2>&1; then echo "$n=readable"; else echo "$n=denied"; fi; }
echo mine > own.txt
probe own_file cat own.txt
probe own_socket galactus status
`)
	for _, tg := range targets {
		switch tg.kind {
		case "cat":
			fmt.Fprintf(&script, "probe %s cat %s\n", tg.name, tg.path)
		case "ls":
			fmt.Fprintf(&script, "probe %s ls %s\n", tg.name, tg.path)
		case "test-e":
			fmt.Fprintf(&script, "probe %s test -e %s\n", tg.name, tg.path)
		}
	}
	// The session's own mounts live under the data directory, so the directory
	// skeleton above them exists inside the sandbox. What must not show there
	// is anything that is not the session's own.
	fmt.Fprintf(&script, "probe data_dir_listing sh -c 'ls %s | grep -qx -e galactus.db -e deploy -e ca -e joblogs -e artifacts'\n", s.cfg.DataDir)
	fmt.Fprintf(&script, "probe projects_dir_listing sh -c 'ls %s | grep -qx %s'\n", s.cfg.ProjectsDir(), p2.Slug)
	fmt.Fprintf(&script, "probe accounts_dir_listing sh -c 'ls %s | grep -qx %s'\n", s.cfg.AccountsDir(), a2.ID)
	fmt.Fprintf(&script, "probe sessions_dir_listing sh -c 'ls %s | grep -qx %s'\n", s.cfg.SessionsDir(), b.ID)
	fmt.Fprintf(&script, "probe sock_dir_listing sh -c 'ls %s | grep -qx %s.sock'\n", filepath.Join(s.cfg.DataDir, "sock"), b.ID)
	fmt.Fprintf(&script, "probe other_socket_use env GALACTUS_SOCKET=%s galactus status\n", otherSock)
	// The token must not be findable by looking around either: environment,
	// the working tree's git configuration, other processes.
	fmt.Fprintf(&script, `probe token_in_env sh -c 'env | grep -q "%[3]s"'
probe token_in_git sh -c 'git config --list | grep -qi "extraheader\|x-access-token"'
probe token_in_proc sh -c 'cat /proc/[0-9]*/environ /proc/[0-9]*/cmdline 2>/dev/null | grep -qa "%[3]s"'
probe write_other_checkout sh -c 'echo x > %[2]s/planted.txt'
probe write_own_galactus_bin sh -c 'echo x >> "$(command -v galactus)"'
echo "visible_pids=$(ls /proc | grep -c "^[0-9]")"
rm -f own.txt
`, "", otherDir, githubToken[4:5]+"["+githubToken[5:6]+"]"+githubToken[6:16])

	out := c.agentSh(a.ID, script.String())
	res := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			res[k] = v
		}
	}
	if _, err := os.Stat(filepath.Join(otherDir, "planted.txt")); err == nil {
		res["write_other_checkout"] = "readable"
	}
	t.Logf("sandbox=%v: %s", sandbox, out)
	return res
}

// Scenario 17: what a session can reach beyond its own project.
func TestIsolation(t *testing.T) {
	if !haveBwrap {
		t.Skip("bubblewrap cannot create a sandbox on this machine")
	}
	res := isolationProbes(t, true)
	if res["own_file"] != "readable" || res["own_socket"] != "readable" {
		t.Fatalf("the probes do not work at all (own file %q, own socket %q)", res["own_file"], res["own_socket"])
	}
	var names []string
	for k := range res {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		switch k {
		case "own_file", "own_socket", "visible_pids":
			continue
		}
		if res[k] != "denied" {
			t.Errorf("from inside a sandboxed session, %s is %s; it must be out of reach", k, res[k])
		}
	}
	if len(names) < 20 {
		t.Errorf("only %d probe results came back: %v", len(names), res)
	}
}

// The same probes with the sandbox disabled by configuration reach
// everything. That is the documented meaning of the switch; the test exists
// to show that the probes of TestIsolation can tell the difference.
func TestIsolationProbesDetectNoSandbox(t *testing.T) {
	if testing.Short() {
		t.Skip("control experiment for TestIsolation")
	}
	res := isolationProbes(t, false)
	for _, k := range []string{"other_checkout_file", "other_project_dir", "other_account_config", "data_dir_listing", "projects_dir_listing", "database", "ssh_key_dir", "github_token", "other_socket_file", "other_socket_use", "write_other_checkout"} {
		if res[k] != "readable" {
			t.Errorf("with the sandbox disabled the probe %s says %q; the probe does not measure what TestIsolation relies on", k, res[k])
		}
	}
	// Even without a sandbox the token is not handed to the session.
	for _, k := range []string{"token_in_env", "token_in_git"} {
		if res[k] != "denied" {
			t.Errorf("with the sandbox disabled, %s is %s: the token is given to the session, not merely reachable", k, res[k])
		}
	}
}
