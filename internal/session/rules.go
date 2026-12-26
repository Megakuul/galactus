package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// The user's rules for all projects in conversations that have begun. They are
// part of the instructions (placeInstructions), but a CLI keeps those that a
// conversation started with: Claude Code records its system prompt and renders
// it anew only after a compaction. So the next message brings changed rules
// along, once.

var errNoRules = errors.New("the project store has no rules")

// userRules are the rules for an agent of the kind. partly: the repository with
// more of them cannot be read, and this is only what the console has.
func (m *Manager) userRules(ctx context.Context, kind core.AgentKind) (rules string, partly bool, err error) {
	p, ok := m.deps.Projects.(rulesProvider)
	if !ok {
		return "", false, errNoRules
	}
	rules, err = p.UserRules(ctx, kind)
	return rules, err != nil, nil
}

// rulesFor puts the rules in front of agents that have no session
// instructions, "" without any.
func rulesFor(rules string) string {
	if strings.TrimSpace(rules) == "" {
		return ""
	}
	return "The user's rules for all projects. Follow them in what you write, as far as they apply to it; the project's own instructions go first.\n\n" + quoteRules(rules)
}

func quoteRules(rules string) string { return "<user_rules>\n" + rules + "\n</user_rules>\n\n" }

// rulesKey names a state of the rules, "" for none.
func rulesKey(rules string) string {
	if strings.TrimSpace(rules) == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(rules))
	return hex.EncodeToString(sum[:8])
}

// rulesGiven says which rules a conversation has.
type rulesGiven struct {
	// All is the key of the last complete ones, Part that of the console's
	// alone, given after them while the repository could not be read.
	All  string `json:"all,omitempty"`
	Part string `json:"part,omitempty"`
}

// next returns what to put in front of the next message of a conversation
// that has begun, "" for nothing, and what it has then.
func (g rulesGiven) next(rules string, partly bool) (note string, then rulesGiven) {
	key := rulesKey(rules)
	has := firstNonEmpty(g.Part, g.All)
	if partly {
		// Never that rules are gone: nobody can tell.
		if key == "" || key == has {
			return "", g
		}
		return "[Galactus: these are rules of the user for all projects. Follow them from now on. Other rules of the user that you were given stay in force where these do not say otherwise; the project's own instructions go first.]\n\n" + quoteRules(rules), rulesGiven{All: g.All, Part: key}
	}
	then = rulesGiven{All: key}
	switch key {
	case has:
		return "", then
	case "":
		return "[Galactus: the user removed their rules for all projects. The user defaults you were given no longer hold.]\n\n", then
	}
	return "[Galactus: the user's rules for all projects have changed. From now on these hold instead of those you were given; the project's own instructions still go first.]\n\n" + quoteRules(rules), then
}

// begin is what a conversation has that starts with the rules.
func (rulesGiven) begin(rules string, partly bool) rulesGiven {
	if partly {
		return rulesGiven{Part: rulesKey(rules)}
	}
	return rulesGiven{All: rulesKey(rules)}
}

// sessionRules are the rules a session works with.
type sessionRules struct {
	text   string
	partly bool
}

// RefreshInstructions has every open session read its instructions again
// before its next turn. The user changed the rules for all projects.
func (m *Manager) RefreshInstructions() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.runs {
		r.mu.Lock()
		r.staleRules = true
		r.mu.Unlock()
	}
}

// freshInstructions places changed instructions and ends a process that was
// started with the old ones, which it would go back to after a compaction;
// the next one goes on in the same conversation. Work the agent left in the
// background is not cut off: then the process stays. While the repository
// cannot be read this is tried again at every turn.
func (r *run) freshInstructions() {
	r.mu.Lock()
	stale, busy, old := r.staleRules, len(r.tasks) > 0 || r.selfTurn, r.rules
	r.staleRules = false // before they are read: a change meanwhile counts
	r.mu.Unlock()
	if !stale {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err := r.placeInstructions(ctx)
	if err == nil {
		r.mu.Lock()
		same := old != nil && r.rules != nil && *old == *r.rules
		r.mu.Unlock()
		if same {
			return
		}
		if !busy {
			r.stopProc(true)
		}
		err = r.adapter.Install(r.agentSession())
	}
	if err != nil {
		r.m.log.Warn("session: the changed rules could not be placed", "session", r.id, "err", err)
		r.mu.Lock()
		r.staleRules = true
		r.mu.Unlock()
	}
}

// withRules adds the rules to a message if the conversation has others. The
// caller calls has once the agent got the message.
func (r *run) withRules(prompt string) (_ string, has func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rules == nil {
		return prompt, func() {}
	}
	note, then := r.meta.Rules.next(r.rules.text, r.rules.partly)
	if r.s.AgentRef == "" || !r.meta.RefCreated { // it begins with them
		note, then = "", r.meta.Rules.begin(r.rules.text, r.rules.partly)
	}
	if note != "" && strings.HasPrefix(prompt, "/") {
		return prompt, func() {} // a command of the CLI has to come first
	}
	return note + prompt, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.meta.Rules != then {
			r.meta.Rules = then
			r.saveMetaLocked()
		}
	}
}
