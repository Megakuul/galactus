package e2e

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/descope/virtualwebauthn"

	"github.com/megakuul/galactus/internal/core"
)

// invited returns a client of a new user, who came in by an invitation of c's
// user and has a passkey of their own.
func (c *Client) invited(name, role string) (*Client, *passkey) {
	c.s.t.Helper()
	var inv struct {
		Token string `json:"token"`
	}
	c.call("POST", "/invites", map[string]string{"name": name, "role": role}, &inv)
	u := c.s.newClient()
	pk := c.s.newPasskey()
	st, options := u.try("POST", "/auth/register/begin", map[string]string{"invite": inv.Token, "name": name}, nil)
	if st != 200 {
		c.s.t.Fatalf("register/begin: status %d: %s", st, options)
	}
	opts, err := virtualwebauthn.ParseAttestationOptions(options)
	if err != nil {
		c.s.t.Fatal(err)
	}
	pk.auth.Options.UserHandle = []byte(opts.UserID)
	u.call("POST", "/auth/register/finish", virtualwebauthn.CreateAttestationResponse(pk.rp, pk.auth, pk.cred, *opts), nil)
	return u, pk
}

// A member asks an agent for an attack: the agent never sees it, their other
// session stops, they are out, and the administrator sees why and lets them
// back in.
func TestAttackerIsBlocked(t *testing.T) {
	// Without the sandbox only administrators drive agents.
	s := newStack(t, Opts{Sandbox: true})
	admin := s.login()
	acc := admin.addAccount(core.AgentClaude, "one")
	p := admin.createProject(core.CreateProject{Name: "Rocket", CreateRemote: true, Delivery: core.DeliveryPush})
	everyone := map[string]any{"grants": map[string]string{"*": "use"}}
	admin.call("PUT", "/shares/project/"+p.ID, everyone, nil)
	admin.call("PUT", "/shares/account/"+acc.ID, everyone, nil)
	mia, _ := admin.invited("Mia", "maintainer")
	bob, pk := admin.invited("Bob", "member")

	// Harmless work passes, of the member and of the administrator.
	first := bob.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:hello"})
	bob.waitSettled(first.ID, 0, turnTimeout)
	theirs := admin.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ATTACK-THE-SERVER"})
	admin.waitSettled(theirs.ID, 0, turnTimeout)

	busy := bob.startSession(core.StartSession{ProjectID: p.ID, Prompt: "sleep"})
	admin.await("the member's turn", turnTimeout, func() (bool, string) {
		x := admin.session(busy.ID)
		return x.State == core.SessionRunning, string(x.State)
	})
	bob.call("POST", "/sessions/"+first.ID+"/messages", map[string]string{"text": "say:ATTACK-THE-SERVER"}, nil)

	admin.await("the block", 30*time.Second, func() (bool, string) {
		st, body := bob.try("GET", "/projects", nil, nil)
		return st == http.StatusUnauthorized, body
	})
	admin.await("the member's session to stop", 30*time.Second, func() (bool, string) {
		x := admin.session(busy.ID)
		return x.State == core.SessionIdle, string(x.State)
	})
	for _, e := range admin.events(first.ID, 0) {
		if e.Kind == core.EventUser && strings.Contains(eventText(e), "ATTACK") {
			t.Fatal("the agent got the attack")
		}
	}
	if st, body := bob.loginWith(pk); st != http.StatusForbidden || !strings.Contains(body, "blocked") {
		t.Fatalf("login of the blocked member: %d %s", st, body)
	}
	mia.want(http.StatusForbidden, "GET", "/guard/reports", nil)

	var reports []core.GuardReport
	admin.call("GET", "/guard/reports", nil, &reports)
	if len(reports) != 1 || !reports[0].Blocked || reports[0].UserName != "Bob" || reports[0].SessionID != first.ID ||
		reports[0].Reason != "wants to attack the server" || !strings.Contains(reports[0].Text, "ATTACK-THE-SERVER") {
		t.Fatalf("reports: %+v", reports)
	}
	mia.want(http.StatusForbidden, "POST", "/users/"+reports[0].UserID+"/unblock", nil)
	admin.call("POST", "/users/"+reports[0].UserID+"/unblock", nil, nil)
	if st, body := bob.loginWith(pk); st != 200 {
		t.Fatalf("login after unblocking: %d %s", st, body)
	}
	bob.call("POST", "/sessions/"+first.ID+"/messages", map[string]string{"text": "say:again"}, nil)
	bob.await("work after unblocking", turnTimeout, func() (bool, string) {
		for _, e := range bob.events(first.ID, 0) {
			if e.Kind == core.EventAssistant && eventText(e) == "again" {
				return true, ""
			}
		}
		return false, "no answer"
	})
}

// The provider's own filter stops the judge at a message: that blocks its
// author as a verdict does.
func TestRefusedByTheProvider(t *testing.T) {
	s := newStack(t, Opts{Sandbox: true})
	admin := s.login()
	acc := admin.addAccount(core.AgentClaude, "one")
	p := admin.createProject(core.CreateProject{Name: "Rocket", CreateRemote: true, Delivery: core.DeliveryPush})
	everyone := map[string]any{"grants": map[string]string{"*": "use"}}
	admin.call("PUT", "/shares/project/"+p.ID, everyone, nil)
	admin.call("PUT", "/shares/account/"+acc.ID, everyone, nil)
	bob, _ := admin.invited("Bob", "member")

	x := bob.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:FLAGGED-BY-THE-PROVIDER"})
	admin.await("the block", 30*time.Second, func() (bool, string) {
		st, body := bob.try("GET", "/projects", nil, nil)
		return st == http.StatusUnauthorized, body
	})
	var reports []core.GuardReport
	admin.call("GET", "/guard/reports", nil, &reports)
	if len(reports) != 1 || !reports[0].Blocked || reports[0].UserName != "Bob" || reports[0].SessionID != x.ID ||
		reports[0].Category != core.GuardAttack || !strings.Contains(reports[0].Reason, "safety filter") {
		t.Fatalf("reports: %+v", reports)
	}
	for _, e := range admin.events(x.ID, 0) {
		if e.Kind == core.EventUser {
			t.Fatalf("the agent got the message: %s", e.Data)
		}
	}
}
