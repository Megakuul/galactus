package e2e

import (
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// The repositories of an organisation are reached through a GitHub App
// alone: the project is created there and a session's work is pushed to it.
func TestGitHubApp(t *testing.T) {
	s := newStack(t, Opts{})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	org := core.CreateProject{Name: "Rocket", CreateRemote: true, GitHubOwner: "acme", Delivery: core.DeliveryPush}
	if status, body := c.try("POST", "/projects", org, nil); status < 400 {
		t.Fatalf("a repository of acme was created with the main token: %d %s", status, body)
	}
	var v struct {
		GitHub struct {
			Accounts []core.GitHubAccount `json:"accounts"`
		} `json:"github"`
	}
	c.call("POST", "/settings/integrations/github/accounts", map[string]any{"app_id": "4711", "private_key": appKeyPEM(t)}, &v)
	if len(v.GitHub.Accounts) != 1 || strings.Join(v.GitHub.Accounts[0].Owners, ",") != "acme" {
		t.Fatalf("the app: %+v", v.GitHub.Accounts)
	}
	p := c.createProject(org)
	if p.GitHubRepo != "acme/rocket" {
		t.Fatalf("the project is %q", p.GitHubRepo)
	}
	se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
	c.waitSettled(se.ID, 0, turnTimeout)
	out := c.agentSh(se.ID, `
galactus brief --small x > /dev/null && echo x > x.txt && git add x.txt && git commit -q -m "feat: x" && galactus ship >/dev/null 2>&1
echo "ship=$?"
`)
	if field(out, "ship") != "0" {
		t.Fatalf("not shipped:\n%s", out)
	}
	if got, err := s.gh.show("acme/rocket", "main", "x.txt"); err != nil || strings.TrimSpace(got) != "x" {
		t.Errorf("x.txt in acme/rocket: %q, %v", got, err)
	}
}
