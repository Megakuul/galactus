package session

import (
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
)

// What the user really wants (decision D130). A session writes down how it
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
}

type briefRecord struct {
	core.Brief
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
	// Rounds counts the checks in a row that found something.
	Rounds int `json:"rounds,omitempty"`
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
		if !b.Small && !b.Checked {
			out = append(out, b)
		}
	}
	return out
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

// briefNote is what the agent gets with a message. The conversation shows the
// message as the user wrote it.
func (r *run) briefNote(msg message) string {
	// A slash command is for the CLI.
	if !r.asksForWork(msg) || strings.HasPrefix(strings.TrimSpace(msg.Text), "/") {
		return ""
	}
	return briefNote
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
		w.Briefs = append(w.Briefs, briefRecord{Brief: b, Asked: w.Asked, At: time.Now()})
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
		r.note("Understood as: "+b.Goal, map[string]any{"brief": b})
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

// undeliverable says why the session's work must not be delivered or called
// done yet; "" if nothing is in the way.
func (m *Manager) undeliverable(ctx context.Context, s core.Session, meta sessionMeta) (string, error) {
	look, ok := m.deps.Projects.(measurer)
	if !ok {
		return "", nil
	}
	w, good := meta.Work, ""
	if w.Check != nil {
		good = w.Check.Good
	}
	u, err := look.WorkSize(ctx, s.ProjectID, s.Checkout(), good)
	if err != nil {
		return "", err
	}
	if u.Since == 0 {
		return "", nil // nothing, or nothing that was not checked
	}
	if meta.DelegateOf != "" {
		return "you do one task for another session; that one delivers", nil
	}
	if len(w.Briefs) == 0 {
		return "there is no brief of what the user really wants. File one with `galactus brief` (see its --help), play its examples through against what you built, and change what does not hold", nil
	}
	b := w.Briefs[len(w.Briefs)-1]
	if b.Asked != w.Asked {
		return "the user has written since your brief. File one for the new message, or `galactus brief --same` if it belongs to the one you have", nil
	}
	if len(w.unchecked()) > 0 {
		switch c := w.Check; {
		case c == nil || c.At.Before(w.unchecked()[0].At):
			return "nobody but you has checked it. Run `galactus check` (commit first)", nil
		case c.Failed != "":
			return "the check did not take place (" + clip(c.Failed, 300) + "). Run `galactus check` again", nil
		default:
			return "the check found something that is not settled. Fix it, commit, and run `galactus check` again:\n\n" + clip(c.Text, 6000), nil
		}
	}
	if u.Since > smallChange {
		if b.Small {
			return fmt.Sprintf("%d changed lines are no small change (up to %d are). File a full brief with `galactus brief`, then run `galactus check`", u.Since, smallChange), nil
		}
		return fmt.Sprintf("%d lines changed since the last check. Run `galactus check` again", u.Since), nil
	}
	return "", nil
}

// MayDeliver refuses to deliver work whose meaning was not written down or that
// nobody else has checked. despite is why the agent delivers although the check
// objects or cannot take place; the user is asked about it.
func (m *Manager) MayDeliver(ctx context.Context, sessionID, despite string) error {
	s, err := m.deps.Store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	meta, err := m.loadMeta(ctx, sessionID)
	if err != nil {
		return err
	}
	why, err := m.undeliverable(ctx, s, meta)
	if err != nil {
		return fmt.Errorf("whether the work was checked cannot be told: %w", err)
	}
	if why == "" {
		return nil
	}
	c, despite := meta.Work.Check, strings.TrimSpace(despite)
	open := meta.Work.unchecked()
	latest := len(meta.Work.Briefs) > 0 && meta.Work.Briefs[len(meta.Work.Briefs)-1].Asked == meta.Work.Asked
	tried := c != nil && latest && len(open) > 0 && !c.At.Before(open[0].At) && (c.Failed != "" || c.Rounds >= stubbornRounds)
	switch {
	case despite == "" && tried:
		return fmt.Errorf("%w: not delivered: %s\n\nIf that is not possible or the check is wrong: --despite \"why\" delivers all the same, and the user is asked whether that is right", core.ErrInvalid, why)
	case despite == "":
		return fmt.Errorf("%w: not delivered: %s", core.ErrInvalid, why)
	case !tried:
		return fmt.Errorf("%w: not delivered, and --despite is only for a check that failed or has objected %d times: %s", core.ErrInvalid, stubbornRounds, why)
	}
	said := c.Text
	if c.Failed != "" {
		said = "The check did not take place: " + c.Failed
	}
	if _, err := m.deps.Inbox.Ask(ctx, core.Question{ProjectID: s.ProjectID, SessionID: s.ID, Options: []string{followLeave, "Fix it"}, Recommended: "Fix it",
		Text:    fmt.Sprintf("%q was delivered without passing its check. Is that right?", clip(open[len(open)-1].Goal, 150)),
		Details: "The session's reason: " + clip(despite, 500) + "\n\n" + clip(said, 1300)}); err != nil {
		return err
	}
	m.log.Info("session: delivers without a passed check", "session", s.ID)
	return m.changeWork(ctx, sessionID, func(w *workRecord) {
		for i := range w.Briefs {
			w.Briefs[i].Checked = true
		}
		w.Check.Good, w.Check.GoodAt = w.Check.Commit, w.Check.At
	})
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
	case !slices.ContainsFunc(w.Briefs, func(b briefRecord) bool { return !b.Small }):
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
			if !b.Small {
				briefs = []briefRecord{b}
			}
		}
	}
	var examples []string
	for _, b := range briefs {
		examples = append(examples, b.Examples...)
	}
	found := ""
	if !last.Passed && last.Failed == "" && !last.At.IsZero() && !last.At.Before(briefs[0].At) {
		found = last.Text
	}
	return core.WorkCheck{
		Prompt: workCheckPrompt(words, examples, "origin/"+p.DefaultBranch, u.Head, found),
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

func workCheckPrompt(words string, examples []string, base, commit, found string) string {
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
	if found != "" {
		b.WriteString("An earlier check found this. See whether it is settled:\n\n> " + strings.ReplaceAll(strings.TrimSpace(clip(found, 6000)), "\n", "\n> ") + "\n\n")
	}
	b.WriteString(`1. Before you look at the change, decide from the user's words alone what they want to achieve, what they would take for granted without saying it, and what would annoy them. "galactus brief" lists their accounts, machines and clusters.
2. Try the examples on the result. Run it, or the part that decides, where that is possible (heavy things with "galactus run"); follow the code by hand where it is not. The examples come from the builder: add one to three of your own from the user's real situation, among them an awkward one with very unequal, missing or unknown values. Would a reasonable person call a result stupid?
3. People name the place where something struck them. Look for other places where the same purpose applies, by the same rule or for the same thing, that still behave the old way.
4. Look for where the wording is met and the purpose is not, and for what was quietly weakened: off by default, only for one provider or platform, a step left to the user, a part that is missing, something that is said to work and does not. That is a finding if nothing the user reads names it.
5. Commit messages, comments and documents are claims, not evidence.

Spend effort in proportion to the change. Report only what the user would mind, not style and not work nobody asked for. Do not change files of the working tree, do not commit, ship or deploy, and do not ask the user.

End with your findings, each with the case, what happens and what should happen, and as the last line exactly one of:
Verdict: pass
Verdict: fix`)
	return b.String()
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
		}
		switch {
		case v.Passed:
			next.Good, next.GoodAt, next.Rounds = c.Commit, c.Started, 0
			for i := range w.Briefs {
				if w.Briefs[i].At.Before(c.Started) {
					w.Briefs[i].Checked = true
				}
			}
		case v.Failed == "":
			next.Rounds++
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
