package e2e

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// Scenario 1: the first minutes of a new installation.
func TestFirstRun(t *testing.T) {
	s := newStack(t, Opts{})
	anon := s.newClient()

	var st struct {
		SetupNeeded bool `json:"setup_needed"`
		LoggedIn    bool `json:"logged_in"`
	}
	anon.call("GET", "/auth/state", nil, &st)
	if !st.SetupNeeded || st.LoggedIn {
		t.Fatalf("fresh installation: %+v", st)
	}

	// Nothing but /auth answers without a login.
	for _, r := range [][2]string{
		{"GET", "/projects"}, {"GET", "/sessions"}, {"GET", "/accounts"}, {"GET", "/nodes"}, {"GET", "/events"},
		{"GET", "/meta"}, {"GET", "/overview"}, {"GET", "/questions"}, {"GET", "/deploy/keys"}, {"GET", "/auth/passkeys"},
		{"POST", "/nodes/enrol-token"}, {"POST", "/projects"}, {"POST", "/sessions"}, {"POST", "/accounts"},
	} {
		var body any
		if r[0] == "POST" {
			body = map[string]any{}
		}
		if code, b := anon.try(r[0], r[1], body, nil); code != 401 {
			t.Errorf("%s %s without login: status %d, want 401: %s", r[0], r[1], code, clip(b, 200))
		}
	}
	anon.want(403, "POST", "/auth/register/begin", map[string]string{"setup_token": "wrong"})

	// The owner reads the token from the log and registers a passkey.
	owner := s.login()
	owner.call("GET", "/auth/state", nil, &st)
	if st.SetupNeeded || !st.LoggedIn {
		t.Fatalf("after registration: %+v", st)
	}
	owner.want(200, "GET", "/projects", nil)
	// The cookie belongs to that browser only.
	anon.want(401, "GET", "/projects", nil)

	// Requests that do not come from the UI's own pages are refused even
	// with the cookie.
	if res, err := owner.request(t.Context(), "GET", "/projects", nil, map[string]string{"Sec-Fetch-Site": "cross-site"}); err != nil {
		t.Fatal(err)
	} else {
		res.Body.Close()
		if res.StatusCode != 403 {
			t.Errorf("cross-site GET with the login cookie: status %d, want 403", res.StatusCode)
		}
	}
	if res, err := owner.request(t.Context(), "POST", "/accounts", map[string]string{"provider": "claude", "label": "x"}, map[string]string{"Origin": "https://evil.example"}); err != nil {
		t.Fatal(err)
	} else {
		res.Body.Close()
		if res.StatusCode != 403 {
			t.Errorf("POST with a foreign Origin: status %d, want 403", res.StatusCode)
		}
	}

	// Logout ends the session on the server.
	owner.want(200, "POST", "/auth/logout", nil)
	owner.want(401, "GET", "/projects", nil)

	// Login with the passkey.
	if code, body := owner.loginWith(owner.pk); code != 200 {
		t.Fatalf("login: status %d: %s", code, body)
	}
	owner.want(200, "GET", "/projects", nil)

	// A second passkey, added while logged in (the login just made counts as
	// the fresh confirmation the API asks for).
	second := owner.register("", "phone")
	var keys []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	owner.call("GET", "/auth/passkeys", nil, &keys)
	if len(keys) != 2 || keys[1].Name != "phone" {
		t.Fatalf("passkeys after adding a second one: %+v", keys)
	}
	phone := s.newClient()
	if code, body := phone.loginWith(second); code != 200 {
		t.Fatalf("login with the second passkey: status %d: %s", code, body)
	}
	phone.want(200, "GET", "/projects", nil)

	// The UI itself is served without a login (it shows the login page).
	if res, err := anon.request(t.Context(), "GET", s.origin+"/", nil, map[string]string{"Sec-Fetch-Site": "none", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}); err != nil {
		t.Fatal(err)
	} else {
		res.Body.Close()
		if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
			t.Errorf("GET / : status %d, content type %q; want the UI", res.StatusCode, res.Header.Get("Content-Type"))
		}
	}
}

// The ways in that must stay closed. Separate from TestFirstRun because the
// API allows ten login or registration steps per address before it slows
// them down, which the legitimate first run above nearly uses up.
func TestAuthRejections(t *testing.T) {
	s := newStack(t, Opts{})
	anon := s.newClient()
	// Nobody can log in before a passkey exists, and nobody registers
	// without the token.
	anon.want(409, "POST", "/auth/login/begin", nil)
	anon.want(403, "POST", "/auth/register/begin", map[string]string{})

	token := s.setupToken()
	owner := s.login()
	// The setup token is spent.
	anon.want(401, "POST", "/auth/register/begin", map[string]string{"setup_token": token})
	// A passkey the server never saw does not log in.
	stranger := s.newClient()
	if code, _ := stranger.loginWith(s.newPasskey()); code != 401 {
		t.Errorf("login with an unknown passkey: status %d, want 401", code)
	}
	stranger.want(401, "GET", "/projects", nil)
	// The last passkey cannot be deleted: nobody could log in again.
	var keys []struct {
		ID string `json:"id"`
	}
	owner.call("GET", "/auth/passkeys", nil, &keys)
	if len(keys) != 1 {
		t.Fatalf("passkeys: %+v", keys)
	}
	owner.want(409, "DELETE", "/auth/passkeys/"+keys[0].ID, nil)
	// Hammering the login is slowed down.
	limited := false
	for i := 0; i < 15 && !limited; i++ {
		code, _ := stranger.try("POST", "/auth/login/begin", nil, nil)
		limited = code == 429
	}
	if !limited {
		t.Errorf("15 more login attempts from one address were not rate limited")
	}
}

// Scenario 2: creating projects.
func TestProjectLifecycle(t *testing.T) {
	s := newStack(t, Opts{})
	c := s.login()

	// An empty project with a new private repository on GitHub.
	p := c.createProject(core.CreateProject{Name: "Alpha One", CreateRemote: true})
	if p.Slug != "alpha-one" || p.GitHubRepo != "me/alpha-one" || p.DefaultBranch == "" {
		t.Fatalf("created project: %+v", p)
	}
	if got := s.gh.branches(p.GitHubRepo); len(got) != 1 || got[0] != p.DefaultBranch {
		t.Fatalf("branches of %s on GitHub after creation: %v, want only %s", p.GitHubRepo, got, p.DefaultBranch)
	}
	for _, f := range []string{"docs/IDEA.md", "docs/REQUIREMENTS.md", "docs/STATUS.md", "docs/DECISIONS.md", "flake.nix"} {
		if content, err := s.gh.show(p.GitHubRepo, p.DefaultBranch, f); err != nil || strings.TrimSpace(content) == "" {
			t.Errorf("%s is not in the new repository on GitHub: %v %s", f, err, content)
		}
	}
	var mem core.Memory
	c.call("GET", "/projects/"+p.ID+"/memory", nil, &mem)
	if mem.Idea == "" || mem.Requirements == "" || mem.Status == "" || mem.Decisions == "" {
		t.Errorf("memory of a new project has empty files: %+v", mem)
	}

	// An existing repository becomes a project.
	s.gh.seed("me/legacy", "trunk", map[string]string{
		"README.md":    "# Legacy\n",
		"docs/IDEA.md": "# Idea\n\nThe legacy idea.\n",
		"main.go":      "package main\n",
	})
	q := c.createProject(core.CreateProject{Name: "Legacy", GitHubRepo: "me/legacy", DefaultAgent: core.AgentCodex})
	if q.GitHubRepo != "me/legacy" || q.DefaultBranch != "trunk" || q.DefaultAgent != core.AgentCodex {
		t.Fatalf("cloned project: %+v", q)
	}
	c.call("GET", "/projects/"+q.ID+"/memory", nil, &mem)
	if !strings.Contains(mem.Idea, "The legacy idea.") {
		t.Errorf("memory of the cloned project does not show its docs/IDEA.md: %+v", mem)
	}

	var list []core.Project
	c.call("GET", "/projects", nil, &list)
	if len(list) != 2 {
		t.Fatalf("GET /projects: %d projects, want 2", len(list))
	}

	// Bad requests are the user's to fix, not server errors.
	c.want(400, "POST", "/projects", core.CreateProject{Name: ""})
	c.want(400, "POST", "/projects", core.CreateProject{Name: "x", GitHubRepo: "not a repo"})
	t.Run("clone-of-a-missing-repository", func(t *testing.T) {
		code, body := c.try("POST", "/projects", core.CreateProject{Name: "Ghost", GitHubRepo: "me/does-not-exist"}, nil)
		finding(t, code == 500, "project (status mapping in api)",
			"creating a project from a GitHub repository that does not exist (or that the token cannot see) is answered 500 with git's raw error instead of a 4xx the UI can show as the user's mistake: %s", clip(body, 300))
		if code/100 == 2 || code >= 500 {
			t.Errorf("cloning a repository that does not exist: status %d: %s", code, clip(body, 300))
		}
		var list []core.Project
		c.call("GET", "/projects", nil, &list)
		if len(list) != 2 {
			t.Errorf("the failed clone left a project behind: %s", mustJSON(list))
		}
	})

	// A session in the cloned project works on the repository's files, on a
	// branch that is not the default branch.
	c.addAccount(core.AgentCodex, "codex")
	se := c.startSession(core.StartSession{ProjectID: q.ID, Prompt: "cat:README.md"})
	evs := c.waitSettled(se.ID, 0, turnTimeout)
	found := false
	for _, e := range evs {
		if e.Kind == core.EventAssistant && strings.Contains(eventText(e), "# Legacy") {
			found = true
		}
	}
	if !found {
		t.Errorf("the session does not see the repository's README:%s", describeEvents(evs))
	}
	se = c.session(se.ID)
	if se.Branch == "" || se.Branch == q.DefaultBranch {
		t.Errorf("session branch %q: want a session branch, never the default branch", se.Branch)
	}

	// Archiving hides nothing but marks the project.
	c.want(200, "DELETE", "/projects/"+p.ID, nil)
	var got core.Project
	c.call("GET", "/projects/"+p.ID, nil, &got)
	if !got.Archived {
		t.Errorf("project is not archived after DELETE: %+v", got)
	}
}

// Scenario 3: accounts and how sessions are spread over them.
func TestAccounts(t *testing.T) {
	s := newStack(t, Opts{})
	c := s.login()
	p := c.createProject(core.CreateProject{Name: "Pool"})

	// Without an account a session cannot start, and the API says why.
	code, body := c.try("POST", "/sessions", core.StartSession{ProjectID: p.ID, Prompt: "say:hi"}, nil)
	if code != 503 || !strings.Contains(body, `"until"`) {
		t.Errorf("starting a session without any account: status %d body %s; want 503 with an until key", code, body)
	}

	// A session starts on a fake account of another provider than the
	// project's default when asked to.
	cx := c.addAccount(core.AgentCodex, "codex")
	if cx.ID == "" || cx.Provider != core.AgentCodex || cx.Label != "codex" || cx.ConfigDir == "" {
		t.Fatalf("account: %+v", cx)
	}
	one := c.startSession(core.StartSession{ProjectID: p.ID, Agent: core.AgentCodex, Prompt: "say:hi"})
	if one.AccountID != cx.ID || one.Agent != core.AgentCodex {
		t.Fatalf("session started on account %q agent %q, want %q codex", one.AccountID, one.Agent, cx.ID)
	}
	c.waitSettled(one.ID, 0, turnTimeout)
	c.want(200, "POST", "/sessions/"+one.ID+"/close", nil)
	// The project's default agent still has no account.
	if code, _ := c.try("POST", "/sessions", core.StartSession{ProjectID: p.ID, Prompt: "say:hi"}, nil); code != 503 {
		t.Errorf("starting a claude session with only a codex account: status %d, want 503", code)
	}

	// Two accounts of which nothing is known yet, two sessions started
	// together: one each.
	a1 := c.addAccount(core.AgentClaude, "first")
	a2 := c.addAccount(core.AgentClaude, "second")
	type result struct {
		se   core.Session
		code int
		body string
	}
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			var se core.Session
			code, body := c.try("POST", "/sessions", core.StartSession{ProjectID: p.ID, Prompt: "say:together quiet:300"}, &se)
			results <- result{se, code, body}
		}()
	}
	used := map[string]int{}
	for i := 0; i < 2; i++ {
		r := <-results
		if r.code != 200 {
			t.Fatalf("starting a session: status %d: %s", r.code, r.body)
		}
		used[r.se.AccountID]++
		defer c.waitSettled(r.se.ID, 0, turnTimeout)
	}
	if used[a1.ID] != 1 || used[a2.ID] != 1 {
		t.Errorf("two sessions started together on two accounts were placed %v; want one on each of %s and %s", used, a1.ID, a2.ID)
	}

	var accounts []core.Account
	c.call("GET", "/accounts", nil, &accounts)
	if len(accounts) != 3 {
		t.Fatalf("GET /accounts: %d, want 3", len(accounts))
	}
	for _, a := range accounts {
		if a.Provider == core.AgentClaude && a.Usage.ActiveSessions != 1 {
			b, _ := json.Marshal(a.Usage)
			t.Errorf("account %s shows %d active sessions while one runs on it: %s", a.Label, a.Usage.ActiveSessions, b)
		}
	}

	// A disabled account is not used.
	c.want(200, "POST", "/accounts/"+a1.ID+"/disabled", map[string]bool{"disabled": true})
	third := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:hi"})
	if third.AccountID != a2.ID {
		t.Errorf("a session was placed on the disabled account")
	}
	c.waitSettled(third.ID, 0, turnTimeout)
}
