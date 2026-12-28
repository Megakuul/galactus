package session

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// How much of each list the project chat is told. The summary goes with
// every question, so it has to stay small.
const (
	stateOpenSessions   = 12
	stateClosedSessions = 8
	stateItems          = 15
	stateIdeas          = 40
	// stateTail is how far back in a session's events its last messages are
	// looked for.
	stateTail = 200
)

// deliveriesProvider (Projects): work pushed onto the default branch.
type deliveriesProvider interface {
	Deliveries(ctx context.Context, projectID string, limit int) ([]core.Delivered, error)
}

// projectState describes for the project chat what is not in the
// repository: sessions, questions, ideas, deliveries, deployments. What
// cannot be read is named as missing rather than left out.
//
// files are the sessions' files the chat can read (writeTranscripts).
func (m *Manager) projectState(ctx context.Context, p core.Project, commit string, files map[string]sessionFiles) string {
	now := time.Now()
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	missing := func(what string, err error) {
		m.log.Warn("session: project state for the chat", "project", p.Slug, "what", what, "err", err)
		line("(%s could not be read)", what)
	}
	ago := func(t time.Time) string {
		if t.IsZero() {
			return "at an unknown time"
		}
		return now.Sub(t).Round(time.Minute).String() + " ago"
	}

	line("Time: %s", now.UTC().Format("Mon 2006-01-02 15:04 MST"))
	delivery := "sessions push finished work straight onto the default branch"
	if p.Delivery == core.DeliveryPullRequest {
		delivery = "sessions open pull requests that the user merges"
	}
	line("Repository: %s, default branch %s at %.12s; %s", firstNonEmpty(p.GitHubRepo, "not on GitHub"), p.DefaultBranch, commit, delivery)

	if sessions, err := m.deps.Store.ListSessions(ctx, p.ID); err != nil {
		missing("sessions", err)
	} else {
		open, closed := splitSessions(sessions)
		line("\nOpen sessions: %d", len(open))
		for i, s := range recent(open, stateOpenSessions) {
			model := ""
			if s.Model != "" {
				model = " " + s.Model
			}
			line("%d. %q: %s, %s%s, branch %s, started %s, last change %s%s", i+1, s.Title, stateWord(s), s.Agent, model, s.Branch, ago(s.CreatedAt), ago(s.UpdatedAt), queuedWord(s))
			asked, said := m.lastWords(ctx, s.ID)
			if asked != "" {
				line("   last told: %s", oneLine(asked, 400))
			}
			if said != "" {
				line("   last said: %s", oneLine(said, 900))
			}
			m.openJobs(ctx, s.ID, line)
			if f := files[s.ID]; f.transcript != "" {
				line("   everything said and done in it: %s", f.transcript)
			}
			if f := files[s.ID]; f.work != "" {
				line("   its work that is not delivered: %s", f.work)
			}
		}
		if len(open) > stateOpenSessions {
			line("The others, in short:")
			for _, s := range recent(open, len(open))[stateOpenSessions:] {
				line("- %q: %s%s", oneLine(s.Title, 200), stateWord(s), transcriptWord(files[s.ID]))
			}
		}
		if len(closed) > 0 {
			line("\nClosed sessions: %d, the latest:", len(closed))
			for _, s := range recent(closed, stateClosedSessions) {
				_, said := m.lastWords(ctx, s.ID)
				line("- %q, closed %s: %s%s", s.Title, ago(s.UpdatedAt), firstNonEmpty(oneLine(said, 300), "(said nothing)"), transcriptWord(files[s.ID]))
			}
		}
	}

	if qs, err := m.deps.Inbox.Open(ctx, p.ID); err != nil {
		missing("open questions", err)
	} else {
		line("\nQuestions waiting for the user: %d", len(qs))
		for _, q := range head(qs, stateItems) {
			line("- (%s) %s", ago(q.AskedAt), oneLine(q.Text, 400))
		}
	}
	if ideas, err := m.stagedIdeas(ctx, p.ID); err != nil {
		missing("ideas", err)
	} else {
		ideas = slices.DeleteFunc(ideas, func(i stagedIdea) bool { return i.stage == core.IdeaFinished })
		line("\nIdeas that are not done: %d, by priority and then newest first, each with its ID in brackets", len(ideas))
		for _, i := range head(ideas, stateIdeas) {
			line("- [%s] (%s; %s) %s", i.ID, ago(i.CreatedAt), i.facts(), oneLine(i.Text, 300))
		}
		if f := files[ideasFile]; f.transcript != "" {
			line("The full text of every idea, of those that are done too: %s", f.transcript)
		}
	}
	if d, ok := m.deps.Projects.(deliveriesProvider); ok {
		if ds, err := d.Deliveries(ctx, p.ID, stateItems); err != nil {
			missing("deliveries", err)
		} else if len(ds) > 0 {
			line("\nLatest work delivered to the default branch:")
			for _, d := range ds {
				line("- %s, %.12s: %s", ago(d.DeliveredAt), d.Commit, oneLine(d.Title, 200))
			}
		}
	}
	if prs, err := m.deps.Projects.PullRequests(ctx, p.ID, stateItems); err != nil {
		missing("pull requests", err)
	} else if len(prs) > 0 {
		line("\nLatest pull requests opened from here (whether they are merged is not known here):")
		for _, pr := range prs {
			line("- #%d, %s: %s", pr.PR.Number, ago(pr.OpenedAt), oneLine(pr.PR.Title, 200))
		}
	}
	if m.deps.Deployments != nil {
		if ds, err := m.deps.Deployments(ctx, core.Actor(ctx), p.ID); err != nil {
			missing("deployments", err)
		} else if len(ds) > 0 {
			line("\nLatest deployments:")
			for _, d := range ds {
				why := ""
				if d.Error != "" {
					why = ": " + oneLine(d.Error, 300)
				}
				line("- %s, %.12s to %s: %s%s", ago(d.StartedAt), d.Commit, d.ClusterID, d.State, why)
			}
		}
	}
	m.elsewhere(ctx, p, line, ago)
	return b.String()
}

// elsewhere lists what is at work in the user's other projects: names and
// states only, nothing of what is said there. Isolated projects stay out.
func (m *Manager) elsewhere(ctx context.Context, p core.Project, line func(string, ...any), ago func(time.Time) string) {
	projects, err := m.deps.Projects.List(ctx)
	if err != nil {
		return
	}
	names, user := map[string]string{}, core.Actor(ctx)
	for _, o := range projects {
		if o.ID != p.ID && !o.Isolated && (m.deps.Access == nil || user == "" || m.deps.Access.MayUse(ctx, user, core.KindProject, o.ID)) {
			names[o.ID] = o.Name
		}
	}
	all, err := m.List(ctx, "")
	if err != nil {
		return
	}
	at := slices.DeleteFunc(all, func(s core.Session) bool {
		return names[s.ProjectID] == "" || s.State != core.SessionRunning && s.State != core.SessionWaiting && s.State != core.SessionLimited
	})
	if len(at) == 0 {
		return
	}
	line("\nAt work in the user's other projects, of which you know no more than this: %d", len(at))
	for _, s := range recent(at, stateItems) {
		line("- %s, %q: %s, last change %s", oneLine(names[s.ProjectID], 80), oneLine(s.Title, 200), stateWord(s), ago(s.UpdatedAt))
	}
}

func splitSessions(all []core.Session) (open, closed []core.Session) {
	for _, s := range all {
		if s.State == core.SessionClosed {
			closed = append(closed, s)
		} else {
			open = append(open, s)
		}
	}
	return open, closed
}

func transcriptWord(f sessionFiles) string {
	if f.transcript == "" {
		return ""
	}
	return " (transcript: " + f.transcript + ")"
}

func stateWord(s core.Session) string {
	switch s.State {
	case core.SessionRunning:
		if s.WaitsForRoom {
			return "waiting until the server has room for one more session at work"
		}
		return "working right now"
	case core.SessionWaiting:
		return "waiting for the user's answer to a question"
	case core.SessionIdle:
		return "idle, waiting for the user's next message"
	case core.SessionLimited:
		if !s.LimitedUntil.IsZero() {
			return "stopped by a usage limit until " + s.LimitedUntil.UTC().Format("2006-01-02 15:04 MST")
		}
		return "stopped by a usage limit"
	}
	return string(s.State)
}

func queuedWord(s core.Session) string {
	if s.QueuedMessages == 0 {
		return ""
	}
	return fmt.Sprintf(", %d messages queued", s.QueuedMessages)
}

// lastWords returns the last message the session was sent by its user and
// the last one its agent wrote.
func (m *Manager) lastWords(ctx context.Context, sessionID string) (asked, said string) {
	evs, err := m.deps.Store.TailEvents(ctx, sessionID, 0, stateTail)
	if err != nil {
		return "", ""
	}
	for i := len(evs) - 1; i >= 0 && (asked == "" || said == ""); i-- {
		if k := evs[i].Kind; k != core.EventUser && k != core.EventAssistant {
			continue
		}
		var d struct {
			Text   string `json:"text"`
			Auto   bool   `json:"auto"`
			Parent string `json:"parent_tool_use_id"`
		}
		if json.Unmarshal(evs[i].Data, &d) != nil || d.Auto || d.Parent != "" {
			continue
		}
		if evs[i].Kind == core.EventUser && asked == "" {
			asked = d.Text
		} else if evs[i].Kind == core.EventAssistant && said == "" {
			said = d.Text
		}
	}
	return asked, said
}

func (m *Manager) openJobs(ctx context.Context, sessionID string, line func(string, ...any)) {
	jobs, err := m.deps.Store.ListJobs(ctx, sessionID, 20)
	if err != nil {
		return
	}
	for _, j := range jobs {
		switch j.State {
		case core.JobDone, core.JobFailed, core.JobCanceled:
		default:
			line("   job %s: %s", j.State, oneLine(strings.Join(j.Argv, " "), 200))
		}
	}
}

// recent returns the n sessions that changed last, newest first.
func recent(s []core.Session, n int) []core.Session {
	out := append([]core.Session(nil), s...)
	slices.SortFunc(out, func(a, b core.Session) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	return head(out, n)
}

func head[T any](s []T, n int) []T {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// oneLine puts text on one line of at most n characters.
func oneLine(text string, n int) string {
	r := []rune(strings.Join(strings.Fields(text), " "))
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return string(r)
}
