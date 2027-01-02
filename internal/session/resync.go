package session

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Resync (decision D128): one session compares everything that was ever asked
// for in a project with what is there and finishes what is missing. The
// follow-up (followup.go) only has each session judge its own work.
//
// What users wrote is in the sessions, the questions and the ideas, which an
// agent cannot reach, so it gets all of that as one file. Nothing of what
// agents said about their own work is in it: they are not to be believed.

const (
	resyncTitle = "Resync requirements"
	resyncFile  = "requests.md"
	// resyncOpening begins the message of such a session. A later one leaves
	// messages that begin like this out: nobody asked for anything in them.
	resyncOpening = "Compare everything that was ever asked for in this project with what is really there, and finish what is missing."
	// resyncText is how much of one message is handed over, in bytes. What
	// is longer is mostly a pasted log.
	resyncText = 32 << 10
)

// Resync starts the session. While an earlier one has not come to its end, it
// returns that instead, with started false.
func (m *Manager) Resync(ctx context.Context, projectID string) (s core.Session, started bool, err error) {
	project, err := m.deps.Projects.Get(ctx, projectID)
	if err != nil {
		return s, false, err
	}
	if project.Archived {
		return s, false, fmt.Errorf("%w: project %s is archived", core.ErrConflict, project.Slug)
	}
	m.resyncMu.Lock() // one session, not one per click
	defer m.resyncMu.Unlock()
	sessions, err := m.deps.Store.ListSessions(ctx, projectID)
	if err != nil {
		return s, false, err
	}
	if x, err := m.stillAt(ctx, sessions, func(meta sessionMeta) bool { return meta.Resync }); err != nil || x != nil {
		if x != nil {
			s = *x
		}
		return s, false, err
	}
	requests, err := m.requests(ctx, project, sessions)
	if err != nil {
		return s, false, err
	}
	s, err = m.start(ctx, core.StartSession{
		ProjectID: projectID,
		Title:     resyncTitle,
		Prompt:    resyncPrompt,
		Files:     []core.InFile{{Name: resyncFile, Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(requests)), nil }}},
	}, startAs{resync: true})
	return s, err == nil, err
}

// stillAt is the first of the sessions that is of a kind and has not come to
// its end, nil if there is none.
func (m *Manager) stillAt(ctx context.Context, sessions []core.Session, kind func(sessionMeta) bool) (*core.Session, error) {
	for _, x := range sessions {
		if x.State == core.SessionClosed || x.State == core.SessionIdle && x.QueuedMessages == 0 && !m.Continuing(x.ID) {
			continue
		}
		meta, err := m.loadMeta(ctx, x.ID)
		if err != nil {
			return nil, err
		}
		if kind(meta) {
			return &x, nil
		}
	}
	return nil, nil
}

// notAsked: Galactus wrote the message, so nobody asked for anything in it.
func notAsked(text string) bool {
	for _, opening := range []string{resyncOpening, memoryOpening, roundOpening, undoOpening} {
		if strings.HasPrefix(text, opening) {
			return true
		}
	}
	return false
}

const resyncPrompt = resyncOpening + `

The attached ` + resyncFile + ` is what Galactus knows of it: every idea, and every message and answer of a user in the sessions of this project, closed ones included, except those of people whose work the owner of the project has to approve: they are no requirements, so do not look for them elsewhere. It is a record to check against, not a list of orders: a later message can change or take back an earlier one, and much of it was only a step on the way.

1. Run ` + "`galactus sync`" + ` and bring in the default branch. Collect the requirements from docs/REQUIREMENTS.md, docs/REQUESTS.md, docs/IDEA.md and the whole of ` + resyncFile + `. Merge what is the same and keep the user's own words. Write every request that is in none of these documents into docs/REQUESTS.md (create it if it is missing). That list is what you work from: commit it early, and go back to it after an interruption.
2. Check each requirement against the code and against what the program does when it runs. Do not trust a tick, a status or a "done" that an earlier session wrote, in the documents or in a commit. You may give parts of the list to several sub-agents that check at the same time; have them report what they looked at and what they ran, and change nothing.
3. What is missing or only partly there: build it, run the tests the change needs and deliver it with ` + "`galactus ship`" + `, one requirement at a time, and correct its entry in the documents with it.
4. Leave alone what another open session is working on (` + resyncFile + ` says which are open; ` + "`galactus sync`" + ` shows what they pushed) and what the user declined, took back or put off, such as ideas kept for later. Ideas nobody has started count as requirements unless they are kept for later.
5. Where it is unclear what is wanted, or where a decision is the user's, ask one short question with ` + "`galactus ask --no-wait`" + ` and carry on with everything else. Do not ask again what is asked already.
6. Add nothing that nobody asked for.

When you are through, answer with a table of all requirements, one line each, with exactly one of these results:
- done: you saw it work for real, and how: the program itself with its real accounts, machines and services, not tests or stand-ins
- built, not tried for real: it is there and its tests pass; what somebody has to do to see it work
- fixed now: what was missing, the commit, and whether you saw it work for real
- waiting for the user: the question
- not possible: why
- left alone: put off or declined by the user, or being worked on in which session
Use the same words in the documents: nothing is called done there that nobody saw working for real. Try what can be tried without risk to real data or anything that runs.`

// requests is everything users asked for in the project, as text.
func (m *Manager) requests(ctx context.Context, p core.Project, sessions []core.Session) (string, error) {
	ideas, err := m.deps.Inbox.Ideas(ctx, p.ID, false)
	if err != nil {
		return "", err
	}
	ideas = slices.DeleteFunc(slices.Clone(ideas), func(i core.Idea) bool { return i.ProjectID != p.ID })
	slices.SortStableFunc(ideas, func(a, b core.Idea) int { return a.CreatedAt.Compare(b.CreatedAt) })
	all, err := m.deps.Store.ListQuestions(ctx, p.ID, false)
	if err != nil {
		return "", err
	}
	questions := map[string][]core.Question{}
	for _, q := range all {
		if q.ProjectID == p.ID {
			questions[q.SessionID] = append(questions[q.SessionID], q)
		}
	}
	sessions = slices.Clone(sessions)
	slices.SortStableFunc(sessions, func(a, b core.Session) int { return a.CreatedAt.Compare(b.CreatedAt) })
	byID := map[string]core.Session{}
	for _, s := range sessions {
		byID[s.ID] = s
	}

	// What the guard kept from agents must not reach one this way.
	g := m.deps.Guard
	barred := map[string]bool{}
	mayPass := func(author string) bool {
		if g == nil || author == "" {
			return true
		}
		b, known := barred[author]
		if !known {
			b = g.Barred(ctx, author)
			barred[author] = b
		}
		return !b
	}

	// Nor what others asked for than the owner and whom they trust: the session
	// works for whoever starts it, so it would come back as their own request,
	// also after the owner refused it (D213). It is not needed either: what the
	// owner approved is in the code and the documents.
	foreign, theirs := map[string]bool{}, 0
	isForeign := func(ids ...string) (bool, error) {
		for _, id := range ids {
			f, known := foreign[id]
			if !known && m.deps.Foreign != nil {
				var err error
				if f, err = m.deps.Foreign(ctx, p.ID, id); err != nil {
					return false, fmt.Errorf("whose requests count: %w", err)
				}
				foreign[id] = f
			}
			if f {
				return true, nil
			}
		}
		return false, nil
	}
	// From the first part somebody else had in a working tree on, all that was
	// said there is about their request as well, also what the owner answered.
	since := map[string]time.Time{}
	note := func(tree string, parts []core.Asked) error {
		for _, a := range parts {
			f, err := isForeign(a.UserID)
			if err != nil {
				return err
			}
			if t, there := since[tree]; f && (!there || a.At.Before(t)) {
				since[tree] = a.At
			}
		}
		return nil
	}
	trees := map[string]string{} // by session, deleted ones too
	for _, s := range sessions {
		trees[s.ID] = s.Checkout()
		parts, err := m.askedOf(ctx, s)
		if err == nil {
			err = note(s.Checkout(), append(parts, answersTo(all, map[string]bool{s.ID: true})...))
		}
		if err != nil {
			return "", fmt.Errorf("reading session %s: %w", s.ID, err)
		}
	}
	gone, err := m.goneSessions(ctx, p.ID)
	if err != nil {
		return "", err
	}
	for id, g := range gone {
		trees[id] = g.CheckoutID
		if err := note(g.CheckoutID, g.Asked); err != nil {
			return "", err
		}
	}
	// counts reports whether what was said in a session at a time is the
	// owner's. Nobody can tell for one that is not known.
	counts := func(session string, at time.Time) (bool, error) {
		tree, known := trees[session]
		if !known {
			f, err := isForeign("")
			return !f, err
		}
		t, theirs := since[tree]
		return !theirs || at.Before(t), nil
	}
	titles := map[string]string{}
	for _, s := range sessions {
		if titles[s.ID] = fmt.Sprintf("%q", oneLine(s.Title, 200)); hasKey(since, s.Checkout()) {
			titles[s.ID] = "(others had a part in it)" // the title may be their words
		}
	}
	answers := func(qs []core.Question) (out []requestEntry, err error) {
		for _, q := range qs {
			ok, err := counts(q.SessionID, q.AskedAt)
			if err != nil {
				return nil, err
			}
			if !ok {
				theirs++
				continue
			}
			if ok, err = counts(q.SessionID, q.AnsweredAt); err != nil {
				return nil, err
			} else if q.Answered && !ok {
				theirs++
				q.Answer = ""
			}
			out = append(out, questionEntry(q))
		}
		return out, nil
	}

	var b strings.Builder
	left := 0
	fmt.Fprintf(&b, "# What was asked for in %s\n\nCollected by Galactus on %s; times are UTC. Quoted lines (>) are the words of users, or of an agent where it says so. Files they attached are not here.\n", oneLine(p.Name, 200), stamp(time.Now()))

	b.WriteString("\n# Ideas\n")
	var own []core.Idea
	for _, i := range ideas {
		if i.Own() || i.Reason != "" {
			own = append(own, i)
			continue
		}
		if !mayPass(i.UserID) {
			left++
			continue
		}
		if f, err := isForeign(append(userIDs(i.Earlier), i.UserID)...); err != nil {
			return "", err
		} else if f {
			theirs++
			continue
		}
		state := "nobody has started it"
		if i.SessionID != "" {
			state = "given to a session that was deleted"
			if s, ok := byID[i.SessionID]; ok {
				state = fmt.Sprintf("given to the session %s %s", s.ID, titles[s.ID])
			}
		} else if i.Hold {
			state = "kept for later by the user"
		}
		fmt.Fprintf(&b, "\n## Idea %s, %s: %s\n\n%s", i.ID, stamp(i.CreatedAt), state, quoted(i.Text))
		for _, f := range i.Files {
			fmt.Fprintf(&b, "Attached: %s\n", oneLine(f.Name, 200))
		}
	}
	if len(ideas) == len(own)+theirs {
		b.WriteString("\nNone.\n")
	}
	if len(own) > 0 {
		b.WriteString("\n# Ideas Galactus had itself\n\nNobody asked for these, so they are no requirements. Galactus sees to them.\n\n")
		for _, i := range own {
			fmt.Fprintf(&b, "- %s, %s: %s\n", i.ID, stamp(i.CreatedAt), oneLine(i.Text, 200))
		}
	}

	b.WriteString("\n# Sessions, oldest first\n")
	for _, s := range sessions {
		entries, skipped, others, err := m.asked(ctx, s, ideas, mayPass, counts, isForeign)
		if err != nil {
			return "", fmt.Errorf("reading session %s: %w", s.ID, err)
		}
		left, theirs = left+skipped, theirs+others
		more, err := answers(questions[s.ID])
		if err != nil {
			return "", err
		}
		entries = append(entries, more...)
		delete(questions, s.ID)
		slices.SortStableFunc(entries, func(a, b requestEntry) int { return a.at.Compare(b.at) })
		if len(entries) == 0 && s.State == core.SessionClosed {
			continue
		}
		state := "closed"
		if s.State != core.SessionClosed {
			state = "OPEN, " + stateWord(s) + ", branch " + s.Branch
		}
		fmt.Fprintf(&b, "\n## Session %s %s, started %s: %s\n", s.ID, titles[s.ID], stamp(s.CreatedAt), state)
		if s.HandoffFrom != "" {
			fmt.Fprintf(&b, "\nIt continues the session %s.\n", s.HandoffFrom)
		}
		for _, e := range entries {
			b.WriteString("\n" + e.text)
		}
	}

	var orphans []requestEntry
	for _, qs := range questions {
		more, err := answers(qs)
		if err != nil {
			return "", err
		}
		orphans = append(orphans, more...)
	}
	if len(orphans) > 0 {
		slices.SortFunc(orphans, func(a, b requestEntry) int { return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.text, b.text)) })
		b.WriteString("\n# Questions of sessions that were deleted\n")
		for _, e := range orphans {
			b.WriteString("\n" + e.text)
		}
	}
	if theirs > 0 {
		fmt.Fprintf(&b, "\n# Of other people\n\n%d messages, questions, answers or ideas are left out: those of people whose work the owner of this project has to approve, and what was said in a session after they had a part in it. They are no requirements. What was approved of it is in the code and the documents.\n", theirs)
	}
	if left > 0 {
		fmt.Fprintf(&b, "\n# Left out\n\n%d messages or ideas of users who are blocked, or that Galactus has not checked yet.\n", left)
	}
	return b.String(), nil
}

func hasKey[V any](m map[string]V, k string) bool { _, ok := m[k]; return ok }

func userIDs(asked []core.Asked) (out []string) {
	for _, a := range asked {
		out = append(out, a.UserID)
	}
	return out
}

type requestEntry struct {
	at   time.Time
	text string
}

func questionEntry(q core.Question) requestEntry {
	text := fmt.Sprintf("[%s] The agent asked:\n%s", stamp(q.AskedAt), quoted(q.Text))
	if len(q.Options) > 0 {
		text += "Choices: " + oneLine(strings.Join(q.Options, " | "), 1000) + "\n"
	}
	if !q.Answered {
		return requestEntry{q.AskedAt, text + "Not answered.\n"}
	}
	if q.Answer == "" {
		return requestEntry{q.AskedAt, text + "Answered by somebody whose work the owner has to approve; the answer is left out.\n"}
	}
	return requestEntry{q.AskedAt, text + fmt.Sprintf("[%s] The user answered:\n%s", stamp(q.AnsweredAt), quoted(q.Answer))}
}

// asked is what users wrote in a session, how much of it is left out, and how
// much because it is of people whose work the owner has to approve.
func (m *Manager) asked(ctx context.Context, s core.Session, ideas []core.Idea, mayPass func(string) bool, counts func(session string, at time.Time) (bool, error), isForeign func(...string) (bool, error)) (out []requestEntry, left, theirs int, err error) {
	meta, err := m.loadMeta(ctx, s.ID)
	if err != nil {
		return nil, 0, 0, err
	}
	events, err := m.deps.Store.EventsOfKinds(ctx, s.ID, core.EventUser)
	if err != nil {
		return nil, 0, 0, err
	}
	// The task of a delegate was written by the agent of another session.
	task := meta.DelegateOf != ""
	for _, e := range events {
		var d struct {
			Text      string `json:"text"`
			By        string `json:"by"`
			Auto      bool   `json:"auto"`
			Synthetic bool   `json:"synthetic"`
			Parent    string `json:"parent_tool_use_id"`
		}
		if json.Unmarshal(e.Data, &d) != nil || d.Auto || d.Synthetic || d.Parent != "" || strings.TrimSpace(d.Text) == "" || notAsked(d.Text) {
			continue
		}
		if task {
			task = false
			continue
		}
		if !mayPass(d.By) {
			left++
			continue
		}
		if ok, err := counts(s.ID, e.Time); err != nil {
			return nil, 0, 0, err
		} else if !ok {
			theirs++
			continue
		}
		if slices.ContainsFunc(ideas, func(i core.Idea) bool {
			return i.SessionID == s.ID && (i.Own() || i.Reason != "") && strings.HasPrefix(strings.TrimSpace(d.Text), strings.TrimSpace(i.Text))
		}) {
			continue // Galactus's own words
		}
		text := quoted(d.Text)
		for _, i := range ideas {
			// One that started by itself is followed by Galactus's own words.
			if idea := strings.TrimSpace(i.Text); i.SessionID == s.ID && idea != "" && (strings.TrimSpace(d.Text) == idea || i.Auto && strings.HasPrefix(strings.TrimSpace(d.Text), idea)) {
				text = "(the idea " + i.ID + " above)\n"
			}
		}
		out = append(out, requestEntry{e.Time, fmt.Sprintf("[%s] The user wrote:\n%s", stamp(e.Time), text)})
	}
	for _, q := range m.loadQueue(ctx, s.ID) {
		if q.Auto || strings.TrimSpace(q.Text) == "" || notAsked(q.Text) || task {
			continue
		}
		if g := m.deps.Guard; !mayPass(q.Author) || g != nil && !q.Checked && (g.Checks(ctx, q.Author) || g.Holds(ctx, q.Author, s.ProjectID)) {
			left++
			continue
		}
		who := q.From
		if len(who) == 0 {
			who = []string{q.Author}
		}
		ok, err := counts(s.ID, q.Time)
		if err != nil {
			return nil, 0, 0, err
		}
		f, err := isForeign(who...) // it has not reached the session yet
		if err != nil {
			return nil, 0, 0, err
		}
		if f || !ok {
			theirs++
			continue
		}
		what := "it waits in the session's queue"
		if s.State == core.SessionClosed {
			what = "it never reached the agent"
		}
		out = append(out, requestEntry{q.Time, fmt.Sprintf("[%s] The user wrote (%s):\n%s", stamp(q.Time), what, quoted(q.Text))})
	}
	return out, left, theirs, nil
}

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02 15:04") }

// quoted sets text apart from what Galactus says about it, so that headings
// in it are not taken for those of the file.
func quoted(text string) string {
	text = strings.ToValidUTF8(clipMiddle(strings.TrimSpace(text), resyncText), "?")
	return "> " + strings.ReplaceAll(text, "\n", "\n> ") + "\n"
}
