package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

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
	}
}

// onLoginLost tells in the inbox that an account has to be logged in again.
func (b *Bot) onLoginLost(ctx context.Context, a core.Account) {
	label := a.Label
	if label == "" {
		label = a.ID
	}
	text := fmt.Sprintf("%s 🔑 The %s account **%s** has lost its login. It gets no work until you log it in again in the web UI under Accounts.",
		b.userMention(), a.Provider, label)
	b.postInbox(ctx, text, "lost login of account "+a.ID)
}

// onGuard tells in the inbox what the guard stopped. The message itself is
// left out: it is an attacker's text.
func (b *Bot) onGuard(ctx context.Context, g core.GuardReport) {
	who := g.UserName
	if who == "" {
		who = "somebody"
	}
	text := fmt.Sprintf("%s 🛡️ The guard has a report about **%s**", b.userMention(), who)
	if g.Blocked {
		text = fmt.Sprintf("%s 🛡️ **%s** was blocked", b.userMention(), who)
	}
	b.postInbox(ctx, text+": "+g.Reason+"\nSee Settings > Security reports in the web UI.", "guard report "+g.ID)
}

// postInbox posts to the inbox channel, which is made again if it is gone.
func (b *Bot) postInbox(ctx context.Context, text, what string) {
	for attempt := 0; ; attempt++ {
		ch, err := b.ensureInbox(ctx)
		if err == nil {
			_, err = b.sendChunks(ch, []string{text}, nil, true, nil)
			if isUnknown(err) && attempt == 0 {
				b.forgetChannel(ctx, ch)
				continue
			}
		}
		if err != nil {
			b.log.Warn("post to the inbox", "what", what, "err", err)
		}
		return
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

func (b *Bot) turnOf(sid string) *turn {
	t := b.turns[sid]
	if t == nil {
		t = &turn{}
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
			t := b.turnOf(e.SessionID)
			t.text, t.seq = d.Text, e.Seq
		}
	case core.EventDelta:
		// Ignored even if a publisher puts deltas on this topic: posting
		// them would flood the phone and duplicate the final message.
	case core.EventUser:
		t := b.turnOf(e.SessionID)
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
	t := b.turnOf(sid)
	if t.state == st {
		return
	}
	prev := t.state
	t.state = st
	if st == core.SessionRunning {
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
		line = "-# " + b.userMention() + " waiting for you"
	case core.SessionFailed:
		line = b.userMention() + " ❌ **Session failed**"
		if detail != "" {
			line += ": " + truncate(detail, 500)
		}
	case core.SessionLimited:
		line = b.userMention() + " ⏳ **Usage limit reached**" + b.limitLifts(ctx, sid, detail, until)
	case core.SessionPaused:
		line, mention = "-# ⏸️ Session paused.", false
	case core.SessionClosed:
		line, mention = "-# Session closed.", false
	case core.SessionWaiting:
		// The question itself is posted with a mention; nothing more here.
	}
	if text == "" && line == "" {
		return
	}
	chunks, file := turnMessages(text, line)
	if _, err := b.postToSessionFile(ctx, sid, chunks, mention, file); err != nil {
		b.log.Warn("post turn", "session", sid, "err", err)
		return
	}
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
	if _, err := b.postToSession(ctx, pr.SessionID, []string{text}, false); err != nil {
		b.log.Warn("post pull request", "session", pr.SessionID, "err", err)
	}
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
	if _, err := b.postToSession(ctx, d.SessionID, []string{text}, false); err != nil {
		b.log.Warn("post delivery", "session", d.SessionID, "err", err)
	}
}
