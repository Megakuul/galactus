package session

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/ownpreset"
)

// What the user really wants (decision D134). A session writes down how it
// understood a request before it builds (`galactus brief`), and an agent that
// did not build it checks the result against the user's own words (`galactus
// check`). What makes sure of it, for every agent CLI:
//
//   - every message of the user carries a reminder (briefNote), the agent
//     CLI's hooks hold back edits (Claude Code) and the end of a turn that
//     changed files without a brief (internal/agent/hook.sh),
//   - MayDeliver refuses to ship, open a pull request or deploy without them,
//   - "Requirements: done" does not count without them (followup.go).
//
// How much is asked for follows the change: nothing where no file changes, one
// line for a small one, which counts as small only up to smallChange lines.

const (
	// smallChange is how many lines (core.WorkSize) go without a check.
	smallChange = 40
	// maxBriefs bounds the briefs kept per session.
	maxBriefs = 20
	// stubbornRounds is how often a check must have objected before the agent
	// may deliver all the same, which the user is asked about.
	stubbornRounds = 2
	maxWords       = 40_000
)

type workRecord struct {
	// Asked is the ID of the user's latest message.
	Asked  string        `json:"asked,omitempty"`
	Briefs []briefRecord `json:"briefs,omitempty"`
	Check  *checkRecord  `json:"check,omitempty"`
	// Base is the commit up to which the work was checked or delivered.
	Base string `json:"base,omitempty"`
	// Shipped counts the lines one idea of a preset with a limit has
	// delivered, up to the commit ShippedAt.
	Shipped   int    `json:"shipped,omitempty"`
	ShippedAt string `json:"shipped_at,omitempty"`
	// Loose counts the lines delivered without a check for the request, so
	// that a large change does not pass in small pieces.
	Loose int `json:"loose,omitempty"`
}

type briefRecord struct {
	core.Brief
	// Must: it needs a check although it is small.
	Must bool `json:"must,omitempty"`
	// Asked is the latest message it covers.
	Asked   string    `json:"asked,omitempty"`
	At      time.Time `json:"at"`
	Checked bool      `json:"checked,omitempty"`
}

// checkRecord is the last check.
type checkRecord struct {
	core.WorkVerdict
	At     time.Time `json:"at"`
	Commit string    `json:"commit,omitempty"`
	// Good is the commit of the last check that passed.
	Good   string    `json:"good,omitempty"`
	GoodAt time.Time `json:"good_at,omitzero"`
	// Rounds counts the checks in a row that found something in the work of
	// the latest full brief.
	Rounds int `json:"rounds,omitempty"`
	// Found is what the last check with a verdict objected to. One that did
	// not take place does not settle it.
	Found string `json:"found,omitempty"`
	// Settled: delivered all the same, and the user was asked.
	Settled bool `json:"settled,omitempty"`
}

func (w workRecord) clone() workRecord {
	w.Briefs = slices.Clone(w.Briefs)
	if w.Check != nil {
		c := *w.Check
		w.Check = &c
	}
	return w
}

// unchecked are the briefs that need a check and had none.
func (w workRecord) unchecked() []briefRecord {
	var out []briefRecord
	for _, b := range w.Briefs {
		if b.needsCheck() && !b.Checked {
			out = append(out, b)
		}
	}
	return out
}

func (b briefRecord) needsCheck() bool { return !b.Small || b.Must }

// passed reports whether the latest request was understood, and its work
// checked by an agent that did not build it.
func (w workRecord) passed() bool {
	return w.Check != nil && w.Check.Passed && len(w.Briefs) > 0 && w.Briefs[len(w.Briefs)-1].Asked == w.Asked && len(w.unchecked()) == 0
}

// measurer (Projects): how much a session has not delivered.
type measurer interface {
	WorkSize(ctx context.Context, projectID, checkoutID, since string) (core.WorkSize, error)
}

// ------------------------------------------------------------------- brief

const briefNote = "\n\n[Galactus, not the user: before you change anything for this message, work out what the user really wants and file it with `galactus brief` " +
	"(your instructions, \"Understand first\"; `--small` for a tiny change, `--same` if it belongs to the brief you filed). " +
	"Where nothing has to be changed, just answer.]"

// asksForWork reports whether a message can be a request that needs a brief.
func (r *run) asksForWork(msg message) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !msg.Auto && !msg.handoff && !msg.Pause && r.meta.DelegateOf == ""
}

// testNote says with each message how much this project tests: sessions that
// began earlier have older instructions, and the CLIs remind of testing in
// general.
func (r *run) testNote() string {
	return "\n\n[Galactus, not the user: " + core.TestDepth(r.m.testsInFull(context.Background(), r.projectID())) + "]"
}

func (r *run) projectID() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.s.ProjectID
}

// testDepth (Projects): whether a project tests thoroughly.
type testDepth interface {
	TestsInFull(ctx context.Context, projectID string) bool
}

func (m *Manager) testsInFull(ctx context.Context, projectID string) bool {
	d, ok := m.deps.Projects.(testDepth)
	return ok && d.TestsInFull(ctx, projectID)
}

// briefNote is what the agent gets with a message. The conversation shows the
// message as the user wrote it.
func (r *run) briefNote(msg message) string {
	// A slash command is for the CLI.
	if !r.asksForWork(msg) || strings.HasPrefix(strings.TrimSpace(msg.Text), "/") {
		return ""
	}
	return briefNote + r.testNote()
}

// FileBrief records how the session understood what it was asked for. With
// same the latest message belongs to the brief it has.
func (m *Manager) FileBrief(ctx context.Context, sessionID string, b core.Brief, same bool) error {
	r, err := m.active(ctx, sessionID)
	if err != nil {
		return err
	}
	r.mu.Lock()
	w := &r.meta.Work
	switch {
	case r.meta.DelegateOf != "":
		err = fmt.Errorf("%w: you do one task for another session, which files the brief", core.ErrForbidden)
	case same && len(w.Briefs) == 0:
		err = fmt.Errorf("%w: there is no brief yet that this message could belong to", core.ErrInvalid)
	case same:
		w.Briefs[len(w.Briefs)-1].Asked = w.Asked
	default:
		if len(w.Briefs) > 0 && w.Briefs[len(w.Briefs)-1].Asked != w.Asked {
			w.Loose = 0 // another request
		}
		if w.Check != nil && !b.Small {
			w.Check.Rounds = 0
		}
		w.Briefs = append(w.Briefs, briefRecord{Brief: b, Must: ownpreset.Guided(r.meta.Preset), Asked: w.Asked, At: time.Now()})
		if n := len(w.Briefs) - maxBriefs; n > 0 {
			// One that still needs a check is the last to go.
			w.Briefs = slices.DeleteFunc(w.Briefs, func(old briefRecord) bool {
				drop := n > 0 && (old.Small || old.Checked)
				if drop {
					n--
				}
				return drop
			})
		}
	}
	if err == nil {
		r.saveMetaLocked()
	}
	r.mu.Unlock()
	if err != nil {
		return err
	}
	m.forgetFollowPast(sessionID)
	if err := agent.BriefFiled(filepath.Join(r.base, "state")); err != nil {
		m.log.Warn("session: the brief's marker could not be removed", "session", sessionID, "err", err)
	}
	if !same && !b.Small {
		// So that the user sees a misunderstanding before it is built.
		text := "Understood as: " + b.Goal
		if len(b.Deviations) > 0 {
			text += " · What it will not do: " + strings.Join(b.Deviations, "; ")
		}
		r.note(text, map[string]any{"brief": b})
	}
	return nil
}

func (m *Manager) forgetFollowPast(id string) {
	m.follow.pastMu.Lock()
	delete(m.follow.pasts, id)
	m.follow.pastMu.Unlock()
}

// CurrentBrief returns the session's latest brief, nil without one, and
// whether it covers the user's latest message.
func (m *Manager) CurrentBrief(ctx context.Context, sessionID string) (*core.Brief, bool, error) {
	meta, err := m.loadMeta(ctx, sessionID)
	if err != nil || len(meta.Work.Briefs) == 0 {
		return nil, false, err
	}
	b := meta.Work.Briefs[len(meta.Work.Briefs)-1]
	return &b.Brief, b.Asked == meta.Work.Asked, nil
}

// ---------------------------------------------------------------- delivery

// workState is what undeliverable finds.
type workState struct {
	size core.WorkSize
	// why the work must not be delivered yet; "" if nothing is in the way.
	why string
	// stuck: another check may not help, so the agent may deliver with a
	// reason.
	stuck bool
	// ship is how many lines count for workRecord.Shipped.
	ship int
}

// tooMuch says why the work of an idea is more than its preset allows.
func (m *Manager) tooMuch(ctx context.Context, look measurer, s core.Session, meta sessionMeta) (why string, lines int, err error) {
	limit := ownpreset.Of(meta.Preset).Lines
	if limit == 0 || s.Own != core.OwnIdea {
		return "", 0, nil
	}
	u, err := look.WorkSize(ctx, s.ProjectID, s.Checkout(), meta.Work.ShippedAt)
	if err != nil {
		return "", 0, err
	}
	if n := meta.Work.Shipped + u.Since; n > limit {
		return fmt.Sprintf("%d changed lines are more than one small change; \"%s\" allows %d for an idea, without tests and documents. Cut it to the part the user notices most. If that is not possible, deliver nothing, take it back and say so: then it is not for this preset", n, ownpreset.Name(meta.Preset), limit), u.Since, nil
	}
	return "", u.Since, nil
}

// unfinished says why the session's work must not be called done yet.
func (m *Manager) unfinished(ctx context.Context, s core.Session, meta sessionMeta) (string, error) {
	st, err := m.undeliverable(ctx, s, meta)
	if err != nil || st.why != "" {
		return st.why, err
	}
	w := meta.Work
	understood := len(w.Briefs) > 0 && w.Briefs[len(w.Briefs)-1].Asked == w.Asked
	if n := st.size.Uncommitted; n > 0 && meta.DelegateOf == "" && (!understood || len(w.unchecked()) > 0) {
		return fmt.Sprintf("%d path(s) are not committed, and there is no brief or no check for them. Commit them, or remove what does not belong to the work", n), nil
	}
	return "", nil
}

func (m *Manager) undeliverable(ctx context.Context, s core.Session, meta sessionMeta) (st workState, err error) {
	look, ok := m.deps.Projects.(measurer)
	if !ok {
		return st, nil
	}
	w := meta.Work
	if st.size, err = look.WorkSize(ctx, s.ProjectID, s.Checkout(), w.Base); err != nil {
		return st, err
	}
	// Before what was checked counts as nothing: the whole is measured here.
	if st.why, st.ship, err = m.tooMuch(ctx, look, s, meta); err != nil || st.why != "" {
		return st, err
	}
	u := st.size
	if u.Since == 0 && u.Side == 0 {
		return st, nil // nothing, or nothing that was not checked or delivered
	}
	if meta.DelegateOf != "" {
		st.why = "you do one task for another session; that one delivers"
		return st, nil
	}
	if len(w.Briefs) == 0 {
		st.why = "there is no brief of what the user really wants. File one with `galactus brief` (see its --help), play its examples through against what you built, and change what does not hold"
		return st, nil
	}
	b := w.Briefs[len(w.Briefs)-1]
	if b.Asked != w.Asked {
		st.why = "the user has written since your brief. File one for the new message, or `galactus brief --same` if it belongs to the one you have"
		return st, nil
	}
	open, c := w.unchecked(), w.Check
	// Tests and documents that come with checked work follow from it.
	size := u.Since
	if size == 0 && b.Small {
		size = u.Side
	}
	size += w.Loose
	if c != nil && (c.Settled || c.Passed || len(open) > 0 && c.At.Before(open[0].At)) {
		c = nil // says nothing about this work
	}
	switch {
	case c != nil && c.Found != "":
		st.why, st.stuck = "the check found something that is not settled. Fix it, commit, and run `galactus check` again:\n\n"+clip(c.Found, 6000), c.Rounds >= stubbornRounds || c.Failed != ""
		if c.Failed != "" {
			st.why += "\n\nThe check after that did not take place: " + clip(c.Failed, 300)
		}
	case len(open) == 0 && size <= smallChange:
	case len(open) == 0 && b.Small && !b.Must:
		st.why = fmt.Sprintf("%d changed lines are no small change (up to %d for a request are). File a full brief with `galactus brief`, then run `galactus check`", size, smallChange)
	case c != nil:
		st.why, st.stuck = "the check did not take place ("+clip(c.Failed, 300)+"). Run `galactus check` again", true
	case len(open) > 0:
		st.why = "nobody but you has checked it. Run `galactus check` (commit first)"
	default:
		st.why = fmt.Sprintf("%d lines changed since the last check. Run `galactus check` again", size)
	}
	return st, nil
}

// MayDeliver refuses to deliver work whose meaning was not written down or that
// nobody else has checked. despite is why the agent delivers although the check
// objects or cannot take place; the user is asked about it. delivered records
// the delivery, once it has taken place.
func (m *Manager) MayDeliver(ctx context.Context, sessionID, despite string) (delivered func(context.Context), err error) {
	s, err := m.deps.Store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	meta, err := m.loadMeta(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	st, err := m.undeliverable(ctx, s, meta)
	if err != nil {
		return nil, fmt.Errorf("whether the work was checked cannot be told: %w", err)
	}
	despite = strings.TrimSpace(despite)
	switch {
	case st.why == "":
	case despite == "" && st.stuck:
		return nil, fmt.Errorf("%w: not delivered: %s\n\nIf that is not possible or the check is wrong: --despite \"why\" delivers all the same, and the user is asked whether that is right", core.ErrInvalid, st.why)
	case despite == "":
		return nil, fmt.Errorf("%w: not delivered: %s", core.ErrInvalid, st.why)
	case !st.stuck:
		return nil, fmt.Errorf("%w: not delivered, and --despite is only for a check that failed or has objected %d times: %s", core.ErrInvalid, stubbornRounds, st.why)
	}
	return func(ctx context.Context) {
		if st.why != "" {
			if err := m.askDespite(ctx, s, meta.Work, despite); err != nil {
				m.log.Error("session: the user could not be asked about work that did not pass its check", "session", s.ID, "err", err)
			}
		}
		if st.size.Head == "" {
			return
		}
		if err := m.changeWork(ctx, sessionID, func(w *workRecord) {
			w.Base, w.Loose = st.size.Head, w.Loose+st.size.Since
			w.Shipped, w.ShippedAt = w.Shipped+st.ship, st.size.Head
			if st.why == "" {
				return
			}
			w.Loose = 0
			for i := range w.Briefs {
				w.Briefs[i].Checked = true
			}
			if w.Check != nil {
				w.Check.Settled, w.Check.Rounds = true, 0
			}
		}); err != nil {
			m.log.Error("session: a delivery could not be recorded", "session", s.ID, "err", err)
		}
	}, nil
}

// askDespite asks the user about work delivered without a passed check.
func (m *Manager) askDespite(ctx context.Context, s core.Session, w workRecord, despite string) error {
	said := clip(w.Check.Found, 1000)
	if w.Check.Failed != "" {
		said = strings.TrimSpace("The last check did not take place: " + clip(w.Check.Failed, 250) + "\n\n" + said)
	}
	m.log.Info("session: delivered without a passed check", "session", s.ID)
	_, err := m.deps.Inbox.Ask(ctx, core.Question{ProjectID: s.ProjectID, SessionID: s.ID, Options: []string{followLeave, "Fix it"}, Recommended: "Fix it",
		Text:    fmt.Sprintf("%q was delivered without passing its check. Is that right?", clip(w.Briefs[len(w.Briefs)-1].Goal, 150)),
		Details: "The session's reason: " + clip(despite, 500) + "\n\n" + clip(said, 1300)})
	return err
}

func (m *Manager) changeWork(ctx context.Context, id string, change func(*workRecord)) error {
	defer m.forgetFollowPast(id)
	return m.changeMeta(ctx, id, func(meta *sessionMeta) { change(&meta.Work) })
}

// ------------------------------------------------------------------- check

// PrepareCheck puts together what the checking agent gets: the user's words,
// the examples and where the result is. Nothing the builder says about it.
func (m *Manager) PrepareCheck(ctx context.Context, sessionID string) (core.WorkCheck, error) {
	var out core.WorkCheck
	s, err := m.deps.Store.GetSession(ctx, sessionID)
	if err != nil {
		return out, err
	}
	meta, err := m.loadMeta(ctx, sessionID)
	if err != nil {
		return out, err
	}
	look, ok := m.deps.Projects.(measurer)
	if !ok {
		return out, fmt.Errorf("%w: the project store cannot tell what changed", core.ErrInvalid)
	}
	w := meta.Work
	refuse := func(why string) (core.WorkCheck, error) {
		return out, fmt.Errorf("%w: nothing to check yet: %s", core.ErrInvalid, why)
	}
	switch {
	case meta.DelegateOf != "":
		return out, fmt.Errorf("%w: you do one task for another session, which has it checked", core.ErrForbidden)
	case len(w.Briefs) == 0 || w.Briefs[len(w.Briefs)-1].Asked != w.Asked:
		return refuse("file a brief for the user's latest message first (`galactus brief --help`)")
	case !slices.ContainsFunc(w.Briefs, briefRecord.needsCheck):
		return refuse("a small change needs no check. If this is more, file a full brief with examples")
	}
	var last checkRecord
	if w.Check != nil {
		last = *w.Check
	}
	u, err := look.WorkSize(ctx, s.ProjectID, s.Checkout(), last.Good)
	if err != nil {
		return out, err
	}
	if u.Uncommitted > 0 {
		return refuse(fmt.Sprintf("%d path(s) are not committed. Commit them, or remove what does not belong to the work", u.Uncommitted))
	}
	if u.Files == 0 {
		return refuse("the branch has nothing that is not delivered")
	}
	if last.Passed && last.Good == u.Head && len(w.unchecked()) == 0 {
		return out, fmt.Errorf("%w: this commit passed its check; deliver it", core.ErrInvalid)
	}
	if why, _, err := m.tooMuch(ctx, look, s, meta); err != nil {
		return out, err
	} else if why != "" {
		return refuse(why)
	}
	words, err := m.userWords(ctx, s, last.GoodAt)
	if err != nil {
		return out, err
	}
	p, err := m.deps.Projects.Get(ctx, s.ProjectID)
	if err != nil {
		return out, err
	}
	briefs := w.unchecked()
	if len(briefs) == 0 {
		// More was changed after a check.
		for _, b := range w.Briefs {
			if b.needsCheck() {
				briefs = []briefRecord{b}
			}
		}
	}
	var examples, deviations []string
	for _, b := range briefs {
		examples, deviations = append(examples, b.Examples...), append(deviations, b.Deviations...)
	}
	found := ""
	if last.Found != "" && !last.Settled && !last.At.Before(briefs[0].At) {
		found = last.Found
	}
	return core.WorkCheck{
		Prompt: workCheckPrompt(words, examples, deviations, "origin/"+p.DefaultBranch, u.Head, found, m.testsForCheck(ctx, s, u)) + presetCheck(meta.Preset, s.Own),
		Commit: u.Head, Started: time.Now(), Agent: s.Agent, Model: s.Model, Effort: s.Effort,
	}, nil
}

// userWords are the messages and answers of the user, over handoffs, oldest
// first. Those from before checked are marked as earlier.
func (m *Manager) userWords(ctx context.Context, s core.Session, checked time.Time) (string, error) {
	line := []string{s.ID}
	for from := s.HandoffFrom; from != "" && !slices.Contains(line, from); {
		prev, err := m.deps.Store.GetSession(ctx, from)
		if err != nil {
			break // deleted since
		}
		line, from = append(line, prev.ID), prev.HandoffFrom
	}
	type word struct {
		at   time.Time
		text string
	}
	var words []word
	quote := func(text string) string { return "> " + strings.ReplaceAll(strings.TrimSpace(text), "\n", "\n> ") }
	for _, id := range line {
		events, err := m.deps.Store.EventsOfKinds(ctx, id, core.EventUser)
		if err != nil {
			return "", err
		}
		for _, e := range events {
			var d struct {
				Text   string `json:"text"`
				Auto   bool   `json:"auto"`
				Parent string `json:"parent_tool_use_id"`
			}
			if json.Unmarshal(e.Data, &d) == nil && !d.Auto && d.Parent == "" && strings.TrimSpace(d.Text) != "" {
				words = append(words, word{e.Time, quote(clip(d.Text, 12_000))})
			}
		}
	}
	questions, err := m.deps.Store.ListQuestions(ctx, s.ProjectID, true)
	if err != nil {
		return "", err
	}
	for _, q := range questions {
		if q.Answered && slices.Contains(line, q.SessionID) {
			words = append(words, word{q.AnsweredAt, "Asked: " + clip(q.Text, 1000) + "\nThe user answered:\n" + quote(clip(q.Answer, 4000))})
		}
	}
	slices.SortStableFunc(words, func(a, b word) int { return a.at.Compare(b.at) })
	var b strings.Builder
	earlier := false
	for _, w := range words {
		if w.at.Before(checked) != earlier {
			earlier = !earlier
			if earlier {
				b.WriteString("Earlier, delivered and checked already:\n\n")
			} else {
				b.WriteString("Since then:\n\n")
			}
		}
		b.WriteString(w.text + "\n\n")
	}
	return clip(b.String(), maxWords), nil
}

// maxRunsForCheck bounds the test runs a checker is told of.
const maxRunsForCheck = 15

// testsForCheck tells a checker what tests ran for the work and how much this
// project tests, so that it repeats nothing.
func (m *Manager) testsForCheck(ctx context.Context, s core.Session, u core.WorkSize) string {
	var b strings.Builder
	full := m.testsInFull(ctx, s.ProjectID)
	if m.deps.Tests == nil {
		return testsWanted(full)
	}
	o, err := m.deps.Tests.Overview(ctx, s.ProjectID)
	if err != nil {
		m.log.Warn("session: the test runs for a check cannot be read", "session", s.ID, "err", err)
		return testsWanted(full)
	}
	line := map[string]bool{s.ID: true}
	for from := s.HandoffFrom; from != "" && !line[from]; {
		prev, err := m.deps.Store.GetSession(ctx, from)
		if err != nil {
			break
		}
		line[prev.ID], from = true, prev.HandoffFrom
	}
	// The latest of each command and platform, on this content also of other
	// sessions.
	seen, n := map[string]bool{}, 0
	for _, r := range slices.Backward(o.Runs) {
		exact := r.Tree != "" && r.Tree == u.Tree
		key := strings.Join([]string{r.Command, r.Variant, r.Platform, fmt.Sprint(exact)}, "\x00")
		if !exact && !line[r.Session] || seen[key] || !exact && seen[strings.TrimSuffix(key, "false")+"true"] || n == maxRunsForCheck {
			continue
		}
		seen[key] = true
		n++
		on := "on content that is not known"
		switch {
		case exact:
			on = "on exactly the content of this commit"
		case r.Tree != "":
			on = fmt.Sprintf("on an earlier state; `git diff --stat %s %s` shows what changed since", r.Tree, u.Head)
		}
		read := "`galactus logs " + r.Job + "` has the output"
		if !line[r.Session] {
			read = "by another session"
		}
		fmt.Fprintf(&b, "- `%s` on %s: %s, %s (%s)\n", r.Command, r.Node, r.Outcome(), on, read)
	}
	text := testsWanted(full)
	if b.Len() > 0 {
		text += "\n\nThese tests ran on machines for it. Galactus recorded them, not the agent that built it, so they are evidence:\n\n" + b.String() + `
Do not run again what passed on exactly this content. Where a run was on an earlier state, run again only what the changes since can affect. Wait for one that still runs (galactus logs JOB -f) instead of starting it a second time. Run a test yourself only where a result is missing that this project asks for, or where you have a concrete doubt; then only that test.`
	} else {
		text += "\n\nGalactus has no record of tests for it. That does not prove that none ran: it knows only what ran on a machine under a name it recognises. Run a test only where you have a concrete doubt, not a whole suite to make up for the record."
	}
	for _, h := range o.Heavy {
		text += fmt.Sprintf("\n\n`%s` takes too long for this project already (%s). Do not run it as a whole. If the change adds tests to it without taking out as much, that is a finding.", h.Command, time.Duration(h.Seconds*float64(time.Second)).Round(time.Second))
	}
	return strings.TrimSpace(text)
}

func testsWanted(full bool) string {
	text := core.TestDepth(full)
	if full {
		return text + " Tests that are missing for what the change does are a finding."
	}
	return text + " That few tests were written or run is no finding, unless the user asked for them."
}

func workCheckPrompt(words string, examples, deviations []string, base, commit, found, tests string) string {
	var b strings.Builder
	b.WriteString(`Check the work of another agent before the user gets it. You did not build it, and you get nothing it says about it, only what the user wrote. The question is not whether the code does what the wording says, but whether the user gets what they wanted.

The user's own words, oldest first:

`)
	b.WriteString(strings.TrimSpace(words) + "\n\n")
	fmt.Fprintf(&b, "The result is commit %s, which is checked out here; `git diff %s...%s` shows what changed.\n\n", commit, base, commit)
	if len(examples) > 0 {
		b.WriteString("Examples from the user's situation, with the result that is expected:\n\n")
		for _, e := range examples {
			b.WriteString("- " + e + "\n")
		}
		b.WriteString("\n")
	}
	if len(deviations) > 0 {
		b.WriteString("The user is told that the result falls short here. That is no finding unless it could be avoided without much work, or it falls short of more than this:\n\n")
		for _, d := range deviations {
			b.WriteString("- " + d + "\n")
		}
		b.WriteString("\n")
	}
	if found != "" {
		b.WriteString("An earlier check found this. See whether it is settled:\n\n> " + strings.ReplaceAll(strings.TrimSpace(clip(found, 6000)), "\n", "\n> ") + "\n\n")
	}
	b.WriteString("How much is tested:\n\n" + tests + "\n\n")
	b.WriteString(`1. Before you look at the change, decide from the user's words alone what they want to achieve, what they would take for granted without saying it, and what would annoy them. "galactus brief" lists their accounts, machines and clusters.
2. Try the examples on the result. Run the part that decides, where that is quick (heavy things with "galactus run"); follow the code by hand where it is not. Trying an example is not running the test suite. The examples come from the builder: add one to three of your own from the user's real situation, among them an awkward one with very unequal, missing or unknown values. Would a reasonable person call a result stupid?
3. People name the place where something struck them. Look for other places where the same purpose applies, by the same rule or for the same thing, that still behave the old way.
4. Look for where the wording is met and the purpose is not, and for what was quietly weakened: off by default, only for one provider or platform, a step left to the user, a part that is missing, something that is said to work and does not. That is a finding if nothing the user reads names it.
5. The user's rules for all projects ("User defaults" in your instructions, if there are any) hold for this work, except where the project's own instructions say otherwise. Work that breaks one is a finding.
6. Commit messages, comments and documents are claims, not evidence.

Spend effort in proportion to the change. Report only what the user would mind, not style and not work nobody asked for. Do not change files of the working tree, do not commit, ship or deploy, and do not ask the user.

End with your findings, each with the case, what happens and what should happen, and as the last line exactly one of:
Verdict: pass
Verdict: fix`)
	return b.String()
}

// presetCheck is what the work of an idea of Galactus is judged by besides.
func presetCheck(p core.OwnPreset, own core.OwnWork) string {
	text := ownpreset.Check(p)
	if text == "" || own != core.OwnIdea {
		return ""
	}
	return "\n\nOne more thing about this work, which counts where it says something else than the above: the words quoted at the beginning are an idea Galactus had itself for the user, with what it knows of the user's wish. Nobody asked for it in these words, so judge it by what the user chose.\n\n" + text + "\n\nThe verdict stays the last line of your answer."
}

const checkVerdict = "verdict:"

// parseWorkVerdict reads the last verdict line of a checker's answer.
func parseWorkVerdict(text string) (passed, ok bool) {
	for line := range strings.Lines(text) {
		line = strings.ToLower(strings.Trim(line, " \t\r\n*_`>-#."))
		if rest, found := strings.CutPrefix(line, checkVerdict); found {
			switch strings.Trim(rest, " *_`.") {
			case "pass":
				passed, ok = true, true
			case "fix":
				passed, ok = false, true
			}
		}
	}
	return passed, ok
}

// CheckDone records how a check ended. A session that has come to rest
// meanwhile gets the result as a message.
func (m *Manager) CheckDone(ctx context.Context, sessionID string, c core.WorkCheck, answer string, failed error) (core.WorkVerdict, error) {
	v := core.WorkVerdict{Text: strings.TrimSpace(answer)}
	if failed != nil {
		v.Failed = failed.Error()
	} else if passed, ok := parseWorkVerdict(answer); ok {
		v.Passed = passed
	} else {
		v.Failed = "the checking agent gave no verdict"
	}
	err := m.changeWork(ctx, sessionID, func(w *workRecord) {
		next := checkRecord{WorkVerdict: v, At: c.Started, Commit: c.Commit}
		if w.Check != nil {
			next.Good, next.GoodAt, next.Rounds = w.Check.Good, w.Check.GoodAt, w.Check.Rounds
			if !w.Check.Settled {
				next.Found = w.Check.Found
			}
		}
		switch {
		case v.Passed:
			next.Good, next.GoodAt, next.Rounds, next.Found = c.Commit, c.Started, 0, ""
			w.Base, w.Loose = c.Commit, 0
			for i := range w.Briefs {
				if w.Briefs[i].At.Before(c.Started) {
					w.Briefs[i].Checked = true
				}
			}
		case v.Failed == "":
			next.Rounds++
			next.Found = cmp.Or(v.Text, "no reason given")
		}
		w.Check = &next
	})
	if err != nil {
		return v, err
	}
	r := m.lookup(sessionID)
	if r == nil {
		return v, nil
	}
	<-r.ready
	if r.err != nil {
		return v, nil
	}
	switch {
	case v.Passed:
		r.note("an agent that did not build it checked the work: nothing to fix", map[string]any{"check": v})
	case v.Failed != "":
		r.note("the check of the work did not take place: "+v.Failed, map[string]any{"check": v})
	default:
		r.note("an agent that did not build it checked the work and found something to fix", map[string]any{"check": v})
	}
	if !r.settled() {
		return v, nil // the agent waits for it, or will ask
	}
	s := r.session()
	past, err := m.followPastOf(ctx, s)
	if err != nil || past.stopped {
		return v, err
	}
	_, err = m.nudge(ctx, s, message{Text: "The check you started has ended.\n\n" + v.Advice()})
	if errors.Is(err, core.ErrConflict) {
		err = nil
	}
	return v, err
}

// Tell shows a line about the session in its conversation.
func (m *Manager) Tell(ctx context.Context, sessionID, text string) error {
	r, err := m.active(ctx, sessionID)
	if err != nil {
		return err
	}
	r.note(text, nil)
	return nil
}
