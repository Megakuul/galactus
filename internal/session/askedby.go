package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Who had a part in what a session works on, for the lock in front of
// deliveries (internal/approval, D209). Unlike the record that bounds what a
// session may use (gitident.go), which begins anew with each message, this one
// only grows: what somebody wrote stays in the conversation.
//
// It is written where words reach the agent, from who was logged in, and never
// from what a text says.

// askers is core.Askers, with "" for somebody nobody can name when there is
// nobody.
func askers(ctx context.Context) []string {
	if ids := core.Askers(ctx); len(ids) > 0 {
		return ids
	}
	return []string{""}
}

// addAsked records a part. It reports whether that is new.
func (m *sessionMeta) addAsked(how string, users ...string) (added bool) {
	for _, u := range users {
		if !slices.ContainsFunc(m.Asked, func(a core.Asked) bool { return a.UserID == u && a.How == how }) {
			m.Asked, added = append(m.Asked, core.Asked{UserID: u, How: how, At: time.Now().UTC()}), true
		}
	}
	return added
}

// askedBy records whose words a message is that an agent gets now.
func (m *sessionMeta) askedBy(msg message) {
	switch {
	case msg.Inner:
	case len(msg.From) > 0:
		m.addAsked(core.AskedMessage, msg.From...)
	default:
		// Queued before this was kept, or let through by the guard.
		m.addAsked(core.AskedMessage, msg.Author)
		if msg.By != "" {
			m.addAsked(core.AskedMessage, msg.By)
		}
	}
}

// AskedBy returns every part somebody had in the work of the sessions of a
// working tree: one session, those it took over from or that took over from it,
// and their delegates.
func (m *Manager) AskedBy(ctx context.Context, projectID, checkoutID string) ([]core.Asked, error) {
	sessions, err := m.deps.Store.ListSessions(ctx, projectID)
	if err != nil {
		return nil, err
	}
	sessions = slices.DeleteFunc(sessions, func(s core.Session) bool { return s.Checkout() != checkoutID })
	gone, err := m.goneSessions(ctx, projectID)
	if err != nil {
		return nil, err
	}
	var out []core.Asked
	known := len(sessions) > 0
	for _, g := range gone {
		if g.CheckoutID == checkoutID {
			known, out = true, append(out, g.Asked...)
		}
	}
	if !known {
		return []core.Asked{{How: core.AskedStart}}, nil // nobody can tell
	}
	here := map[string]bool{}
	for _, s := range sessions {
		here[s.ID] = true
		part, err := m.askedOf(ctx, s)
		if err != nil {
			return nil, fmt.Errorf("session %s: %w", s.ID, err)
		}
		out = append(out, part...)
	}
	questions, err := m.deps.Store.ListQuestions(ctx, projectID, false)
	if err != nil {
		return nil, err
	}
	out = append(out, answersTo(questions, here)...)
	slices.SortStableFunc(out, func(a, b core.Asked) int { return a.At.Compare(b.At) })
	return out, nil
}

// AskedOnBranch is AskedBy for every working tree that had a branch. Nobody can
// tell whose a branch is that no session is known for.
func (m *Manager) AskedOnBranch(ctx context.Context, projectID, branch string) ([]core.Asked, error) {
	sessions, err := m.deps.Store.ListSessions(ctx, projectID)
	if err != nil {
		return nil, err
	}
	gone, err := m.goneSessions(ctx, projectID)
	if err != nil {
		return nil, err
	}
	var trees []string
	add := func(on, tree string) {
		if on == branch && !slices.Contains(trees, tree) {
			trees = append(trees, tree)
		}
	}
	for _, s := range sessions {
		add(s.Branch, s.Checkout())
	}
	for _, g := range gone {
		add(g.Branch, g.CheckoutID)
	}
	if len(trees) == 0 {
		return []core.Asked{{How: core.AskedStart, Text: "Commits of the branch " + branch + ", whose session is not known any more."}}, nil
	}
	var out []core.Asked
	for _, t := range trees {
		more, err := m.AskedBy(ctx, projectID, t)
		if err != nil {
			return nil, err
		}
		out = append(out, more...)
	}
	return out, nil
}

// goneSession is what stays of a deleted session: its commits may still be on
// their way through another one.
type goneSession struct {
	ProjectID  string       `json:"project_id"`
	CheckoutID string       `json:"checkout_id"`
	Branch     string       `json:"branch"`
	Asked      []core.Asked `json:"asked"`
}

const goneNamespace = "session.gone"

func (m *Manager) goneSessions(ctx context.Context, projectID string) (map[string]goneSession, error) {
	all, err := m.deps.Store.KVList(ctx, goneNamespace)
	if err != nil {
		return nil, err
	}
	out := map[string]goneSession{}
	for id, b := range all {
		var g goneSession
		if err := json.Unmarshal(b, &g); err != nil {
			return nil, fmt.Errorf("deleted session %s: %w", id, err)
		}
		if g.ProjectID == projectID {
			out[id] = g
		}
	}
	return out, nil
}

// rememberAsked keeps who had a part in a session that is about to be deleted.
func (m *Manager) rememberAsked(ctx context.Context, s core.Session) error {
	asked, err := m.askedOf(ctx, s)
	if err != nil {
		return err
	}
	questions, err := m.deps.Store.ListQuestions(ctx, s.ProjectID, false)
	if err != nil {
		return err
	}
	asked = append(asked, answersTo(questions, map[string]bool{s.ID: true})...)
	g := goneSession{ProjectID: s.ProjectID, CheckoutID: s.Checkout(), Branch: s.Branch}
	for _, a := range asked {
		a.Text = clip(a.Text, 500)
		if !slices.ContainsFunc(g.Asked, func(o core.Asked) bool { return o.UserID == a.UserID && o.How == a.How }) {
			g.Asked = append(g.Asked, a)
		}
	}
	b, err := json.Marshal(g)
	if err != nil {
		return err
	}
	return m.deps.Store.KVPut(ctx, goneNamespace, s.ID, b)
}

// forgetGone is for a project that is deleted.
func (m *Manager) forgetGone(ctx context.Context, projectID string) error {
	all, err := m.deps.Store.KVList(ctx, goneNamespace)
	for id, b := range all {
		var g goneSession
		if json.Unmarshal(b, &g) == nil && g.ProjectID == projectID {
			err = errors.Join(err, m.deps.Store.KVDelete(ctx, goneNamespace, id))
		}
	}
	return err
}

// answersTo are the parts of those who answered questions of sessions.
func answersTo(questions []core.Question, sessions map[string]bool) (out []core.Asked) {
	for _, q := range questions {
		if !sessions[q.SessionID] || !q.Answered || q.AnsweredBy == "" && strings.HasPrefix(q.Answer, withdrawnMark) {
			continue
		}
		out = append(out, core.Asked{UserID: q.AnsweredBy, How: core.AskedAnswer, At: q.AnsweredAt,
			Text: "Question: " + clip(q.Text, 600) + "\nAnswer: " + clip(q.Answer, 2000)})
	}
	return out
}

// askedOf is AskedBy for one session, without its questions: what was recorded,
// with the texts from the conversation.
func (m *Manager) askedOf(ctx context.Context, s core.Session) ([]core.Asked, error) {
	meta, err := m.metaNow(ctx, s.ID)
	if err != nil {
		return nil, err
	}
	events, err := m.deps.Store.EventsOfKinds(ctx, s.ID, core.EventUser)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(meta.Asked)
	task := meta.DelegateOf != "" // its first message is from an agent
	for _, e := range events {
		var d struct {
			Text      string   `json:"text"`
			By        string   `json:"by"`
			From      []string `json:"from"`
			Auto      bool     `json:"auto"`
			Synthetic bool     `json:"synthetic"`
			Parent    string   `json:"parent_tool_use_id"`
		}
		if err := json.Unmarshal(e.Data, &d); err != nil {
			return nil, err
		}
		if d.Auto || d.Synthetic || d.Parent != "" || strings.TrimSpace(d.Text) == "" {
			continue
		}
		if task {
			if task = false; d.By == "" {
				continue
			}
		}
		if d.By == "" && len(d.From) > 0 {
			d.By = d.From[0]
		}
		if d.By == "" && meta.AskedKnown {
			continue // it is among what was recorded
		}
		out = append(out, core.Asked{UserID: d.By, How: core.AskedMessage, Text: d.Text, At: e.Time})
	}
	if !meta.AskedKnown {
		// From before this was recorded: whoever else is known of.
		started := ""
		if m.deps.Access != nil {
			started = m.deps.Access.SessionActor(ctx, s.ID)
		}
		out = append(out, core.Asked{UserID: started, How: core.AskedStart, At: s.CreatedAt})
		for _, u := range append([]string{meta.Prompter}, meta.Others...) {
			if u != "" {
				out = append(out, core.Asked{UserID: u, How: core.AskedMessage})
			}
		}
	}
	// Whoever has another part as well needs no mention of a message without
	// its text: they started what somebody else wrote.
	return slices.DeleteFunc(out, func(a core.Asked) bool {
		return a.Text == "" && a.How == core.AskedMessage && slices.ContainsFunc(out, func(o core.Asked) bool {
			return o.UserID == a.UserID && (o.How != a.How || o.Text != "")
		})
	}), nil
}

// metaNow is loadMeta, of a session that runs as it is in memory.
func (m *Manager) metaNow(ctx context.Context, id string) (sessionMeta, error) {
	if r := m.lookup(id); r != nil {
		<-r.ready
		if r.err == nil {
			r.mu.Lock()
			defer r.mu.Unlock()
			meta := r.meta
			meta.Asked, meta.Others = slices.Clone(meta.Asked), slices.Clone(meta.Others)
			return meta, nil
		}
	}
	return m.loadMeta(ctx, id)
}

// Decided tells the session that works in the tree of a request what the owner
// of the project decided about it.
func (m *Manager) Decided(ctx context.Context, a core.Approval) error {
	sessions, err := m.deps.Store.ListSessions(ctx, a.ProjectID)
	if err != nil {
		return err
	}
	var to core.Session
	for _, s := range sessions {
		meta, err := m.metaNow(ctx, s.ID)
		if err != nil {
			return err
		}
		if s.Checkout() == a.CheckoutID && s.State != core.SessionClosed && meta.DelegateOf == "" && (to.ID == "" || s.CreatedAt.After(to.CreatedAt)) {
			to = s
		}
	}
	if to.ID == "" {
		return fmt.Errorf("no session works there any more: %w", core.ErrNotFound)
	}
	command := "galactus ship"
	switch a.Action {
	case core.LeaveDeploy:
		command = "galactus deploy " + a.Target
	case core.LeaveRollback:
		command = "galactus rollback " + a.Target
	}
	text, note := "", ""
	if a.Decision == core.ApprovalApproved {
		note = fmt.Sprintf("the owner of the project approved commit %.10s", a.Commit)
		text = fmt.Sprintf("[Galactus, not the user: the owner of the project approved commit %.12s. Run `%s` now, with the same options as before. Only this commit goes out, or a clean merge of it with the default branch if that has moved; any other change is asked about anew.]", a.Commit, command)
	} else {
		note = fmt.Sprintf("the owner of the project refused commit %.10s", a.Commit)
		text = fmt.Sprintf("[Galactus, not the user: the owner of the project refused commit %.12s. It is never delivered. Do not deliver it in another form and do not try a way around it. Say in one sentence that it was refused, and end your turn, unless the owner writes what they want instead.]", a.Commit)
	}
	r, err := m.active(ctx, to.ID)
	if err != nil {
		return err
	}
	r.note(note, map[string]any{"approval": a.ID, "decision": a.Decision})
	_, err = r.enqueue(message{Text: text, Auto: true, OwnWork: true}, false)
	return err
}
