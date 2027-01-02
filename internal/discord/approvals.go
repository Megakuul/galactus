package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	dg "github.com/bwmarrin/discordgo"

	"github.com/megakuul/galactus/internal/core"
)

// Approvals is the lock in front of what a project delivers
// (*approval.Service). The bot obeys one person, the operator; only when they
// own the project do they get the buttons.
type Approvals interface {
	List(ctx context.Context, projectID string) ([]core.Approval, error)
	WithFor(ctx context.Context, a core.Approval) core.Approval
	Decide(ctx context.Context, id, userID string, approve bool) (core.Approval, error)
}

const (
	cidApprove = "a:y:" // a:y:<approval ID>
	cidRefuse  = "a:n:" // a:n:<approval ID>

	nsApproval = "discord.approval" // approval ID -> approvalPost JSON, while it is open
)

type approvalPost struct {
	ChannelID string `json:"channel_id"`
	MessageID string `json:"message_id"`
}

// operator is the user the bot's person is, "" when nobody can tell.
func (b *Bot) operator(ctx context.Context) string {
	if b.deps.People == nil {
		return ""
	}
	return b.deps.People.Operator(ctx)
}

// as has what ctx does count as the operator's: who else would it be from.
func (b *Bot) as(ctx context.Context) context.Context {
	if op := b.operator(ctx); op != "" {
		return core.WithAsker(ctx, op)
	}
	return ctx
}

// onApproval posts a request to the owner of a project, or says on the posted
// one what became of it.
func (b *Bot) onApproval(ctx context.Context, a core.Approval) {
	if b.deps.Approvals == nil {
		return
	}
	b.qMu.Lock()
	defer b.qMu.Unlock()
	var rec approvalPost
	posted, err := b.kvGetJSON(ctx, nsApproval, a.ID, &rec)
	if err != nil {
		return
	}
	switch {
	case a.Open() && !posted:
		b.postApproval(ctx, b.deps.Approvals.WithFor(ctx, a))
	case !a.Open() && posted:
		content, empty := b.approvalText(ctx, a), []dg.MessageComponent{}
		_, err := b.getAPI().Edit(&dg.MessageEdit{ID: rec.MessageID, Channel: rec.ChannelID, Content: &content, Components: &empty, AllowedMentions: noMentions()})
		if err != nil && !isUnknown(err) {
			b.log.Warn("request to an owner", "id", a.ID, "err", err)
			return
		}
		b.kvDel(ctx, nsApproval, a.ID)
	}
}

func (b *Bot) postApproval(ctx context.Context, a core.Approval) {
	op := b.operator(ctx)
	mine := op != "" && a.For == op
	var comps []dg.MessageComponent
	if mine {
		comps = []dg.MessageComponent{dg.ActionsRow{Components: []dg.MessageComponent{
			dg.Button{Label: "Approve", Style: dg.SuccessButton, CustomID: cidApprove + a.ID},
			dg.Button{Label: "Refuse", Style: dg.DangerButton, CustomID: cidRefuse + a.ID},
		}}}
	}
	text := b.approvalText(ctx, a)
	pictures := b.questionPictures(core.Question{ID: a.ID, Images: a.Images})
	for attempt := 0; ; attempt++ {
		ch, err := b.ensureInbox(ctx)
		var msgs []*dg.Message
		if err == nil {
			msgs, err = b.sendChunks(ch, []string{text}, comps, mine, pictures...)
			if err != nil && len(pictures) > 0 && !isUnknown(err) {
				pictures = nil
				msgs, err = b.sendChunks(ch, []string{text}, comps, mine)
			}
			if isUnknown(err) && attempt == 0 {
				b.forgetChannel(ctx, ch)
				continue
			}
		}
		if err != nil {
			b.log.Warn("request to an owner, tried again later", "id", a.ID, "err", err)
			return
		}
		if err := b.kvPutJSON(ctx, nsApproval, a.ID, approvalPost{ChannelID: ch, MessageID: msgs[0].ID}); err != nil {
			b.log.Warn("kv put", "err", err)
		}
		return
	}
}

// approvalText says who asked for it, in their words, and what it changes.
func (b *Bot) approvalText(ctx context.Context, a core.Approval) string {
	project := a.ProjectID
	if p, err := b.deps.Projects.Get(ctx, a.ProjectID); err == nil {
		project = p.Name
	}
	what := "delivered"
	switch a.Action {
	case core.LeaveDeploy:
		what = "deployed to " + plainName(a.Target)
	case core.LeaveRollback:
		what = "rolled back in " + plainName(a.Target)
	}
	var sb strings.Builder
	switch a.Decision {
	case core.ApprovalApproved:
		fmt.Fprintf(&sb, "✅ Approved: **%s** in **%s**\n", plainName(a.Title), plainName(project))
	case core.ApprovalRefused:
		fmt.Fprintf(&sb, "🚫 Refused: **%s** in **%s**\n", plainName(a.Title), plainName(project))
	case core.ApprovalReplaced:
		fmt.Fprintf(&sb, "~~Waiting for approval~~ **%s** in **%s**: the work changed or was given up.\n", plainName(a.Title), plainName(project))
	default:
		start, _ := b.call(ctx, a.For)
		fmt.Fprintf(&sb, "%s ✋ **%s** in **%s** is not %s until you approve it.\n", start, plainName(a.Title), plainName(project), what)
	}
	var words []string
	for _, x := range a.Asked {
		if t := strings.Join(strings.Fields(x.Text), " "); t != "" {
			words = append(words, fmt.Sprintf("**%s**: “%s”", plainName(x.Name), plainName(truncate(t, 350))))
		} else if line := "**" + plainName(x.Name) + "** " + core.AskedHow(x.How); len(words) == 0 || words[len(words)-1] != line {
			words = append(words, line)
		}
	}
	if n := len(words) - 3; n > 0 {
		words = append(words[:3], fmt.Sprintf("and %d more", n))
	}
	sb.WriteString(strings.Join(words, "\n"))
	added, deleted := 0, 0
	for _, f := range a.Files {
		added, deleted = added+f.Added, deleted+f.Deleted
	}
	fmt.Fprintf(&sb, "\n%d commit(s) up to `%s`, %d file(s), +%d −%d", len(a.Commits)+a.MoreCommits, shortCommit(a.Commit), len(a.Files)+a.MoreFiles, added, deleted)
	for _, c := range a.Commits[:min(len(a.Commits), 4)] {
		sb.WriteString("\n- " + plainName(truncate(c.Subject, 120)))
	}
	if len(a.Images) == 0 && a.NoImages != "" {
		sb.WriteString("\nNo pictures: " + plainName(truncate(a.NoImages, 200)))
	}
	if a.Open() {
		sb.WriteString("\n-# The files are under Needs you in the web UI. Only the owner of the project can decide.")
	}
	return truncate(sb.String(), msgLimit)
}

// reconcileApprovals posts what never made it here and settles what was
// decided meanwhile.
func (b *Bot) reconcileApprovals(ctx context.Context) {
	if b.deps.Approvals == nil {
		return
	}
	all, err := b.deps.Approvals.List(ctx, "")
	if err != nil {
		b.log.Warn("requests to owners", "err", err)
		return
	}
	posted, err := b.deps.Store.KVList(ctx, nsApproval)
	if err != nil {
		return
	}
	for _, a := range all {
		if _, ok := posted[a.ID]; ok != a.Open() {
			b.onApproval(ctx, a)
		}
		delete(posted, a.ID)
	}
	for id, raw := range posted { // its project was deleted
		var rec approvalPost
		if json.Unmarshal(raw, &rec) == nil {
			b.onApproval(ctx, core.Approval{ID: id, Title: "A request", ProjectID: "a deleted project", Decision: core.ApprovalReplaced})
		}
	}
}

func (b *Bot) decideApproval(i *dg.Interaction, id string, approve bool) {
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	op := b.operator(ctx)
	if b.deps.Approvals == nil || op == "" {
		b.ephemeral(i, "⚠️ Decide this in the web UI.")
		return
	}
	a, err := b.deps.Approvals.Decide(ctx, id, op, approve)
	if err != nil {
		b.ephemeral(i, "⚠️ Not decided: "+err.Error())
		return
	}
	// The change on the bus edits it too; whichever comes second does nothing.
	b.updateMessage(i, b.approvalText(ctx, a))
}
