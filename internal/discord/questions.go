package discord

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	dg "github.com/bwmarrin/discordgo"

	"github.com/megakuul/galactus/internal/core"
)

// questionPost is what the bot remembers about a posted question.
type questionPost struct {
	ChannelID string `json:"channel_id"`
	// MessageIDs of all chunks; the last one carries the components.
	MessageIDs []string `json:"message_ids"`
	Mode       string   `json:"mode"`
	Answered   bool     `json:"answered"`
	// For is core.Question.For when it was posted or last passed on.
	For string `json:"for,omitempty"`
}

func (p questionPost) last() string { return p.MessageIDs[len(p.MessageIDs)-1] }

// Answer modes, chosen by what Discord can show for the options.
const (
	modeText     = "text"     // no options
	modeButtons  = "buttons"  // up to 20 buttons, label <= 80
	modeSelect   = "select"   // up to 25 select options, label <= 100
	modeNumbered = "numbered" // anything else: a numbered list, answer by number
)

const (
	maxButtons     = 20 // 4 rows of 5; the 5th row holds "Answer with text"
	maxButtonLabel = 80
	maxSelectOpts  = 25
	maxSelectLabel = 100
)

func questionMode(opts []string) string {
	if len(opts) == 0 {
		return modeText
	}
	longest := 0
	for _, o := range opts {
		if strings.TrimSpace(o) == "" {
			return modeNumbered
		}
		longest = max(longest, dlen(o))
	}
	switch {
	case len(opts) <= maxButtons && longest <= maxButtonLabel:
		return modeButtons
	case len(opts) <= maxSelectOpts && longest <= maxSelectLabel:
		return modeSelect
	}
	return modeNumbered
}

// Custom IDs. Question IDs are 26 characters, well under the 100 limit.
const (
	cidOption = "q:o:" // q:o:<qid>:<index>
	cidSelect = "q:s:" // q:s:<qid>
	cidText   = "q:t:" // q:t:<qid> opens the modal
	cidModal  = "q:m:" // q:m:<qid>
	cidStart  = "i:s:" // i:s:<projectID>:<ideaID>
	cidAssign = "i:p:" // i:p:<ideaID>
	// Confirmations (cidConfirm, cidCancel) are in deploy.go.
)

// maxPictureBytes is what one message carries: Discord's limit for a server
// without boosts.
const maxPictureBytes = 10 << 20

// questionPictures reads the pictures of a question, numbered like its
// options. All of them or none: a choice with one missing misleads.
func (b *Bot) questionPictures(q core.Question) []attachment {
	if b.deps.Picture == nil {
		return nil
	}
	var out []attachment
	room := int64(maxPictureBytes)
	for i, img := range q.Images {
		data, err := b.readPicture(q.ID, img.Name, room)
		if err != nil {
			b.log.Warn("picture of a question", "id", q.ID, "name", img.Name, "err", err)
			return nil
		}
		room -= int64(len(data))
		out = append(out, attachment{Name: fmt.Sprintf("%d%s", i+1, filepath.Ext(img.Name)), ContentType: http.DetectContentType(data), Data: data})
	}
	return out
}

func (b *Bot) readPicture(questionID, name string, room int64) ([]byte, error) {
	f, err := b.deps.Picture(questionID, name)
	if err != nil {
		return nil, err
	}
	src, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer src.Close()
	data, err := io.ReadAll(io.LimitReader(src, room+1))
	if err == nil && int64(len(data)) > room {
		err = errors.New("the pictures are too large for one message")
	}
	return data, err
}

// renderQuestion returns the message chunks of an unanswered question.
func (b *Bot) renderQuestion(ctx context.Context, q core.Question, mode string) []string {
	var sb strings.Builder
	start, _ := b.call(ctx, q.For)
	sb.WriteString(start)
	sb.WriteString(" ❓ **Question**\n")
	sb.WriteString(q.Text)
	if q.Details != "" {
		sb.WriteString("\n> " + strings.ReplaceAll(q.Details, "\n", "\n> "))
	}
	if len(q.Images) > 0 {
		fmt.Fprintf(&sb, "\n-# %d pictures", len(q.Images))
		if len(q.Options) > 0 {
			sb.WriteString(", in the order of the choices")
		}
		sb.WriteString("; the console shows them large.")
	}
	if mode == modeNumbered || q.Recommended != "" || len(q.OptionNotes) > 0 {
		sb.WriteString("\n")
		for i, o := range q.Options {
			if mode == modeNumbered {
				fmt.Fprintf(&sb, "\n**%d.** %s", i+1, o)
			} else {
				fmt.Fprintf(&sb, "\n**%s**", o)
			}
			if o == q.Recommended {
				sb.WriteString(" (recommended)")
			}
			if i < len(q.OptionNotes) && q.OptionNotes[i] != "" {
				sb.WriteString(": " + q.OptionNotes[i])
			}
		}
	}
	if mode == modeNumbered {
		sb.WriteString("\n-# Reply to this message with a number or your own answer.")
	} else {
		sb.WriteString("\n-# Or reply to this message to answer in text.")
	}
	return chunk(sb.String(), msgLimit)
}

// answeredContent is the last chunk with the answer instead of the hint.
func (b *Bot) answeredContent(ctx context.Context, q core.Question, mode string) string {
	c := b.renderQuestion(ctx, q, mode)
	last := c[len(c)-1]
	if i := strings.LastIndex(last, "\n-# "); i >= 0 {
		last = last[:i]
	}
	ans := "\n\n✅ **Answer:** " + q.Answer
	if dlen(last)+dlen(ans) > msgLimit {
		ans = truncate(ans, msgLimit-dlen(last))
	}
	return last + ans
}

func questionComponents(q core.Question, mode string) []dg.MessageComponent {
	textBtn := dg.Button{Label: "Answer with text", Style: dg.SecondaryButton, CustomID: cidText + q.ID}
	var rows []dg.MessageComponent
	switch mode {
	case modeButtons:
		var row []dg.MessageComponent
		for i, o := range q.Options {
			style := dg.PrimaryButton
			if q.Recommended != "" && o != q.Recommended {
				style = dg.SecondaryButton
			}
			row = append(row, dg.Button{Label: o, Style: style, CustomID: fmt.Sprintf("%s%s:%d", cidOption, q.ID, i)})
			if len(row) == 5 {
				rows = append(rows, dg.ActionsRow{Components: row})
				row = nil
			}
		}
		if len(row) > 0 {
			rows = append(rows, dg.ActionsRow{Components: row})
		}
	case modeSelect:
		var opts []dg.SelectMenuOption
		for i, o := range q.Options {
			opts = append(opts, dg.SelectMenuOption{Label: o, Value: strconv.Itoa(i)})
		}
		rows = append(rows, dg.ActionsRow{Components: []dg.MessageComponent{dg.SelectMenu{
			CustomID: cidSelect + q.ID, Placeholder: "Choose an answer", Options: opts,
		}}})
	}
	return append(rows, dg.ActionsRow{Components: []dg.MessageComponent{textBtn}})
}

// questionTarget is the session thread, else the project channel, else the inbox.
func (b *Bot) questionTarget(ctx context.Context, q core.Question) (string, error) {
	if q.SessionID != "" {
		s, err := b.deps.Sessions.Get(ctx, q.SessionID)
		if err == nil {
			return b.ensureThread(ctx, s)
		}
		if !errors.Is(err, core.ErrNotFound) {
			return "", err
		}
	}
	if q.ProjectID != "" {
		return b.ensureProjectChannel(ctx, q.ProjectID)
	}
	return b.ensureInbox(ctx)
}

// postQuestion posts an open question once. It is safe to call repeatedly.
func (b *Bot) postQuestion(ctx context.Context, q core.Question) error {
	b.qMu.Lock()
	defer b.qMu.Unlock()
	var rec questionPost
	if ok, err := b.kvGetJSON(ctx, nsQuestion, q.ID, &rec); err != nil || ok {
		if ok && !rec.Answered && rec.For != q.For && rec.For != "" {
			return b.passedOn(ctx, q, &rec)
		}
		return err
	}
	mode := questionMode(q.Options)
	chunks := b.renderQuestion(ctx, q, mode)
	_, mine := b.addressee(ctx, q.For)
	comps := questionComponents(q, mode)
	pictures := b.questionPictures(q)
	var msgs []*dg.Message
	for attempt := 0; ; attempt++ {
		ch, err := b.questionTarget(ctx, q)
		if err != nil {
			return err
		}
		msgs, err = b.sendChunks(ch, chunks, comps, mine, pictures...)
		if err != nil && len(pictures) > 0 && !isUnknown(err) {
			// Discord refused the upload, or it did not get through: the
			// question matters more than its pictures.
			b.log.Warn("question with pictures", "id", q.ID, "err", err)
			pictures = nil
			msgs, err = b.sendChunks(ch, chunks, comps, mine)
		}
		if isUnknown(err) && attempt == 0 && len(msgs) == 0 {
			b.forgetChannel(ctx, ch)
			continue
		}
		if err != nil && len(msgs) < len(chunks) {
			// Partly posted: remember nothing so the next reconcile tries
			// again; a duplicate beats a question without buttons.
			return err
		}
		rec.ChannelID = ch
		break
	}
	for _, m := range msgs {
		rec.MessageIDs = append(rec.MessageIDs, m.ID)
		if err := b.kvPut(ctx, nsMsgQuestion, m.ID, q.ID); err != nil {
			return err
		}
	}
	rec.Mode, rec.For = mode, q.For
	if mine && b.quietNow() {
		b.queueQuestion(ctx, q.ID)
	}
	return b.kvPutJSON(ctx, nsQuestion, q.ID, rec)
}

// markAnswered edits the posted question to show the answer and removes its
// components. Used for answers from anywhere: Discord or the web UI.
func (b *Bot) markAnswered(ctx context.Context, q core.Question) error {
	b.qMu.Lock()
	defer b.qMu.Unlock()
	var rec questionPost
	ok, err := b.kvGetJSON(ctx, nsQuestion, q.ID, &rec)
	if err != nil || !ok || rec.Answered || len(rec.MessageIDs) == 0 {
		return err
	}
	content := b.answeredContent(ctx, q, rec.Mode)
	empty := []dg.MessageComponent{}
	_, err = b.getAPI().Edit(&dg.MessageEdit{
		ID: rec.last(), Channel: rec.ChannelID,
		Content: &content, Components: &empty, AllowedMentions: noMentions(),
	})
	if err != nil && !isUnknown(err) {
		return err
	}
	rec.Answered = true
	return b.kvPutJSON(ctx, nsQuestion, q.ID, rec)
}

// recordAnswered notes that an interaction response already updated the message.
func (b *Bot) recordAnswered(ctx context.Context, qid string) {
	b.qMu.Lock()
	defer b.qMu.Unlock()
	var rec questionPost
	if ok, err := b.kvGetJSON(ctx, nsQuestion, qid, &rec); err != nil || !ok {
		return
	}
	rec.Answered = true
	if err := b.kvPutJSON(ctx, nsQuestion, qid, rec); err != nil {
		b.log.Warn("kv put", "err", err)
	}
}

func (b *Bot) questionModeOf(ctx context.Context, q core.Question) string {
	var rec questionPost
	if ok, _ := b.kvGetJSON(ctx, nsQuestion, q.ID, &rec); ok && rec.Mode != "" {
		return rec.Mode
	}
	return questionMode(q.Options)
}

// answer files the answer. On ErrConflict (answered elsewhere first) it
// returns the stored question and conflict=true instead of an error.
func (b *Bot) answer(ctx context.Context, qid, text string) (q core.Question, conflict bool, err error) {
	actx := ctx
	if op := b.operator(ctx); op != "" {
		actx = core.WithActor(ctx, op)
	}
	err = b.deps.Inbox.Answer(actx, qid, text)
	conflict = errors.Is(err, core.ErrConflict)
	if err != nil && !conflict {
		return q, false, err
	}
	q, gerr := b.deps.Inbox.Get(ctx, qid)
	if gerr != nil {
		return q, conflict, gerr
	}
	if !q.Answered && !conflict {
		// The inbox accepted the answer but Get raced; show what we sent.
		q.Answered, q.Answer = true, text
	}
	return q, conflict, nil
}

// reconcileQuestions posts open questions that never made it to Discord
// (bot offline, bus drop) and closes posts answered while we were away.
func (b *Bot) reconcileQuestions(ctx context.Context) error {
	open, err := b.deps.Inbox.Open(ctx, "")
	if err != nil {
		return err
	}
	isOpen := map[string]bool{}
	for _, q := range open {
		isOpen[q.ID] = true
		if err := b.postQuestion(ctx, q); err != nil {
			b.log.Warn("post question", "id", q.ID, "err", err)
		}
	}
	posted, err := b.deps.Store.KVList(ctx, nsQuestion)
	if err != nil {
		return err
	}
	for qid := range posted {
		if isOpen[qid] {
			continue
		}
		var rec questionPost
		if ok, _ := b.kvGetJSON(ctx, nsQuestion, qid, &rec); !ok || rec.Answered {
			continue
		}
		q, err := b.deps.Inbox.Get(ctx, qid)
		if err != nil || !q.Answered {
			continue
		}
		if err := b.markAnswered(ctx, q); err != nil {
			b.log.Warn("mark answered", "id", qid, "err", err)
		}
	}
	return nil
}

// answerByReply handles a message that replies to a question message.
func (b *Bot) answerByReply(ctx context.Context, m *dg.Message, qid string) bool {
	text := strings.TrimSpace(m.Content)
	if text == "" {
		return true
	}
	q, err := b.deps.Inbox.Get(ctx, qid)
	if b.later(err) {
		return false
	}
	if err != nil {
		b.reply(m, "⚠️ Could not load the question: "+err.Error())
		return true
	}
	if b.questionModeOf(ctx, q) == modeNumbered {
		if n, err := strconv.Atoi(text); err == nil && n >= 1 && n <= len(q.Options) {
			text = q.Options[n-1]
		}
	}
	q, conflict, err := b.answer(ctx, qid, text)
	if b.later(err) {
		return false
	}
	if err != nil {
		b.reply(m, "⚠️ Could not answer: "+err.Error())
		return true
	}
	if err := b.markAnswered(ctx, q); err != nil {
		b.log.Warn("mark answered", "id", qid, "err", err)
	}
	if conflict {
		b.reply(m, "This was already answered: "+truncate(q.Answer, 1500))
		return true
	}
	b.react(m, "✅")
	return true
}

func (b *Bot) react(m *dg.Message, emoji string) {
	if err := b.getAPI().React(m.ChannelID, m.ID, emoji); err != nil {
		b.log.Warn("react", "err", err)
	}
}

func (b *Bot) reply(m *dg.Message, text string) {
	_, err := b.getAPI().Send(m.ChannelID, &dg.MessageSend{
		Content:         truncate(text, msgLimit),
		Reference:       &dg.MessageReference{MessageID: m.ID, ChannelID: m.ChannelID, GuildID: m.GuildID},
		AllowedMentions: noMentions(),
	})
	if err != nil {
		b.log.Warn("reply", "err", err)
	}
}
