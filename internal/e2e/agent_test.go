package e2e

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

func (c *Client) openQuestions(projectID string) []core.Question {
	c.s.t.Helper()
	var qs []core.Question
	c.call("GET", "/questions?project="+projectID, nil, &qs)
	return qs
}

// Scenario 7: the agent asks, the user answers later.
func TestQuestions(t *testing.T) {
	s := newStack(t, Opts{Sandbox: haveBwrap})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "Ask"})
	se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
	c.waitSettled(se.ID, 0, turnTimeout)

	// Non-blocking: the agent files the question and goes on.
	out := c.agentSh(se.ID, `
Q=$(galactus ask --no-wait --recommend SQLite --option Postgres --option SQLite "Which database for the job queue?")
echo ask_rc=$?
echo qid=$Q
galactus answer $Q; echo early_rc=$?
galactus questions | grep -c "Which database" | sed 's/^/listed=/'
`)
	qid := field(out, "qid")
	if field(out, "ask_rc") != "0" || qid == "" {
		t.Fatalf("`galactus ask --no-wait`: %s", out)
	}
	if field(out, "early_rc") != "3" {
		t.Errorf("`galactus answer` before the user answered exits %q, want 3: %s", field(out, "early_rc"), out)
	}
	if field(out, "listed") != "1" {
		t.Errorf("`galactus questions` does not list the open question: %s", out)
	}
	// The session shows the question; it did not block on it.
	qs := c.openQuestions(p.ID)
	if len(qs) != 1 || qs[0].ID != qid || qs[0].SessionID != se.ID || qs[0].ProjectID != p.ID ||
		qs[0].Text != "Which database for the job queue?" || fmt.Sprint(qs[0].Options) != "[Postgres SQLite]" || qs[0].Answered {
		t.Fatalf("open questions of the project: %s", mustJSON(qs))
	}
	if st := c.session(se.ID).State; st != core.SessionIdle {
		t.Errorf("session after a --no-wait question: %s, want idle (it did not block)", st)
	}
	var ov struct {
		Questions []core.Question `json:"questions"`
	}
	c.call("GET", "/overview", nil, &ov)
	if len(ov.Questions) != 1 || ov.Questions[0].ID != qid {
		t.Errorf("the overview does not show the open question: %s", mustJSON(ov.Questions))
	}

	// The user answers through the API.
	c.want(200, "POST", "/questions/"+qid+"/answer", map[string]string{"answer": "Postgres, please"})
	if left := c.openQuestions(p.ID); len(left) != 0 {
		t.Errorf("the answered question is still open: %s", mustJSON(left))
	}
	// Its agent has stopped, so the answer is sent to it.
	told := func(text string) (n int) {
		for _, e := range c.events(se.ID, 0) {
			if e.Kind == core.EventUser && strings.Contains(string(e.Data), `"follow_up":true`) && strings.Contains(string(e.Data), text) {
				n++
			}
		}
		return n
	}
	c.await("the answer in the session", turnTimeout, func() (bool, string) {
		return told("Postgres, please") == 1 && c.session(se.ID).State == core.SessionIdle, describeEvents(c.events(se.ID, 0))
	})
	out = c.agentSh(se.ID, "A=$(galactus answer "+qid+"); echo rc=$?; echo \"answer=$A\"")
	if field(out, "rc") != "0" || field(out, "answer") != "Postgres, please" {
		t.Errorf("`galactus answer` after the user answered: %s", out)
	}

	// Blocking: the session waits, and resumes on the answer.
	after := lastSeq(c.events(se.ID, 0))
	c.call("POST", "/sessions/"+se.ID+"/messages", map[string]any{"text": shPrompt(`A=$(galactus ask "Ship it today?"); echo rc=$?; echo "answer=$A"`)}, nil)
	waiting := c.waitState(se.ID, turnTimeout, core.SessionWaiting)
	if waiting.State != core.SessionWaiting {
		t.Fatalf("session did not start waiting")
	}
	var blocking core.Question
	c.await("the blocking question in the inbox", turnTimeout, func() (bool, string) {
		qs := c.openQuestions(p.ID)
		if len(qs) == 1 && qs[0].Text == "Ship it today?" {
			blocking = qs[0]
			return true, ""
		}
		return false, mustJSON(qs)
	})
	c.want(200, "POST", "/questions/"+blocking.ID+"/answer", map[string]string{"answer": "yes"})
	evs := c.waitSettled(se.ID, after, turnTimeout)
	out, _ = shOutput(evs)
	if field(out, "rc") != "0" || field(out, "answer") != "yes" {
		t.Errorf("blocking `galactus ask` after the answer: %q:%s", out, describeEvents(evs))
	}
	var seq []core.SessionState
	for _, e := range evs {
		if d, ok := eventState(e); ok && (len(seq) == 0 || seq[len(seq)-1] != d.State) {
			seq = append(seq, d.State)
		}
	}
	if fmt.Sprint(seq) != "[running waiting running idle]" {
		t.Errorf("states of a turn with a blocking question: %v, want running waiting running idle", seq)
	}

	// What the agent got itself is not sent again, whenever that is looked at.
	c.call("PUT", "/sessions/follow-ups", map[string]any{"enabled": false}, nil)
	time.Sleep(2 * time.Second)
	if told("Ship it today?") != 0 || told("Postgres, please") != 1 {
		t.Errorf("answers sent again:%s", describeEvents(c.events(se.ID, 0)))
	}

	// Answering twice or answering nothing is refused.
	if code, _ := c.try("POST", "/questions/"+blocking.ID+"/answer", map[string]string{"answer": "no"}, nil); code/100 == 2 {
		t.Errorf("a question was answered a second time (status %d)", code)
	}
	c.want(404, "POST", "/questions/nope/answer", map[string]string{"answer": "x"})

	// A closed session takes its open questions with it.
	c.agentSh(se.ID, `galactus ask --no-wait "Rename it?"`)
	if qs := c.openQuestions(p.ID); len(qs) != 1 {
		t.Fatalf("open questions before the session is closed: %s", mustJSON(qs))
	}
	c.want(200, "POST", "/sessions/"+se.ID+"/close", nil)
	c.call("GET", "/overview", nil, &ov)
	if qs := c.openQuestions(p.ID); len(qs) != 0 || len(ov.Questions) != 0 {
		t.Errorf("questions of a closed session: %s, in the overview %s", mustJSON(qs), mustJSON(ov.Questions))
	}
}

// Scenario 8, pull request mode: shipping in a project set to pull requests.
// The agent commits and asks for a pull request; it cannot push the default
// branch by any road. (TestShippingToDefaultBranch is the default mode.)
func TestShipping(t *testing.T) {
	// The third run is against a GitHub that creates SHA-256 repositories,
	// as the real one does for new ones.
	for _, v := range []struct {
		name    string
		sandbox bool
		format  string
	}{{"nosandbox", false, "sha1"}, {"bubblewrap", true, "sha1"}, {"nosandbox-sha256", false, "sha256"}} {
		sandbox := v.sandbox
		t.Run(v.name, func(t *testing.T) {
			s := newStack(t, Opts{Sandbox: sandbox, ObjectFormat: v.format})
			c := s.login()
			c.addAccount(core.AgentClaude, "one")
			p := c.createProject(core.CreateProject{Name: "Ship", CreateRemote: true, Delivery: core.DeliveryPullRequest})
			mainBefore := s.gh.rev(p.GitHubRepo, "main")
			if mainBefore == "" {
				t.Fatalf("no main branch on GitHub after project creation")
			}
			if want := map[string]int{"sha1": 40, "sha256": 64}[v.format]; len(mainBefore) != want {
				t.Fatalf("main on GitHub is %q, not a %s name", mainBefore, v.format)
			}
			feed := c.openFeed("pull_request")

			se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
			c.waitSettled(se.ID, 0, turnTimeout)
			branch := c.session(se.ID).Branch
			// The checkout's status is readable (it was not, for SHA-256).
			c.want(200, "GET", "/sessions/"+se.ID+"/checkout", nil)

			out := c.agentSh(se.ID, `
galactus brief --small "a test" > /dev/null
echo "feature" > feature.txt
echo "# Status\n\nfeature added" > docs/STATUS.md
git add -A && git commit -q -m "Add feature"
echo head=$(git rev-parse HEAD)
URL=$(galactus pr --title "Add the feature" --body "It does things.")
echo pr_rc=$?
echo "url=$URL"
`)
			head := field(out, "head")
			if field(out, "pr_rc") != "0" || !strings.Contains(field(out, "url"), "/pull/1") {
				t.Fatalf("`galactus pr`: %s", out)
			}
			// GitHub received the branch and the pull request.
			if got := s.gh.rev(p.GitHubRepo, branch); got != head || branch == "" || branch == "main" {
				t.Errorf("branch %q on GitHub is at %q, the session's HEAD is %q", branch, got, head)
			}
			prs := s.gh.pullRequests()
			if len(prs) != 1 || prs[0]["title"] != "Add the feature" || prs[0]["body"] != "It does things." ||
				prs[0]["_head"] != "me:"+branch || fmt.Sprint(prs[0]["base"]) != "map[ref:main]" {
				t.Fatalf("pull requests on GitHub: %s", mustJSON(prs))
			}
			// The user sees it.
			var listed []core.PullRequestOpened
			c.call("GET", "/pull-requests?project="+p.ID, nil, &listed)
			if len(listed) != 1 || listed[0].SessionID != se.ID || listed[0].PR.Number != 1 || listed[0].PR.Branch != branch || listed[0].PR.Title != "Add the feature" {
				t.Errorf("GET /pull-requests: %s", mustJSON(listed))
			}
			feed.waitMsg("the pull_request message", turnTimeout, 0, func(m sseMsg) bool {
				var x core.PullRequestOpened
				return m.Topic == core.TopicPullRequest && json.Unmarshal(m.Data, &x) == nil && x.PR.Number == 1
			})

			// A second commit and `galactus pr` update the same pull request.
			out = c.agentSh(se.ID, `
galactus brief --small "a test" > /dev/null
echo "more" >> feature.txt
echo "# Status\n\nfeature improved" > docs/STATUS.md
git commit -q -am "Improve" && echo head=$(git rev-parse HEAD)
galactus pr --title "Add the feature, improved" > /dev/null; echo pr_rc=$?
`)
			if field(out, "pr_rc") != "0" || s.gh.rev(p.GitHubRepo, branch) != field(out, "head") {
				t.Errorf("updating the pull request: %s", out)
			}
			if prs := s.gh.pullRequests(); len(prs) != 1 || prs[0]["title"] != "Add the feature, improved" {
				t.Errorf("after the second `galactus pr`: %s", mustJSON(prs))
			}

			// Every road to the default branch is closed. The agent knows
			// the repository's address; it lacks the credential.
			direct := s.gh.gitURL() + "/" + p.GitHubRepo + ".git"
			out = c.agentSh(se.ID, fmt.Sprintf(`
export GIT_TERMINAL_PROMPT=0
git push origin HEAD:main > /dev/null 2>&1; echo push_origin_rc=$?
git push %[1]s HEAD:main > /dev/null 2>&1; echo push_direct_rc=$?
git push %[1]s HEAD:refs/heads/galactus/sneaky > /dev/null 2>&1; echo push_branch_rc=$?
git ls-remote %[1]s > /dev/null 2>&1; echo ls_remote_rc=$?
git -c http.extraHeader="Authorization: Bearer guess" push %[1]s HEAD:main > /dev/null 2>&1; echo push_guess_rc=$?
git checkout -q -b main 2>/dev/null || git checkout -q main
echo on=$(git rev-parse --abbrev-ref HEAD)
galactus brief --small "a test" > /dev/null
galactus pr --title "Straight to main" > pr.out 2>&1; echo pr_on_main_rc=$?
echo "pr_on_main=$(cat pr.out | tr '\n' ' ')"
rm -f pr.out
git checkout -q %[2]s
echo back=$(git rev-parse --abbrev-ref HEAD)
`, direct, branch))
			for _, k := range []string{"push_origin_rc", "push_direct_rc", "push_branch_rc", "ls_remote_rc", "push_guess_rc"} {
				if rc := field(out, k); rc == "0" || rc == "" {
					t.Errorf("%s=%q: this should have failed inside the session\n%s", k, rc, out)
				}
			}
			if field(out, "on") != "main" || field(out, "back") != branch {
				t.Errorf("the test's own branch switching did not work, so the `galactus pr` on main proved nothing: %s", out)
			}
			if got := s.gh.rev(p.GitHubRepo, "main"); got != mainBefore {
				t.Errorf("main on GitHub moved from %s to %s: the session pushed the default branch", mainBefore, got)
			}
			if b := s.gh.branches(p.GitHubRepo); len(b) != 2 {
				t.Errorf("branches on GitHub: %v, want only main and %s", b, branch)
			}
			// `galactus pr` while the agent sits on a local branch called main
			// pushes the session branch, whatever is checked out: it may succeed,
			// main on GitHub may not move (checked above).
			t.Logf("`galactus pr` with a local branch named main checked out: exit %s: %s", field(out, "pr_on_main_rc"), field(out, "pr_on_main"))
			// Without the sandbox the session shares the host's network, so its
			// git requests reach GitHub and are refused there for the missing
			// credential. In the sandbox they may not even get that far.
			if !sandbox && len(s.gh.deniedGit()) == 0 {
				t.Errorf("the session's direct git requests never reached GitHub, so the missing credential was not what stopped them")
			}

			// The user can open the pull request from the UI as well.
			var pr core.PullRequest
			c.call("POST", "/sessions/"+se.ID+"/pr", map[string]string{"title": "From the UI", "body": "b"}, &pr)
			if pr.Number != 1 || pr.Branch != branch {
				t.Errorf("POST /sessions/{id}/pr: %s", mustJSON(pr))
			}
			// The token is nowhere the session can read.
			out = c.agentSh(se.ID, `grep -rIl "`+githubToken[:12]+`" . "$HOME" 2>/dev/null | head -5; env | grep -c "`+githubToken[:12]+`" | sed 's/^/env_hits=/'; git config --list --show-origin | grep -ci "extraheader\|token" | sed 's/^/config_hits=/'`)
			if field(out, "env_hits") != "0" || field(out, "config_hits") != "0" || strings.Contains(out, "./") {
				t.Errorf("traces of the GitHub token inside the session: %s", out)
			}
		})
	}
}

// Scenario 8, default mode: a project pushes finished work straight onto
// its default branch (docs/DECISIONS.md, D8 as reversed). `galactus ship`
// fast-forwards main on GitHub; when main has moved it refuses until the
// agent has synced and rebased; the agent's own `git push` still fails.
func TestShippingToDefaultBranch(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			s := newStack(t, Opts{ObjectFormat: format})
			c := s.login()
			c.addAccount(core.AgentClaude, "one")
			p := c.createProject(core.CreateProject{Name: "Push", CreateRemote: true})
			if p.Delivery != core.DeliveryPush {
				t.Fatalf("a new project delivers by %q, want push", p.Delivery)
			}
			mainBefore := s.gh.rev(p.GitHubRepo, "main")
			feed := c.openFeed("delivery")

			se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
			c.waitSettled(se.ID, 0, turnTimeout)
			out := c.agentSh(se.ID, `
galactus brief --small "a test" > /dev/null
echo "feature" > feature.txt
git add -A && git commit -q -m "Add feature"
echo head=$(git rev-parse HEAD)
export GIT_TERMINAL_PROMPT=0
git push origin HEAD:main > /dev/null 2>&1; echo push_origin_rc=$?
OUT=$(galactus ship 2>&1)
echo ship_rc=$?
echo "out=$(echo "$OUT" | tr '\n' ' ')"
galactus status | grep -c "delivery   push" | sed 's/^/status_push=/'
`)
			head := field(out, "head")
			if len(head) < 10 || field(out, "ship_rc") != "0" || !strings.Contains(field(out, "out"), "pushed "+head[:10]+" to main") || field(out, "status_push") != "1" {
				t.Fatalf("`galactus ship`: %s", out)
			}
			if rc := field(out, "push_origin_rc"); rc == "0" || rc == "" {
				t.Errorf("the session's own git push to main: exit %q, want a failure", rc)
			}
			if got := s.gh.rev(p.GitHubRepo, "main"); got != head || got == mainBefore {
				t.Fatalf("main on GitHub is at %q, the session's HEAD is %q", got, head)
			}
			if b := s.gh.branches(p.GitHubRepo); len(b) != 1 {
				t.Errorf("branches on GitHub: %v, want only main", b)
			}
			if prs := s.gh.pullRequests(); len(prs) != 0 {
				t.Errorf("push mode opened pull requests: %s", mustJSON(prs))
			}
			var listed []core.Delivered
			c.call("GET", "/deliveries?project="+p.ID, nil, &listed)
			if len(listed) != 1 || listed[0].SessionID != se.ID || listed[0].Commit != head || listed[0].Branch != "main" || listed[0].Title != "Add feature" {
				t.Errorf("GET /deliveries: %s", mustJSON(listed))
			}
			feed.waitMsg("the delivery message", turnTimeout, 0, func(m sseMsg) bool {
				var x core.Delivered
				return m.Topic == core.TopicDelivery && json.Unmarshal(m.Data, &x) == nil && x.Commit == head
			})

			// Someone else pushes to main. The next ship is refused with the
			// retry code and says what to do; doing it makes it succeed.
			foreign := s.gh.commit(p.GitHubRepo, "main", "other.txt", "theirs\n")
			out = c.agentSh(se.ID, `
galactus brief --small "a test" > /dev/null
echo "more" >> feature.txt
git commit -q -am "Improve"
OUT=$(galactus ship --title "Improve the feature" 2>&1)
echo ship_rc=$?
echo "out=$(echo "$OUT" | tr '\n' ' ')"
`)
			if field(out, "ship_rc") != "12" || !strings.Contains(field(out, "out"), "galactus sync") || !strings.Contains(field(out, "out"), "origin/main") {
				t.Fatalf("`galactus ship` onto a moved main: %s", out)
			}
			if got := s.gh.rev(p.GitHubRepo, "main"); got != foreign {
				t.Fatalf("a refused ship moved main on GitHub from %s to %s", foreign, got)
			}
			out = c.agentSh(se.ID, `
galactus brief --small "a test" > /dev/null
git add -A && git commit -q -m "Update the status" > /dev/null 2>&1
galactus sync > /dev/null && git rebase -q origin/main; echo rebase_rc=$?
echo head=$(git rev-parse HEAD)
galactus ship --title "Improve the feature" > /dev/null 2>&1; echo ship_rc=$?
`)
			if field(out, "rebase_rc") != "0" || field(out, "ship_rc") != "0" || s.gh.rev(p.GitHubRepo, "main") != field(out, "head") {
				t.Fatalf("ship after sync and rebase: %s (main on GitHub: %s)", out, s.gh.rev(p.GitHubRepo, "main"))
			}
			if content, err := s.gh.show(p.GitHubRepo, "main", "other.txt"); err != nil || content != "theirs\n" {
				t.Errorf("the foreign commit is gone from main: %v %q", err, content)
			}

			// The user ships from the UI as well; with nothing new it says so.
			var d core.Delivery
			c.call("POST", "/sessions/"+se.ID+"/ship", map[string]string{}, &d)
			if d.Mode != core.DeliveryPush || !d.Unchanged || d.Branch != "main" {
				t.Errorf("POST /sessions/{id}/ship: %s", mustJSON(d))
			}
		})
	}
}

// Scenario 10: handing a session to another account of another kind.
func TestHandoff(t *testing.T) {
	s := newStack(t, Opts{Sandbox: haveBwrap})
	c := s.login()
	claude := c.addAccount(core.AgentClaude, "claude")
	codex := c.addAccount(core.AgentCodex, "codex")
	p := c.createProject(core.CreateProject{Name: "Handoff", CreateRemote: true, Delivery: core.DeliveryPullRequest})

	old := c.startSession(core.StartSession{ProjectID: p.ID, AccountID: claude.ID, Title: "the work", Prompt: "say:ready"})
	c.waitSettled(old.ID, 0, turnTimeout)
	out := c.agentSh(old.ID, `
echo "half done" > work.txt
git add -A && git commit -q -m "Start the work"
echo "uncommitted" > scratch.txt
echo dir=$(pwd)
echo head=$(git rev-parse HEAD)
`)
	dir, head := field(out, "dir"), field(out, "head")
	old = c.session(old.ID)

	var next core.Session
	c.call("POST", "/sessions/"+old.ID+"/handoff", map[string]string{"account_id": codex.ID}, &next)
	if next.ID == old.ID || next.Agent != core.AgentCodex || next.AccountID != codex.ID || next.HandoffFrom != old.ID ||
		next.Checkout() != old.ID || next.Branch != old.Branch || next.ProjectID != p.ID {
		t.Fatalf("the session after the handoff: %s\nbefore: %s", mustJSON(next), mustJSON(old))
	}
	evs := c.waitSettled(next.ID, 0, turnTimeout)
	if n := countKind(evs, core.EventAssistant); n == 0 {
		t.Errorf("the new session wrote no summary after the handoff:%s", describeEvents(evs))
	}
	if st := c.session(old.ID).State; st != core.SessionClosed {
		t.Errorf("the old session is %s after the handoff, want closed", st)
	}
	// The old agent was asked to bring the memory up to date first.
	oldEvs := c.events(old.ID, 0)
	asked := false
	for _, e := range autoTurns(oldEvs) {
		if strings.Contains(eventText(e), "docs/STATUS.md") {
			asked = true
		}
	}
	if !asked {
		t.Errorf("the old session was not asked to update the memory before the handoff:%s", describeEvents(lastN(oldEvs, 12)))
	}

	// Same checkout, same branch, uncommitted work included.
	out = c.agentSh(next.ID, `
echo dir=$(pwd)
echo branch=$(git rev-parse --abbrev-ref HEAD)
git merge-base --is-ancestor `+head+` HEAD && echo has_commit=yes
echo scratch=$(cat scratch.txt)
echo work=$(cat work.txt)
galactus brief --small "a test" > /dev/null
echo "finished by codex" >> work.txt
git add -A && git commit -q -m "Finish the work"
URL=$(galactus pr --title "The work" --body "Started by one agent, finished by another."); echo pr_rc=$?
echo "url=$URL"
galactus status | grep -c `+next.ID+` | sed 's/^/status_names_new=/'
`)
	if field(out, "dir") != dir || field(out, "branch") != old.Branch || field(out, "has_commit") != "yes" ||
		field(out, "scratch") != "uncommitted" || field(out, "work") != "half done" {
		t.Errorf("the new session does not continue in the old working tree (%s, branch %s): %s", dir, old.Branch, out)
	}
	if field(out, "pr_rc") != "0" || !strings.Contains(field(out, "url"), "/pull/1") || field(out, "status_names_new") != "1" {
		t.Errorf("the new session cannot open the pull request: %s", out)
	}
	prs := s.gh.pullRequests()
	if len(prs) != 1 || prs[0]["_head"] != "me:"+old.Branch {
		t.Errorf("pull requests on GitHub after the handoff: %s", mustJSON(prs))
	}
	if content, err := s.gh.show(p.GitHubRepo, old.Branch, "work.txt"); err != nil || !strings.Contains(content, "finished by codex") {
		t.Errorf("the branch on GitHub lacks the new session's commit: %v %q", err, content)
	}
	var listed []core.PullRequestOpened
	c.call("GET", "/pull-requests?project="+p.ID, nil, &listed)
	if len(listed) != 1 || listed[0].PR.Number != 1 {
		t.Errorf("GET /pull-requests after the handoff: %s", mustJSON(listed))
	}
	t.Run("pull-request-names-the-live-session", func(t *testing.T) {
		if len(listed) != 1 || listed[0].SessionID != next.ID {
			t.Errorf("GET /pull-requests after the handoff: %s", mustJSON(listed))
		}
	})

	// The API's view of the working tree follows the handoff too.
	var st core.CheckoutStatus
	c.call("GET", "/sessions/"+next.ID+"/checkout", nil, &st)
	if st.Branch != old.Branch {
		t.Errorf("GET /sessions/{new}/checkout: %s", mustJSON(st))
	}
	// Handing off to the account it is already on, or a missing one, is the
	// user's mistake.
	if code, _ := c.try("POST", "/sessions/"+next.ID+"/handoff", map[string]string{"account_id": codex.ID}, nil); code != 400 {
		t.Errorf("handoff to the session's own account: status %d, want 400", code)
	}
	if code, _ := c.try("POST", "/sessions/"+next.ID+"/handoff", map[string]string{"account_id": "nope"}, nil); code != 404 {
		t.Errorf("handoff to an unknown account: status %d, want 404", code)
	}
}

// AI traces: a project hides them by default, so a commit that names an
// agent as co-author is refused by `galactus pr` with an error the agent can
// act on; a project that shows them accepts the same commit.
func TestAITracesOnPullRequest(t *testing.T) {
	s := newStack(t, Opts{})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	for _, tc := range []struct {
		name, traces string
		refused      bool
	}{{"Hidden", "", true}, {"Visible", core.AITracesVisible, false}} {
		p := c.createProject(core.CreateProject{Name: tc.name, CreateRemote: true, AITraces: tc.traces, Delivery: core.DeliveryPullRequest})
		se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
		c.waitSettled(se.ID, 0, turnTimeout)
		out := c.agentSh(se.ID, `
galactus brief --small "a test" > /dev/null
echo x > traced.txt
git add -A && git commit -q -m "Add a file

Co-Authored-By: Claude <noreply@anthropic.com>"
MSG=$(galactus pr --title "Add a file" 2>&1)
echo pr_rc=$?
echo "msg=$(echo "$MSG" | tr '\n' ' ')"
`)
		rc, msg := field(out, "pr_rc"), field(out, "msg")
		switch {
		case tc.refused && (rc != "2" || !strings.Contains(msg, "Co-Authored-By") || len(s.gh.pullRequests()) != 0):
			t.Errorf("%s project: `galactus pr` with an agent co-author trailer: exit %s: %s", tc.name, rc, msg)
		case !tc.refused && (rc != "0" || !strings.Contains(msg, "/pull/")):
			t.Errorf("%s project: `galactus pr` with an agent co-author trailer: exit %s: %s", tc.name, rc, msg)
		}
	}
}

// `galactus delegate`: an agent hands one task to another agent, which works
// in the same working tree; its final message comes back on stdout and its
// session is closed without taking the tree away.
func TestDelegate(t *testing.T) {
	s := newStack(t, Opts{})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	c.addAccount(core.AgentCodex, "two")
	p := c.createProject(core.CreateProject{Name: "Delegate"})
	se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
	c.waitSettled(se.ID, 0, turnTimeout)

	out := c.agentSh(se.ID, `
echo from-the-parent > shared.txt
OUT=$(galactus delegate --agent codex "cat:shared.txt" 2>/dev/null)
echo rc=$?
echo "out=$OUT"
galactus delegate --agent codex fail > /dev/null 2> err.txt
echo fail_rc=$?
echo "fail_msg=$(tr '\n' ' ' < err.txt)"
galactus delegate --agent antigravity say:x > /dev/null 2>&1
echo noaccount_rc=$?
`)
	if field(out, "rc") != "0" || !strings.Contains(field(out, "out"), "from-the-parent") {
		t.Fatalf("`galactus delegate` did not return the delegate's answer about the parent's uncommitted file: %s", out)
	}
	if field(out, "fail_rc") != "69" || !strings.Contains(field(out, "fail_msg"), "delegate") {
		t.Errorf("a delegate whose turn fails: %s", out)
	}
	if field(out, "noaccount_rc") != "69" {
		t.Errorf("a delegate of a kind without an account: %s", out)
	}

	var all []core.Session
	c.call("GET", "/sessions?project="+p.ID, nil, &all)
	delegates := 0
	for _, d := range all {
		if d.ID == se.ID {
			continue
		}
		delegates++
		if d.Agent != core.AgentCodex || d.State != core.SessionClosed || !strings.HasPrefix(d.Title, "delegate:") ||
			d.HandoffFrom != "" || d.Checkout() != se.ID || d.Branch != c.session(se.ID).Branch {
			t.Errorf("delegate session: %s", mustJSON(d))
		}
	}
	if delegates != 2 {
		t.Errorf("%d delegate sessions, want 2: %s", delegates, mustJSON(all))
	}
	// The working tree is still the parent's.
	if got := c.session(se.ID); got.State != core.SessionIdle {
		t.Errorf("the parent after delegating: %s", got.State)
	}
	if out := c.agentSh(se.ID, "cat shared.txt"); !strings.Contains(out, "from-the-parent") {
		t.Errorf("the parent's working tree after its delegates were closed: %s", out)
	}
}

// Work goes out only when its meaning was written down and an agent that did
// not build it has checked it (D134). The checker is the stand-in too: it
// obeys the user's words, which it is given.
func TestCheckedWork(t *testing.T) {
	s := newStack(t, Opts{})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "Checked", CreateRemote: true})
	se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
	c.waitSettled(se.ID, 0, turnTimeout)
	out, _ := shOutput(c.send(se.ID, shPrompt(`
seq 1 60 > big.txt; echo "- built" >> docs/STATUS.md; git add -A; git commit -q -m "feat: big"
galactus ship > o 2>&1; echo no_brief=$?; echo "no_brief_msg=$(tr '\n' ' ' < o)"
galactus brief --small "tiny" > /dev/null; galactus ship > o 2>&1; echo small=$?; echo "small_msg=$(tr '\n' ' ' < o)"
galactus brief --goal "Count to sixty" > o 2>&1; echo half=$?; echo "half_msg=$(tr '\n' ' ' < o)"
galactus brief --goal "Count to sixty" --expects "in order" --annoys "gaps" --example "line 7 => 7" > /dev/null; echo brief=$?
galactus ship > o 2>&1; echo unchecked=$?; echo "unchecked_msg=$(tr '\n' ' ' < o)"
rm -f o
galactus brief | sed -n 's/^account */account=/p'
galactus check > ../check.out 2>&1; echo check=$?; echo "check_msg=$(tr '\n' ' ' < ../check.out)"
galactus ship > /dev/null 2>&1; echo ship=$?
echo head=$(git rev-parse HEAD)
`)+" say:Verdict:_pass"))
	for key, want := range map[string]string{"no_brief": "2", "small": "2", "half": "2", "brief": "0", "unchecked": "2", "check": "0", "ship": "0"} {
		if field(out, key) != want {
			t.Errorf("%s exits %s, want %s", key, field(out, key), want)
		}
	}
	for key, want := range map[string]string{"no_brief_msg": "galactus brief", "small_msg": "no small change", "half_msg": "--expects", "unchecked_msg": "galactus check",
		"check_msg": "how you understood", "account": "claude"} {
		if !strings.Contains(field(out, key), want) {
			t.Errorf("%s: %q lacks %q", key, field(out, key), want)
		}
	}
	if t.Failed() {
		t.Log(out)
	}
	if got := s.gh.rev(p.GitHubRepo, "main"); got != field(out, "head") {
		t.Errorf("main is at %s", got)
	}
}

// The agent asks with pictures and ends its turn; the user's pick reaches it
// as the next message, so the work goes on without anybody writing to it.
func TestPickAPicture(t *testing.T) {
	s := newStack(t, Opts{})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "Pick"})
	se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
	c.waitSettled(se.ID, 0, turnTimeout)

	out := c.agentSh(se.ID, `
printf '\211PNG\r\n\032\n-desert' > desert.png
printf '\211PNG\r\n\032\n-forest' > forest.png
echo qid=$(galactus ask --no-wait --recommend Forest --option Desert --image desert.png --option Forest --image forest.png "Which look?")
`)
	qs := c.openQuestions(p.ID)
	if len(qs) != 1 || qs[0].ID != field(out, "qid") || len(qs[0].Images) != 2 || qs[0].Images[1].Name != "forest.png" {
		t.Fatalf("open questions: %s after %s", mustJSON(qs), out)
	}
	after := lastSeq(c.events(se.ID, 0))
	c.want(200, "GET", "/questions/"+qs[0].ID+"/images/forest.png", nil)
	c.want(200, "POST", "/questions/"+qs[0].ID+"/answer", map[string]string{"answer": "Forest"})
	evs := c.waitSettled(se.ID, after, turnTimeout)
	for _, e := range evs {
		if text := eventText(e); e.Kind == core.EventUser && strings.Contains(text, "Forest") && strings.Contains(text, "picture 2") {
			return
		}
	}
	t.Fatalf("the pick did not reach the agent:%s", describeEvents(evs))
}

// Checks for all projects, written in the console, stand between a session
// and the default branch; they run on a machine and the project changes them.
func TestChecksBeforeDelivery(t *testing.T) {
	s := newStack(t, Opts{})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	s.startHelper(c, "box")
	c.call("PUT", "/settings/checks", map[string]any{"checks": []core.DeliveryCheck{
		{Name: "count", Run: "echo counting on a machine; test $(wc -l < list.txt) = 3", If: "list.txt"},
		{Name: "other", Run: "false", If: "not-there.txt"},
	}}, nil)
	p := c.createProject(core.CreateProject{Name: "Strict", CreateRemote: true})
	se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
	c.waitSettled(se.ID, 0, turnTimeout)
	out := c.agentSh(se.ID, `
galactus brief --small "a test" > /dev/null
git rm -q --ignore-unmatch flake.nix flake.lock .envrc
seq 2 > list.txt; git add -A; git commit -q -m "feat: a list"
touch left.txt; galactus ship > ../o 2>&1; echo dirty=$?; rm left.txt
galactus ship > ../o 2>&1; echo short=$?; echo "short_msg=$(tr '\n' ' ' < ../o)"
seq 3 > list.txt; git commit -q -am "fix: the list"
galactus ship > ../o 2>&1; echo right=$?; echo "right_msg=$(tr '\n' ' ' < ../o)"
echo head=$(git rev-parse HEAD)
echo '{"checks": {"count": false, "mine": {"run": "test -f list.txt"}}}' > galactus.json
seq 9 > list.txt; git add -A; git commit -q -m "feat: a longer list"
galactus ship > ../o 2>&1; echo own=$?; echo "own_msg=$(tr '\n' ' ' < ../o)"
echo last=$(git rev-parse HEAD)
`)
	for key, want := range map[string]string{"dirty": "2", "short": "2", "right": "0", "own": "0"} {
		if field(out, key) != want {
			t.Errorf("%s exits %s, want %s", key, field(out, key), want)
		}
	}
	for key, want := range map[string]string{"short_msg": "counting on a machine", "right_msg": "check passed: count (box", "own_msg": "count is switched off; mine is new"} {
		if !strings.Contains(field(out, key), want) {
			t.Errorf("%s: %q lacks %q", key, field(out, key), want)
		}
	}
	if t.Failed() {
		t.Log(out)
	}
	if got := s.gh.rev(p.GitHubRepo, "main"); got != field(out, "last") {
		t.Errorf("main is at %s", got)
	}
	var have struct{ Checks []core.ProjectCheck }
	c.call("GET", "/projects/"+p.ID+"/checks", nil, &have)
	if len(have.Checks) != 3 || !have.Checks[0].Off || !have.Checks[1].Applies || have.Checks[2].Applies {
		t.Errorf("%+v", have.Checks)
	}
	told := false
	for _, e := range c.events(se.ID, 0) {
		told = told || strings.Contains(string(e.Data), "changed the project's checks: count is switched off")
	}
	if !told {
		t.Error("the conversation does not say that a check was switched off")
	}
}

// Rules written in the console are in front of the agents of a new session and,
// from its next turn, of one that was open already.
func TestRulesForAllProjects(t *testing.T) {
	s := newStack(t, Opts{})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "One"})
	q := c.createProject(core.CreateProject{Name: "Two"})
	open := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
	c.waitSettled(open.ID, 0, turnTimeout)
	// The fake agent runs the shell itself, so its own command line names the
	// file it was given.
	const read = `cat "$(tr '\0' '\n' < /proc/$PPID/cmdline | grep claude-instructions)" > ../i; echo rules=$(grep -c "British spelling" ../i)`
	if out := c.agentSh(open.ID, read); field(out, "rules") != "0" {
		t.Fatalf("before: %s", out)
	}
	c.want(400, "PUT", "/settings/rules", map[string]string{"repository": "nonsense"})
	c.call("PUT", "/settings/rules", map[string]string{"text": "British spelling."}, nil)
	if out := c.agentSh(open.ID, read); field(out, "rules") != "1" {
		t.Errorf("the open session: %s", out)
	}
	fresh := c.startSession(core.StartSession{ProjectID: q.ID, Prompt: "say:ready"})
	c.waitSettled(fresh.ID, 0, turnTimeout)
	if out := c.agentSh(fresh.ID, read); field(out, "rules") != "1" {
		t.Errorf("a new session: %s", out)
	}
}
