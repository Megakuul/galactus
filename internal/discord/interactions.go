package discord

import (
	"strconv"
	"strings"

	dg "github.com/bwmarrin/discordgo"

	"github.com/megakuul/galactus/internal/core"
)

// handleInteraction dispatches an (already authorised) interaction.
func (b *Bot) handleInteraction(i *dg.Interaction) {
	switch i.Type {
	case dg.InteractionApplicationCommand:
		b.handleCommand(i)
	case dg.InteractionApplicationCommandAutocomplete:
		b.handleAutocomplete(i)
	case dg.InteractionMessageComponent:
		b.handleComponent(i)
	case dg.InteractionModalSubmit:
		b.handleModal(i)
	}
}

func (b *Bot) handleComponent(i *dg.Interaction) {
	d, ok := i.Data.(dg.MessageComponentInteractionData)
	if !ok {
		return
	}
	id := d.CustomID
	switch {
	case strings.HasPrefix(id, cidOption):
		rest := strings.TrimPrefix(id, cidOption)
		k := strings.LastIndexByte(rest, ':')
		if k < 0 {
			return
		}
		idx, err := strconv.Atoi(rest[k+1:])
		if err != nil {
			return
		}
		b.answerOption(i, rest[:k], idx)
	case strings.HasPrefix(id, cidSelect):
		if len(d.Values) != 1 {
			return
		}
		idx, err := strconv.Atoi(d.Values[0])
		if err != nil {
			return
		}
		b.answerOption(i, strings.TrimPrefix(id, cidSelect), idx)
	case strings.HasPrefix(id, cidText):
		b.openAnswerModal(i, strings.TrimPrefix(id, cidText))
	case strings.HasPrefix(id, cidStart):
		rest := strings.TrimPrefix(id, cidStart)
		pid, iid, ok := strings.Cut(rest, ":")
		if !ok {
			return
		}
		b.startFromIdea(i, pid, iid)
	case strings.HasPrefix(id, cidAssign):
		if len(d.Values) != 1 {
			return
		}
		b.assignIdeaProject(i, strings.TrimPrefix(id, cidAssign), d.Values[0])
	case strings.HasPrefix(id, cidApprove):
		b.decideApproval(i, strings.TrimPrefix(id, cidApprove), true)
	case strings.HasPrefix(id, cidRefuse):
		b.decideApproval(i, strings.TrimPrefix(id, cidRefuse), false)
	case strings.HasPrefix(id, cidConfirm):
		b.onConfirm(i, strings.TrimPrefix(id, cidConfirm), true)
	case strings.HasPrefix(id, cidCancel):
		b.onConfirm(i, strings.TrimPrefix(id, cidCancel), false)
	}
}

func (b *Bot) answerOption(i *dg.Interaction, qid string, idx int) {
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	q, err := b.deps.Inbox.Get(ctx, qid)
	if err != nil {
		b.ephemeral(i, "⚠️ Could not load the question: "+err.Error())
		return
	}
	if idx < 0 || idx >= len(q.Options) {
		b.ephemeral(i, "⚠️ That option no longer exists.")
		return
	}
	b.answerInteraction(i, q, q.Options[idx])
}

// answerInteraction answers and edits the question message in the
// interaction response itself, so the buttons vanish at once.
func (b *Bot) answerInteraction(i *dg.Interaction, q core.Question, text string) {
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	mode := b.questionModeOf(ctx, q)
	q, conflict, err := b.answer(ctx, q.ID, text)
	if err != nil {
		b.ephemeral(i, "⚠️ Could not answer: "+err.Error())
		return
	}
	content := b.answeredContent(ctx, q, mode)
	empty := []dg.MessageComponent{}
	if i.Message != nil {
		err = b.getAPI().Respond(i, &dg.InteractionResponse{
			Type: dg.InteractionResponseUpdateMessage,
			Data: &dg.InteractionResponseData{Content: content, Components: empty, AllowedMentions: noMentions()},
		})
		if err != nil {
			b.log.Warn("respond", "err", err)
		} else {
			b.recordAnswered(ctx, q.ID)
		}
	} else {
		// A modal not opened from the message: edit the message directly.
		if err := b.markAnswered(ctx, q); err != nil {
			b.log.Warn("mark answered", "err", err)
		}
		msg := "✅ Answered."
		if conflict {
			msg = "This was already answered: " + truncate(q.Answer, 1500)
		}
		b.ephemeral(i, msg)
		return
	}
	if conflict {
		err := b.getAPI().Followup(i, &dg.WebhookParams{
			Content: "-# This was already answered elsewhere; your answer was not used.",
			Flags:   dg.MessageFlagsEphemeral, AllowedMentions: noMentions(),
		})
		if err != nil {
			b.log.Warn("followup", "err", err)
		}
	}
}

const modalAnswerField = "answer"

func (b *Bot) openAnswerModal(i *dg.Interaction, qid string) {
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	q, err := b.deps.Inbox.Get(ctx, qid)
	if err != nil {
		b.ephemeral(i, "⚠️ Could not load the question: "+err.Error())
		return
	}
	if q.Answered {
		// Answered from the web UI before the bus told us: show it instead
		// of asking again.
		content := b.answeredContent(ctx, q, b.questionModeOf(ctx, q))
		empty := []dg.MessageComponent{}
		if err := b.getAPI().Respond(i, &dg.InteractionResponse{
			Type: dg.InteractionResponseUpdateMessage,
			Data: &dg.InteractionResponseData{Content: content, Components: empty, AllowedMentions: noMentions()},
		}); err != nil {
			b.log.Warn("respond", "err", err)
		}
		b.recordAnswered(ctx, q.ID)
		return
	}
	err = b.getAPI().Respond(i, &dg.InteractionResponse{
		Type: dg.InteractionResponseModal,
		Data: &dg.InteractionResponseData{
			CustomID: cidModal + qid,
			Title:    "Answer the agent", // modal titles are limited to 45 characters
			Components: []dg.MessageComponent{dg.ActionsRow{Components: []dg.MessageComponent{dg.TextInput{
				CustomID:    modalAnswerField,
				Label:       "Your answer",
				Style:       dg.TextInputParagraph,
				Placeholder: truncate(firstLine(q.Text), 100),
				Required:    true,
				MaxLength:   4000,
			}}}},
		},
	})
	if err != nil {
		b.log.Warn("open modal", "err", err)
	}
}

func (b *Bot) handleModal(i *dg.Interaction) {
	d, ok := i.Data.(dg.ModalSubmitInteractionData)
	if !ok || !strings.HasPrefix(d.CustomID, cidModal) {
		return
	}
	qid := strings.TrimPrefix(d.CustomID, cidModal)
	text := strings.TrimSpace(textInputValue(d.Components, modalAnswerField))
	if text == "" {
		b.ephemeral(i, "Empty answer ignored.")
		return
	}
	b.answerInteraction(i, core.Question{ID: qid}, text)
}

// textInputValue digs the value out of the modal's rows; discordgo
// unmarshals components as pointers, tests may build values.
func textInputValue(comps []dg.MessageComponent, id string) string {
	for _, c := range comps {
		var inner []dg.MessageComponent
		switch r := c.(type) {
		case *dg.ActionsRow:
			inner = r.Components
		case dg.ActionsRow:
			inner = r.Components
		}
		for _, x := range inner {
			switch t := x.(type) {
			case *dg.TextInput:
				if t.CustomID == id {
					return t.Value
				}
			case dg.TextInput:
				if t.CustomID == id {
					return t.Value
				}
			}
		}
	}
	return ""
}
