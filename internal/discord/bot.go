// Package discord is the Discord bot (requirement R9.2): the fast path from a
// phone for writing down ideas, answering the questions agents queued,
// starting and handing off sessions and following deployments (R10). The rest
// lives in the web UI.
//
// The bot obeys exactly one Discord user (config.Discord.UserID) in exactly
// one guild (config.Discord.GuildID) and that user's direct messages. Every
// other message and interaction is dropped without a reply, because the bot
// can start agents that act with the user's GitHub and model accounts and
// deploy to production servers.
package discord

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	dg "github.com/bwmarrin/discordgo"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/deploysetup"
)

// Deps are the core services the bot uses.
type Deps struct {
	// Store holds the bot's own state in KV. /digest also reads
	// ListQuestions and TailEvents; the bot writes nothing else through it.
	Store    core.Store
	Projects core.Projects
	// Sessions may also implement fileAdder; then attachments are copied
	// into the session instead of being passed on as URLs.
	Sessions core.Sessions
	Inbox    core.Inbox
	Nodes    core.Nodes
	Bus      core.Bus
	// Accounts is optional. Without it /usage and /handoff are not offered.
	Accounts core.Accounts
	// Deployments is optional. Without it there are no deployment notices
	// and no /deploy, /rollback, /clusters or /deployments.
	Deployments core.Deployments
	// Picture opens a picture of a question. Optional: without it questions
	// are posted as text.
	Picture func(questionID, name string) (core.InFile, error)
	// People says whom something concerns. Optional: without it everything is
	// the bot's one user's.
	People People
	// Approvals: what waits for the owner of a project. nil: not shown.
	Approvals Approvals
	// Deliveries lists what reached the default branch, newest first, to tell
	// whose work an automatic deployment was. Optional.
	Deliveries func(ctx context.Context, projectID string, limit int) ([]core.Delivered, error)
	// Logger is optional; slog.Default() is used when nil.
	Logger *slog.Logger
}

// KV namespaces. Separate namespaces so KVList stays cheap and unambiguous.
const (
	nsMeta          = "discord"                  // see the meta* keys
	nsProjectChan   = "discord.project_channel"  // project ID -> channel ID
	nsSessionThread = "discord.session_thread"   // session ID -> thread ID
	nsThreadSession = "discord.thread_session"   // thread ID -> session ID
	nsQuestion      = "discord.question"         // question ID -> questionPost JSON
	nsMsgQuestion   = "discord.message_question" // message ID -> question ID
	nsSessionSeq    = "discord.session_seq"      // session ID -> last posted assistant Seq
	nsArchived      = "discord.archived"         // project ID -> time its channel was marked archived
	nsDeploy        = "discord.deployment"       // deployment ID -> deployPosted JSON
	nsConfirm       = "discord.confirm"          // token -> pendingConfirm JSON
	nsIdeaFiles     = "discord.idea_files"       // idea ID -> []fileRef JSON
	nsQuietQueue    = "discord.quiet_queue"      // question ID -> time queued (RFC3339)
	nsReminder      = "discord.reminder"         // ID -> reminder JSON
	nsTrouble       = "discord.trouble"          // core.Trouble.ID -> troublePost JSON
	nsServer        = "discord.lost_server"      // cluster machine ID -> serverPost JSON
	nsTaken         = "discord.taken_over"       // service ID -> when a server went on with it, of those told
)

// Keys in nsMeta.
const (
	metaCategory   = "category"
	metaInbox      = "inbox"
	metaHistory    = "history"     // []histEntry JSON, capped
	metaLastSeen   = "last_seen"   // RFC3339: the user's last interaction
	metaQuiet      = "quiet"       // quietConfig JSON
	metaQuietFlush = "quiet_flush" // RFC3339: when quiet hours were last closed out
)

const (
	categoryName   = "galactus"
	inboxName      = "inbox"
	reconcileEvery = 5 * time.Minute
	timerEvery     = time.Minute
	callTimeout    = 30 * time.Second
	// startTimeout is longer because starting a session creates a worktree.
	startTimeout = 2 * time.Minute
	// handoffTimeout: a handoff first lets the old agent update the memory
	// files. Discord's interaction token lives 15 minutes.
	handoffTimeout = 10 * time.Minute
)

type Bot struct {
	cfg  config.Discord
	deps Deps
	log  *slog.Logger

	deploySetup *deploysetup.Setup

	dial func(token string, h handler) (API, error)

	apiMu sync.RWMutex
	api   API

	// base is the context of Run; gateway handlers derive from it.
	baseMu sync.RWMutex
	base   context.Context

	// chMu serialises creation of categories, channels and threads so that
	// concurrent events do not create duplicates. qMu does the same for
	// question messages. Lock order: qMu before chMu.
	chMu sync.Mutex
	qMu  sync.Mutex
	// cfMu makes taking a confirmation one-shot; histMu and remMu serialise
	// read-modify-write of KV lists; quietMu guards the cached quiet config.
	cfMu    sync.Mutex
	histMu  sync.Mutex
	remMu   sync.Mutex
	quietMu sync.Mutex
	quietC  *quietConfig // nil: not loaded yet

	startMu  sync.Mutex
	starting map[string]bool // idea IDs with a session start in flight

	readyCh        chan struct{}
	commandsSet    atomic.Bool
	syncInProgress atomic.Bool
	takeMu         sync.Mutex // one message at a time (inbound.go)

	// Only touched by the Run loop goroutine.
	turns map[string]*turn

	now      func() time.Time
	http     *http.Client
	cdnHosts []string
}

// turn collects what the bot needs to post when a session's turn ends.
type turn struct {
	text  string
	seq   int64
	state core.SessionState
}

// New validates the configuration. A bot without a token file is valid and
// does nothing in Run.
func New(cfg config.Config, deps Deps) (*Bot, error) {
	d := cfg.Discord
	log := deps.Logger
	if log == nil {
		log = slog.Default()
	}
	b := &Bot{
		cfg:      d,
		deps:     deps,
		log:      log.With("component", "discord"),
		dial:     dialGateway,
		readyCh:  make(chan struct{}, 1),
		turns:    map[string]*turn{},
		starting: map[string]bool{},
		base:     context.Background(),
		now:      time.Now,
		cdnHosts: discordCDNHosts,

		deploySetup: &deploysetup.Setup{Deployments: deps.Deployments, Sessions: deps.Sessions},
	}
	b.http = b.downloadClient()
	if d.TokenFile == "" {
		return b, nil
	}
	if d.GuildID == "" || d.UserID == "" {
		return nil, errors.New("discord: guild_id and user_id are required when token_file is set")
	}
	if deps.Store == nil || deps.Projects == nil || deps.Sessions == nil || deps.Inbox == nil || deps.Nodes == nil || deps.Bus == nil {
		return nil, errors.New("discord: Store, Projects, Sessions, Inbox, Nodes and Bus are required")
	}
	return b, nil
}

// Run connects and serves until ctx ends. It returns nil at once when the
// bot is disabled. Connection failures are retried with backoff; once
// connected, discordgo reconnects on its own.
func (b *Bot) Run(ctx context.Context) error {
	if b.cfg.TokenFile == "" {
		b.log.Info("discord bot disabled: discord.token_file is empty")
		return nil
	}
	token, err := config.Secret(b.cfg.TokenFile)
	if err != nil {
		return fmt.Errorf("discord: read token: %w", err)
	}
	if token == "" {
		return errors.New("discord: token file is empty")
	}
	b.baseMu.Lock()
	b.base = ctx
	b.baseMu.Unlock()

	// Deliberately not the delta topic: the thread gets complete messages only.
	sub, unsubscribe := b.deps.Bus.Subscribe(core.TopicSessionEvent, core.TopicSessionState, core.TopicQuestion,
		core.TopicPullRequest, core.TopicDelivery, core.TopicProject, core.TopicDeployment, core.TopicAccountLogin, core.TopicGuard, core.TopicApproval, core.TopicClusters, core.TopicTrouble)
	defer unsubscribe()

	backoff := time.Second
	for {
		api, err := b.dial(token, b)
		if err == nil {
			b.setAPI(api)
			if err = api.Open(); err == nil {
				defer api.Close()
				break
			}
		}
		b.log.Warn("discord connect failed, retrying", "err", err, "in", backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 5*time.Minute)
	}
	b.log.Info("discord connected")

	tick := time.NewTicker(reconcileEvery)
	defer tick.Stop()
	timer := time.NewTicker(timerEvery)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-b.readyCh:
			b.sync(ctx)
			b.readMissed(ctx)
			b.catchUp(ctx)
		case <-tick.C:
			b.sync(ctx)
			b.readMissed(ctx)
			b.catchUp(ctx)
		case <-timer.C:
			b.timers(ctx)
		case m, ok := <-sub:
			if !ok {
				return errors.New("discord: bus subscription closed")
			}
			b.handleBus(ctx, m)
		}
	}
}

func (b *Bot) setAPI(a API) {
	b.apiMu.Lock()
	b.api = a
	b.apiMu.Unlock()
}

func (b *Bot) getAPI() API {
	b.apiMu.RLock()
	defer b.apiMu.RUnlock()
	return b.api
}

func (b *Bot) ctx(d time.Duration) (context.Context, context.CancelFunc) {
	b.baseMu.RLock()
	base := b.base
	b.baseMu.RUnlock()
	return context.WithTimeout(b.as(base), d)
}

// ------------------------------------------------------------ authorisation

// allowedMessage is the gate for every message. Bots (including this one)
// and webhooks never pass, which also prevents loops on our own posts.
func (b *Bot) allowedMessage(m *dg.Message) bool {
	if m == nil || m.Author == nil || m.Author.Bot || m.WebhookID != "" {
		return false
	}
	if m.Author.ID == "" || m.Author.ID != b.cfg.UserID {
		return false
	}
	if bot := b.getAPI(); bot != nil && m.Author.ID == bot.BotUserID() {
		return false
	}
	// An empty guild ID is a DM. Bots cannot join group DMs, so a DM from the
	// user is a conversation between the user and this bot.
	return m.GuildID == "" || m.GuildID == b.cfg.GuildID
}

// allowedInteraction is the gate for every interaction: commands,
// autocomplete, buttons, selects and modals.
func (b *Bot) allowedInteraction(i *dg.Interaction) bool {
	if i == nil {
		return false
	}
	var uid string
	switch {
	case i.GuildID != "":
		if i.GuildID != b.cfg.GuildID || i.Member == nil || i.Member.User == nil {
			return false
		}
		uid = i.Member.User.ID
	default:
		if i.User == nil {
			return false
		}
		uid = i.User.ID
	}
	return uid != "" && uid == b.cfg.UserID
}

// interactionUser is the user behind an interaction, the same way
// allowedInteraction determines it.
func interactionUser(i *dg.Interaction) string {
	if i.GuildID != "" {
		if i.Member != nil && i.Member.User != nil {
			return i.Member.User.ID
		}
		return ""
	}
	if i.User != nil {
		return i.User.ID
	}
	return ""
}

// ----------------------------------------------------------- gateway events

func (b *Bot) onReady() {
	select {
	case b.readyCh <- struct{}{}:
	default:
	}
}

func (b *Bot) onMessage(m *dg.Message) {
	b.take(m) // else readMissed does
}

func (b *Bot) onInteraction(i *dg.Interaction) {
	if !b.allowedInteraction(i) {
		return
	}
	// /digest reads the previous value and touches afterwards. Autocomplete
	// is typing, not an interaction that should reset the digest.
	if i.Type != dg.InteractionApplicationCommandAutocomplete && !isCommand(i, "digest") {
		b.touch()
	}
	b.handleInteraction(i)
}

func (b *Bot) onChannelDelete(ch *dg.Channel) {
	if ch == nil || ch.ID == "" {
		return
	}
	if ch.GuildID != "" && ch.GuildID != b.cfg.GuildID {
		return
	}
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	b.forgetChannel(ctx, ch.ID)
}

// sync makes the guild match the projects and posts questions that were
// never posted (or edits those answered while the bot was away).
func (b *Bot) sync(ctx context.Context) {
	if !b.syncInProgress.CompareAndSwap(false, true) {
		return
	}
	defer b.syncInProgress.Store(false)
	api := b.getAPI()
	if api == nil {
		return
	}
	if !b.commandsSet.Load() {
		if err := api.SetCommands(b.cfg.GuildID, b.commandDefs()); err != nil {
			b.log.Warn("register slash commands", "err", err)
		} else {
			b.commandsSet.Store(true)
		}
	}
	if err := b.syncChannels(ctx); err != nil {
		b.log.Warn("sync channels", "err", err)
	}
	if err := b.reconcileQuestions(ctx); err != nil {
		b.log.Warn("reconcile questions", "err", err)
	}
	b.pruneState(ctx)
	b.timers(ctx)
}

// timers handles the end of quiet hours and due reminders. Both live in KV,
// so a restart only delays them.
func (b *Bot) timers(ctx context.Context) {
	if b.getAPI() == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	b.flushQuiet(ctx)
	b.fireReminders(ctx)
}
