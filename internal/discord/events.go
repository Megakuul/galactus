package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	dg "github.com/bwmarrin/discordgo"

	"github.com/megakuul/galactus/internal/core"
)

// handleBus runs on the Run goroutine only; turns is not locked for that reason.
func (b *Bot) handleBus(ctx context.Context, m core.Message) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	switch m.Topic {
	case core.TopicSessionEvent:
		if e, ok := payload[core.Event](m.Payload); ok {
			b.onSessionEvent(ctx, e)
		}
	case core.TopicSessionState:
		if s, ok := payload[core.Session](m.Payload); ok {
			b.onState(ctx, s.ID, s.State, "", s.LimitedUntil, 0)
		}
	case core.TopicQuestion:
		if q, ok := payload[core.Question](m.Payload); ok {
			var err error
			if q.Answered {
				b.record(ctx, histEntry{Key: "q:" + q.ID + ":answered", T: orNow(q.AnsweredAt, b.now()), Kind: histAnswered, ProjectID: q.ProjectID, SessionID: q.SessionID})
				err = b.markAnswered(ctx, q)
			} else {
				b.record(ctx, histEntry{Key: "q:" + q.ID + ":asked", T: orNow(q.AskedAt, b.now()), Kind: histAsked, ProjectID: q.ProjectID, SessionID: q.SessionID})
				err = b.postQuestion(ctx, q)
			}
			if err != nil {
				b.log.Warn("question", "id", q.ID, "err", err)
			}
		}
	case core.TopicPullRequest:
		if pr, ok := payload[core.PullRequestOpened](m.Payload); ok {
			b.onPullRequest(ctx, pr)
		}
	case core.TopicDelivery:
		if d, ok := payload[core.Delivered](m.Payload); ok {
			b.onDelivery(ctx, d)
		}
	case core.TopicProject:
		if p, ok := payload[core.Project](m.Payload); ok {
			b.onProject(ctx, p)
		}
	case core.TopicDeployment:
		if d, ok := payload[core.Deployment](m.Payload); ok {
			b.onDeployment(ctx, d)
		}
	case core.TopicAccountLogin:
		if a, ok := payload[core.Account](m.Payload); ok {
			b.onLoginLost(ctx, a)
		}
	case core.TopicGuard:
		if g, ok := payload[core.GuardReport](m.Payload); ok && g.Closed.IsZero() {
			b.onGuard(ctx, g)
		}
	case core.TopicApproval:
		if a, ok := payload[core.Approval](m.Payload); ok {
			b.onApproval(ctx, a)
		}
	case core.TopicClusters:
		if v, ok := payload[[]core.ClusterView](m.Payload); ok {
			b.onClusters(ctx, v)
		}
	case core.TopicTrouble:
		if v, ok := payload[[]core.Trouble](m.Payload); ok {
			b.onTrouble(ctx, v)
		}
	}
}

// serverPost is the message about a cluster machine that is gone.
type serverPost struct {
	Name      string `json:"name"`
	ChannelID string `json:"channel_id"`
	MessageID string `json:"message_id"`
	Failed    bool   `json:"failed,omitempty"` // that a service could not start elsewhere was told
}

func (b *Bot) serviceName(ctx context.Context, v core.ClusterService) string {
	if p, err := b.deps.Projects.Get(ctx, v.ProjectID); err == nil && p.Name != "" {
		return p.Name + ": " + v.Name
	}
	return v.Name
}

// onClusters tells in the inbox, once, that a cluster machine is gone while
// services on it wait for a decision, and crosses that out when it is settled.
func (b *Bot) onClusters(ctx context.Context, all []core.ClusterView) {
	told, err := b.deps.Store.KVList(ctx, nsServer)
	if err != nil {
		b.log.Warn("kv list", "ns", nsServer, "err", err)
		return
	}
	for _, l := range core.LostServers(all) {
		// Told again when what was to happen by itself failed.
		var rec serverPost
		told, failed := told[l.Machine.ID] != nil && json.Unmarshal(told[l.Machine.ID], &rec) == nil, false
		names := make([]string, len(l.Services))
		for i, v := range l.Services {
			names[i] = b.serviceName(ctx, v) + " " + v.Outlook(time.Now())
			failed = failed || (v.FailoverMinutes > 0 && v.FailoverAt.IsZero() && v.MoveError != "") || v.CopyProblem != ""
		}
		if told && (!failed || rec.Failed) {
			continue
		}
		text := fmt.Sprintf("%s 🛑 Server **%s** is gone: it does not answer (cluster %s).\n%s\nSee Deploy in the web UI: wait for the server, or start its services on another one from their latest backup.",
			b.userMention(), l.Machine.Name, l.Cluster.Name, truncate(strings.Join(names, "\n"), 1000))
		msg := b.postInbox(ctx, text, "lost server "+l.Machine.ID)
		if msg == nil {
			continue // tried again with the next change of a cluster
		}
		if err := b.kvPutJSON(ctx, nsServer, l.Machine.ID, serverPost{l.Machine.Name, msg.ChannelID, msg.ID, failed}); err != nil {
			b.log.Warn("kv put", "err", err)
		}
	}
	for _, v := range core.TookOver(all, time.Now()) {
		// Not what the notice about its server says below.
		var at time.Time
		if ok, err := b.kvGetJSON(ctx, nsTaken, v.ID, &at); err != nil || ok && at.Equal(v.Restored.At) {
			continue
		}
		if err := b.kvPutJSON(ctx, nsTaken, v.ID, v.Restored.At); err != nil {
			b.log.Warn("kv put", "err", err)
			continue
		}
		if told[v.Restored.MachineID] == nil {
			b.post(ctx, "taken:"+v.ID, outboxPost{Text: fmt.Sprintf("🔁 Server **%s** was lost. %s went on elsewhere with %s. What was written after that is lost.",
				v.Restored.Machine, b.serviceName(ctx, v), v.Restored.Data(fmt.Sprintf("<t:%d:f>", v.Restored.Backup.Unix())))})
		}
	}
	for id := range told {
		if !core.ServerSettled(all, id) {
			continue
		}
		var rec serverPost
		if ok, err := b.kvGetJSON(ctx, nsServer, id, &rec); err == nil && ok {
			text := fmt.Sprintf("✅ ~~Server **%s** is gone~~ Settled: it answers again, or nothing on it waits for you any more.", rec.Name)
			for _, v := range core.FailedOver(all, id) {
				text += fmt.Sprintf("\n%s runs elsewhere with %s. What was written on that server since is lost.", b.serviceName(ctx, v), v.Restored.Data(fmt.Sprintf("<t:%d:f>", v.Restored.Backup.Unix())))
			}
			if _, err := b.getAPI().Edit(&dg.MessageEdit{ID: rec.MessageID, Channel: rec.ChannelID, Content: &text, AllowedMentions: noMentions()}); err != nil && !isUnknown(err) {
				b.log.Warn("edit the notice about a server", "server", id, "err", err)
				continue
			}
		}
		b.kvDel(ctx, nsServer, id)
	}
}

// troublePost is the message about a core.Trouble.
type troublePost struct {
	Title     string `json:"title"`
	ChannelID string `json:"channel_id"`
	MessageID string `json:"message_id"`
	Severe    bool   `json:"severe,omitempty"`
}

// onTrouble tells in the inbox once of each trouble, again when it became
// worse, and crosses it out when it is over. What fails is tried again with
// the next message, which comes every minute while there is any.
func (b *Bot) onTrouble(ctx context.Context, open []core.Trouble) {
	told, err := b.deps.Store.KVList(ctx, nsTrouble)
	if err != nil {
		b.log.Warn("kv list", "ns", nsTrouble, "err", err)
		return
	}
	over := func(id string, rec troublePost, text string) bool {
		if _, err := b.getAPI().Edit(&dg.MessageEdit{ID: rec.MessageID, Channel: rec.ChannelID, Content: &text, AllowedMentions: noMentions()}); err != nil && !isUnknown(err) {
			b.log.Warn("edit the notice about a trouble", "trouble", id, "err", err)
			return false
		}
		return true
	}
	for _, t := range open {
		var rec troublePost
		was := told[t.ID] != nil && json.Unmarshal(told[t.ID], &rec) == nil
		delete(told, t.ID)
		if t.Quiet || was && (!t.Severe || rec.Severe) {
			continue
		}
		msg := b.postInbox(ctx, fmt.Sprintf("%s ⚠️ **%s**\n%s", b.userMention(), t.Title, truncate(t.Text, 1000)), "trouble "+t.ID)
		if msg == nil {
			continue
		}
		if was {
			over(t.ID, rec, fmt.Sprintf("~~%s~~ It became worse, see below.", rec.Title))
		}
		if err := b.kvPutJSON(ctx, nsTrouble, t.ID, troublePost{t.Title, msg.ChannelID, msg.ID, t.Severe}); err != nil {
			b.log.Warn("kv put", "err", err)
		}
	}
	for id, raw := range told {
		var rec troublePost
		if json.Unmarshal(raw, &rec) == nil && !over(id, rec, fmt.Sprintf("✅ ~~%s~~ It is over.", rec.Title)) {
			continue
		}
		b.kvDel(ctx, nsTrouble, id)
	}
}

// onLoginLost tells in the inbox that an account has to be logged in again.
func (b *Bot) onLoginLost(ctx context.Context, a core.Account) {
	label := a.Label
	if label == "" {
		label = a.ID
	}
	start := b.userMention()
	if b.deps.People != nil {
		start, _ = b.call(ctx, b.deps.People.OwnerOf(ctx, core.KindAccount, a.ID))
	}
	text := fmt.Sprintf("%s 🔑 The %s account **%s** has lost its login. It gets no work until you log it in again in the web UI under Accounts.",
		start, a.Provider, label)
	b.post(ctx, "login:"+a.ID, outboxPost{Text: text})
}

// onGuard tells in the inbox what the guard stopped. The message itself is
// left out: it is an attacker's text.
func (b *Bot) onGuard(ctx context.Context, g core.GuardReport) {
	who := g.UserName
	if who == "" {
		who = "somebody"
	}
	if g.Category == core.GuardPurpose {
		// The owner has to read what it is to decide, and it is no attack.
		start := b.userMention()
		if b.deps.People != nil {
			start, _ = b.call(ctx, g.For)
		}
		b.post(ctx, "guard:"+g.ID, outboxPost{Text: fmt.Sprintf("%s ✋ **%s** asks for something in a project of yours that does not seem to fit it, so no agent has it yet: “%s”\n%s\nLet it through or refuse it under Needs you in the web UI.",
			start, plainName(who), plainName(truncate(g.Text, 400)), plainName(g.Reason))})
		return
	}
	text := fmt.Sprintf("%s 🛡️ The guard has a report about **%s**", b.userMention(), who)
	if g.Blocked {
		text = fmt.Sprintf("%s 🛡️ **%s** was blocked", b.userMention(), who)
	}
	b.post(ctx, "guard:"+g.ID, outboxPost{Text: text + ": " + g.Reason + "\nSee Settings > Security reports in the web UI."})
}

// postInbox posts to the inbox channel, which is made again if it is gone. It
// returns the message, nil if that failed.
func (b *Bot) postInbox(ctx context.Context, text, what string) *dg.Message {
	for attempt := 0; ; attempt++ {
		var sent []*dg.Message
		ch, err := b.ensureInbox(ctx)
		if err == nil {
			sent, err = b.sendChunks(ch, []string{text}, nil, true)
			if isUnknown(err) && attempt == 0 {
				b.forgetChannel(ctx, ch)
				continue
			}
		}
		if err != nil {
			b.log.Warn("post to the inbox", "what", what, "err", err)
			return nil
		}
		return sent[0]
	}
}

// payload accepts both values and pointers, since publishers differ.
func payload[T any](p any) (T, bool) {
	switch v := p.(type) {
	case T:
		return v, true
	case *T:
		if v != nil {
			return *v, true
		}
	}
	var zero T
	return zero, false
}

func orNow(t, now time.Time) time.Time {
	if t.IsZero() {
		return now
	}
	return t
}

func (b *Bot) turnOf(ctx context.Context, sid string) *turn {
	t := b.turns[sid]
	if t == nil {
		t = &turn{}
		if st, err := b.kvGet(ctx, nsSessionState, sid); err == nil {
			t.state = core.SessionState(st)
		}
		b.turns[sid] = t
	}
	return t
}

func (b *Bot) onSessionEvent(ctx context.Context, e core.Event) {
	switch e.Kind {
	case core.EventAssistant:
		// One complete message (core contract); streaming pieces are
		// EventDelta and never reach the thread.
		var d struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(e.Data, &d) == nil && strings.TrimSpace(d.Text) != "" {
			// Only the last assistant text before the turn ends is posted;
			// text before a tool call is narration, not the answer.
			t := b.turnOf(ctx, e.SessionID)
			t.text, t.seq = d.Text, e.Seq
		}
	case core.EventDelta:
		// Ignored even if a publisher puts deltas on this topic: posting
		// them would flood the phone and duplicate the final message.
	case core.EventUser:
		t := b.turnOf(ctx, e.SessionID)
		t.text, t.seq = "", 0
	case core.EventState:
		var d struct {
			State  core.SessionState `json:"state"`
			Detail string            `json:"detail"`
			Until  time.Time         `json:"until"`
		}
		if json.Unmarshal(e.Data, &d) == nil && d.State != "" {
			b.onState(ctx, e.SessionID, d.State, d.Detail, d.Until, e.Seq)
		}
	}
}

// onState posts the end of a turn and state changes the user cares about.
// Both TopicSessionState and state events lead here; repeats are dropped.
func (b *Bot) onState(ctx context.Context, sid string, st core.SessionState, detail string, until time.Time, seq int64) {
	t := b.turnOf(ctx, sid)
	if t.state == st {
		return
	}
	prev := t.state
	t.state = st
	if st == core.SessionRunning {
		b.keepState(ctx, sid, st)
		return
	}

	text, tseq := t.text, t.seq
	t.text, t.seq = "", 0
	if text == "" && seq > 0 {
		// The assistant event may have been dropped by the bus (slow
		// subscriber); read the tail of the stream instead.
		text, tseq = b.lastAssistantText(ctx, sid, seq)
	}
	if text != "" {
		posted, _ := b.kvGet(ctx, nsSessionSeq, sid)
		if p, _ := strconv.ParseInt(posted, 10, 64); tseq > 0 && tseq <= p {
			text = "" // already posted before a restart
		}
	}
	if st == core.SessionIdle && (prev == core.SessionRunning || text != "") {
		key := fmt.Sprintf("turn:%s:%d", sid, seq)
		if seq == 0 {
			key = fmt.Sprintf("turn:%s:t%d", sid, b.now().UnixNano())
		}
		b.record(ctx, histEntry{Key: key, T: b.now(), Kind: histTurn, SessionID: sid})
	}

	var line string
	mention := true
	switch st {
	case core.SessionIdle:
		line, mention = "-# Turn finished.", false
	case core.SessionFailed:
		line = "❌ **Session failed**"
		if detail != "" {
			line += ": " + truncate(detail, 500)
		}
		line, mention = b.whoGoesOn(ctx, sid, line, ". Galactus tells it to go on")
	case core.SessionLimited:
		line, mention = b.whoGoesOn(ctx, sid, "⏳ **Usage limit reached**"+b.limitLifts(ctx, sid, detail, until)+b.freeElsewhere(ctx, sid), "")
	case core.SessionPaused:
		line, mention = "-# ⏸️ Session paused.", false
	case core.SessionClosed:
		line, mention = "-# Session closed.", false
	case core.SessionWaiting:
		// The question itself is posted with a mention; nothing more here.
	}
	if text == "" && line == "" {
		b.keepState(ctx, sid, st)
		return
	}
	chunks, file := turnMessages(text, line)
	if _, err := b.postToSessionFile(ctx, sid, chunks, mention, file); err != nil {
		b.log.Warn("post turn", "session", sid, "err", err)
		if errors.Is(err, core.ErrNotFound) {
			b.keepState(ctx, sid, st)
		} else {
			t.state = prev // catchUp posts it
		}
		return
	}
	b.keepState(ctx, sid, st)
	if tseq > 0 {
		if err := b.kvPut(ctx, nsSessionSeq, sid, strconv.FormatInt(tseq, 10)); err != nil {
			b.log.Warn("kv put", "err", err)
		}
	}
}

// maxInlineChunks is how many messages a reply may take before the bot
// posts only the start and attaches the whole text as a file.
const maxInlineChunks = 3

// maxReplyFile keeps the attachment well under Discord's upload limit for
// bots (10 MiB).
const maxReplyFile = 8 << 20

// turnMessages lays out a turn's reply and status line: inline when short,
// otherwise the first chunk plus the full text as reply.md.
func turnMessages(text, line string) ([]string, *attachment) {
	body := text
	if line != "" {
		if body != "" {
			body += "\n\n"
		}
		body += line
	}
	chunks := chunk(body, msgLimit)
	if len(chunks) <= maxInlineChunks {
		return chunks, nil
	}
	note := fmt.Sprintf("\n-# Full reply (%d characters) attached as reply.md.", len([]rune(text)))
	tail := note
	if line != "" {
		tail += "\n\n" + line
	}
	head := ""
	if c := chunk(text, msgLimit-dlen(tail)); len(c) > 0 {
		head = c[0]
	}
	data := []byte(text)
	if len(data) > maxReplyFile {
		data = append([]byte(strings.ToValidUTF8(string(data[:maxReplyFile]), "")), "\n\n(cut: the rest is in the web UI)\n"...)
	}
	return []string{head + tail}, &attachment{Name: "reply.md", ContentType: "text/markdown; charset=utf-8", Data: data}
}

func (b *Bot) lastAssistantText(ctx context.Context, sid string, seq int64) (string, int64) {
	evs, err := b.deps.Sessions.Events(ctx, sid, max(0, seq-200), 200)
	if err != nil {
		return "", 0
	}
	for i := len(evs) - 1; i >= 0; i-- {
		e := evs[i]
		if e.Seq > seq {
			continue
		}
		if e.Kind == core.EventUser {
			break
		}
		if e.Kind == core.EventAssistant {
			var d struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(e.Data, &d) == nil && strings.TrimSpace(d.Text) != "" {
				return d.Text, e.Seq
			}
		}
	}
	return "", 0
}

// whoGoesOn mentions the user if a session that stopped does not go on without
// them, and says why; byItself is added if it does.
func (b *Bot) whoGoesOn(ctx context.Context, sid, line, byItself string) (string, bool) {
	why, known, project := "", false, ""
	if t, ok := b.deps.Sessions.(interface {
		Stuck(ctx context.Context, s core.Session) (string, error)
	}); ok {
		if s, err := b.deps.Sessions.Get(ctx, sid); err == nil {
			project = s.ProjectID
			why, err = t.Stuck(ctx, s)
			known = err == nil
		}
	}
	switch {
	case known && why == "":
		return line + byItself + ".", false
	case why != "":
		line += ". It needs you: " + truncate(why, 300)
	}
	start, mine := b.callForSession(ctx, sid, project)
	return start + " " + line, mine
}

// limitLifts says when the limit ends, as a Discord timestamp so the phone
// shows it in local time. The event's "until" comes first, then the
// session's LimitedUntil.
func (b *Bot) limitLifts(ctx context.Context, sid, detail string, until time.Time) string {
	if until.IsZero() {
		if s, err := b.deps.Sessions.Get(ctx, sid); err == nil {
			until = s.LimitedUntil
		}
	}
	if until.After(b.now()) {
		return ", lifts " + discordTime(until)
	}
	if detail != "" {
		return ": " + truncate(detail, 300)
	}
	return ""
}

// freeElsewhere says that another account could take the session over. Not
// which one: everybody in the channel reads it.
func (b *Bot) freeElsewhere(ctx context.Context, sid string) string {
	f, ok := b.deps.Sessions.(interface {
		FreeAccount(ctx context.Context, sessionID string) (*core.FreeAccount, error)
	})
	if !ok {
		return ""
	}
	a, err := f.FreeAccount(ctx, sid)
	switch {
	case err != nil || a == nil:
		return ""
	case a.ByItself:
		return ". Another account has room: the session goes on there by itself in a moment, nothing to do"
	}
	return ". Another account has room: open the session in the console to move it there"
}

// discordTime renders t relative and as a clock time in the reader's zone.
func discordTime(t time.Time) string {
	u := t.Unix()
	return fmt.Sprintf("<t:%d:R> (<t:%d:t>)", u, u)
}

func (b *Bot) onPullRequest(ctx context.Context, pr core.PullRequestOpened) {
	if pr.PR.URL == "" {
		return
	}
	pid := pr.ProjectID
	if pid == "" && pr.SessionID != "" {
		if s, err := b.deps.Sessions.Get(ctx, pr.SessionID); err == nil {
			pid = s.ProjectID
		}
	}
	b.record(ctx, histEntry{Key: "pr:" + pr.PR.URL, T: orNow(pr.OpenedAt, b.now()), Kind: histPR, ProjectID: pid, SessionID: pr.SessionID,
		Text: fmt.Sprintf("#%d", pr.PR.Number)})
	if pr.SessionID == "" {
		return
	}
	title := pr.PR.Title
	if title == "" {
		title = pr.PR.Branch
	}
	text := fmt.Sprintf("🔀 Pull request #%d: %s\n%s", pr.PR.Number, truncate(title, 200), pr.PR.URL)
	b.post(ctx, "pr:"+pr.PR.URL, outboxPost{SessionID: pr.SessionID, Text: text})
}

// deliverer is the capability of Deps.Projects (*project.Service has it)
// behind /pr: deliver a session's work the way its project is set up.
type deliverer interface {
	Deliver(ctx context.Context, projectID, checkoutID, actingSessionID, title, body string) (core.Delivery, error)
}

func shortCommit(sha string) string {
	if len(sha) > 10 {
		return sha[:10]
	}
	return sha
}

// onDelivery tells the session's thread that its work was pushed onto the
// default branch. Pull requests come as their own topic.
func (b *Bot) onDelivery(ctx context.Context, d core.Delivered) {
	if d.SessionID == "" || d.Commit == "" {
		return
	}
	text := fmt.Sprintf("🚀 Shipped `%s` to %s", shortCommit(d.Commit), d.Branch)
	if d.Title != "" {
		text += ": " + truncate(d.Title, 200)
	}
	if d.URL != "" {
		text += "\n" + d.URL
	}
	b.post(ctx, "delivery:"+d.SessionID+":"+d.Commit, outboxPost{SessionID: d.SessionID, Text: text})
}
