package discord

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	dg "github.com/bwmarrin/discordgo"

	"github.com/megakuul/galactus/internal/core"
)

// quietConfig: between From and To (minutes after midnight in TZ) mentions
// are suppressed. Messages are still posted; questions asked meanwhile are
// mentioned together when quiet hours end. From == To means off.
type quietConfig struct {
	From int    `json:"from"`
	To   int    `json:"to"`
	TZ   string `json:"tz"`
}

func (q quietConfig) on() bool { return q.From != q.To }

func (q quietConfig) loc() *time.Location {
	if l, err := time.LoadLocation(q.TZ); err == nil && q.TZ != "" {
		return l
	}
	return time.UTC
}

func (q quietConfig) contains(t time.Time) bool {
	if !q.on() {
		return false
	}
	t = t.In(q.loc())
	m := t.Hour()*60 + t.Minute()
	if q.From < q.To {
		return m >= q.From && m < q.To
	}
	return m >= q.From || m < q.To
}

// lastEnd is the most recent end of a quiet period at or before t.
func (q quietConfig) lastEnd(t time.Time) time.Time {
	l := t.In(q.loc())
	end := time.Date(l.Year(), l.Month(), l.Day(), q.To/60, q.To%60, 0, 0, q.loc())
	if end.After(t) {
		end = end.AddDate(0, 0, -1)
	}
	return end
}

// lastStart is the start of the quiet period that ended at end.
func (q quietConfig) lastStart(end time.Time) time.Time {
	l := end.In(q.loc())
	start := time.Date(l.Year(), l.Month(), l.Day(), q.From/60, q.From%60, 0, 0, q.loc())
	if !start.Before(end) {
		start = start.AddDate(0, 0, -1)
	}
	return start
}

func hhmm(m int) string { return fmt.Sprintf("%02d:%02d", m/60, m%60) }

func parseHHMM(s string) (int, error) {
	s = strings.TrimSpace(s)
	h, m, ok := strings.Cut(s, ":")
	if !ok {
		h, m = s, "0"
	}
	hi, err1 := strconv.Atoi(h)
	mi, err2 := strconv.Atoi(m)
	if err1 != nil || err2 != nil || hi < 0 || hi > 23 || mi < 0 || mi > 59 {
		return 0, fmt.Errorf("not a time of day: %q (examples: 22:30, 7)", s)
	}
	return hi*60 + mi, nil
}

// quiet returns the configuration, loading it from KV once.
func (b *Bot) quiet() quietConfig {
	b.quietMu.Lock()
	defer b.quietMu.Unlock()
	if b.quietC == nil {
		ctx, cancel := b.ctx(callTimeout)
		defer cancel()
		var q quietConfig
		if _, err := b.kvGetJSON(ctx, nsMeta, metaQuiet, &q); err != nil {
			// Not cached: the next call tries again instead of being
			// stuck without quiet hours.
			b.log.Warn("load quiet hours", "err", err)
			return quietConfig{}
		}
		b.quietC = &q
	}
	return *b.quietC
}

func (b *Bot) quietNow() bool { return b.quiet().contains(b.now()) }

func (b *Bot) cmdQuiet(i *dg.Interaction, o cmdOpts) {
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	from := strings.ToLower(o.str("from"))
	if from == "" {
		q := b.quiet()
		if !q.on() {
			b.respondEphemeral(i, "Quiet hours are off. Set them with `/quiet from:22:00 to:07:00 timezone:Europe/Zurich`.", nil)
			return
		}
		b.respondEphemeral(i, fmt.Sprintf("Quiet hours: %s to %s (%s).", hhmm(q.From), hhmm(q.To), q.loc()), nil)
		return
	}
	var q quietConfig
	if from != "off" {
		f, err := parseHHMM(from)
		if err != nil {
			b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
			return
		}
		t, err := parseHHMM(o.str("to"))
		if err != nil {
			b.respondEphemeral(i, "⚠️ to: "+err.Error(), nil)
			return
		}
		q = quietConfig{From: f, To: t, TZ: o.str("timezone")}
		if q.TZ == "" {
			q.TZ = b.quiet().TZ
		}
		if q.TZ != "" {
			if _, err := time.LoadLocation(q.TZ); err != nil {
				b.respondEphemeral(i, "⚠️ Unknown time zone "+strconv.Quote(q.TZ)+" (use a name like Europe/Zurich).", nil)
				return
			}
		}
	}
	if err := b.kvPutJSON(ctx, nsMeta, metaQuiet, q); err != nil {
		b.respondEphemeral(i, "⚠️ "+err.Error(), nil)
		return
	}
	// Quiet periods that ended before now are not summarised after the fact.
	if err := b.kvPut(ctx, nsMeta, metaQuietFlush, b.now().UTC().Format(time.RFC3339)); err != nil {
		b.log.Warn("kv put", "err", err)
	}
	b.quietMu.Lock()
	b.quietC = &q
	b.quietMu.Unlock()
	if !q.on() {
		b.flushQueued(ctx, time.Time{})
		b.respondEphemeral(i, "Quiet hours off.", nil)
		return
	}
	b.respondEphemeral(i, fmt.Sprintf("Quiet hours set: %s to %s (%s). Mentions are held back then; questions are mentioned together afterwards with a digest of the night.", hhmm(q.From), hhmm(q.To), q.loc()), nil)
}

// queueQuestion notes a question posted without a ping.
func (b *Bot) queueQuestion(ctx context.Context, qid string) {
	if err := b.kvPut(ctx, nsQuietQueue, qid, b.now().UTC().Format(time.RFC3339)); err != nil {
		b.log.Warn("kv put", "err", err)
	}
}

// flushQuiet runs every minute. Once per quiet period, after it ends, it
// posts the night's digest and the questions that are still open, with one
// mention.
func (b *Bot) flushQuiet(ctx context.Context) {
	q := b.quiet()
	if !q.on() || q.contains(b.now()) {
		return
	}
	end := q.lastEnd(b.now())
	if v, _ := b.kvGet(ctx, nsMeta, metaQuietFlush); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil && !t.Before(end) {
			return
		}
	}
	if err := b.flushQueued(ctx, q.lastStart(end)); err != nil {
		b.log.Warn("quiet hours summary", "err", err)
		return
	}
	if err := b.kvPut(ctx, nsMeta, metaQuietFlush, b.now().UTC().Format(time.RFC3339)); err != nil {
		b.log.Warn("kv put", "err", err)
	}
}

// flushQueued posts the queued questions (and, with since set, a digest)
// to the inbox and empties the queue.
func (b *Bot) flushQueued(ctx context.Context, since time.Time) error {
	queued, err := b.deps.Store.KVList(ctx, nsQuietQueue)
	if err != nil {
		return err
	}
	names := b.projectNames(ctx)
	var lines []string
	ids := make([]string, 0, len(queued))
	for id := range queued {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		qu, err := b.deps.Inbox.Get(ctx, id)
		if err != nil || qu.Answered {
			continue
		}
		if _, mine := b.addressee(ctx, qu.For); !mine {
			continue // passed on meanwhile
		}
		l := "• "
		if n := names[qu.ProjectID]; n != "" {
			l += "[" + n + "] "
		}
		l += truncate(firstLine(qu.Text), 100)
		var rec questionPost
		if ok, _ := b.kvGetJSON(ctx, nsQuestion, id, &rec); ok && len(rec.MessageIDs) > 0 {
			l += fmt.Sprintf(" [→](https://discord.com/channels/%s/%s/%s)", b.cfg.GuildID, rec.ChannelID, rec.last())
		}
		lines = append(lines, l)
	}
	var parts []string
	if !since.IsZero() {
		if d := b.buildDigest(ctx, since); len(d) > 0 {
			parts = append(parts, "🌅 "+b.renderDigest(ctx, since, d))
		}
	}
	if len(lines) > 0 {
		parts = append(parts, fitLines(fmt.Sprintf("%s ❓ **%d question%s waiting for you**", b.userMention(), len(lines), plural(len(lines))), lines, 1200))
	}
	if len(parts) > 0 {
		ch, err := b.ensureInbox(ctx)
		if err != nil {
			return err
		}
		if _, err := b.sendChunks(ch, chunk(strings.Join(parts, "\n\n"), msgLimit), nil, len(lines) > 0); err != nil {
			if isUnknown(err) {
				b.forgetChannel(ctx, ch)
			}
			return err
		}
	}
	for _, id := range ids {
		b.kvDel(ctx, nsQuietQueue, id)
	}
	return nil
}

// ---------------------------------------------------------------- reminders

type reminder struct {
	At        time.Time `json:"at"`
	ChannelID string    `json:"channel_id"`
	Text      string    `json:"text"`
}

func (b *Bot) addReminder(ctx context.Context, r reminder) error {
	return b.kvPutJSON(ctx, nsReminder, core.NewID(), r)
}

func (b *Bot) fireReminders(ctx context.Context) {
	b.remMu.Lock()
	defer b.remMu.Unlock()
	all, err := b.deps.Store.KVList(ctx, nsReminder)
	if err != nil {
		return
	}
	for id := range all {
		var r reminder
		if ok, err := b.kvGetJSON(ctx, nsReminder, id, &r); err != nil || !ok || b.now().Before(r.At) {
			continue
		}
		_, err := b.sendChunks(r.ChannelID, []string{b.userMention() + " " + r.Text}, nil, true)
		if err != nil && !isUnknown(err) && b.now().Sub(r.At) < 24*time.Hour {
			continue // try again next minute
		}
		b.kvDel(ctx, nsReminder, id)
	}
}

// ------------------------------------------------------------------ pruning

// pruneState drops KV entries that can no longer matter, so the bot's
// state stays bounded.
func (b *Bot) pruneState(ctx context.Context) {
	now := b.now()
	if all, err := b.deps.Store.KVList(ctx, nsConfirm); err == nil {
		b.cfMu.Lock()
		for k := range all {
			var pc pendingConfirm
			if ok, err := b.kvGetJSON(ctx, nsConfirm, k, &pc); err != nil || (ok && !now.Before(pc.Expires)) {
				b.kvDel(ctx, nsConfirm, k)
			}
		}
		b.cfMu.Unlock()
	}
	if all, err := b.deps.Store.KVList(ctx, nsDeploy); err == nil {
		for k := range all {
			var r deployPosted
			if ok, err := b.kvGetJSON(ctx, nsDeploy, k, &r); err != nil || (ok && now.Sub(r.T) > 30*24*time.Hour) {
				b.kvDel(ctx, nsDeploy, k)
			}
		}
	}
	// Idea attachments of ideas that were started elsewhere (web UI).
	if all, err := b.deps.Store.KVList(ctx, nsIdeaFiles); err == nil {
		for k := range all {
			if idea, err := b.deps.Inbox.GetIdea(ctx, k); errors.Is(err, core.ErrNotFound) || (err == nil && idea.SessionID != "") {
				b.kvDel(ctx, nsIdeaFiles, k)
			}
		}
	}
}
