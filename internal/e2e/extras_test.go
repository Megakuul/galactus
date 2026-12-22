package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/megakuul/galactus/internal/core"
)

// terminal is a terminal WebSocket of the API, as the UI's terminal view
// opens it.
type terminal struct {
	t    *testing.T
	conn *websocket.Conn
	seen bytes.Buffer
}

func (c *Client) openTerminal(path string) *terminal {
	c.s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), httpTimeout)
	defer cancel()
	conn, res, err := websocket.Dial(ctx, "ws://"+strings.TrimPrefix(c.s.origin, "http://")+"/api/v1"+path, &websocket.DialOptions{
		HTTPClient: c.hc,
		HTTPHeader: http.Header{"Origin": {c.s.origin}, "Sec-Fetch-Site": {"same-origin"}, "Sec-Fetch-Mode": {"websocket"}, "Sec-Fetch-Dest": {"empty"}},
	})
	if err != nil {
		status := 0
		if res != nil {
			status = res.StatusCode
		}
		c.s.t.Fatalf("terminal %s: %v (status %d)", path, err, status)
	}
	conn.SetReadLimit(1 << 20)
	t := &terminal{t: c.s.t, conn: conn}
	c.s.onClose(func() { conn.CloseNow() })
	return t
}

// expect reads until the terminal has printed want.
func (t *terminal) expect(want string, timeout time.Duration) {
	t.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for !strings.Contains(t.seen.String(), want) {
		_, b, err := t.conn.Read(ctx)
		if err != nil {
			t.t.Fatalf("terminal: waiting for %q: %v; seen so far: %q", want, err, t.seen.String())
		}
		t.seen.Write(b)
	}
}

func (t *terminal) typeLine(s string) {
	t.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := t.conn.Write(ctx, websocket.MessageBinary, []byte(s+"\r")); err != nil {
		t.t.Fatalf("terminal: typing: %v", err)
	}
}

// waitClosed waits for the server to end the terminal.
func (t *terminal) waitClosed(timeout time.Duration) {
	t.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for {
		_, b, err := t.conn.Read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				t.t.Fatalf("terminal did not close within %v; seen: %q", timeout, t.seen.String())
			}
			return
		}
		t.seen.Write(b)
	}
}

// The very first thing a real user does after the passkey: log an agent CLI
// in through the terminal in the browser. The login made there must be the
// one sessions run with.
func TestAccountLoginAndTerminal(t *testing.T) {
	for _, kind := range []core.AgentKind{core.AgentClaude, core.AgentCodex} {
		t.Run(string(kind), func(t *testing.T) {
			s := newStack(t, Opts{Sandbox: haveBwrap})
			c := s.login()
			acct := c.addAccount(kind, "mine")
			p := c.createProject(core.CreateProject{Name: "Login", DefaultAgent: kind})

			term := c.openTerminal("/accounts/" + acct.ID + "/login?cols=100&rows=30")
			term.expect("paste the code here", 20*time.Second)
			term.typeLine("code-from-the-browser")
			term.expect("Login successful", 20*time.Second)
			term.waitClosed(20 * time.Second)

			// A session on that account runs with that login.
			se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "token"})
			evs := c.waitSettled(se.ID, 0, turnTimeout)
			got := ""
			for _, e := range evs {
				if e.Kind == core.EventAssistant && strings.HasPrefix(eventText(e), "token=") {
					got = strings.TrimPrefix(eventText(e), "token=")
				}
			}
			if got != "code-from-the-browser" {
				t.Errorf("the session's CLI sees login %q, the user logged in with %q:%s", got, "code-from-the-browser", describeEvents(evs))
			}

			// The escape hatch (R1.4): the CLI's own interface on the same
			// conversation, in the browser.
			ref := c.session(se.ID).AgentRef
			att := c.openTerminal("/sessions/" + se.ID + "/terminal?cols=100&rows=30")
			att.expect("INTERACTIVE session="+ref, 20*time.Second)
			att.typeLine("typed in the terminal")
			att.expect("recorded turn 2", 20*time.Second)
			att.typeLine("exit")
			att.expect("bye", 20*time.Second)
			att.waitClosed(20 * time.Second)

			// Afterwards the headless session goes on, on the conversation
			// the terminal added to.
			evs = c.send(se.ID, "say:back_to_headless")
			said := false
			for _, e := range evs {
				if e.Kind == core.EventAssistant && eventText(e) == "back to headless" {
					said = true
				}
			}
			if !said || c.session(se.ID).State != core.SessionIdle {
				t.Errorf("the session after a terminal was attached and closed:%s", describeEvents(evs))
			}
			if c.session(se.ID).AgentRef != ref {
				t.Errorf("the conversation changed after the terminal: %s -> %s", ref, c.session(se.ID).AgentRef)
			}

			// Not without a login.
			anon := s.newClient()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			conn, res, err := websocket.Dial(ctx, "ws://"+s.webAddr+"/api/v1/sessions/"+se.ID+"/terminal", &websocket.DialOptions{
				HTTPClient: anon.hc, HTTPHeader: http.Header{"Origin": {s.origin}},
			})
			if err == nil {
				conn.CloseNow()
				t.Errorf("a terminal opened without a login")
			} else if res == nil || (res.StatusCode != 401 && res.StatusCode != 403 && res.StatusCode != 421) {
				t.Errorf("terminal without a login: %v", err)
			}
		})
	}
}

// Smaller things of a session's life that the UI offers on its first screen.
func TestSessionLife(t *testing.T) {
	s := newStack(t, Opts{Sandbox: haveBwrap})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "Life", CreateRemote: true})
	other := c.createProject(core.CreateProject{Name: "Other"})

	// An idea written down first, started later.
	var idea core.Idea
	c.call("POST", "/ideas", map[string]string{"project_id": p.ID, "text": "say:from_the_idea"}, &idea)
	var se core.Session
	c.call("POST", "/ideas/"+idea.ID+"/start", map[string]string{"project_id": p.ID}, &se)
	evs := c.waitSettled(se.ID, 0, turnTimeout)
	found := false
	for _, e := range evs {
		if e.Kind == core.EventAssistant && eventText(e) == "from the idea" {
			found = true
		}
	}
	if !found || se.ProjectID != p.ID {
		t.Errorf("a session started from an idea:%s", describeEvents(evs))
	}
	var ideas []core.Idea
	c.call("GET", "/ideas?project="+p.ID+"&unassigned=1", nil, &ideas)
	if len(ideas) != 0 {
		t.Errorf("the started idea is still listed as unassigned: %s", mustJSON(ideas))
	}

	// A file handed to the agent.
	var up struct {
		Path string `json:"path"`
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	res, err := c.request(t.Context(), "POST", "/sessions/"+se.ID+"/files?name=spec.txt", []byte("the specification\n"), map[string]string{"Content-Type": "text/plain"})
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&up) != nil || up.Path == "" || up.Size != 18 {
		t.Fatalf("upload: status %d: %+v", res.StatusCode, up)
	}
	if out := c.agentSh(se.ID, "cat "+up.Path+"; git status --porcelain | wc -l | sed 's/^/dirty=/'"); !strings.Contains(out, "the specification") {
		t.Errorf("the agent cannot read the uploaded file at %s: %s", up.Path, out)
	} else if field(out, "dirty") != "0" {
		t.Errorf("the uploaded file shows up as a change in the working tree: %s", out)
	}

	// Messages sent while the agent works wait their turn, in order.
	after := lastSeq(c.events(se.ID, 0))
	c.call("POST", "/sessions/"+se.ID+"/messages", map[string]any{"text": "say:first quiet:600"}, nil)
	c.call("POST", "/sessions/"+se.ID+"/messages", map[string]any{"text": "say:second"}, nil)
	c.call("POST", "/sessions/"+se.ID+"/messages", map[string]any{"text": "say:third"}, nil)
	var all []core.Event
	c.await("the three queued messages to be answered", turnTimeout, func() (bool, string) {
		all = c.events(se.ID, after)
		// The record says idle a moment before the event about it is stored.
		told := len(all) > 0 && slices.ContainsFunc(all, func(e core.Event) bool { d, ok := eventState(e); return ok && d.State == core.SessionIdle })
		return countKind(all, core.EventAssistant) == 3 && told && c.session(se.ID).State == core.SessionIdle, describeEvents(all)
	})
	var texts []string
	idles := 0
	for _, e := range all {
		if e.Kind == core.EventAssistant {
			texts = append(texts, eventText(e))
		}
		if d, ok := eventState(e); ok && d.State == core.SessionIdle {
			idles++
		}
	}
	if strings.Join(texts, ",") != "first,second,third" {
		t.Errorf("queued messages were answered as %q", texts)
	}
	if idles != 1 {
		t.Errorf("the session went idle %d times between three queued messages, want once at the end:%s", idles, describeEvents(all))
	}
	if q := c.session(se.ID).QueuedMessages; q != 0 {
		t.Errorf("queued_messages is %d after the queue drained", q)
	}

	// Lists.
	var list []core.Session
	c.call("GET", "/sessions?project="+p.ID, nil, &list)
	if len(list) != 1 || list[0].ID != se.ID {
		t.Errorf("GET /sessions?project=: %s", mustJSON(list))
	}
	c.call("GET", "/sessions?project="+other.ID, nil, &list)
	if len(list) != 0 {
		t.Errorf("sessions of another project: %s", mustJSON(list))
	}

	// Work that is not on GitHub is not thrown away by closing.
	out := c.agentSh(se.ID, `echo precious > precious.txt; echo "# Status" > docs/STATUS.md; git add -A; git commit -q -m precious; pwd | sed 's/^/dir=/'`)
	dir := field(out, "dir")
	c.await("the commit to be pushed after the turn", turnTimeout, func() (bool, string) {
		return s.gh.rev(p.GitHubRepo, c.session(se.ID).Branch) != "", describeEvents(c.events(se.ID, after))
	})
	c.want(200, "POST", "/sessions/"+se.ID+"/close", nil)
	if st := c.session(se.ID).State; st != core.SessionClosed {
		t.Fatalf("state after close: %s", st)
	}
	branch := c.session(se.ID).Branch
	onGitHub := s.gh.rev(p.GitHubRepo, branch) != ""
	_, statErr := os.Stat(dir)
	if !onGitHub && statErr != nil {
		t.Errorf("closing the session removed its working tree (%s) although its commit was never pushed (branch %s is not on GitHub): the work is gone", dir, branch)
	}
	t.Logf("after close: branch on GitHub: %v, working tree kept: %v", onGitHub, statErr == nil)

	// A closed session can be deleted, and only a closed one.
	c.want(200, "DELETE", "/sessions/"+se.ID, nil)
	c.want(404, "GET", "/sessions/"+se.ID, nil)
	live := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
	c.waitSettled(live.ID, 0, turnTimeout)
	c.want(409, "DELETE", "/sessions/"+live.ID, nil)
}
