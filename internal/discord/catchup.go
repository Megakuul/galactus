package discord

import (
	"context"
	"errors"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// What happened while the bot was not there (a restart of galactusd), could
// not reach Discord, or missed on the bus is posted later: catchUp compares
// what was posted with what is.

const (
	nsSessionState = "discord.session_state" // session ID -> last state that was posted, or needed no post
	nsOutbox       = "discord.outbox"        // key -> outboxPost JSON, until it is posted

	// metaSince in nsMeta: when the bot first ran. What ended before is no
	// news to anybody who has just switched Discord on.
	metaSince = "since"

	// catchUpFor is how far back it looks.
	catchUpFor = 24 * time.Hour
)

// outboxPost is a message that is posted once, whatever happens meanwhile.
type outboxPost struct {
	SessionID string    `json:"session_id,omitempty"` // "" is the inbox
	Text      string    `json:"text"`
	T         time.Time `json:"t"`
}

// post posts to a session's thread, or the inbox, and tries again later if
// that fails.
func (b *Bot) post(ctx context.Context, key string, p outboxPost) {
	p.T = b.now()
	if err := b.kvPutJSON(ctx, nsOutbox, key, p); err != nil {
		b.log.Warn("kv put", "err", err)
	}
	b.postKept(ctx, key, p)
}

func (b *Bot) postKept(ctx context.Context, key string, p outboxPost) {
	if p.SessionID == "" {
		if b.postInbox(ctx, p.Text, key) == nil {
			return
		}
	} else if _, err := b.postToSession(ctx, p.SessionID, []string{p.Text}, false); err != nil && !errors.Is(err, core.ErrNotFound) {
		b.log.Warn("post to a session, tried again later", "session", p.SessionID, "what", key, "err", err)
		return
	}
	b.kvDel(ctx, nsOutbox, key)
}

// catchUp runs on the Run goroutine, like handleBus.
func (b *Bot) catchUp(ctx context.Context) {
	if b.getAPI() == nil {
		return
	}
	now := b.now()
	since := now
	if raw, err := b.kvGet(ctx, nsMeta, metaSince); err != nil {
		return
	} else if raw == "" {
		if err := b.kvPut(ctx, nsMeta, metaSince, now.UTC().Format(time.RFC3339)); err != nil {
			b.log.Warn("kv put", "err", err)
		}
	} else if t, err := time.Parse(time.RFC3339, raw); err == nil {
		since = t
	}
	if t := now.Add(-catchUpFor); since.Before(t) {
		since = t
	}
	one := func(f func(context.Context)) {
		ctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		f(ctx)
	}

	if all, err := b.deps.Store.KVList(ctx, nsOutbox); err == nil {
		for key := range all {
			var p outboxPost
			if ok, err := b.kvGetJSON(ctx, nsOutbox, key, &p); err != nil || !ok || p.T.Before(since) {
				b.kvDel(ctx, nsOutbox, key)
				continue
			}
			one(func(ctx context.Context) { b.postKept(ctx, key, p) })
		}
	}
	one(b.reconcileApprovals)
	if all, err := b.deps.Store.KVList(ctx, nsSessionState); err == nil {
		for sid, st := range all {
			one(func(ctx context.Context) { b.catchUpSession(ctx, sid, core.SessionState(st), since) })
		}
	}
	if b.deps.Deployments != nil {
		ds, err := b.deps.Deployments.List(ctx, "", "", 50)
		if err != nil {
			b.log.Warn("list deployments", "err", err)
		}
		for i := len(ds) - 1; i >= 0; i-- {
			if d := ds[i]; deployTerminal(d.State) && d.EndedAt.After(since) {
				one(func(ctx context.Context) { b.onDeployment(ctx, d) })
			}
		}
	}
}

// catchUpSession posts the end of a turn, or the state, that was missed.
func (b *Bot) catchUpSession(ctx context.Context, sid string, posted core.SessionState, since time.Time) {
	s, err := b.deps.Sessions.Get(ctx, sid)
	if errors.Is(err, core.ErrNotFound) || err == nil && s.State == core.SessionClosed && posted == s.State {
		b.kvDel(ctx, nsSessionState, sid)
		delete(b.turns, sid)
		return
	}
	if err != nil || s.State == posted || s.State == core.SessionRunning {
		return
	}
	if c, ok := b.deps.Sessions.(interface{ Continuing(string) bool }); ok && c.Continuing(sid) {
		return // it is back at work in a moment
	}
	evs, err := b.deps.Store.TailEvents(ctx, sid, 0, 1)
	if err != nil {
		b.log.Warn("read a session", "session", sid, "err", err)
		return
	}
	var seq int64
	if len(evs) > 0 {
		seq = evs[len(evs)-1].Seq
	}
	if s.UpdatedAt.Before(since) {
		// Too long ago to be news.
		b.keepState(ctx, sid, s.State)
		b.turnOf(ctx, sid).state = s.State
		return
	}
	b.onState(ctx, sid, s.State, "", s.LimitedUntil, seq)
}

func (b *Bot) keepState(ctx context.Context, sid string, st core.SessionState) {
	if err := b.kvPut(ctx, nsSessionState, sid, string(st)); err != nil {
		b.log.Warn("kv put", "err", err)
	}
}
