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

// userRules are the rules for an agent of the kind.
func (m *Manager) userRules(ctx context.Context, kind core.AgentKind) (string, error) {
	p, ok := m.deps.Projects.(rulesProvider)
	if !ok {
		return "", errNoRules
	}
	return p.UserRules(ctx, kind)
}

// rulesFor puts the rules in front of agents that have no session
// instructions, "" without any.
func rulesFor(rules string) string {
	if strings.TrimSpace(rules) == "" {
		return ""
	}
	return "The user's rules for all projects. Follow them in what you write, as far as they apply to it; the project's own instructions go first.\n\n<user_rules>\n" + rules + "\n</user_rules>\n\n"
}

// rulesKey names a state of the rules, "" for none.
func rulesKey(rules string) string {
	if strings.TrimSpace(rules) == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(rules))
	return hex.EncodeToString(sum[:8])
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
// background is not cut off: then the process stays.
func (r *run) freshInstructions() {
	r.mu.Lock()
	stale, busy := r.staleRules, len(r.tasks) > 0 || r.selfTurn
	r.staleRules = false
	r.mu.Unlock()
	if !stale {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err := r.placeInstructions(ctx)
	if err == nil {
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
	rules := *r.rules
	key := rulesKey(rules)
	has = func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.meta.Rules != key {
			r.meta.Rules = key
			r.saveMetaLocked()
		}
	}
	switch begun := r.s.AgentRef != "" && r.meta.RefCreated; {
	case !begun || r.meta.Rules == key:
		return prompt, has
	case strings.HasPrefix(prompt, "/"): // a command of the CLI, which has to come first
		return prompt, func() {}
	case key == "":
		return "[Galactus: the user removed their rules for all projects. The user defaults you were given no longer hold.]\n\n" + prompt, has
	}
	return "[Galactus: the user's rules for all projects have changed. From now on these hold instead of the user defaults you were given; the project's own instructions still go first.]\n\n<user_rules>\n" + rules + "\n</user_rules>\n\n" + prompt, has
}
