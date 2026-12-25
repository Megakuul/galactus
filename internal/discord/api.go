package discord

import (
	"errors"
	"fmt"
	"sync"

	dg "github.com/bwmarrin/discordgo"
)

// API is the part of Discord the bot uses. The bot never touches
// discordgo.Session directly, so every code path can run against a fake.
//
// discordgo's REST client already queues requests per rate-limit bucket and
// retries 429 responses, so implementations do not add their own limiter.
type API interface {
	// Open connects the gateway. Events are delivered to the handler given to
	// the dial function. After a successful Open the implementation
	// reconnects on its own.
	Open() error
	Close() error
	// BotUserID is known after the first Ready event.
	BotUserID() string

	GuildChannels(guildID string) ([]*dg.Channel, error)
	// Listened lists where the user may write to the bot, with the last
	// message of each: channels, active threads and the user's DM channel.
	Listened(guildID, userID string) ([]*dg.Channel, error)
	// MessagesAfter lists messages of a channel after an ID, in no order.
	MessagesAfter(channelID, after string, limit int) ([]*dg.Message, error)
	CreateChannel(guildID string, d dg.GuildChannelCreateData) (*dg.Channel, error)
	EditChannel(channelID string, d *dg.ChannelEdit) (*dg.Channel, error)
	// DeleteChannel deletes a channel with its threads and messages.
	DeleteChannel(channelID string) error
	// StartThread creates a public thread without a starter message.
	StartThread(channelID string, d *dg.ThreadStart) (*dg.Channel, error)

	Send(channelID string, m *dg.MessageSend) (*dg.Message, error)
	Edit(m *dg.MessageEdit) (*dg.Message, error)
	React(channelID, messageID, emoji string) error

	// SetCommands replaces the guild's slash commands with cmds.
	SetCommands(guildID string, cmds []*dg.ApplicationCommand) error
	Respond(i *dg.Interaction, r *dg.InteractionResponse) error
	// EditResponse edits the original response, which for a component
	// interaction is the message carrying the component.
	EditResponse(i *dg.Interaction, e *dg.WebhookEdit) error
	Followup(i *dg.Interaction, p *dg.WebhookParams) error
}

// handler receives gateway events. Calls may arrive concurrently.
type handler interface {
	onReady()
	onMessage(m *dg.Message)
	onInteraction(i *dg.Interaction)
	onChannelDelete(ch *dg.Channel)
}

// isUnknown reports whether err is Discord saying the channel or message no
// longer exists, which happens when the user deletes things by hand.
func isUnknown(err error) bool {
	var re *dg.RESTError
	if errors.As(err, &re) && re.Message != nil {
		return re.Message.Code == dg.ErrCodeUnknownChannel || re.Message.Code == dg.ErrCodeUnknownMessage
	}
	return false
}

// intents are the gateway intents the bot needs; docs/discord-setup.md
// explains each one.
const intents = dg.IntentsGuilds | dg.IntentsGuildMessages | dg.IntentsDirectMessages | dg.IntentsMessageContent

type gateway struct {
	s *dg.Session

	mu    sync.RWMutex
	botID string
	appID string
}

func dialGateway(token string, h handler) (API, error) {
	s, err := dg.New("Bot " + token)
	if err != nil {
		return nil, err
	}
	s.Identify.Intents = intents
	s.ShouldReconnectOnError = true
	s.ShouldRetryOnRateLimit = true
	s.StateEnabled = false
	g := &gateway{s: s}
	s.AddHandler(func(_ *dg.Session, r *dg.Ready) {
		g.mu.Lock()
		if r.User != nil {
			g.botID = r.User.ID
		}
		if r.Application != nil {
			g.appID = r.Application.ID
		}
		g.mu.Unlock()
		h.onReady()
	})
	s.AddHandler(func(_ *dg.Session, m *dg.MessageCreate) { h.onMessage(m.Message) })
	s.AddHandler(func(_ *dg.Session, i *dg.InteractionCreate) { h.onInteraction(i.Interaction) })
	s.AddHandler(func(_ *dg.Session, c *dg.ChannelDelete) { h.onChannelDelete(c.Channel) })
	s.AddHandler(func(_ *dg.Session, c *dg.ThreadDelete) { h.onChannelDelete(c.Channel) })
	return g, nil
}

func (g *gateway) Open() error  { return g.s.Open() }
func (g *gateway) Close() error { return g.s.Close() }

func (g *gateway) BotUserID() string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.botID
}

func (g *gateway) GuildChannels(guildID string) ([]*dg.Channel, error) {
	return g.s.GuildChannels(guildID)
}

func (g *gateway) Listened(guildID, userID string) ([]*dg.Channel, error) {
	out, err := g.s.GuildChannels(guildID)
	if err != nil {
		return nil, err
	}
	threads, err := g.s.GuildThreadsActive(guildID)
	if err != nil {
		return nil, err
	}
	out = append(out, threads.Threads...)
	// A user who takes no messages from the bot has not written it one either.
	if dm, err := g.s.UserChannelCreate(userID); err == nil {
		dm.Type = dg.ChannelTypeDM
		out = append(out, dm)
	}
	return out, nil
}

func (g *gateway) MessagesAfter(channelID, after string, limit int) ([]*dg.Message, error) {
	return g.s.ChannelMessages(channelID, limit, "", after, "")
}

func (g *gateway) CreateChannel(guildID string, d dg.GuildChannelCreateData) (*dg.Channel, error) {
	return g.s.GuildChannelCreateComplex(guildID, d)
}

func (g *gateway) EditChannel(channelID string, d *dg.ChannelEdit) (*dg.Channel, error) {
	return g.s.ChannelEdit(channelID, d)
}

func (g *gateway) DeleteChannel(channelID string) error {
	_, err := g.s.ChannelDelete(channelID)
	return err
}

func (g *gateway) StartThread(channelID string, d *dg.ThreadStart) (*dg.Channel, error) {
	return g.s.ThreadStartComplex(channelID, d)
}

func (g *gateway) Send(channelID string, m *dg.MessageSend) (*dg.Message, error) {
	return g.s.ChannelMessageSendComplex(channelID, m)
}

func (g *gateway) Edit(m *dg.MessageEdit) (*dg.Message, error) {
	return g.s.ChannelMessageEditComplex(m)
}

func (g *gateway) React(channelID, messageID, emoji string) error {
	return g.s.MessageReactionAdd(channelID, messageID, emoji)
}

func (g *gateway) SetCommands(guildID string, cmds []*dg.ApplicationCommand) error {
	g.mu.RLock()
	app := g.appID
	g.mu.RUnlock()
	if app == "" {
		return fmt.Errorf("application ID unknown before Ready")
	}
	_, err := g.s.ApplicationCommandBulkOverwrite(app, guildID, cmds)
	return err
}

func (g *gateway) Respond(i *dg.Interaction, r *dg.InteractionResponse) error {
	return g.s.InteractionRespond(i, r)
}

func (g *gateway) EditResponse(i *dg.Interaction, e *dg.WebhookEdit) error {
	_, err := g.s.InteractionResponseEdit(i, e)
	return err
}

func (g *gateway) Followup(i *dg.Interaction, p *dg.WebhookParams) error {
	_, err := g.s.FollowupMessageCreate(i, true, p)
	return err
}
