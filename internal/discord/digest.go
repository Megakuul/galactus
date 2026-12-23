package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	dg "github.com/bwmarrin/discordgo"

	"github.com/megakuul/galactus/internal/core"
)

// The digest is built from what the bot saw on the bus (kept in KV, capped)
// merged with what the stores hold, so it covers both the time the bot was
// offline and things the stores cannot answer cheaply. No model is asked.

type histKind string

const (
	histTurn     histKind = "turn"
	histAsked    histKind = "asked"
	histAnswered histKind = "answered"
	histPR       histKind = "pr"
	histDeploy   histKind = "deploy"
)

type histEntry struct {
	Key       string    `json:"k"` // dedup key, e.g. "q:<id>:asked"
	T         time.Time `json:"t"`
	Kind      histKind  `json:"kind"`
	ProjectID string    `json:"p,omitempty"`
	SessionID string    `json:"s,omitempty"`
	Text      string    `json:"x,omitempty"`
}

const (
	maxHistEntries = 500
	maxHistBytes   = 96 << 10
	// digestEventScan bounds how many stored events are read per session.
	digestEventScan  = 400
	digestMaxSession = 40
)

// record adds or replaces (same Key) an entry in the history and enforces
// the cap by dropping the oldest entries.
func (b *Bot) record(ctx context.Context, e histEntry) {
	if e.ProjectID == "" && e.SessionID != "" {
		if s, err := b.deps.Sessions.Get(ctx, e.SessionID); err == nil {
			e.ProjectID = s.ProjectID
		}
	}
	e.Text = truncate(e.Text, 120)
	b.histMu.Lock()
	defer b.histMu.Unlock()
	var h []histEntry
	if _, err := b.kvGetJSON(ctx, nsMeta, metaHistory, &h); err != nil {
		h = nil // a corrupt list is replaced rather than blocking forever
	}
	replaced := false
	for k := range h {
		if h[k].Key == e.Key {
			h[k], replaced = e, true
			break
		}
	}
	if !replaced {
		h = append(h, e)
	}
	sort.SliceStable(h, func(a, c int) bool { return h[a].T.Before(h[c].T) })
	if len(h) > maxHistEntries {
		h = h[len(h)-maxHistEntries:]
	}
	raw, err := json.Marshal(h)
	for err == nil && len(raw) > maxHistBytes && len(h) > 1 {
		h = h[len(h)/4:]
		raw, err = json.Marshal(h)
	}
	if err == nil {
		err = b.deps.Store.KVPut(ctx, nsMeta, metaHistory, raw)
	}
	if err != nil {
		b.log.Warn("record history", "err", err)
	}
}

func (b *Bot) history(ctx context.Context) []histEntry {
	b.histMu.Lock()
	defer b.histMu.Unlock()
	var h []histEntry
	b.kvGetJSON(ctx, nsMeta, metaHistory, &h)
	return h
}

// touch records the user's last interaction.
func (b *Bot) touch() {
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	if err := b.kvPut(ctx, nsMeta, metaLastSeen, b.now().UTC().Format(time.RFC3339Nano)); err != nil {
		b.log.Warn("kv put", "err", err)
	}
}

func isCommand(i *dg.Interaction, name string) bool {
	if i.Type != dg.InteractionApplicationCommand {
		return false
	}
	d, ok := i.Data.(dg.ApplicationCommandInteractionData)
	return ok && d.Name == name
}

// projectDigest is what happened in one project.
type projectDigest struct {
	turns    map[string]int // session -> turns
	asked    int
	answered int
	prs      []string
	deploys  map[string]string // deployment key -> text, latest wins
}

func (b *Bot) buildDigest(ctx context.Context, since time.Time) map[string]*projectDigest {
	out := map[string]*projectDigest{}
	get := func(pid string) *projectDigest {
		d := out[pid]
		if d == nil {
			d = &projectDigest{turns: map[string]int{}, deploys: map[string]string{}}
			out[pid] = d
		}
		return d
	}
	seen := map[string]bool{}
	sessProject := map[string]string{}
	histTurns := map[string]int{}

	for _, e := range b.history(ctx) {
		if !e.T.After(since) {
			continue
		}
		switch e.Kind {
		case histTurn:
			histTurns[e.SessionID]++
			sessProject[e.SessionID] = e.ProjectID
		case histDeploy:
			get(e.ProjectID).deploys[e.Key] = e.Text
		default:
			if seen[e.Key] {
				continue
			}
			seen[e.Key] = true
			d := get(e.ProjectID)
			switch e.Kind {
			case histAsked:
				d.asked++
			case histAnswered:
				d.answered++
			case histPR:
				d.prs = append(d.prs, e.Text)
			}
		}
	}

	// Questions: the store has every one, including those asked while the
	// bot was offline.
	if qs, err := b.deps.Store.ListQuestions(ctx, "", false); err == nil {
		for _, q := range qs {
			if q.AskedAt.After(since) && !seen["q:"+q.ID+":asked"] {
				seen["q:"+q.ID+":asked"] = true
				get(q.ProjectID).asked++
			}
			if q.Answered && q.AnsweredAt.After(since) && !seen["q:"+q.ID+":answered"] {
				seen["q:"+q.ID+":answered"] = true
				get(q.ProjectID).answered++
			}
		}
	}
	if prs, err := b.deps.Projects.PullRequests(ctx, "", 100); err == nil {
		for _, pr := range prs {
			if pr.OpenedAt.After(since) && !seen["pr:"+pr.PR.URL] {
				seen["pr:"+pr.PR.URL] = true
				get(pr.ProjectID).prs = append(get(pr.ProjectID).prs, fmt.Sprintf("#%d", pr.PR.Number))
			}
		}
	}
	if b.deps.Deployments != nil {
		if ds, err := b.deps.Deployments.List(ctx, "", "", 50); err == nil {
			for _, d := range ds {
				if d.StartedAt.After(since) || d.EndedAt.After(since) {
					cluster := b.clusterLabel(ctx, d.ClusterID)
					get(d.ProjectID).deploys["dep:"+d.ID] = deployHistText(cluster, d)
				}
			}
		}
	}
	// Turns: the stored events of recently active sessions. Per session the
	// larger of the two counts is used, so the sources do not add up twice.
	if ss, err := b.deps.Sessions.List(ctx, ""); err == nil {
		sort.Slice(ss, func(a, c int) bool { return ss[a].UpdatedAt.After(ss[c].UpdatedAt) })
		for n, s := range ss {
			if n >= digestMaxSession || !s.UpdatedAt.After(since) {
				break
			}
			sessProject[s.ID] = s.ProjectID
			evs, err := b.deps.Store.TailEvents(ctx, s.ID, 0, digestEventScan)
			if err != nil {
				continue
			}
			c := 0
			for _, e := range evs {
				if e.Kind != core.EventState || !e.Time.After(since) {
					continue
				}
				var st struct {
					State core.SessionState `json:"state"`
				}
				if json.Unmarshal(e.Data, &st) == nil && st.State == core.SessionIdle {
					c++
				}
			}
			histTurns[s.ID] = max(histTurns[s.ID], c)
		}
	}
	for sid, c := range histTurns {
		if c > 0 {
			get(sessProject[sid]).turns[sid] = c
		}
	}
	return out
}

// renderDigest lays the digest out per project, projects by name.
func (b *Bot) renderDigest(ctx context.Context, since time.Time, ds map[string]*projectDigest) string {
	names := b.projectNames(ctx)
	ids := make([]string, 0, len(ds))
	for id := range ds {
		ids = append(ids, id)
	}
	name := func(id string) string {
		if n := names[id]; n != "" {
			return n
		}
		if id == "" {
			return "Unsorted"
		}
		return shortID(id)
	}
	sort.Slice(ids, func(a, c int) bool { return name(ids[a]) < name(ids[c]) })
	var lines []string
	for _, id := range ids {
		d := ds[id]
		var parts []string
		turns := 0
		for _, c := range d.turns {
			turns += c
		}
		if turns > 0 {
			parts = append(parts, fmt.Sprintf("%d turn%s completed in %d session%s", turns, plural(turns), len(d.turns), plural(len(d.turns))))
		}
		if d.asked > 0 || d.answered > 0 {
			parts = append(parts, fmt.Sprintf("%d question%s asked, %d answered", d.asked, plural(d.asked), d.answered))
		}
		if len(d.prs) > 0 {
			parts = append(parts, "PR "+strings.Join(d.prs, ", "))
		}
		if len(d.deploys) > 0 {
			var dl []string
			for _, t := range d.deploys {
				dl = append(dl, t)
			}
			sort.Strings(dl)
			parts = append(parts, "deployments: "+strings.Join(dl, "; "))
		}
		if len(parts) == 0 {
			continue
		}
		l := "• **" + name(id) + "**: " + strings.Join(parts, " · ")
		if ch, _ := b.kvGet(ctx, nsProjectChan, id); ch != "" {
			l += " <#" + ch + ">"
		}
		lines = append(lines, l)
	}
	header := fmt.Sprintf("**Since %s**", discordTime(since))
	if len(lines) == 0 {
		return header + "\nNothing happened."
	}
	if open, err := b.deps.Inbox.Open(ctx, ""); err == nil && len(open) > 0 {
		lines = append(lines, fmt.Sprintf("❓ %d question%s still open (/status).", len(open), plural(len(open))))
	}
	return fitLines(header, lines, msgLimit)
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// digestSince is the user's previous interaction, or a day ago.
func (b *Bot) digestSince(ctx context.Context) time.Time {
	if v, _ := b.kvGet(ctx, nsMeta, metaLastSeen); v != "" {
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return t
		}
	}
	return b.now().Add(-24 * time.Hour)
}

func (b *Bot) cmdDigest(i *dg.Interaction, o cmdOpts) {
	defer b.touch()
	ctx, cancel := b.ctx(callTimeout)
	defer cancel()
	since := b.digestSince(ctx)
	if h := o.num("hours"); h > 0 {
		since = b.now().Add(-time.Duration(h * float64(time.Hour)))
	}
	b.respondEphemeral(i, b.renderDigest(ctx, since, b.buildDigest(ctx, since)), nil)
}
