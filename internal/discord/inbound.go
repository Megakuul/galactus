package discord

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	dg "github.com/bwmarrin/discordgo"

	"github.com/megakuul/galactus/internal/core"
)

// Discord delivers a message once, to a bot that listens. What the user wrote
// while it did not (a restart of galactusd, an outage) is read from the
// channels afterwards. Each message is handled once: the ones done since the
// mark metaReadTo are in nsHandled, and what a message creates has an ID made
// from the message's, should galactusd end between the two.
//
// Buttons and commands need none of this: Discord itself tells the user at
// once that nobody answered.

const (
	nsHandled = "discord.handled" // message ID -> time it was handled

	// metaReadTo in nsMeta: every message up to this ID is done.
	metaReadTo = "read_to"

	// readBehind is how far the mark stays behind the clock, which may differ
	// from Discord's.
	readBehind = 10 * time.Minute
	// readFor is how old a message may be to be handled still.
	readFor = 7 * 24 * time.Hour
	// messagePage is the most Discord hands out at once.
	messagePage = 100
)

// discordEpoch is where the time in Discord's IDs begins, in Unix ms.
const discordEpoch = 1420070400000

// snowflake is the smallest message ID of a moment.
func snowflake(t time.Time) uint64 { return uint64(max(0, t.UnixMilli()-discordEpoch)) << 22 }

// idNumber orders message IDs; 0 for what is none.
func idNumber(id string) uint64 {
	n, _ := strconv.ParseUint(id, 10, 64)
	return n
}

// take handles a message of the user unless that has happened. It returns
// false when it has to be done later.
func (b *Bot) take(m *dg.Message) bool {
	if !b.allowedMessage(m) {
		return true
	}
	b.takeMu.Lock()
	defer b.takeMu.Unlock()
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	if at, err := b.kvGet(ctx, nsHandled, m.ID); err != nil {
		b.log.Warn("kv get", "err", err)
		return false
	} else if at != "" {
		return true
	}
	b.touch()
	if !b.handleMessage(m) {
		return false
	}
	// Also when galactusd is just ending.
	kctx, kcancel := context.WithTimeout(context.WithoutCancel(ctx), callTimeout)
	defer kcancel()
	if err := b.kvPut(kctx, nsHandled, m.ID, b.now().UTC().Format(time.RFC3339)); err != nil {
		b.log.Warn("kv put", "err", err)
	}
	return true
}

// later reports whether err only means that galactusd is ending: the next one
// handles the message, and the user hears nothing of it.
func (b *Bot) later(err error) bool {
	b.baseMu.RLock()
	defer b.baseMu.RUnlock()
	return err != nil && (errors.Is(err, core.ErrRestarting) || b.base.Err() != nil)
}

// readMissed handles what the user wrote while the bot was not there.
func (b *Bot) readMissed(ctx context.Context) {
	api := b.getAPI()
	raw, err := b.kvGet(ctx, nsMeta, metaReadTo)
	if err != nil {
		return
	}
	now := b.now()
	next := snowflake(now.Add(-readBehind))
	if raw == "" {
		// The first time: what is there is older than the bot.
		next = snowflake(now)
	} else {
		from := max(idNumber(raw), snowflake(now.Add(-readFor)))
		channels, err := api.Listened(b.cfg.GuildID, b.cfg.UserID)
		if err != nil {
			b.log.Warn("messages written meanwhile cannot be read, tried again later", "err", err)
			return
		}
		all := true
		for _, ch := range channels {
			if idNumber(ch.LastMessageID) > from {
				all = b.readChannel(ctx, api, ch, from) && all
			}
		}
		if !all || ctx.Err() != nil {
			return
		}
		next = max(next, from)
	}
	if err := b.kvPut(ctx, nsMeta, metaReadTo, strconv.FormatUint(next, 10)); err != nil {
		b.log.Warn("kv put", "err", err)
		return
	}
	if done, err := b.deps.Store.KVList(ctx, nsHandled); err == nil {
		for id := range done {
			if idNumber(id) <= next {
				b.kvDel(ctx, nsHandled, id)
			}
		}
	}
}

// readChannel handles the messages of a channel after an ID, oldest first. It
// returns false when some are left.
func (b *Bot) readChannel(ctx context.Context, api API, ch *dg.Channel, after uint64) bool {
	if ch.Type != dg.ChannelTypeDM {
		cctx, cancel := context.WithTimeout(ctx, callTimeout)
		kind, _, err := b.classify(cctx, ch.ID)
		cancel()
		if err != nil {
			return false
		}
		if kind == chUnknown {
			return true // not one of the bot's
		}
	}
	for ctx.Err() == nil {
		page, err := api.MessagesAfter(ch.ID, strconv.FormatUint(after, 10), messagePage)
		if isUnknown(err) {
			return true
		}
		if err != nil {
			b.log.Warn("messages written meanwhile cannot be read, tried again later", "channel", ch.ID, "err", err)
			return false
		}
		slices.SortFunc(page, func(x, y *dg.Message) int {
			if idNumber(x.ID) < idNumber(y.ID) {
				return -1
			}
			return 1
		})
		for _, m := range page {
			if m.GuildID = b.cfg.GuildID; ch.Type == dg.ChannelTypeDM {
				m.GuildID = ""
			}
			if !b.take(m) {
				return false
			}
			after = max(after, idNumber(m.ID))
		}
		if len(page) < messagePage {
			return true
		}
	}
	return false
}
