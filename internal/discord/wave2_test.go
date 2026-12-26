package discord

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dg "github.com/bwmarrin/discordgo"

	"github.com/megakuul/galactus/internal/core"
)

func (h *harness) respContent() string {
	h.t.Helper()
	r := h.api.lastResponse()
	if r == nil || r.Data == nil {
		return ""
	}
	return r.Data.Content
}

func (h *harness) lastWebEdit() string {
	h.t.Helper()
	h.api.mu.Lock()
	defer h.api.mu.Unlock()
	if len(h.api.webEdits) == 0 || h.api.webEdits[len(h.api.webEdits)-1].Content == nil {
		return ""
	}
	return *h.api.webEdits[len(h.api.webEdits)-1].Content
}

func (h *harness) lastIn(ch string) sentMsg {
	h.t.Helper()
	msgs := h.api.msgsIn(ch)
	if len(msgs) == 0 {
		h.t.Fatalf("no messages in %s", ch)
	}
	return *msgs[len(msgs)-1]
}

func pinged(m sentMsg) bool {
	return m.Mentions != nil && slices.Contains(m.Mentions.Users, testUser)
}

// silent reports a message that makes no device notify.
func silent(m sentMsg) bool {
	return !pinged(m) && !strings.Contains(m.Content, "<@") && m.Flags&dg.MessageFlagsSuppressNotifications != 0
}

// ------------------------------------------------------- contract catch-up

func TestProjectTopic(t *testing.T) {
	h := newHarness(t)
	h.sync()
	ctx := context.Background()

	// A new project gets its channel at once, not at the next reconcile.
	p4 := core.Project{ID: "proj4", Slug: "kite", Name: "Kite"}
	h.projects.projects = append(h.projects.projects, p4)
	h.bot.handleBus(ctx, core.Message{Topic: core.TopicProject, Payload: &p4})
	ch := h.kv(nsProjectChan, "proj4")
	if ch == "" {
		t.Fatal("no channel for the new project")
	}

	// Archived: marked once, also across a restart and a reconcile.
	p1 := h.projects.projects[0]
	p1.Archived = true
	h.projects.projects[0] = p1
	h.bot.handleBus(ctx, core.Message{Topic: core.TopicProject, Payload: p1})
	c1 := h.kv(nsProjectChan, "proj1")
	if top := h.api.channels[c1].Topic; !strings.HasPrefix(top, archivedPrefix) || !strings.Contains(top, projectMarker("proj1")) {
		t.Fatalf("topic = %q", top)
	}
	notices := func() int {
		n := 0
		for _, m := range h.api.msgsIn(c1) {
			n += strings.Count(m.Content, "Project archived")
		}
		return n
	}
	h.bot.handleBus(ctx, core.Message{Topic: core.TopicProject, Payload: p1})
	h.bot = h.newBot()
	h.sync()
	if n := notices(); n != 1 {
		t.Fatalf("%d archive notices", n)
	}
	if h.kv(nsProjectChan, "proj1") != c1 {
		t.Fatal("archived project's channel was dropped")
	}

	// Unarchived: the mark goes again.
	p1.Archived = false
	h.projects.projects[0] = p1
	h.bot.handleBus(ctx, core.Message{Topic: core.TopicProject, Payload: p1})
	if top := h.api.channels[c1].Topic; strings.HasPrefix(top, archivedPrefix) || h.kv(nsArchived, "proj1") != "" {
		t.Fatalf("still marked: %q", top)
	}
}

func TestDeltaIgnoredAndLimitUntil(t *testing.T) {
	h := newHarness(t)
	h.sync()
	ctx := context.Background()
	h.bot.handleBus(ctx, ev("s1", 1, core.EventState, map[string]string{"state": "running"}))
	h.bot.handleBus(ctx, ev("s1", 0, core.EventDelta, map[string]any{"text": "partial words"}))
	h.bot.handleBus(ctx, ev("s1", 2, core.EventAssistant, map[string]string{"text": "Complete answer."}))
	h.bot.handleBus(ctx, ev("s1", 0, core.EventDelta, map[string]any{"text": "trailing piece"}))
	h.bot.handleBus(ctx, ev("s1", 3, core.EventState, map[string]string{"state": "idle"}))
	th := h.kv(nsSessionThread, "s1")
	var all string
	for _, m := range h.api.msgsIn(th) {
		all += m.Content + "\n"
	}
	if strings.Contains(all, "partial") || strings.Contains(all, "trailing") || strings.Count(all, "Complete answer.") != 1 {
		t.Fatalf("posts = %q", all)
	}

	until := h.now().Add(90 * time.Minute)
	h.bot.handleBus(ctx, ev("s1", 4, core.EventState, map[string]string{"state": "running"}))
	h.bot.handleBus(ctx, ev("s1", 5, core.EventState, map[string]any{"state": "limited", "detail": "x", "until": until.Format(time.RFC3339)}))
	if c := h.lastIn(th).Content; !strings.Contains(c, fmt.Sprintf("<t:%d:R>", until.Unix())) {
		t.Fatalf("limited post = %q", c)
	}

	// Without "until", Session.LimitedUntil from the state topic is used.
	until2 := h.now().Add(3 * time.Hour)
	h.bot.handleBus(ctx, ev("s1", 6, core.EventState, map[string]string{"state": "running"}))
	h.bot.handleBus(ctx, core.Message{Topic: core.TopicSessionState, Payload: core.Session{ID: "s1", State: core.SessionLimited, LimitedUntil: until2}})
	if c := h.lastIn(th).Content; !strings.Contains(c, fmt.Sprintf("<t:%d:R>", until2.Unix())) {
		t.Fatalf("limited post = %q", c)
	}
}

// ------------------------------------------------------- sessions, accounts

func TestNewSession(t *testing.T) {
	h := newHarness(t)
	h.sync()
	h.bot.onInteraction(h.command(h.kv(nsMeta, "inbox"), "new", opt("project", "rocket"), opt("prompt", "Add a launch pad\nwith lights"), opt("agent", "antigravity")))
	if len(h.sessions.started) != 1 {
		t.Fatal("no session started")
	}
	st := h.sessions.started[0]
	if st.ProjectID != "proj1" || st.Agent != core.AgentAntigravity || st.Title != "Add a launch pad" || st.Prompt != "Add a launch pad\nwith lights" {
		t.Fatalf("start = %+v", st)
	}
	if r := h.api.responses[0]; r.Type != dg.InteractionResponseDeferredChannelMessageWithSource {
		t.Fatalf("not deferred: %v", r.Type)
	}
	if c := h.lastWebEdit(); !strings.Contains(c, "<#th-") || !strings.Contains(c, "antigravity") {
		t.Fatalf("reply = %q", c)
	}

	h.bot.onInteraction(h.command("x", "new", opt("project", "old"), opt("prompt", "x")))
	if !strings.Contains(h.respContent(), "archived") || len(h.sessions.started) != 1 {
		t.Fatal("started a session in an archived project")
	}
}

func TestNoAccountTellsWhenAndReminds(t *testing.T) {
	h := newHarness(t)
	h.sync()
	ctx := context.Background()
	until := h.now().Add(2 * time.Hour)
	h.sessions.startErr = fmt.Errorf("start: %w", &core.NoAccountError{Provider: core.AgentClaude, Until: until})
	h.bot.onInteraction(h.command("x", "new", opt("project", "rocket"), opt("prompt", "go")))
	c := h.lastWebEdit()
	if !strings.Contains(c, fmt.Sprintf("<t:%d:R>", until.Unix())) || !strings.Contains(c, "ping you") {
		t.Fatalf("reply = %q", c)
	}

	// The reminder survives a restart and fires once, in the project channel.
	h.bot = h.newBot()
	ch := h.kv(nsProjectChan, "proj1")
	before := len(h.api.msgsIn(ch))
	h.bot.timers(ctx)
	if len(h.api.msgsIn(ch)) != before {
		t.Fatal("reminder fired early")
	}
	h.advance(2*time.Hour + time.Minute)
	h.bot.timers(ctx)
	h.bot.timers(ctx)
	msgs := h.api.msgsIn(ch)
	if len(msgs) != before+1 || !strings.Contains(msgs[len(msgs)-1].Content, "claude account has usage again") || !pinged(*msgs[len(msgs)-1]) {
		t.Fatalf("reminder posts: %d", len(msgs)-before)
	}

	// The Start button on an idea says the same.
	h.sessions.startErr = &core.NoAccountError{Provider: core.AgentCodex}
	h.bot.onMessage(h.userMsg(ch, "an idea"))
	offer := h.lastIn(ch)
	h.bot.onInteraction(h.componentClick(offer.ID, ch, customIDs(offer.Comps)[0]))
	if f := h.api.followups[len(h.api.followups)-1].Content; !strings.Contains(f, "no enabled codex account") {
		t.Fatalf("followup = %q", f)
	}
}

func TestHandoffAndUsage(t *testing.T) {
	h := newHarness(t)
	h.sync()
	ctx := context.Background()
	th, _ := h.bot.ensureThread(ctx, h.sessions.sessions["s1"])
	h.bot.onInteraction(h.command(th, "handoff", opt("account", "acc2")))
	if !slices.Equal(h.sessions.handoffs, []string{"s1>acc2"}) {
		t.Fatalf("handoffs = %v", h.sessions.handoffs)
	}
	if c := h.lastWebEdit(); !strings.Contains(c, "google") || !strings.Contains(c, "<#th-") {
		t.Fatalf("reply = %q", c)
	}
	h.bot.onInteraction(h.command(h.kv(nsMeta, "inbox"), "handoff", opt("account", "acc2")))
	if !strings.Contains(h.respContent(), "session thread") {
		t.Fatalf("handoff outside a thread: %q", h.respContent())
	}

	h.bot.onInteraction(h.command(th, "usage"))
	u := h.respContent()
	for _, want := range []string{"personal", "(claude)", "window 42%", "week ?", "google", "(antigravity)", "limited until"} {
		if !strings.Contains(u, want) {
			t.Fatalf("usage lacks %q:\n%s", want, u)
		}
	}

	ac := h.command(th, "handoff", &dg.ApplicationCommandInteractionDataOption{Name: "account", Value: "goo", Focused: true})
	ac.Type = dg.InteractionApplicationCommandAutocomplete
	h.bot.onInteraction(ac)
	if r := h.api.lastResponse(); len(r.Data.Choices) != 1 || r.Data.Choices[0].Value != "acc2" {
		t.Fatalf("autocomplete = %+v", r.Data.Choices)
	}
}

// ------------------------------------------------------------ deployments

func depMsg(d core.Deployment) core.Message {
	return core.Message{Topic: core.TopicDeployment, Payload: d}
}

func TestDeploymentNotices(t *testing.T) {
	h := newHarness(t)
	h.sync()
	ctx := context.Background()
	th, _ := h.bot.ensureThread(ctx, h.sessions.sessions["s1"])
	d := core.Deployment{ID: "d1", ProjectID: "proj1", ClusterID: "c1", SessionID: "s1", Commit: "abcdef1234", State: core.DeployPending}
	before := len(h.api.msgsIn(th))
	for _, s := range []core.DeploymentState{core.DeployPending, core.DeployBuilding, core.DeployActivating, core.DeployLive, core.DeployLive} {
		d.State = s
		h.bot.handleBus(ctx, depMsg(d))
	}
	h.bot = h.newBot() // restart: nothing again
	h.bot.handleBus(ctx, depMsg(d))
	msgs := h.api.msgsIn(th)[before:]
	if len(msgs) != 2 {
		t.Fatalf("%d posts", len(msgs))
	}
	if c := msgs[0].Content; !strings.Contains(c, "started") || !strings.Contains(c, "**staging**") || !strings.Contains(c, "`abcdef1`") || !silent(*msgs[0]) {
		t.Fatalf("start = %+v", msgs[0])
	}
	if c := msgs[1].Content; !strings.Contains(c, "is live") || !silent(*msgs[1]) {
		t.Fatalf("live = %+v", msgs[1])
	}

	// Outside a session: project channel.
	ch := h.kv(nsProjectChan, "proj1")
	h.bot.handleBus(ctx, depMsg(core.Deployment{ID: "d2", ProjectID: "proj1", ClusterID: "c2", Commit: "fedcba9876", State: core.DeployFailed, Error: "health check failed: 502"}))
	m := h.lastIn(ch)
	if !strings.Contains(m.Content, "failed: health check failed: 502") || !strings.Contains(m.Content, "**prod**") || !pinged(m) {
		t.Fatalf("failed = %+v", m)
	}
	h.bot.handleBus(ctx, depMsg(core.Deployment{ID: "d3", ProjectID: "proj1", ClusterID: "c2", Commit: "1111111aaa", State: core.DeployRolledBack}))
	if m := h.lastIn(ch); !strings.Contains(m.Content, "rolled back to `1111111`") || !pinged(m) {
		t.Fatalf("rolled back = %+v", m)
	}

	// Disabled: nothing.
	h.noDeploy = true
	h.bot = h.newBot()
	n := h.api.calls()
	h.bot.handleBus(ctx, depMsg(core.Deployment{ID: "d4", ProjectID: "proj1", ClusterID: "c1", State: core.DeployLive}))
	if h.api.calls() != n {
		t.Fatal("posted without Deployments")
	}
	h.bot.onInteraction(h.command(ch, "clusters"))
	if !strings.Contains(h.respContent(), "not configured") {
		t.Fatalf("clusters without Deployments: %q", h.respContent())
	}
}

func confirmToken(t *testing.T, r *dg.InteractionResponse) string {
	t.Helper()
	ids := customIDs(r.Data.Components)
	if len(ids) != 2 || !strings.HasPrefix(ids[0], cidConfirm) || !strings.HasPrefix(ids[1], cidCancel) {
		t.Fatalf("confirm components = %v", ids)
	}
	return strings.TrimPrefix(ids[0], cidConfirm)
}

func TestDeployCommand(t *testing.T) {
	h := newHarness(t)
	h.sync()
	ch := h.kv(nsProjectChan, "proj1")

	// Confirmed, it deploys the default branch tip, as the user.
	h.bot.onInteraction(h.command(ch, "deploy", opt("cluster", "staging")))
	if len(h.deploys.requests) != 0 {
		t.Fatal("deployed without confirmation")
	}
	h.bot.onInteraction(h.componentClick("eph", ch, cidConfirm+confirmToken(t, h.api.lastResponse())))
	if len(h.deploys.requests) != 1 || !reflect.DeepEqual(h.deploys.requests[0], core.DeployRequest{ProjectID: "proj1", Cluster: "c1"}) {
		t.Fatalf("requests = %+v", h.deploys.requests)
	}
	if c := h.lastWebEdit(); !strings.Contains(c, "Deploying `0123456`") || !strings.Contains(c, "<#"+ch+">") {
		t.Fatalf("reply = %q", c)
	}

	// The question shows project, cluster and commit.
	h.deploys.deps = append(h.deploys.deps, core.Deployment{ID: "old", ProjectID: "proj1", ClusterID: "c2", Commit: "9999999abc", State: core.DeployLive})
	h.bot.onInteraction(h.command(h.kv(nsMeta, "inbox"), "deploy", opt("cluster", "prod"), opt("project", "rocket")))
	r := h.api.lastResponse()
	if len(h.deploys.requests) != 1 {
		t.Fatal("deployed without confirmation")
	}
	if r.Data.Flags&dg.MessageFlagsEphemeral == 0 {
		t.Fatal("confirmation is not ephemeral")
	}
	for _, want := range []string{"Rocket", "**prod**", "tip of `main`", "live now: `9999999`", "expires"} {
		if !strings.Contains(r.Data.Content, want) {
			t.Fatalf("confirmation lacks %q: %q", want, r.Data.Content)
		}
	}
	token := confirmToken(t, r)
	click := func(cid, user string) {
		i := h.componentClick("eph", ch, cid)
		i.Member.User.ID = user
		// Past the gate on purpose: the binding is the second line of defence.
		h.bot.handleInteraction(i)
	}

	// Someone else (if the gate ever let them through) cannot confirm.
	click(cidConfirm+token, "intruder")
	if len(h.deploys.requests) != 1 || !strings.Contains(h.respContent(), "someone else") {
		t.Fatalf("foreign click: %d requests, %q", len(h.deploys.requests), h.respContent())
	}

	// After a restart the user's click still works, once.
	h.bot = h.newBot()
	click(cidConfirm+token, testUser)
	if len(h.deploys.requests) != 2 || h.deploys.requests[1].Cluster != "c2" || h.deploys.requests[1].ProjectID != "proj1" {
		t.Fatalf("requests = %+v", h.deploys.requests)
	}
	if e := h.api.webEdits[len(h.api.webEdits)-1]; e.Components == nil || len(*e.Components) != 0 {
		t.Fatal("buttons not removed")
	}
	click(cidConfirm+token, testUser)
	if len(h.deploys.requests) != 2 || !strings.Contains(h.respContent(), "already used") {
		t.Fatalf("second click: %d requests, %q", len(h.deploys.requests), h.respContent())
	}

	// Expired.
	h.bot.onInteraction(h.command(ch, "deploy", opt("cluster", "prod")))
	token = confirmToken(t, h.api.lastResponse())
	h.advance(confirmTTL + time.Second)
	click(cidConfirm+token, testUser)
	if len(h.deploys.requests) != 2 || !strings.Contains(h.respContent(), "expired") {
		t.Fatalf("expired click: %d requests, %q", len(h.deploys.requests), h.respContent())
	}

	// Cancelled.
	h.bot.onInteraction(h.command(ch, "deploy", opt("cluster", "prod")))
	token = confirmToken(t, h.api.lastResponse())
	click(cidCancel+token, testUser)
	click(cidConfirm+token, testUser)
	if len(h.deploys.requests) != 2 {
		t.Fatal("cancelled deployment ran")
	}

	// Pruning removes stale confirmations.
	h.bot.onInteraction(h.command(ch, "deploy", opt("cluster", "prod")))
	h.advance(confirmTTL + time.Second)
	h.sync()
	if n := len(h.store.kv[nsConfirm]); n != 0 {
		t.Fatalf("%d confirmations left", n)
	}

	// Unknown cluster and no project context.
	h.bot.onInteraction(h.command(ch, "deploy", opt("cluster", "nope")))
	if !strings.Contains(h.respContent(), "Unknown cluster") {
		t.Fatal(h.respContent())
	}
	h.bot.onInteraction(h.command(h.kv(nsMeta, "inbox"), "deploy", opt("cluster", "staging")))
	if !strings.Contains(h.respContent(), "name a project") {
		t.Fatal(h.respContent())
	}
}

func TestRollbackClustersDeployments(t *testing.T) {
	h := newHarness(t)
	h.sync()
	ch := h.kv(nsProjectChan, "proj1")
	h.bot.onInteraction(h.command(ch, "rollback", opt("cluster", "staging"), opt("project", "rocket")))
	if !strings.Contains(h.respContent(), "Nothing to roll back") {
		t.Fatal(h.respContent())
	}
	h.deploys.deps = []core.Deployment{
		{ID: "x2", ProjectID: "proj1", ClusterID: "c1", Commit: "bbbbbbbbbb", State: core.DeployFailed, Error: "build failed\nlong log", StartedAt: h.now()},
		{ID: "x1", ProjectID: "proj1", ClusterID: "c1", Commit: "aaaaaaaaaa", State: core.DeployLive, StartedAt: h.now().Add(-time.Hour)},
	}
	h.bot.onInteraction(h.command(ch, "rollback", opt("cluster", "staging"), opt("project", "rocket")))
	r := h.api.lastResponse()
	if !strings.Contains(r.Data.Content, "`aaaaaaa`") {
		t.Fatalf("rollback confirmation = %q", r.Data.Content)
	}
	token := confirmToken(t, r)
	if len(h.deploys.rollbacks) != 0 {
		t.Fatal("rolled back without confirmation")
	}
	h.bot.onInteraction(h.componentClick("eph", ch, cidConfirm+token))
	if !slices.Equal(h.deploys.rollbacks, []string{"proj1/c1"}) {
		t.Fatalf("rollbacks = %v", h.deploys.rollbacks)
	}

	h.bot.onInteraction(h.command(ch, "clusters"))
	if c := h.respContent(); !strings.Contains(c, "**staging**") || !strings.Contains(c, "🔴 beta does not answer") || !strings.Contains(c, "`bbbbbbb`") {
		t.Fatalf("clusters = %q", c)
	}
	h.bot.onInteraction(h.command(ch, "deployments", opt("cluster", "staging")))
	if c := h.respContent(); !strings.Contains(c, "Deployments** (2)") || !strings.Contains(c, "build failed") || strings.Contains(c, "long log") {
		t.Fatalf("deployments = %q", c)
	}
	ac := h.command(ch, "deploy", &dg.ApplicationCommandInteractionDataOption{Name: "cluster", Value: "pro", Focused: true})
	ac.Type = dg.InteractionApplicationCommandAutocomplete
	h.bot.onInteraction(ac)
	if r := h.api.lastResponse(); len(r.Data.Choices) != 1 || r.Data.Choices[0].Value != "prod" {
		t.Fatalf("autocomplete = %+v", r.Data.Choices)
	}
}

// ------------------------------------------------------------ attachments

type cdn struct {
	srv  *httptest.Server
	hits atomic.Int32
}

func newCDN(t *testing.T) *cdn {
	c := &cdn{}
	c.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.hits.Add(1)
		switch r.URL.Path {
		case "/big":
			w.Write([]byte(strings.Repeat("x", maxAttachmentBytes+10)))
		case "/redirect":
			http.Redirect(w, r, "https://example.invalid/x", http.StatusFound)
		default:
			fmt.Fprintf(w, "content of %s", r.URL.Path)
		}
	}))
	t.Cleanup(c.srv.Close)
	return c
}

// withFileSessions makes Sessions offer AddFile and points downloads at c.
func (h *harness) withFileSessions(c *cdn) *fileSessions {
	fs := &fileSessions{fakeSessions: h.sessions, files: map[string]string{}}
	h.sessionsDep = fs
	h.bot = h.newBot()
	h.useCDN(c)
	return fs
}

func (h *harness) useCDN(c *cdn) {
	cl := c.srv.Client()
	cl.CheckRedirect = h.bot.downloadClient().CheckRedirect
	h.bot.http = cl
	h.bot.cdnHosts = []string{"127.0.0.1"}
}

func attach(m *dg.Message, name, url string, size int) *dg.Message {
	m.Attachments = append(m.Attachments, &dg.MessageAttachment{Filename: name, URL: url, Size: size})
	return m
}

func TestAttachmentsInThread(t *testing.T) {
	h := newHarness(t)
	c := newCDN(t)
	fs := h.withFileSessions(c)
	h.sync()
	th, _ := h.bot.ensureThread(context.Background(), h.sessions.sessions["s1"])

	m := h.userMsg(th, "see the plan")
	attach(m, "../../plan.txt", c.srv.URL+"/attachments/1/plan.txt?ex=1", 20)
	attach(m, "evil.txt", "https://evil.example/x", 5)
	attach(m, "huge.bin", c.srv.URL+"/huge", maxAttachmentBytes+1)
	attach(m, "big.bin", c.srv.URL+"/big", 10) // lies about its size
	attach(m, "r.txt", c.srv.URL+"/redirect", 10)
	h.bot.onMessage(m)
	if len(h.sessions.sent) != 1 {
		t.Fatalf("sent = %v", h.sessions.sent)
	}
	sent := h.sessions.sent[0]
	path := "/work/s1/.galactus/files/plan.txt"
	if !strings.Contains(sent, "attached file `"+path+"`") || strings.Contains(sent, "/attachments/1/plan.txt") {
		t.Fatalf("sent = %q", sent)
	}
	if fs.files[path] != "content of /attachments/1/plan.txt" {
		t.Fatalf("files = %v", fs.files)
	}
	for _, name := range []string{"evil.txt", "huge.bin", "big.bin", "r.txt"} {
		if !strings.Contains(sent, name+" could not be copied") {
			t.Fatalf("no note for %s in %q", name, sent)
		}
	}
	if len(fs.files) != 1 {
		t.Fatalf("refused files were added: %v", fs.files)
	}
	// plan.txt, big and the redirect hit the server; evil and huge did not.
	if n := c.hits.Load(); n != 3 {
		t.Fatalf("%d downloads", n)
	}

	// Without AddFile the URL is passed on.
	h2 := newHarness(t)
	h2.sync()
	th2, _ := h2.bot.ensureThread(context.Background(), h2.sessions.sessions["s1"])
	h2.bot.onMessage(attach(h2.userMsg(th2, "look"), "a.png", "https://cdn.discordapp.com/attachments/1/a.png", 3))
	if !slices.Equal(h2.sessions.sent, []string{"s1=look\nhttps://cdn.discordapp.com/attachments/1/a.png"}) {
		t.Fatalf("sent = %v", h2.sessions.sent)
	}
}

func TestIdeaAttachmentsOnStart(t *testing.T) {
	h := newHarness(t)
	c := newCDN(t)
	fs := h.withFileSessions(c)
	h.sync()
	ch := h.kv(nsProjectChan, "proj1")
	url := c.srv.URL + "/attachments/2/sketch.png"
	h.bot.onMessage(attach(h.userMsg(ch, "build this"), "sketch.png", url, 30))
	idea := h.inbox.ideas[0]
	if !strings.Contains(idea.Text, url) || h.kv(nsIdeaFiles, idea.ID) == "" {
		t.Fatalf("idea = %+v", idea)
	}
	if c.hits.Load() != 0 {
		t.Fatal("downloaded before a session exists")
	}
	offer := h.lastIn(ch)
	h.bot = h.newBot() // restart between capture and start
	h.useCDN(c)
	h.bot.onInteraction(h.componentClick(offer.ID, ch, customIDs(offer.Comps)[0]))
	if len(h.sessions.started) != 1 || h.sessions.started[0].Prompt != "" {
		t.Fatalf("started = %+v", h.sessions.started)
	}
	sid := h.inbox.idea(idea.ID).SessionID
	want := sid + "=build this\nattached file `/work/" + sid + "/.galactus/files/sketch.png`"
	if !slices.Equal(h.sessions.sent, []string{want}) {
		t.Fatalf("sent = %q, want %q", h.sessions.sent, want)
	}
	if len(fs.files) != 1 || h.kv(nsIdeaFiles, idea.ID) != "" {
		t.Fatalf("files = %v, ref kept = %q", fs.files, h.kv(nsIdeaFiles, idea.ID))
	}
}

// ------------------------------------------------------------------ digest

func TestDigest(t *testing.T) {
	h := newHarness(t)
	h.sync()
	ctx := context.Background()
	inbox := h.kv(nsMeta, "inbox")
	h.bot.onInteraction(h.command(inbox, "projects")) // last interaction: now
	h.advance(time.Hour)

	// Seen on the bus.
	h.bot.handleBus(ctx, ev("s1", 1, core.EventState, map[string]string{"state": "running"}))
	h.bot.handleBus(ctx, ev("s1", 2, core.EventAssistant, map[string]string{"text": "done"}))
	h.bot.handleBus(ctx, ev("s1", 3, core.EventState, map[string]string{"state": "idle"}))
	h.ask(core.Question{ID: "qd1", SessionID: "s1", ProjectID: "proj1", Text: "Colour?", AskedAt: h.now()})
	h.bot.handleBus(ctx, core.Message{Topic: core.TopicPullRequest, Payload: core.PullRequestOpened{ProjectID: "proj1", SessionID: "s1", OpenedAt: h.now(), PR: core.PullRequest{Number: 7, URL: "https://github.com/o/r/pull/7"}}})
	h.bot.handleBus(ctx, depMsg(core.Deployment{ID: "dg1", ProjectID: "proj2", ClusterID: "c1", Commit: "abcdef0000", State: core.DeployLive, EndedAt: h.now()}))
	// Not seen (bot offline): only in the stores.
	h.inbox.questions["qd2"] = core.Question{ID: "qd2", ProjectID: "proj2", Text: "Size?", AskedAt: h.now(), Answered: true, Answer: "L", AnsweredAt: h.now()}
	h.projects.opened = []core.PullRequestOpened{{ProjectID: "proj1", OpenedAt: h.now(), PR: core.PullRequest{Number: 7, URL: "https://github.com/o/r/pull/7"}}}
	// Too old to count.
	h.inbox.questions["qold"] = core.Question{ID: "qold", ProjectID: "proj2", Text: "Old?", AskedAt: h.now().Add(-2 * time.Hour)}
	h.advance(time.Minute)

	h.bot.onInteraction(h.command(inbox, "digest"))
	d := h.respContent()
	for _, want := range []string{"**Garden**", "**Rocket**", "1 turn completed in 1 session", "1 question asked, 0 answered", "1 question asked, 1 answered", "PR #7", "`abcdef0` → staging: live", "2 questions still open"} {
		if !strings.Contains(d, want) {
			t.Fatalf("digest lacks %q:\n%s", want, d)
		}
	}
	if strings.Count(d, "#7") != 1 {
		t.Fatalf("PR counted twice:\n%s", d)
	}
	// /digest itself counts as looking.
	h.advance(time.Minute)
	h.bot.onInteraction(h.command(inbox, "digest"))
	if !strings.Contains(h.respContent(), "Nothing happened") {
		t.Fatalf("second digest = %q", h.respContent())
	}
	h.bot.onInteraction(h.command(inbox, "digest", opt("hours", 2.0)))
	if !strings.Contains(h.respContent(), "**Rocket**") {
		t.Fatalf("digest with hours = %q", h.respContent())
	}
}

func TestHistoryIsCapped(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	for n := range maxHistEntries + 20 {
		h.bot.record(ctx, histEntry{Key: fmt.Sprintf("k%d", n), T: h.now().Add(time.Duration(n) * time.Second), Kind: histPR, ProjectID: "proj1", Text: strings.Repeat("x", 300)})
	}
	hist := h.bot.history(ctx)
	if len(hist) > maxHistEntries || len(h.kv(nsMeta, metaHistory)) > maxHistBytes {
		t.Fatalf("%d entries, %d bytes", len(hist), len(h.kv(nsMeta, metaHistory)))
	}
	if hist[len(hist)-1].Key != fmt.Sprintf("k%d", maxHistEntries+19) {
		t.Fatal("newest entry dropped")
	}
}

// ------------------------------------------------------------- quiet hours

func TestQuietHours(t *testing.T) {
	h := newHarness(t)
	h.sync()
	ctx := context.Background()
	inbox := h.kv(nsMeta, "inbox")
	h.bot.onInteraction(h.command(inbox, "quiet", opt("from", "22:00"), opt("to", "7:00"), opt("timezone", "Europe/Zurich")))
	if !strings.Contains(h.respContent(), "22:00 to 07:00 (Europe/Zurich)") {
		t.Fatal(h.respContent())
	}
	h.bot.onInteraction(h.command(inbox, "quiet", opt("from", "25:00"), opt("to", "7")))
	if !strings.Contains(h.respContent(), "not a time") {
		t.Fatal(h.respContent())
	}

	// Noon UTC = 13:00 in Zurich: not quiet. A restart keeps the setting.
	h.bot = h.newBot()
	rec := h.ask(core.Question{ID: "qday", SessionID: "s1", Text: "Day?"})
	if !pinged(h.api.msg(rec.last())) {
		t.Fatal("daytime question not pinged")
	}

	// 23:30 Zurich: posted, not pinged, queued. Production deploys too.
	h.advance(10*time.Hour + 30*time.Minute)
	rec = h.ask(core.Question{ID: "qn1", SessionID: "s1", ProjectID: "proj1", Text: "Night one?"})
	h.ask(core.Question{ID: "qn2", SessionID: "s1", Text: "Night two?"})
	m := h.api.msg(rec.last())
	if pinged(m) || !strings.Contains(m.Content, "<@"+testUser+">") {
		t.Fatalf("night question = %+v", m)
	}
	h.bot.handleBus(ctx, depMsg(core.Deployment{ID: "dq", ProjectID: "proj1", ClusterID: "c2", State: core.DeployFailed}))
	if pinged(h.lastIn(h.kv(nsProjectChan, "proj1"))) {
		t.Fatal("production notice pinged during quiet hours")
	}
	h.inbox.Answer(ctx, "qn2", "answered at night")
	h.bot.timers(ctx)
	before := len(h.api.msgsIn(inbox))

	// 07:05 Zurich: one ping with the open question and the night's digest.
	h.advance(7*time.Hour + 35*time.Minute)
	h.bot = h.newBot()
	h.bot.timers(ctx)
	h.bot.timers(ctx)
	msgs := h.api.msgsIn(inbox)[before:]
	if len(msgs) != 1 {
		t.Fatalf("%d morning posts", len(msgs))
	}
	mm := *msgs[0]
	if !pinged(mm) || !strings.Contains(mm.Content, "Night one?") || strings.Contains(mm.Content, "Night two?") ||
		!strings.Contains(mm.Content, "1 question waiting") || !strings.Contains(mm.Content, "/"+rec.ChannelID+"/"+rec.last()) {
		t.Fatalf("morning post = %q", mm.Content)
	}
	if !strings.Contains(mm.Content, "**Rocket**") {
		t.Fatalf("no digest in the morning post: %q", mm.Content)
	}
	if len(h.store.kv[nsQuietQueue]) != 0 {
		t.Fatal("queue not emptied")
	}
	rec = h.ask(core.Question{ID: "qmorning", SessionID: "s1", Text: "Morning?"})
	if !pinged(h.api.msg(rec.last())) {
		t.Fatal("not pinged after quiet hours")
	}

	h.bot.onInteraction(h.command(inbox, "quiet", opt("from", "off")))
	h.bot.onInteraction(h.command(inbox, "quiet"))
	if !strings.Contains(h.respContent(), "off") {
		t.Fatal(h.respContent())
	}
}

func TestQuietConfigWindows(t *testing.T) {
	q := quietConfig{From: 22 * 60, To: 7 * 60}
	at := func(h, m int) time.Time { return time.Date(2026, 1, 2, h, m, 0, 0, time.UTC) }
	for _, c := range []struct {
		t    time.Time
		want bool
	}{{at(21, 59), false}, {at(22, 0), true}, {at(3, 0), true}, {at(6, 59), true}, {at(7, 0), false}, {at(12, 0), false}} {
		if got := q.contains(c.t); got != c.want {
			t.Errorf("%v: %v", c.t, got)
		}
	}
	day := quietConfig{From: 13 * 60, To: 14 * 60}
	if !day.contains(at(13, 30)) || day.contains(at(14, 0)) || (quietConfig{From: 60, To: 60}).contains(at(1, 0)) {
		t.Error("daytime window or off")
	}
	if e := q.lastEnd(at(8, 0)); !e.Equal(at(7, 0)) {
		t.Errorf("lastEnd = %v", e)
	}
	if s := q.lastStart(at(7, 0)); !s.Equal(at(7, 0).Add(-9 * time.Hour)) {
		t.Errorf("lastStart = %v", s)
	}
}

// ---------------------------------------------------------- authorisation

// TestAuthorisationSecondWave sends every new command, button and modal as
// someone else (and from another guild, and as a DM from someone else) and
// checks that nothing reaches Discord or any service.
func TestAuthorisationSecondWave(t *testing.T) {
	h := newHarness(t)
	c := newCDN(t)
	fs := h.withFileSessions(c)
	h.sync()
	ctx := context.Background()
	th, _ := h.bot.ensureThread(ctx, h.sessions.sessions["s1"])
	ch := h.kv(nsProjectChan, "proj1")

	// A real pending confirmation, so a foreign click has something to take.
	h.bot.onInteraction(h.command(ch, "deploy", opt("cluster", "prod")))
	token := confirmToken(t, h.api.lastResponse())
	h.store.KVDelete(ctx, nsMeta, metaLastSeen)
	before := h.api.calls()

	cmds := [][]*dg.ApplicationCommandInteractionDataOption{}
	names := []string{}
	add := func(name string, opts ...*dg.ApplicationCommandInteractionDataOption) {
		names = append(names, name)
		cmds = append(cmds, opts)
	}
	add("new", opt("project", "rocket"), opt("prompt", "evil"), opt("agent", "claude"))
	add("handoff", opt("account", "acc2"))
	add("usage")
	add("digest")
	add("quiet", opt("from", "0:00"), opt("to", "23:59"))
	add("deploy", opt("cluster", "staging"), opt("project", "rocket"))
	add("deploy", opt("cluster", "prod"), opt("project", "rocket"))
	add("rollback", opt("cluster", "staging"), opt("project", "rocket"))
	add("clusters")
	add("deployments")

	intruders := []func(*dg.Interaction){
		func(i *dg.Interaction) { i.Member.User.ID = "intruder" },
		func(i *dg.Interaction) { i.GuildID = "other-guild" },
		func(i *dg.Interaction) { i.GuildID = ""; i.Member = nil; i.User = &dg.User{ID: "intruder"} },
		func(i *dg.Interaction) { i.User = &dg.User{ID: testUser}; i.Member.User.ID = "intruder" },
	}
	for _, mut := range intruders {
		for k, name := range names {
			i := h.command(th, name, cmds[k]...)
			mut(i)
			h.bot.onInteraction(i)
			// Autocomplete of the same command.
			ac := h.command(th, name, &dg.ApplicationCommandInteractionDataOption{Name: "cluster", Value: "", Focused: true})
			ac.Type = dg.InteractionApplicationCommandAutocomplete
			mut(ac)
			h.bot.onInteraction(ac)
		}
		for _, cid := range []string{cidConfirm + token, cidCancel + token} {
			i := h.componentClick("eph", ch, cid)
			mut(i)
			h.bot.onInteraction(i)
		}
		mi := h.componentClick("eph", th, "")
		mi.Type = dg.InteractionModalSubmit
		mi.Data = dg.ModalSubmitInteractionData{CustomID: cidModal + "q1", Components: modalRows("evil")}
		mut(mi)
		h.bot.onInteraction(mi)
	}
	// A message with an attachment from someone else in a session thread.
	bad := attach(&dg.Message{ID: "bad", ChannelID: th, GuildID: testGuild, Content: "x", Author: &dg.User{ID: "intruder"}}, "a.txt", c.srv.URL+"/a", 1)
	h.bot.onMessage(bad)

	if got := h.api.calls(); got != before {
		t.Fatalf("unauthorised interactions reached Discord: %d calls", got-before)
	}
	switch {
	case len(h.sessions.started) != 0:
		t.Fatal("started a session")
	case len(h.sessions.handoffs) != 0:
		t.Fatal("handed off")
	case len(h.deploys.requests) != 0 || len(h.deploys.rollbacks) != 0:
		t.Fatal("deployed or rolled back")
	case len(h.sessions.sent) != 0 || len(fs.files) != 0 || c.hits.Load() != 0:
		t.Fatal("message or attachment reached the session")
	case h.kv(nsMeta, metaQuiet) != "":
		t.Fatal("quiet hours changed")
	case h.kv(nsMeta, metaLastSeen) != "":
		t.Fatal("an intruder reset the digest")
	case h.kv(nsConfirm, token) == "":
		t.Fatal("an intruder consumed the confirmation")
	}

	// Positive control: the user's own click still works.
	h.bot.onInteraction(h.componentClick("eph", ch, cidConfirm+token))
	if len(h.deploys.requests) != 1 {
		t.Fatal("authorised confirmation did not deploy")
	}
}

func TestLostLoginNotice(t *testing.T) {
	h := newHarness(t)
	h.sync()
	inbox := h.kv(nsMeta, "inbox")
	before := len(h.api.msgsIn(inbox))
	h.bot.handleBus(context.Background(), core.Message{Topic: core.TopicAccountLogin,
		Payload: core.Account{ID: "a1", Provider: core.AgentClaude, Label: "work", NeedsLogin: true}})
	msgs := h.api.msgsIn(inbox)[before:]
	if len(msgs) != 1 || !strings.Contains(msgs[0].Content, "**work**") || !strings.Contains(msgs[0].Content, "lost its login") || !pinged(*msgs[0]) {
		t.Fatalf("posts = %+v", msgs)
	}
}

func TestLostServerNotice(t *testing.T) {
	h := newHarness(t)
	h.sync()
	inbox := h.kv(nsMeta, "inbox")
	before := len(h.api.msgsIn(inbox))
	tell := func(m core.ClusterMachine, waiting bool) []*sentMsg {
		m.ID, m.Name = "m1", "node-3"
		h.bot.handleBus(context.Background(), core.Message{Topic: core.TopicClusters, Payload: []core.ClusterView{{
			Cluster: core.Cluster{ID: "c1", Name: "main"}, Machines: []core.ClusterMachine{m},
			Services: []core.ClusterService{{ID: "v1", ProjectID: "none", Name: "db", MachineID: "m1", Waiting: waiting}}}}})
		return h.api.msgsIn(inbox)[before:]
	}
	if msgs := tell(core.ClusterMachine{Gone: true}, false); len(msgs) != 0 {
		t.Fatalf("nothing waits, but it posts %+v", msgs)
	}
	tell(core.ClusterMachine{Gone: true}, true)
	tell(core.ClusterMachine{}, false) // Galactus restarted
	msgs := tell(core.ClusterMachine{Gone: true}, true)
	if len(msgs) != 1 || !strings.Contains(msgs[0].Content, "**node-3** is gone") || !strings.Contains(msgs[0].Content, "db waits for your decision") || !pinged(*msgs[0]) {
		t.Fatalf("posts = %+v", msgs)
	}
	if msgs = tell(core.ClusterMachine{Reachable: true}, false); len(msgs) != 1 || !strings.Contains(msgs[0].Content, "Settled") {
		t.Fatalf("back: %+v", msgs)
	}
	if msgs = tell(core.ClusterMachine{Gone: true}, true); len(msgs) != 2 {
		t.Fatalf("lost again: %+v", msgs)
	}

	// It was to start from its backup by itself. That fails, and works later.
	gone, on := core.ClusterMachine{Gone: true}, core.ClusterService{MachineID: "m1", Waiting: true, FailoverMinutes: 15}
	state := func(v core.ClusterService) []*sentMsg {
		gone.ID, gone.Name, v.ID, v.ProjectID, v.Name = "m1", "node-3", "v1", "none", "db"
		h.bot.handleBus(context.Background(), core.Message{Topic: core.TopicClusters, Payload: []core.ClusterView{{
			Cluster: core.Cluster{ID: "c1", Name: "main"}, Machines: []core.ClusterMachine{gone}, Services: []core.ClusterService{v}}}})
		return h.api.msgsIn(inbox)[before:]
	}
	on.MoveError = "there is no backup of db"
	state(on)
	if msgs = state(on); len(msgs) != 3 || !strings.Contains(msgs[2].Content, "db could not start from its backup: there is no backup of db") {
		t.Fatalf("failed: %+v", msgs)
	}
	msgs = state(core.ClusterService{MachineID: "m2", Restored: &core.ServiceRestored{MachineID: "m1", Backup: time.Unix(1000, 0)}})
	if len(msgs) != 3 || !strings.Contains(msgs[2].Content, "db runs elsewhere with its backup of <t:1000:f>") {
		t.Fatalf("moved: %+v", msgs)
	}
	// Another one went on with a copy by itself, before anybody was told.
	copied := core.ClusterService{MachineID: "m2", Restored: &core.ServiceRestored{MachineID: "m9", Machine: "node-9", Backup: time.Unix(2000, 0), At: time.Now(), Copy: true}}
	state(copied)
	if msgs = state(copied); len(msgs) != 4 || !strings.Contains(msgs[3].Content, "**node-9** was lost. db went on elsewhere with the copy of its data of <t:2000:f>") {
		t.Fatalf("took over: %+v", msgs)
	}
}

func TestTroubleNotice(t *testing.T) {
	h := newHarness(t)
	h.sync()
	inbox := h.kv(nsMeta, "inbox")
	before := len(h.api.msgsIn(inbox))
	tell := func(open ...core.Trouble) []*sentMsg {
		h.bot.handleBus(context.Background(), core.Message{Topic: core.TopicTrouble, Payload: append([]core.Trouble{}, open...)})
		return h.api.msgsIn(inbox)[before:]
	}
	low := core.Trouble{ID: "disk/main", Title: "The server's disk is nearly full", Text: "5 GB free."}
	full := core.Trouble{ID: "disk/main", Title: "The server's disk is full", Text: "2 GB free.", Severe: true}
	tell(low)
	msgs := tell(low)
	if len(msgs) != 1 || !strings.Contains(msgs[0].Content, "**The server's disk is nearly full**\n5 GB free.") || !pinged(*msgs[0]) {
		t.Fatalf("posts = %+v", msgs)
	}
	tell(full)
	tell(low)
	if msgs = tell(full); len(msgs) != 2 || !strings.Contains(msgs[0].Content, "became worse") || !strings.Contains(msgs[1].Content, "is full") {
		t.Fatalf("worse: %+v", msgs)
	}
	if msgs = tell(); len(msgs) != 2 || !strings.Contains(msgs[1].Content, "It is over") {
		t.Fatalf("over: %+v", msgs)
	}
	quiet := low
	quiet.Quiet = true
	if msgs = tell(quiet); len(msgs) != 2 {
		t.Fatalf("back within a day: %+v", msgs)
	}
	if msgs = tell(low); len(msgs) != 3 {
		t.Fatalf("again: %+v", msgs)
	}
}

type freeSessions struct {
	*fakeSessions
	free *core.FreeAccount
}

func (f *freeSessions) FreeAccount(context.Context, string) (*core.FreeAccount, error) {
	return f.free, nil
}

// A limit notice says that another account has room, but not whose.
func TestLimitedNamesTheWayOut(t *testing.T) {
	b := &Bot{}
	fs := &freeSessions{}
	b.deps.Sessions = fs
	if got := b.freeElsewhere(context.Background(), "s1"); got != "" {
		t.Errorf("nothing is free: %q", got)
	}
	fs.free = &core.FreeAccount{ID: "a2", Label: "private label"}
	if got := b.freeElsewhere(context.Background(), "s1"); !strings.Contains(got, "Another account has room") || strings.Contains(got, "private") {
		t.Errorf("%q", got)
	}
	fs.free.ByItself = true
	if got := b.freeElsewhere(context.Background(), "s1"); !strings.Contains(got, "by itself") || strings.Contains(got, "console") {
		t.Errorf("sends the user to a step nobody has to take: %q", got)
	}
}

func TestLinkTakenOutOfAnIdea(t *testing.T) {
	refs := []fileRef{{Name: "a", URL: "https://x/a.png"}, {Name: "b", URL: "https://x/b.png"}}
	if got := stillNamed(refs, "look at\nhttps://x/b.png"); len(got) != 1 || got[0].Name != "b" {
		t.Errorf("%+v", got)
	}
}
