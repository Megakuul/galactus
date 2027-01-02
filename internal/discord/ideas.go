package discord

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	dg "github.com/bwmarrin/discordgo"

	"github.com/megakuul/galactus/internal/core"
)

// handleMessage routes a message from the user (already authorised). It
// returns false when that has to be done again later.
func (b *Bot) handleMessage(m *dg.Message) bool {
	timeout := callTimeout
	if len(m.Attachments) > 0 {
		timeout = startTimeout // downloads
	}
	ctx, cancel := b.ctx(timeout)
	defer cancel()
	ctx = core.WithRequestKey(ctx, "discord/"+m.ID)

	if ref := m.MessageReference; ref != nil && ref.MessageID != "" {
		qid, err := b.kvGet(ctx, nsMsgQuestion, ref.MessageID)
		if err != nil {
			b.log.Warn("kv get", "err", err)
			return false
		}
		if qid != "" {
			return b.answerByReply(ctx, m, qid)
		}
	}

	text := messageText(m)
	if text == "" {
		return true
	}
	if m.GuildID == "" {
		return b.captureIdea(ctx, m, text, "")
	}
	kind, id, err := b.classify(ctx, m.ChannelID)
	if err != nil {
		b.log.Warn("classify channel", "err", err)
		return false
	}
	switch kind {
	case chInbox:
		return b.captureIdea(ctx, m, text, "")
	case chProject:
		return b.captureIdea(ctx, m, text, id)
	case chThread:
		if refs := fileRefs(m); len(refs) > 0 {
			text = b.withFiles(ctx, id, text, refs)
		}
		if err := b.deps.Sessions.Send(ctx, id, text); b.later(err) {
			return false
		} else if err != nil {
			b.reply(m, "⚠️ Could not send to the session: "+err.Error())
			return true
		}
		b.react(m, "📨")
	}
	return true
}

// messageText is the content plus links to attachments, which an agent can
// at least see referenced.
func messageText(m *dg.Message) string {
	text := strings.TrimSpace(m.Content)
	for _, a := range m.Attachments {
		if a != nil && a.URL != "" {
			text += "\n" + a.URL
		}
	}
	return strings.TrimSpace(text)
}

// captureIdea stores an idea and offers the next step: start a session
// (project known) or pick a project (unsorted).
func (b *Bot) captureIdea(ctx context.Context, m *dg.Message, text, projectID string) bool {
	idea, err := b.deps.Inbox.AddIdea(ctx, core.Idea{ProjectID: projectID, Text: text, Source: "discord", UserID: b.operator(ctx)})
	if b.later(err) {
		return false
	}
	if err != nil {
		b.reply(m, "⚠️ Could not save the idea: "+err.Error())
		return true
	}
	// The attachments are fetched when a session starts from the idea,
	// because only then is there a session to put them in.
	if refs := fileRefs(m); len(refs) > 0 {
		if err := b.kvPutJSON(ctx, nsIdeaFiles, idea.ID, refs); err != nil {
			b.log.Warn("kv put", "err", err)
		}
	}
	b.react(m, "✅")
	content, comps := b.ideaFollowup(ctx, idea)
	_, err = b.getAPI().Send(m.ChannelID, &dg.MessageSend{
		Content:         content,
		Components:      comps,
		Reference:       &dg.MessageReference{MessageID: m.ID, ChannelID: m.ChannelID, GuildID: m.GuildID},
		AllowedMentions: noMentions(),
	})
	if err != nil {
		b.log.Warn("idea followup", "err", err)
	}
	return true
}

func (b *Bot) ideaFollowup(ctx context.Context, idea core.Idea) (string, []dg.MessageComponent) {
	if idea.ProjectID != "" {
		return "-# Idea saved.", []dg.MessageComponent{dg.ActionsRow{Components: []dg.MessageComponent{
			dg.Button{Label: "Start session", Style: dg.PrimaryButton, CustomID: cidStart + idea.ProjectID + ":" + idea.ID},
		}}}
	}
	projects, err := b.liveProjects(ctx)
	if err != nil || len(projects) == 0 {
		return "-# Idea saved (unsorted). Create a project in the web UI to file it.", nil
	}
	note := "-# Idea saved (unsorted). File it under a project:"
	if len(projects) > maxSelectOpts {
		projects = projects[:maxSelectOpts]
		note += " (first 25 shown; the rest via the web UI)"
	}
	var opts []dg.SelectMenuOption
	for _, p := range projects {
		opts = append(opts, dg.SelectMenuOption{Label: truncate(p.Name, maxSelectLabel), Value: p.ID})
	}
	return note, []dg.MessageComponent{dg.ActionsRow{Components: []dg.MessageComponent{dg.SelectMenu{
		CustomID: cidAssign + idea.ID, Placeholder: "Project", Options: opts,
	}}}}
}

func (b *Bot) liveProjects(ctx context.Context) ([]core.Project, error) {
	all, err := b.deps.Projects.List(ctx)
	if err != nil {
		return nil, err
	}
	var out []core.Project
	for _, p := range all {
		if !p.Archived {
			out = append(out, p)
		}
	}
	return out, nil
}

// startFromIdea is the "Start session" button: start a session with the
// idea as prompt and hand the idea to it.
func (b *Bot) startFromIdea(i *dg.Interaction, projectID, ideaID string) {
	api := b.getAPI()
	b.startMu.Lock()
	if b.starting[ideaID] {
		b.startMu.Unlock()
		b.ephemeral(i, "Already starting this one.")
		return
	}
	b.starting[ideaID] = true
	b.startMu.Unlock()
	defer func() {
		b.startMu.Lock()
		delete(b.starting, ideaID)
		b.startMu.Unlock()
	}()

	// Starting creates a worktree and may take longer than the 3 s Discord
	// gives us to answer.
	if err := api.Respond(i, &dg.InteractionResponse{Type: dg.InteractionResponseDeferredMessageUpdate}); err != nil {
		b.log.Warn("defer", "err", err)
		return
	}
	ctx, cancel := b.ctx(startTimeout)
	defer cancel()
	idea, release, err := b.deps.Inbox.ClaimIdea(ctx, ideaID)
	if errors.Is(err, core.ErrConflict) {
		if idea, gerr := b.deps.Inbox.GetIdea(ctx, ideaID); gerr == nil && idea.SessionID != "" {
			b.finishIdeaMessage(ctx, i, idea.SessionID, "Already started")
			return
		}
		b.followupErr(i, "This idea is just being started", err)
		return
	}
	if err != nil {
		b.followupErr(i, "Could not find the idea", err)
		return
	}
	defer release()
	if idea.SessionID != "" {
		// Its session has ended. The button of an old message is no wish to
		// start it again; the web UI has one for that.
		b.finishIdeaMessage(ctx, i, idea.SessionID, "Already started")
		return
	}
	if idea.ProjectID != "" {
		projectID = idea.ProjectID // moved since the button was posted
	}
	if w, ok := b.deps.Inbox.(interface {
		Ahead(ctx context.Context) (map[string][]core.IdeaAhead, error)
	}); ok {
		ahead, err := w.Ahead(ctx)
		if err != nil {
			b.followupErr(i, "Could not start the idea", err)
			return
		}
		if len(ahead[idea.ID]) > 0 {
			b.followupErr(i, "Not started: "+core.AheadReason(projectID, ahead[idea.ID])+". The web UI can start it anyway.", nil)
			return
		}
	}
	var refs []fileRef
	b.kvGetJSON(ctx, nsIdeaFiles, idea.ID, &refs)
	refs = stillNamed(refs, idea.Text)
	_, canAdd := b.deps.Sessions.(fileAdder)
	// Whoever wrote it answers for it, not who starts it.
	if idea.UserID == "" && idea.Source == "discord" {
		idea.UserID = b.operator(ctx) // from before that was recorded
	}
	ctx = core.WithAuthor(ctx, idea.UserID)
	prompt := idea.Text
	if len(refs) > 0 && canAdd {
		// Files can only be added to an existing session, so the prompt
		// follows once they are in place.
		prompt = ""
	}
	s, err := b.deps.Sessions.Start(ctx, core.StartSession{
		ProjectID: projectID,
		Title:     truncate(firstLine(idea.Text), 80),
		Prompt:    prompt,
		IdeaID:    idea.ID,
	})
	if err != nil {
		b.startFailed(ctx, i, projectID, err)
		return
	}
	if prompt == "" {
		if err := b.deps.Sessions.Send(ctx, s.ID, b.withFiles(ctx, s.ID, idea.Text, refs)); err != nil {
			b.followupErr(i, "Session started, but the idea could not be sent to it", err)
		}
	}
	if err := b.deps.Inbox.AssignIdea(ctx, idea.ID, s.ID); err != nil {
		b.log.Warn("assign idea", "idea", idea.ID, "err", err)
	}
	b.kvDel(ctx, nsIdeaFiles, idea.ID)
	b.finishIdeaMessage(ctx, i, s.ID, "Session started")
}

// IdeaHasFiles reports whether the idea was written down with attachments
// that a session started from it should get.
func (b *Bot) IdeaHasFiles(ctx context.Context, ideaID string) bool {
	var refs []fileRef
	b.kvGetJSON(ctx, nsIdeaFiles, ideaID, &refs)
	_, canAdd := b.deps.Sessions.(fileAdder)
	return canAdd && len(refs) > 0
}

// stillNamed drops the attachments whose link was taken out of the idea's text
// in the console, which is the only place where it shows them.
func stillNamed(refs []fileRef, text string) []fileRef {
	return slices.DeleteFunc(refs, func(f fileRef) bool { return !strings.Contains(text, f.URL) })
}

// AddIdeaFiles copies the idea's attachments into a session that was started
// from it elsewhere and returns text with their paths in place of the URLs.
func (b *Bot) AddIdeaFiles(ctx context.Context, sessionID, ideaID, text string) string {
	var refs []fileRef
	b.kvGetJSON(ctx, nsIdeaFiles, ideaID, &refs)
	refs = stillNamed(refs, text)
	text = b.withFiles(ctx, sessionID, text, refs)
	b.kvDel(ctx, nsIdeaFiles, ideaID)
	return text
}

// startFailed explains a failed start after a deferred response. When no
// account has usage left it says when one frees up and sets a reminder.
func (b *Bot) startFailed(ctx context.Context, i *dg.Interaction, projectID string, err error) {
	msg := b.startFailedText(ctx, i, projectID, err)
	ferr := b.getAPI().Followup(i, &dg.WebhookParams{Content: truncate(msg, msgLimit), Flags: dg.MessageFlagsEphemeral, AllowedMentions: noMentions()})
	if ferr != nil {
		b.log.Warn("followup", "err", ferr)
	}
}

// accountReminder is the ping for when an account frees up, posted in the
// project's channel (else where the user asked).
func (b *Bot) accountReminder(ctx context.Context, i *dg.Interaction, projectID string, err error) (reminder, bool) {
	var na *core.NoAccountError
	if !errors.As(err, &na) || na.Until.IsZero() {
		return reminder{}, false
	}
	ch := i.ChannelID
	if projectID != "" {
		if c, cerr := b.ensureProjectChannel(ctx, projectID); cerr == nil {
			ch = c
		}
	}
	return reminder{At: na.Until, ChannelID: ch,
		Text: fmt.Sprintf("⏰ A %s account has usage again. Start the session now if you still want it.", na.Provider)}, true
}

// noAccountText phrases *core.NoAccountError for a person; other errors
// are passed through.
func noAccountText(err error) string {
	var na *core.NoAccountError
	if !errors.As(err, &na) {
		return err.Error()
	}
	if len(na.NeedLogin) > 0 {
		s := fmt.Sprintf("no %s account can take it: %s in the web UI.", na.Provider, core.LoginNeeded(na.NeedLogin))
		if !na.Until.IsZero() {
			s += " The others are at their limit until " + discordTime(na.Until) + "."
		}
		return s
	}
	if na.Until.IsZero() {
		return fmt.Sprintf("no enabled %s account. Add or enable one in the web UI.", na.Provider)
	}
	return fmt.Sprintf("every %s account is at its limit; the first frees up %s.", na.Provider, discordTime(na.Until))
}

func (b *Bot) finishIdeaMessage(ctx context.Context, i *dg.Interaction, sessionID, verb string) {
	content := verb + "."
	if s, err := b.deps.Sessions.Get(ctx, sessionID); err == nil {
		if th, err := b.ensureThread(ctx, s); err == nil {
			content = fmt.Sprintf("%s: <#%s>", verb, th)
		} else {
			b.log.Warn("session thread", "err", err)
		}
	}
	empty := []dg.MessageComponent{}
	if err := b.getAPI().EditResponse(i, &dg.WebhookEdit{Content: &content, Components: &empty}); err != nil {
		b.log.Warn("edit idea message", "err", err)
	}
}

// assignIdeaProject files an unsorted idea under a project. Inbox.MoveIdea
// publishes the change.
func (b *Bot) assignIdeaProject(i *dg.Interaction, ideaID, projectID string) {
	api := b.getAPI()
	if err := api.Respond(i, &dg.InteractionResponse{Type: dg.InteractionResponseDeferredMessageUpdate}); err != nil {
		b.log.Warn("defer", "err", err)
		return
	}
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	p, err := b.deps.Projects.Get(ctx, projectID)
	if err != nil {
		b.followupErr(i, "Unknown project", err)
		return
	}
	idea, err := b.deps.Inbox.GetIdea(ctx, ideaID)
	if err != nil {
		b.followupErr(i, "Could not find the idea", err)
		return
	}
	if idea.ProjectID != "" && idea.ProjectID != projectID {
		b.followupErr(i, "Idea is already filed elsewhere", core.ErrConflict)
		return
	}
	if err := b.deps.Inbox.MoveIdea(ctx, idea.ID, projectID); err != nil {
		b.followupErr(i, "Could not file the idea", err)
		return
	}
	idea.ProjectID = projectID
	content := fmt.Sprintf("-# Idea filed under **%s**.", p.Name)
	if ch, err := b.ensureProjectChannel(ctx, p.ID); err == nil {
		content = fmt.Sprintf("-# Idea filed under <#%s>.", ch)
	}
	_, buttons := b.ideaFollowup(ctx, idea)
	if err := api.EditResponse(i, &dg.WebhookEdit{Content: &content, Components: &buttons}); err != nil {
		b.log.Warn("edit idea message", "err", err)
	}
}

func (b *Bot) ephemeral(i *dg.Interaction, text string) {
	err := b.getAPI().Respond(i, &dg.InteractionResponse{
		Type: dg.InteractionResponseChannelMessageWithSource,
		Data: &dg.InteractionResponseData{Content: truncate(text, msgLimit), Flags: dg.MessageFlagsEphemeral, AllowedMentions: noMentions()},
	})
	if err != nil {
		b.log.Warn("respond", "err", err)
	}
}

// followupErr reports a failure after a deferred response.
func (b *Bot) followupErr(i *dg.Interaction, what string, err error) {
	msg := "⚠️ " + what
	if err != nil {
		msg += ": " + err.Error()
	}
	if errors.Is(err, core.ErrNotFound) {
		msg = "⚠️ " + what + " (it may have been removed)."
	}
	ferr := b.getAPI().Followup(i, &dg.WebhookParams{Content: truncate(msg, msgLimit), Flags: dg.MessageFlagsEphemeral, AllowedMentions: noMentions()})
	if ferr != nil {
		b.log.Warn("followup", "err", ferr)
	}
}
