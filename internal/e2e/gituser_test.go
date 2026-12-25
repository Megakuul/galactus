package e2e

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

// Two people prompt one session, one after the other: the commits of each
// turn name the one who asked, are signed with their key where they want
// that, and an agent cannot get a signature for somebody else. The project is
// an organisation's, which only a further GitHub token reaches.
func TestCommitsOfTwoUsers(t *testing.T) {
	for _, sandbox := range []bool{false, true} {
		name := "bare"
		if sandbox {
			name = "sandbox"
		}
		t.Run(name, func(t *testing.T) { testCommitsOfTwoUsers(t, sandbox) })
	}
}

func testCommitsOfTwoUsers(t *testing.T, sandbox bool) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("no ssh-keygen to check signatures with")
	}
	s := newStack(t, Opts{Sandbox: sandbox})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")

	// The organisation is out of reach until its token is there.
	org := core.CreateProject{Name: "Rocket", CreateRemote: true, GitHubOwner: "acme", Delivery: core.DeliveryPush}
	if status, body := c.try("POST", "/projects", org, nil); status < 400 {
		t.Fatalf("a repository of acme was created with the main token: %d %s", status, body)
	}
	c.call("POST", "/settings/integrations/github/accounts", map[string]any{"token": orgToken, "owners": []string{"acme"}}, nil)
	p := c.createProject(org)
	if p.GitHubRepo != "acme/rocket" {
		t.Fatalf("the project is %q", p.GitHubRepo)
	}

	var ada struct {
		PublicKey string `json:"public_key"`
	}
	c.call("PUT", "/me/git", map[string]any{"name": "Ada", "email": "ada@example.org"}, nil)
	c.call("POST", "/me/git/key", nil, &ada)
	c.call("PUT", "/me/git", map[string]any{"name": "Ada", "email": "ada@example.org", "sign": true}, nil)
	bob, err := s.d.Access.CreateUser(context.Background(), "bob", access.RoleMember, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.d.Settings.SetUserGit(bob.ID, "Bob", "bob@example.org", false); err != nil {
		t.Fatal(err)
	}

	const commit = `
git commit -q --allow-empty -m "feat: $RANDOM" || echo failed=yes
echo "who=$(git log -1 --format='%an <%ae> / %cn <%ce>')"
echo "signed=$(git cat-file commit HEAD | grep -c 'BEGIN SSH SIGNATURE')"
printf '%s\n' "ada@example.org ADAKEY" > "$HOME/allowed"
echo "verify=$(git -c gpg.ssh.allowedSignersFile="$HOME/allowed" log -1 --format=%G?)"
`
	script := strings.ReplaceAll(commit, "ADAKEY", ada.PublicKey)
	check := func(out, who, signed, verify string) {
		t.Helper()
		if field(out, "who") != who+" / "+who || field(out, "signed") != signed || field(out, "verify") != verify || field(out, "failed") != "" {
			t.Errorf("want %s, signed %s, verified %s; got:\n%s", who, signed, verify, out)
		}
	}
	se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
	c.waitSettled(se.ID, 0, turnTimeout)
	check(c.agentSh(se.ID, script), "Ada <ada@example.org>", "1", "G")

	// Bob asks next, in the same process of the agent.
	evs := c.events(se.ID, 0)
	last := evs[len(evs)-1].Seq
	if err := s.d.Sessions.Send(core.WithActor(context.Background(), bob.ID), se.ID, shPrompt(script)); err != nil {
		t.Fatal(err)
	}
	out, _ := shOutput(c.waitSettled(se.ID, last, turnTimeout))
	check(out, "Bob <bob@example.org>", "0", "N")

	// Ada again; the agent tries to have a commit signed as Bob, and the key
	// is nowhere in reach. Then the work reaches the organisation.
	out = c.agentSh(se.ID, script+`
git -c user.name=Bob -c user.email=bob@example.org commit -q --allow-empty -m "feat: forged" 2>&1 && echo forged=yes
galactus brief --small x > /dev/null && echo x > x.txt && git add x.txt && git commit -q -m "feat: x" && galactus ship >/dev/null 2>&1
echo "ship=$?"
`)
	check(out, "Ada <ada@example.org>", "1", "G")
	if field(out, "forged") != "" || field(out, "ship") != "0" {
		t.Errorf("forged or not shipped:\n%s", out)
	}
	if got, err := s.gh.show("acme/rocket", "main", "x.txt"); err != nil || strings.TrimSpace(got) != "x" {
		t.Errorf("x.txt in acme/rocket: %q, %v", got, err)
	}

	// A setting changed in the middle of a session applies at once.
	c.call("DELETE", "/me/git/key", nil, nil)
	check(c.agentSh(se.ID, script), "Ada <ada@example.org>", "0", "N")
}
