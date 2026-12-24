package session

import (
	"context"
	"fmt"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// An account whose login is gone (core.Account.NeedsLogin). It is marked by
// whatever finds out, a turn, a side question or an account check, and only
// a login clears the mark: no other answer of a CLI proves that a token works,
// since the CLIs' own status commands merely look at the file.

// accountName is how an account is called in what the user reads.
func accountName(a core.Account) string {
	return fmt.Sprintf("%s account %q", agentName(a.Provider), firstNonEmpty(a.Label, a.ID))
}

// agentName is the agent's name as people write it.
func agentName(k core.AgentKind) string {
	switch k {
	case core.AgentClaude:
		return "Claude"
	case core.AgentCodex:
		return "Codex"
	case core.AgentAntigravity:
		return "Antigravity"
	case core.AgentGemini:
		return "Gemini"
	}
	return string(k)
}

// loginLost marks an account a CLI just refused to work with.
func (m *Manager) loginLost(a core.Account) { m.setNeedsLogin(a, true, true) }

func (m *Manager) setNeedsLogin(a core.Account, needs, tell bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.deps.Accounts.SetNeedsLogin(ctx, a.ID, needs, tell); err != nil {
		m.log.Error("session: cannot store whether an account needs a login", "account", a.ID, "needs_login", needs, "err", err)
		return
	}
	if needs {
		m.log.Warn("session: an account has no usable login", "account", a.ID, "provider", a.Provider)
	}
}

// loginEnded finds out what a login terminal that just closed has achieved.
func (m *Manager) loginEnded(ctx context.Context, accountID string) {
	closed := time.Now()
	account, err := m.deps.Accounts.Get(ctx, accountID)
	if err != nil || !m.autoChecks && !account.NeedsLogin {
		return
	}
	for range 2 {
		account, err = m.CheckAccount(ctx, accountID)
		if err != nil {
			if ctx.Err() == nil {
				m.log.Info("session: account check after a login", "account", accountID, "err", err)
			}
			return
		}
		if !account.Info.CheckedAt.Before(closed) {
			break
		}
		// That was a check from before the login ended; ask once more.
	}
	if account.NeedsLogin && account.Info.LoggedIn && !account.Info.CheckedAt.Before(closed) {
		m.setNeedsLogin(account, false, false)
	}
}
