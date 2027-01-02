package discord

import (
	"context"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// People is what the bot asks about the users of the installation
// (*access.Service). The bot knows one person on Discord, the operator: what
// concerns somebody else is posted for the record, without a mention.
type People interface {
	// Concerns returns the user a session needs when it needs somebody,
	// core.Everyone for all.
	Concerns(ctx context.Context, sessionID, projectID string) string
	ConcernsDeployment(ctx context.Context, d core.Deployment, deliveries []core.Delivered) string
	OwnerOf(ctx context.Context, kind, id string) string
	// Addressee returns a user's name and whether the operator is meant.
	Addressee(ctx context.Context, userID string) (name string, operator bool)
	// Operator is the user the bot obeys.
	Operator(ctx context.Context) string
}

// addressee is who a user ID stands for: mine when the bot's user is meant.
func (b *Bot) addressee(ctx context.Context, userID string) (name string, mine bool) {
	if b.deps.People == nil {
		return "", true
	}
	return b.deps.People.Addressee(ctx, userID)
}

// call starts a message about what concerns a user: with a mention when that
// is the bot's, otherwise with their name.
func (b *Bot) call(ctx context.Context, userID string) (start string, mention bool) {
	name, mine := b.addressee(ctx, userID)
	if mine {
		return b.userMention(), true
	}
	return "For **" + plainName(name) + "**:", false
}

// callForSession is call for whom a session needs.
func (b *Bot) callForSession(ctx context.Context, sessionID, projectID string) (string, bool) {
	if b.deps.People == nil || sessionID == "" {
		return b.userMention(), true
	}
	return b.call(ctx, b.deps.People.Concerns(ctx, sessionID, projectID))
}

// callForDeployment is call for whom a deployment concerns.
func (b *Bot) callForDeployment(ctx context.Context, d core.Deployment) (string, bool) {
	if b.deps.People == nil {
		return b.userMention(), true
	}
	var all []core.Delivered
	if d.Automatic && b.deps.Deliveries != nil {
		var err error
		if all, err = b.deps.Deliveries(ctx, d.ProjectID, 200); err != nil {
			b.log.Warn("whose work was deployed", "deployment", d.ID, "err", err)
		}
	}
	return b.call(ctx, b.deps.People.ConcernsDeployment(ctx, d, all))
}

// plainName keeps a name from formatting or mentioning.
func plainName(name string) string {
	return strings.NewReplacer("*", "", "_", "", "`", "", "<", "", ">", "", "@", "", "~", "", "|", "", "\n", " ").Replace(name)
}

// passedOn says under a posted question that it is for somebody else now.
func (b *Bot) passedOn(ctx context.Context, q core.Question, rec *questionPost) error {
	start, mine := b.call(ctx, q.For)
	text := start + " this question is yours now."
	if by, _ := b.addressee(ctx, q.PassedBy); by != "" && q.PassedBy != q.For {
		text = start + " this question was passed on by " + plainName(by) + "."
	}
	if q.PassNote != "" {
		text += "\n> " + strings.ReplaceAll(truncate(q.PassNote, 1000), "\n", "\n> ")
	}
	if _, err := b.sendChunks(rec.ChannelID, []string{text}, nil, mine); err != nil && !isUnknown(err) {
		return err
	}
	if mine && b.quietNow() {
		b.queueQuestion(ctx, q.ID)
	}
	rec.For = q.For
	return b.kvPutJSON(ctx, nsQuestion, q.ID, *rec)
}
