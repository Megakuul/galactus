package discord

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	dg "github.com/bwmarrin/discordgo"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// ------------------------------------------------------------ authorisation

func TestAuthorisationMessages(t *testing.T) {
	h := newHarness(t)
	h.sync()
	ch := h.kv(nsProjectChan, "proj1")
	inbox := h.kv(nsMeta, "inbox")
	before := h.api.calls()

	bad := []*dg.Message{
		{ID: "m1", ChannelID: ch, GuildID: testGuild, Content: "x", Author: &dg.User{ID: "intruder"}},
		{ID: "m2", ChannelID: inbox, GuildID: testGuild, Content: "x", Author: &dg.User{ID: "intruder"}},
		{ID: "m3", ChannelID: ch, GuildID: "other-guild", Content: "x", Author: &dg.User{ID: testUser}},
		{ID: "m4", ChannelID: ch, GuildID: testGuild, Content: "x", Author: &dg.User{ID: testUser, Bot: true}},
		{ID: "m5", ChannelID: ch, GuildID: testGuild, Content: "x", Author: &dg.User{ID: botUser, Bot: true}},
		{ID: "m6", ChannelID: ch, GuildID: testGuild, Content: "x", Author: &dg.User{ID: testUser}, WebhookID: "wh"},
		{ID: "m7", ChannelID: "dm-intruder", Content: "x", Author: &dg.User{ID: "intruder"}},
		{ID: "m8", ChannelID: ch, GuildID: testGuild, Content: "x"},
		nil,
	}
	for _, m := range bad {
		h.bot.onMessage(m)
	}
	if got := h.api.calls(); got != before {
		t.Fatalf("unauthorised messages reached Discord: %d calls", got-before)
	}
	if n := len(h.inbox.ideas); n != 0 {
		t.Fatalf("unauthorised messages created %d ideas", n)
	}

	// Positive control: the same path works for the user.
	h.bot.onMessage(h.userMsg(ch, "an idea"))
	if len(h.inbox.ideas) != 1 {
		t.Fatal("authorised message was not captured")
	}
}

func TestAuthorisationInteractions(t *testing.T) {
	h := newHarness(t)
	h.sync()
	h.inbox.questions["q1"] = core.Question{ID: "q1", SessionID: "s1", ProjectID: "proj1", Text: "Which?", Options: []string{"A", "B"}}
	if err := h.bot.postQuestion(context.Background(), h.inbox.questions["q1"]); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var rec questionPost
	h.bot.kvGetJSON(ctx, nsQuestion, "q1", &rec)
	before := h.api.calls()

	mk := func(mut func(*dg.Interaction)) *dg.Interaction {
		i := h.componentClick(rec.last(), rec.ChannelID, cidOption+"q1:0")
		mut(i)
		return i
	}
	bad := []*dg.Interaction{
		mk(func(i *dg.Interaction) { i.Member.User.ID = "intruder" }),
		mk(func(i *dg.Interaction) { i.GuildID = "other-guild" }),
		mk(func(i *dg.Interaction) { i.Member = nil }),
		mk(func(i *dg.Interaction) { i.Member.User = nil }),
		// DM from someone else
		mk(func(i *dg.Interaction) { i.GuildID = ""; i.Member = nil; i.User = &dg.User{ID: "intruder"} }),
		// guild interaction carrying the right User but a foreign Member
		mk(func(i *dg.Interaction) { i.User = &dg.User{ID: testUser}; i.Member.User.ID = "intruder" }),
		// slash commands, autocomplete and modals take the same gate
		func() *dg.Interaction {
			i := h.command(rec.ChannelID, "pause", opt("node", "workstation"))
			i.Member.User.ID = "intruder"
			return i
		}(),
		func() *dg.Interaction {
			i := h.command(rec.ChannelID, "pause", opt("node", "work"))
			i.Type = dg.InteractionApplicationCommandAutocomplete
			i.Member.User.ID = "intruder"
			return i
		}(),
		func() *dg.Interaction {
			i := mk(func(*dg.Interaction) {})
			i.Type = dg.InteractionModalSubmit
			i.Data = dg.ModalSubmitInteractionData{CustomID: cidModal + "q1", Components: modalRows("evil")}
			i.Member.User.ID = "intruder"
			return i
		}(),
		func() *dg.Interaction {
			i := mk(func(*dg.Interaction) {})
			i.Data = dg.MessageComponentInteractionData{CustomID: cidStart + "proj1:idea1"}
			i.Member.User.ID = "intruder"
			return i
		}(),
		nil,
	}
	for _, i := range bad {
		h.bot.onInteraction(i)
	}
	if got := h.api.calls(); got != before {
		t.Fatalf("unauthorised interactions reached Discord: %d calls", got-before)
	}
	if a := h.inbox.answered(); len(a) != 0 {
		t.Fatalf("unauthorised interaction answered: %v", a)
	}
	if l := h.nodes.limits; len(l) != 0 {
		t.Fatalf("unauthorised command changed limits: %v", l)
	}
	if len(h.sessions.started) != 0 {
		t.Fatal("unauthorised interaction started a session")
	}

	// Positive control.
	h.bot.onInteraction(h.componentClick(rec.last(), rec.ChannelID, cidOption+"q1:1"))
	if a := h.inbox.answered(); !slices.Equal(a, []string{"q1=B"}) {
		t.Fatalf("answers = %v", a)
	}
}

func modalRows(v string) []dg.MessageComponent {
	return []dg.MessageComponent{&dg.ActionsRow{Components: []dg.MessageComponent{&dg.TextInput{CustomID: modalAnswerField, Value: v}}}}
}

// ------------------------------------------------------------- structure

func TestSyncCreatesStructure(t *testing.T) {
	h := newHarness(t)
	h.sync()
	cat := h.kv(nsMeta, "category")
	inbox := h.kv(nsMeta, "inbox")
	p1, p2 := h.kv(nsProjectChan, "proj1"), h.kv(nsProjectChan, "proj2")
	if cat == "" || inbox == "" || p1 == "" || p2 == "" {
		t.Fatalf("missing channels: cat=%q inbox=%q p1=%q p2=%q", cat, inbox, p1, p2)
	}
	if h.kv(nsProjectChan, "proj3") != "" {
		t.Fatal("archived project got a channel")
	}
	if c := h.api.channels[p1]; c.ParentID != cat || c.Name != "rocket" || !strings.Contains(c.Topic, projectMarker("proj1")) {
		t.Fatalf("project channel = %+v", c)
	}
	n := len(h.api.channels)
	h.sync()
	if len(h.api.channels) != n {
		t.Fatal("second sync created channels")
	}
	var names []string
	for _, c := range h.api.commands {
		names = append(names, c.Name)
		if c.DefaultMemberPermissions == nil || *c.DefaultMemberPermissions != 0 {
			t.Fatalf("command %s visible to non-admins", c.Name)
		}
		if dlen(c.Description) > 100 {
			t.Fatalf("command %s: description longer than Discord allows", c.Name)
		}
		for _, o := range c.Options {
			if dlen(o.Description) > 100 {
				t.Fatalf("/%s %s: description longer than Discord allows", c.Name, o.Name)
			}
		}
	}
	for _, want := range []string{"idea", "new", "usage", "handoff", "digest", "quiet", "deploy", "rollback", "clusters", "deployments"} {
		if !slices.Contains(names, want) {
			t.Fatalf("/%s not registered: %v", want, names)
		}
	}
	// Agents offered by /new include Antigravity.
	for _, c := range h.api.commands {
		if c.Name == "new" {
			var agents []string
			for _, o := range c.Options {
				for _, ch := range o.Choices {
					agents = append(agents, ch.Value.(string))
				}
			}
			if !slices.Equal(agents, []string{"claude", "codex", "gemini", "antigravity"}) {
				t.Fatalf("agents = %v", agents)
			}
		}
	}

	// Without Deployments and Accounts their commands are not registered.
	h.noDeploy = true
	b := h.newBot()
	b.deps.Accounts = nil
	for _, c := range b.commandDefs() {
		switch c.Name {
		case "deploy", "rollback", "clusters", "deployments", "usage", "handoff":
			t.Fatalf("/%s registered without its service", c.Name)
		}
	}
}

func TestChannelDeletedAndRenamed(t *testing.T) {
	h := newHarness(t)
	h.sync()
	p1 := h.kv(nsProjectChan, "proj1")

	// Renamed by hand: still used, not recreated.
	h.api.EditChannel(p1, &dg.ChannelEdit{Name: "my-rocket"})
	h.sync()
	if h.kv(nsProjectChan, "proj1") != p1 {
		t.Fatal("renamed channel was replaced")
	}

	// Deleted while online: the event drops the mapping, sync recreates.
	h.api.deleteChannel(p1)
	h.bot.onChannelDelete(&dg.Channel{ID: p1, GuildID: testGuild})
	if h.kv(nsProjectChan, "proj1") != "" {
		t.Fatal("mapping kept after delete")
	}
	h.sync()
	p1b := h.kv(nsProjectChan, "proj1")
	if p1b == "" || p1b == p1 {
		t.Fatalf("not recreated: %q", p1b)
	}

	// Deleted while offline (no event), including the whole category.
	cat := h.kv(nsMeta, "category")
	h.api.deleteChannel(p1b)
	h.api.deleteChannel(cat)
	h.api.mu.Lock()
	h.api.channels[h.kv(nsProjectChan, "proj2")].ParentID = "" // Discord orphans children
	h.api.mu.Unlock()
	h.sync()
	p1c, cat2 := h.kv(nsProjectChan, "proj1"), h.kv(nsMeta, "category")
	if p1c == "" || p1c == p1b || cat2 == "" || cat2 == cat {
		t.Fatalf("offline delete not repaired: p1=%q cat=%q", p1c, cat2)
	}
	if got := h.api.channels[h.kv(nsProjectChan, "proj2")].ParentID; got != cat2 {
		t.Fatalf("orphaned channel not moved into new category: parent=%q", got)
	}

	// A session thread deleted while offline is recreated on the next post.
	h.bot.onPullRequest(context.Background(), core.PullRequestOpened{SessionID: "s1", PR: core.PullRequest{Number: 1, URL: "u"}})
	th := h.kv(nsSessionThread, "s1")
	h.api.deleteChannel(th)
	h.bot.onPullRequest(context.Background(), core.PullRequestOpened{SessionID: "s1", PR: core.PullRequest{Number: 2, URL: "u2"}})
	th2 := h.kv(nsSessionThread, "s1")
	if th2 == "" || th2 == th {
		t.Fatalf("thread not recreated: %q", th2)
	}
	if msgs := h.api.msgsIn(th2); len(msgs) == 0 || !strings.Contains(msgs[len(msgs)-1].Content, "#2") {
		t.Fatal("post lost after thread recreation")
	}
}

// ------------------------------------------------------------------ ideas

func TestIdeaInProjectChannelAndStart(t *testing.T) {
	h := newHarness(t)
	h.sync()
	ch := h.kv(nsProjectChan, "proj1")
	m := h.userMsg(ch, "Add a launch countdown\nwith sound")
	h.bot.onMessage(m)

	if len(h.inbox.ideas) != 1 {
		t.Fatal("no idea")
	}
	idea := h.inbox.ideas[0]
	if idea.ProjectID != "proj1" || idea.Source != "discord" || idea.Text != m.Content {
		t.Fatalf("idea = %+v", idea)
	}
	if !slices.Contains(h.api.reactions, ch+"/"+m.ID+"/✅") {
		t.Fatalf("no ack reaction: %v", h.api.reactions)
	}
	msgs := h.api.msgsIn(ch)
	offer := msgs[len(msgs)-1]
	ids := customIDs(offer.Comps)
	if len(ids) != 1 || ids[0] != cidStart+"proj1:"+idea.ID {
		t.Fatalf("offer components = %v", ids)
	}

	h.bot.onInteraction(h.componentClick(offer.ID, ch, ids[0]))
	if len(h.sessions.started) != 1 {
		t.Fatal("no session started")
	}
	st := h.sessions.started[0]
	if st.ProjectID != "proj1" || st.Prompt != idea.Text || st.Title != "Add a launch countdown" {
		t.Fatalf("start = %+v", st)
	}
	if got := h.inbox.idea(idea.ID).SessionID; got == "" {
		t.Fatal("idea not assigned")
	}
	if r := h.api.lastResponse(); r.Type != dg.InteractionResponseDeferredMessageUpdate {
		t.Fatalf("response type %v", r.Type)
	}
	after := h.api.msg(offer.ID)
	th := h.kv(nsSessionThread, h.inbox.idea(idea.ID).SessionID)
	if th == "" || !strings.Contains(after.Content, "<#"+th+">") || len(after.Comps) != 0 {
		t.Fatalf("offer after start = %+v (thread %q)", after, th)
	}

	// A second click (stale message elsewhere) does not start another session.
	h.bot.onInteraction(h.componentClick(offer.ID, ch, ids[0]))
	if len(h.sessions.started) != 1 {
		t.Fatal("second click started another session")
	}
}

func TestIdeaInInboxAssignProject(t *testing.T) {
	h := newHarness(t)
	h.sync()
	inbox := h.kv(nsMeta, "inbox")
	h.bot.onMessage(h.userMsg(inbox, "a tool for bees"))
	if len(h.inbox.ideas) != 1 || h.inbox.ideas[0].ProjectID != "" {
		t.Fatalf("ideas = %+v", h.inbox.ideas)
	}
	msgs := h.api.msgsIn(inbox)
	offer := msgs[len(msgs)-1]
	ids := customIDs(offer.Comps)
	if len(ids) != 1 || !strings.HasPrefix(ids[0], cidAssign) {
		t.Fatalf("components = %v", ids)
	}
	h.bot.onInteraction(h.componentClick(offer.ID, inbox, ids[0], "proj2"))
	idea := h.inbox.ideas[0]
	if idea.ProjectID != "proj2" || !slices.Equal(h.inbox.moved, []string{idea.ID + "=proj2"}) {
		t.Fatalf("idea not filed through MoveIdea: %+v, moved %v", idea, h.inbox.moved)
	}
	for _, m := range h.bus.pub {
		if m.Topic == core.TopicIdea {
			t.Fatal("the bot published TopicIdea itself; Inbox.MoveIdea does that")
		}
	}
	after := h.api.msg(offer.ID)
	if ids := customIDs(after.Comps); len(ids) != 1 || ids[0] != cidStart+"proj2:"+idea.ID {
		t.Fatalf("after filing components = %v", ids)
	}
}

func TestDMBecomesUnsortedIdea(t *testing.T) {
	h := newHarness(t)
	h.sync()
	h.bot.onMessage(&dg.Message{ID: "dm1", ChannelID: "dm-user", Content: "dm idea", Author: &dg.User{ID: testUser}})
	if len(h.inbox.ideas) != 1 || h.inbox.ideas[0].ProjectID != "" {
		t.Fatalf("ideas = %+v", h.inbox.ideas)
	}
}

func TestThreadMessageGoesToSession(t *testing.T) {
	h := newHarness(t)
	h.sync()
	th, err := h.bot.ensureThread(context.Background(), h.sessions.sessions["s1"])
	if err != nil {
		t.Fatal(err)
	}
	m := h.userMsg(th, "also add tests")
	h.bot.onMessage(m)
	if !slices.Equal(h.sessions.sent, []string{"s1=also add tests"}) {
		t.Fatalf("sent = %v", h.sessions.sent)
	}
	if len(h.inbox.ideas) != 0 {
		t.Fatal("thread message became an idea")
	}
	if !slices.Contains(h.api.reactions, th+"/"+m.ID+"/📨") {
		t.Fatal("no ack")
	}
}

func TestUnknownChannelIgnored(t *testing.T) {
	h := newHarness(t)
	h.sync()
	h.api.channels["general"] = &dg.Channel{ID: "general", Type: dg.ChannelTypeGuildText}
	before := h.api.calls()
	h.bot.onMessage(h.userMsg("general", "chatting"))
	if h.api.calls() != before || len(h.inbox.ideas) != 0 {
		t.Fatal("message in an unrelated channel was handled")
	}
}

// -------------------------------------------------------------- questions

func (h *harness) ask(q core.Question) questionPost {
	h.t.Helper()
	h.inbox.questions[q.ID] = q
	h.bot.handleBus(context.Background(), core.Message{Topic: core.TopicQuestion, Payload: q})
	var rec questionPost
	ok, err := h.bot.kvGetJSON(context.Background(), nsQuestion, q.ID, &rec)
	if err != nil || !ok {
		h.t.Fatalf("question %s not posted: %v", q.ID, err)
	}
	return rec
}

func TestQuestionButtonRoundTrip(t *testing.T) {
	h := newHarness(t)
	h.sync()
	rec := h.ask(core.Question{ID: "q1", SessionID: "s1", ProjectID: "proj1", Text: "Which database?", Options: []string{"SQLite", "Postgres"}})
	if rec.ChannelID != h.kv(nsSessionThread, "s1") || rec.Mode != modeButtons {
		t.Fatalf("rec = %+v", rec)
	}
	m := h.api.msg(rec.last())
	if !strings.Contains(m.Content, "<@"+testUser+">") || !slices.Equal(m.Mentions.Users, []string{testUser}) {
		t.Fatalf("question does not mention the user: %+v", m)
	}
	ids := customIDs(m.Comps)
	want := []string{cidOption + "q1:0", cidOption + "q1:1", cidText + "q1"}
	if !slices.Equal(ids, want) {
		t.Fatalf("components = %v", ids)
	}

	h.bot.onInteraction(h.componentClick(m.ID, rec.ChannelID, ids[1]))
	if a := h.inbox.answered(); !slices.Equal(a, []string{"q1=Postgres"}) {
		t.Fatalf("answers = %v", a)
	}
	r := h.api.lastResponse()
	if r.Type != dg.InteractionResponseUpdateMessage || r.Data.Components == nil || len(r.Data.Components) != 0 {
		t.Fatalf("response = %+v", r)
	}
	if !strings.Contains(r.Data.Content, "Answer:** Postgres") {
		t.Fatalf("content = %q", r.Data.Content)
	}

	// The inbox then publishes the answered question; nothing more happens.
	edits := len(h.api.edits)
	q, _ := h.inbox.Get(context.Background(), "q1")
	h.bot.handleBus(context.Background(), core.Message{Topic: core.TopicQuestion, Payload: &q})
	if len(h.api.edits) != edits {
		t.Fatal("answered question edited twice")
	}
	// And the same question arriving again is not reposted.
	n := len(h.api.order)
	h.bot.handleBus(context.Background(), core.Message{Topic: core.TopicQuestion, Payload: core.Question{ID: "q1", SessionID: "s1", Text: "Which database?"}})
	if len(h.api.order) != n {
		t.Fatal("question posted twice")
	}
}

func TestQuestionModal(t *testing.T) {
	h := newHarness(t)
	h.sync()
	rec := h.ask(core.Question{ID: "q2", SessionID: "s1", Text: "Name the app?"})
	m := h.api.msg(rec.last())
	if ids := customIDs(m.Comps); !slices.Equal(ids, []string{cidText + "q2"}) {
		t.Fatalf("components = %v", ids)
	}
	h.bot.onInteraction(h.componentClick(m.ID, rec.ChannelID, cidText+"q2"))
	r := h.api.lastResponse()
	if r.Type != dg.InteractionResponseModal || r.Data.CustomID != cidModal+"q2" || dlen(r.Data.Title) > 45 {
		t.Fatalf("modal = %+v", r)
	}
	sub := h.componentClick(m.ID, rec.ChannelID, "")
	sub.Type = dg.InteractionModalSubmit
	sub.Data = dg.ModalSubmitInteractionData{CustomID: cidModal + "q2", Components: modalRows("  Galactus  ")}
	h.bot.onInteraction(sub)
	if a := h.inbox.answered(); !slices.Equal(a, []string{"q2=Galactus"}) {
		t.Fatalf("answers = %v", a)
	}
	if after := h.api.msg(m.ID); len(after.Comps) != 0 || !strings.Contains(after.Content, "Galactus") {
		t.Fatalf("message after modal = %+v", after)
	}
}

func TestQuestionReply(t *testing.T) {
	h := newHarness(t)
	h.sync()
	rec := h.ask(core.Question{ID: "q3", SessionID: "s1", Text: "Deadline?", Options: []string{"Friday", "Monday"}})
	reply := h.userMsg(rec.ChannelID, "Next week")
	reply.MessageReference = &dg.MessageReference{MessageID: rec.last(), ChannelID: rec.ChannelID}
	h.bot.onMessage(reply)
	if a := h.inbox.answered(); !slices.Equal(a, []string{"q3=Next week"}) {
		t.Fatalf("answers = %v", a)
	}
	if len(h.sessions.sent) != 0 {
		t.Fatal("reply was also sent to the session")
	}
	after := h.api.msg(rec.last())
	if len(after.Comps) != 0 || !strings.Contains(after.Content, "Next week") {
		t.Fatalf("message after reply = %+v", after)
	}
	// Replying again: already answered, said so, nothing re-answered.
	again := h.userMsg(rec.ChannelID, "No, Friday")
	again.MessageReference = &dg.MessageReference{MessageID: rec.last()}
	h.bot.onMessage(again)
	if len(h.inbox.answered()) != 1 {
		t.Fatal("answered twice")
	}
	msgs := h.api.msgsIn(rec.ChannelID)
	if last := msgs[len(msgs)-1]; !strings.Contains(last.Content, "already answered") || last.Reference == nil {
		t.Fatalf("no graceful conflict reply: %+v", last)
	}
}

func TestQuestionAnsweredElsewhere(t *testing.T) {
	h := newHarness(t)
	h.sync()
	rec := h.ask(core.Question{ID: "q4", SessionID: "s1", Text: "Ship it?", Options: []string{"Yes", "No"}})

	// Answered in the web UI.
	h.inbox.Answer(context.Background(), "q4", "Yes")
	q, _ := h.inbox.Get(context.Background(), "q4")
	h.bot.handleBus(context.Background(), core.Message{Topic: core.TopicQuestion, Payload: q})
	after := h.api.msg(rec.last())
	if len(after.Comps) != 0 || !strings.Contains(after.Content, "Answer:** Yes") {
		t.Fatalf("not edited: %+v", after)
	}

	// A stale button press (phone had the old message open) is graceful.
	h.bot.onInteraction(h.componentClick(rec.last(), rec.ChannelID, cidOption+"q4:1"))
	r := h.api.lastResponse()
	if r.Type != dg.InteractionResponseUpdateMessage || !strings.Contains(r.Data.Content, "Answer:** Yes") {
		t.Fatalf("stale click response = %+v", r)
	}
	if len(h.api.followups) == 0 || !strings.Contains(h.api.followups[len(h.api.followups)-1].Content, "already answered") {
		t.Fatal("no note that the answer was not used")
	}
	if a := h.inbox.answered(); !slices.Equal(a, []string{"q4=Yes"}) {
		t.Fatalf("answers = %v", a)
	}

	// The text button on an answered question shows the answer, no modal.
	h.bot.onInteraction(h.componentClick(rec.last(), rec.ChannelID, cidText+"q4"))
	if r := h.api.lastResponse(); r.Type != dg.InteractionResponseUpdateMessage {
		t.Fatalf("got %v instead of an update", r.Type)
	}
}

func TestQuestionOptionLimits(t *testing.T) {
	h := newHarness(t)
	h.sync()
	var many, long []string
	for i := range 22 {
		many = append(many, "option "+string(rune('a'+i)))
	}
	for range 3 {
		long = append(long, strings.Repeat("x", 90))
	}
	var huge []string
	for range 30 {
		huge = append(huge, "choice")
	}

	rec := h.ask(core.Question{ID: "qs", SessionID: "s1", Text: "Pick", Options: many})
	if rec.Mode != modeSelect {
		t.Fatalf("22 options: mode %s", rec.Mode)
	}
	rec = h.ask(core.Question{ID: "ql", SessionID: "s1", Text: "Pick", Options: long})
	if rec.Mode != modeSelect {
		t.Fatalf("long labels: mode %s", rec.Mode)
	}
	h.bot.onInteraction(h.componentClick(rec.last(), rec.ChannelID, cidSelect+"ql", "2"))
	if a := h.inbox.answered(); !slices.Equal(a, []string{"ql=" + long[2]}) {
		t.Fatalf("answers = %v", a)
	}

	rec = h.ask(core.Question{ID: "qn", SessionID: "s1", Text: "Pick", Options: huge})
	if rec.Mode != modeNumbered {
		t.Fatalf("30 options: mode %s", rec.Mode)
	}
	m := h.api.msg(rec.last())
	if !strings.Contains(m.Content, "**30.** choice") || !slices.Equal(customIDs(m.Comps), []string{cidText + "qn"}) {
		t.Fatalf("numbered = %+v", m)
	}
	huge[4] = "the fifth"
	h.inbox.questions["qn"] = core.Question{ID: "qn", SessionID: "s1", Text: "Pick", Options: huge}
	reply := h.userMsg(rec.ChannelID, "5")
	reply.MessageReference = &dg.MessageReference{MessageID: rec.last()}
	h.bot.onMessage(reply)
	if a := h.inbox.answered(); a[len(a)-1] != "qn=the fifth" {
		t.Fatalf("numbered reply answers = %v", a)
	}

	// Every rendered component respects Discord's limits.
	for _, id := range h.api.order {
		m := h.api.msg(id)
		if len(m.Comps) > 5 {
			t.Fatalf("%d rows", len(m.Comps))
		}
		for _, row := range m.Comps {
			r := row.(dg.ActionsRow)
			if len(r.Components) > 5 {
				t.Fatalf("%d components in a row", len(r.Components))
			}
			for _, c := range r.Components {
				switch v := c.(type) {
				case dg.Button:
					if dlen(v.Label) > 80 || len(v.CustomID) > 100 {
						t.Fatalf("button %+v", v)
					}
				case dg.SelectMenu:
					if len(v.Options) > 25 {
						t.Fatalf("%d select options", len(v.Options))
					}
				}
			}
		}
	}
}

func TestLongQuestionIsChunked(t *testing.T) {
	h := newHarness(t)
	h.sync()
	text := strings.Repeat("Context line that goes on.\n", 150)
	rec := h.ask(core.Question{ID: "qlong", SessionID: "s1", Text: text, Options: []string{"A"}})
	if len(rec.MessageIDs) < 2 {
		t.Fatalf("%d messages", len(rec.MessageIDs))
	}
	for i, id := range rec.MessageIDs {
		m := h.api.msg(id)
		if (len(m.Comps) > 0) != (i == len(rec.MessageIDs)-1) {
			t.Fatalf("components on message %d", i)
		}
	}
	// A reply to the first chunk counts too.
	r := h.userMsg(rec.ChannelID, "A it is")
	r.MessageReference = &dg.MessageReference{MessageID: rec.MessageIDs[0]}
	h.bot.onMessage(r)
	if a := h.inbox.answered(); !slices.Equal(a, []string{"qlong=A it is"}) {
		t.Fatalf("answers = %v", a)
	}
}

// --------------------------------------------------------------- restart

func TestRestartReconciliation(t *testing.T) {
	h := newHarness(t)
	h.sync()
	ctx := context.Background()
	// Filed while the bot was down: never published to it.
	h.inbox.questions["qa"] = core.Question{ID: "qa", SessionID: "s1", ProjectID: "proj1", Text: "A?"}
	h.inbox.questions["qb"] = core.Question{ID: "qb", ProjectID: "proj2", Text: "B?"}
	h.inbox.questions["qc"] = core.Question{ID: "qc", Text: "C?"}
	h.sync()
	for _, id := range []string{"qa", "qb", "qc"} {
		if h.kv(nsQuestion, id) == "" {
			t.Fatalf("%s not posted", id)
		}
	}
	var rb, rc questionPost
	h.bot.kvGetJSON(ctx, nsQuestion, "qb", &rb)
	h.bot.kvGetJSON(ctx, nsQuestion, "qc", &rc)
	if rb.ChannelID != h.kv(nsProjectChan, "proj2") || rc.ChannelID != h.kv(nsMeta, "inbox") {
		t.Fatalf("targets: qb in %s, qc in %s", rb.ChannelID, rc.ChannelID)
	}
	posted := len(h.api.order)

	// Restart: a new bot on the same store posts nothing twice.
	h.bot = h.newBot()
	h.sync()
	if len(h.api.order) != posted {
		t.Fatalf("restart reposted %d messages", len(h.api.order)-posted)
	}

	// Answered in the web UI while the bot was down.
	h.inbox.Answer(ctx, "qa", "done")
	h.bot = h.newBot()
	h.sync()
	var ra questionPost
	h.bot.kvGetJSON(ctx, nsQuestion, "qa", &ra)
	if !ra.Answered || !strings.Contains(h.api.msg(ra.last()).Content, "done") {
		t.Fatalf("offline answer not reflected: %+v", ra)
	}

	// The thread map survived too: a message in the thread reaches s1.
	th := h.kv(nsSessionThread, "s1")
	h.bot.onMessage(h.userMsg(th, "hi"))
	if !slices.Equal(h.sessions.sent, []string{"s1=hi"}) {
		t.Fatalf("sent = %v", h.sessions.sent)
	}
	// And a reply to an old question message still answers it.
	r := h.userMsg(rb.ChannelID, "bee")
	r.MessageReference = &dg.MessageReference{MessageID: rb.last()}
	h.bot.onMessage(r)
	if a := h.inbox.answered(); a[len(a)-1] != "qb=bee" {
		t.Fatalf("answers = %v", a)
	}
}

// ---------------------------------------------------------- session posts

func ev(sid string, seq int64, kind core.EventKind, data any) core.Message {
	raw, _ := json.Marshal(data)
	return core.Message{Topic: core.TopicSessionEvent, Payload: core.Event{SessionID: sid, Seq: seq, Kind: kind, Data: raw}}
}

func TestTurnPostsFinalTextOnly(t *testing.T) {
	h := newHarness(t)
	h.sync()
	ctx := context.Background()
	for _, m := range []core.Message{
		ev("s1", 1, core.EventUser, map[string]string{"text": "go"}),
		ev("s1", 2, core.EventState, map[string]string{"state": "running"}),
		ev("s1", 3, core.EventAssistant, map[string]string{"text": "Let me look around."}),
		ev("s1", 4, core.EventToolUse, map[string]any{"id": "t", "name": "Bash"}),
		ev("s1", 5, core.EventToolResult, map[string]any{"id": "t", "output": "ok"}),
		ev("s1", 6, core.EventAssistant, map[string]string{"text": "Done: the rocket flies."}),
		ev("s1", 7, core.EventState, map[string]string{"state": "idle"}),
		{Topic: core.TopicSessionState, Payload: core.Session{ID: "s1", State: core.SessionIdle}},
	} {
		h.bot.handleBus(ctx, m)
	}
	th := h.kv(nsSessionThread, "s1")
	var posts []string
	for _, m := range h.api.msgsIn(th) {
		posts = append(posts, m.Content)
	}
	all := strings.Join(posts, "\n")
	if strings.Contains(all, "look around") || strings.Contains(all, "Bash") {
		t.Fatalf("narration or tool calls posted: %q", all)
	}
	if strings.Count(all, "the rocket flies") != 1 || strings.Count(all, "Turn finished") != 1 {
		t.Fatalf("posts = %q", posts)
	}

	for _, m := range h.api.msgsIn(th)[1:] { // after the thread's intro
		if !silent(*m) {
			t.Fatalf("a finished turn notifies: %+v", *m)
		}
	}

	// Failed and limited notices mention the user; limited says when.
	h.bot.handleBus(ctx, ev("s1", 8, core.EventState, map[string]string{"state": "running"}))
	h.bot.handleBus(ctx, ev("s1", 9, core.EventState, map[string]string{"state": "limited", "detail": "resets at 14:00"}))
	msgs := h.api.msgsIn(th)
	last := msgs[len(msgs)-1]
	if !strings.Contains(last.Content, "<@"+testUser+">") || !strings.Contains(last.Content, "14:00") {
		t.Fatalf("limited post = %q", last.Content)
	}
	h.bot.handleBus(ctx, ev("s1", 10, core.EventState, map[string]string{"state": "failed", "detail": "exit 1"}))
	msgs = h.api.msgsIn(th)
	if c := msgs[len(msgs)-1].Content; !strings.Contains(c, "failed") || !strings.Contains(c, "exit 1") {
		t.Fatalf("failed post = %q", c)
	}

	// Pull requests are posted with their link.
	h.bot.handleBus(ctx, core.Message{Topic: core.TopicPullRequest, Payload: core.PullRequestOpened{SessionID: "s1", PR: core.PullRequest{Number: 3, URL: "https://github.com/o/r/pull/3", Title: "Rocket"}}})
	msgs = h.api.msgsIn(th)
	if c := msgs[len(msgs)-1].Content; !strings.Contains(c, "https://github.com/o/r/pull/3") {
		t.Fatalf("pr post = %q", c)
	}

	// So is work that was pushed onto the default branch.
	h.bot.handleBus(ctx, core.Message{Topic: core.TopicDelivery, Payload: core.Delivered{SessionID: "s1", Mode: core.DeliveryPush,
		Commit: "0123456789abcdef0123", Branch: "main", Title: "Rocket", URL: "https://github.com/o/r/commit/0123456789abcdef0123"}})
	msgs = h.api.msgsIn(th)
	if c := msgs[len(msgs)-1].Content; !strings.Contains(c, "Shipped `0123456789` to main: Rocket") || !strings.Contains(c, "/commit/0123456789abcdef0123") {
		t.Fatalf("delivery post = %q", c)
	}
}

func TestTurnFallbackAndNoRepost(t *testing.T) {
	h := newHarness(t)
	h.sync()
	ctx := context.Background()
	// The bus dropped the assistant event; the stream has it.
	raw, _ := json.Marshal(map[string]string{"text": "Recovered answer"})
	h.sessions.events["s1"] = []core.Event{{SessionID: "s1", Seq: 4, Kind: core.EventAssistant, Data: raw}}
	h.bot.handleBus(ctx, ev("s1", 3, core.EventState, map[string]string{"state": "running"}))
	h.bot.handleBus(ctx, ev("s1", 5, core.EventState, map[string]string{"state": "idle"}))
	th := h.kv(nsSessionThread, "s1")
	if msgs := h.api.msgsIn(th); !strings.Contains(msgs[len(msgs)-1].Content, "Recovered answer") {
		t.Fatal("fallback text not posted")
	}
	// After a restart the same idle state does not repost the same text.
	h.bot = h.newBot()
	h.bot.handleBus(ctx, ev("s1", 5, core.EventState, map[string]string{"state": "idle"}))
	n := 0
	for _, m := range h.api.msgsIn(th) {
		n += strings.Count(m.Content, "Recovered answer")
	}
	if n != 1 {
		t.Fatalf("text posted %d times", n)
	}
}

func TestAgentTextCannotPingEveryone(t *testing.T) {
	h := newHarness(t)
	h.sync()
	ctx := context.Background()
	h.bot.handleBus(ctx, ev("s1", 1, core.EventState, map[string]string{"state": "running"}))
	h.bot.handleBus(ctx, ev("s1", 2, core.EventAssistant, map[string]string{"text": "@everyone look"}))
	h.bot.handleBus(ctx, ev("s1", 3, core.EventState, map[string]string{"state": "idle"}))
	for _, id := range h.api.order {
		m := h.api.msg(id)
		if m.Mentions == nil || len(m.Mentions.Parse) != 0 {
			t.Fatalf("message %q allows parsed mentions: %+v", m.Content, m.Mentions)
		}
		for _, u := range m.Mentions.Users {
			if u != testUser {
				t.Fatalf("mentions %s", u)
			}
		}
	}
}

func TestLongTurnIsAttachedAsFile(t *testing.T) {
	h := newHarness(t)
	h.sync()
	ctx := context.Background()
	text := "Here:\n```go\n" + strings.Repeat("fmt.Println(\"hello world\")\n", 1000) + "```\nEnd."
	h.bot.handleBus(ctx, ev("s1", 1, core.EventState, map[string]string{"state": "running"}))
	h.bot.handleBus(ctx, ev("s1", 2, core.EventAssistant, map[string]string{"text": text}))
	h.bot.handleBus(ctx, ev("s1", 3, core.EventState, map[string]string{"state": "idle"}))
	msgs := h.api.msgsIn(h.kv(nsSessionThread, "s1"))
	msgs = msgs[1:] // thread intro
	if len(msgs) != 1 {
		t.Fatalf("%d messages instead of one with a file", len(msgs))
	}
	m := msgs[0]
	if strings.Count(m.Content, "```")%2 != 0 {
		t.Fatalf("unbalanced fences in %q", m.Content)
	}
	if !strings.HasPrefix(m.Content, "Here:\n```go\nfmt.Println") || !strings.Contains(m.Content, "reply.md") || !strings.Contains(m.Content, "Turn finished") {
		t.Fatalf("content = %q", m.Content)
	}
	if m.Files["reply.md"] != text {
		t.Fatalf("attached %d bytes, want the full %d", len(m.Files["reply.md"]), len(text))
	}

	// A reply of a few chunks stays inline.
	medium := strings.Repeat("A sentence of moderate length here.\n", 120) // ~4300 chars: 3 chunks
	h.bot.handleBus(ctx, ev("s1", 4, core.EventUser, map[string]string{"text": "more"}))
	h.bot.handleBus(ctx, ev("s1", 5, core.EventState, map[string]string{"state": "running"}))
	h.bot.handleBus(ctx, ev("s1", 6, core.EventAssistant, map[string]string{"text": medium}))
	h.bot.handleBus(ctx, ev("s1", 7, core.EventState, map[string]string{"state": "idle"}))
	all := h.api.msgsIn(h.kv(nsSessionThread, "s1"))
	inline := all[2:]
	if len(inline) < 2 || len(inline) > maxInlineChunks {
		t.Fatalf("medium reply: %d messages", len(inline))
	}
	for _, m := range inline {
		if len(m.Files) != 0 {
			t.Fatal("medium reply got a file")
		}
	}
}

// --------------------------------------------------------------- commands

func TestCommands(t *testing.T) {
	h := newHarness(t)
	h.sync()
	ctx := context.Background()
	th, _ := h.bot.ensureThread(ctx, h.sessions.sessions["s1"])
	resp := func() string {
		r := h.api.lastResponse()
		if r.Data == nil {
			return ""
		}
		if r.Data.Flags&dg.MessageFlagsEphemeral == 0 && r.Type == dg.InteractionResponseChannelMessageWithSource {
			t.Fatalf("non-ephemeral reply %q", r.Data.Content)
		}
		return r.Data.Content
	}

	h.bot.onInteraction(h.command(th, "limit", opt("node", "workstation"), opt("cores", 4.5), opt("memory", "12G")))
	if l := h.nodes.limits["n1"]; l.Cores != 4.5 || l.MemoryBytes != 12<<30 || l.Paused {
		t.Fatalf("limits = %+v", l)
	}
	h.bot.onInteraction(h.command(th, "pause", opt("node", "workstation")))
	if l := h.nodes.limits["n1"]; !l.Paused || l.Cores != 4.5 {
		t.Fatalf("pause lost limits: %+v", l)
	}
	h.bot.onInteraction(h.command(th, "resume", opt("node", "n1")))
	if l := h.nodes.limits["n1"]; l.Paused {
		t.Fatal("not resumed")
	}
	h.bot.onInteraction(h.command(th, "limit", opt("node", "workstation"), opt("cores", 1.0), opt("memory", "lots")))
	if !strings.Contains(resp(), "not a size") {
		t.Fatal("bad memory accepted")
	}

	h.bot.onInteraction(h.command(th, "interrupt"))
	if !slices.Equal(h.sessions.interrupted, []string{"s1"}) {
		t.Fatalf("interrupted = %v", h.sessions.interrupted)
	}

	h.bot.onInteraction(h.command(th, "pr"))
	if !slices.Equal(h.projects.prs, []string{"s1:Build the rocket"}) {
		t.Fatalf("prs = %v", h.projects.prs)
	}
	if e := h.api.webEdits[len(h.api.webEdits)-1]; !strings.Contains(*e.Content, "pull/7") {
		t.Fatalf("pr reply = %q", *e.Content)
	}
	// With a projects service that delivers, /pr does what the project is
	// set to: here a push onto the default branch.
	old := h.bot.deps.Projects
	dp := &deliveringProjects{Projects: old}
	h.bot.deps.Projects = dp
	h.bot.onInteraction(h.command(th, "pr"))
	if !slices.Equal(dp.calls, []string{"proj1:s1:s1:Build the rocket"}) {
		t.Fatalf("deliveries = %v", dp.calls)
	}
	if e := h.api.webEdits[len(h.api.webEdits)-1]; !strings.Contains(*e.Content, "Shipped `0123456789` to main") {
		t.Fatalf("ship reply = %q", *e.Content)
	}
	h.bot.deps.Projects = old

	h.inbox.questions["qx"] = core.Question{ID: "qx", ProjectID: "proj1", Text: "Open one?"}
	h.bot.onInteraction(h.command(th, "status"))
	s := resp()
	for _, want := range []string{"Open questions** (1)", "Open one?", "Active sessions** (1)", "workstation", "Nodes online** (1/1)"} {
		if !strings.Contains(s, want) {
			t.Fatalf("status lacks %q:\n%s", want, s)
		}
	}

	h.bot.onInteraction(h.command(th, "idea", opt("text", "from a thread")))
	if i := h.inbox.ideas[len(h.inbox.ideas)-1]; i.ProjectID != "proj1" || i.Text != "from a thread" {
		t.Fatalf("idea = %+v", i)
	}
	h.bot.onInteraction(h.command(th, "idea", opt("text", "for the garden"), opt("project", "garden")))
	if i := h.inbox.ideas[len(h.inbox.ideas)-1]; i.ProjectID != "proj2" {
		t.Fatalf("idea = %+v", i)
	}

	for _, name := range []string{"projects", "sessions", "nodes"} {
		h.bot.onInteraction(h.command(th, name))
		if resp() == "" {
			t.Fatalf("/%s replied nothing", name)
		}
	}

	ac := h.command(th, "pause", &dg.ApplicationCommandInteractionDataOption{Name: "node", Value: "work", Focused: true})
	ac.Type = dg.InteractionApplicationCommandAutocomplete
	h.bot.onInteraction(ac)
	if r := h.api.lastResponse(); len(r.Data.Choices) != 1 || r.Data.Choices[0].Value != "n1" {
		t.Fatalf("autocomplete = %+v", r.Data.Choices)
	}
}

// -------------------------------------------------------------------- run

func TestRunDisabled(t *testing.T) {
	b, err := New(config.Default(), Deps{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- b.Run(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
}

func TestNewValidates(t *testing.T) {
	cfg := config.Default()
	cfg.Discord.TokenFile = "/x"
	if _, err := New(cfg, Deps{}); err == nil {
		t.Fatal("missing IDs accepted")
	}
}

func TestRunConnectsAndReconciles(t *testing.T) {
	h := newHarness(t)
	tok := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tok, []byte("secret\n"), 0o600)
	h.bot.cfg.TokenFile = tok
	h.inbox.questions["qr"] = core.Question{ID: "qr", SessionID: "s1", Text: "Still there?"}
	var gotToken string
	dials := 0
	h.bot.dial = func(token string, hd handler) (API, error) {
		dials++
		gotToken = token
		if dials == 1 {
			return nil, os.ErrDeadlineExceeded // first attempt fails: Run retries
		}
		return h.api, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.bot.Run(ctx) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		h.api.mu.Lock()
		opened := h.api.opened
		h.api.mu.Unlock()
		if opened {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("never opened")
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.bot.onReady()
	for h.kv(nsQuestion, "qr") == "" {
		if time.Now().After(deadline) {
			t.Fatal("open question not posted after ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Bus events are handled by the running loop.
	h.bus.Publish(core.TopicPullRequest, core.PullRequestOpened{SessionID: "s1", PR: core.PullRequest{Number: 9, URL: "https://x/9"}})
	for {
		found := false
		for _, m := range h.api.msgsIn(h.kv(nsSessionThread, "s1")) {
			found = found || strings.Contains(m.Content, "https://x/9")
		}
		if found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("bus event not handled")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if gotToken != "secret" {
		t.Fatalf("token = %q", gotToken)
	}
}

func TestQuestionWithPictures(t *testing.T) {
	h := newHarness(t)
	h.sync()
	h.bot.deps.Picture = func(id, name string) (core.InFile, error) {
		if name == "gone.png" {
			return core.InFile{}, core.ErrNotFound
		}
		return core.InFile{Name: name, Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(id + "/" + name)), nil }}, nil
	}
	files := func(rec questionPost) map[string]string {
		h.api.mu.Lock()
		defer h.api.mu.Unlock()
		return h.api.msgs[rec.last()].Files
	}
	rec := h.ask(core.Question{ID: "qp", SessionID: "s1", Text: "Which look?", Options: []string{"Desert", "Forest"},
		Images: []core.Attachment{{Name: "x.png"}, {Name: "y.jpg"}}})
	if f := files(rec); len(f) != 2 || f["1.png"] != "qp/x.png" || f["2.jpg"] != "qp/y.jpg" {
		t.Errorf("attached %v", f)
	}
	// A picture that is gone does not keep the question from being asked.
	rec = h.ask(core.Question{ID: "qg", SessionID: "s1", Text: "Which look?", Images: []core.Attachment{{Name: "x.png"}, {Name: "gone.png"}}})
	if f := files(rec); len(f) != 0 {
		t.Errorf("attached %v", f)
	}
}

func TestQuestionRecommendation(t *testing.T) {
	q := core.Question{ID: "q1", Text: "Which database?", Options: []string{"SQLite", "Postgres"},
		OptionNotes: []string{"nothing to run", ""}, Recommended: "SQLite", Details: "One writer.\nSmall data."}
	h := newHarness(t)
	got := strings.Join(h.bot.renderQuestion(t.Context(), q, modeButtons), "")
	for _, want := range []string{"\n> One writer.\n> Small data.", "**SQLite** (recommended): nothing to run", "\n**Postgres**\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	row := questionComponents(q, modeButtons)[0].(dg.ActionsRow).Components
	if row[0].(dg.Button).Style != dg.PrimaryButton || row[1].(dg.Button).Style != dg.SecondaryButton {
		t.Errorf("the recommended button does not stand out: %+v", row)
	}
}
