// Package usageprobe asks an agent CLI how much of a subscription's allowance
// is used, without starting a model turn, so the account pool can balance
// sessions before a limit is hit rather than after.
//
// The package runs nothing itself: the caller supplies a Runner that executes
// a command for the account inside the session sandbox. Every command is the
// provider's own unmodified CLI through an interface the provider documents.
// No credential file is read and no provider endpoint is called directly;
// docs/spikes/subscription-usage.md says why (the providers' terms) and marks
// which output shapes were captured from the real binaries and which are
// only documented.
package usageprobe

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Runner executes one CLI command for an account, inside the sandbox the
// account's sessions run in, and returns when the process has exited. env
// are additions to the sandbox environment. err is for failures to run the
// command at all; a non-zero exit is reported in exitCode with a nil err.
type Runner interface {
	Run(ctx context.Context, argv []string, env map[string]string, stdin []byte) (stdout, stderr []byte, exitCode int, err error)
}

// Prober reads the subscription usage of one account. Fields the CLI did
// not report are -1 (percentages) or zero (times), which Accounts.ReportUsage
// treats as "keep the stored value".
type Prober interface {
	Probe(ctx context.Context, acct core.Account, run Runner) (core.Usage, error)
}

var (
	// ErrNotAvailable: the provider's CLI has no permitted, non-interactive
	// way to report usage. The wrapping error says why.
	ErrNotAvailable = errors.New("usage probe not available")
	// ErrNotLoggedIn: the CLI has no subscription login for this account.
	ErrNotLoggedIn = errors.New("account is not signed in")
	// ErrNoData: the CLI answered but reported no usage numbers (its own
	// request for them failed, or the plan has none).
	ErrNoData = errors.New("the CLI reported no usage numbers")
)

// For returns the prober for a provider, using the CLI's plain command name.
// A caller that knows the CLI's path (config.Agents) builds the prober
// itself: Claude{Bin: path}, Codex{Bin: path}, Antigravity{Bin: path}.
// ok is false for an unknown kind; a known kind without a usable probe gets
// a Prober whose Probe returns ErrNotAvailable.
func For(kind core.AgentKind) (Prober, bool) {
	switch kind {
	case core.AgentClaude:
		return Claude{}, true
	case core.AgentCodex:
		return Codex{}, true
	case core.AgentAntigravity:
		return Antigravity{}, true
	case core.AgentGemini:
		return unavailable{"Gemini CLI has no usage command outside its terminal UI and no longer serves personal subscription logins (see docs/spikes/agent-clis.md); use Antigravity"}, true
	}
	return nil, false
}

type unavailable struct{ reason string }

func (u unavailable) Probe(context.Context, core.Account, Runner) (core.Usage, error) {
	return core.Usage{}, fmt.Errorf("%w: %s", ErrNotAvailable, u.reason)
}

// Refresh probes one account and hands the result to the pool. It is the
// whole integration for a caller that has a Runner.
func Refresh(ctx context.Context, accounts core.Accounts, acct core.Account, run Runner) error {
	p, ok := For(acct.Provider)
	if !ok {
		return fmt.Errorf("%w: unknown provider %q", ErrNotAvailable, acct.Provider)
	}
	u, err := p.Probe(ctx, acct, run)
	if err != nil {
		return err
	}
	return accounts.ReportUsage(ctx, acct.ID, u)
}

// notLoggedIn finds, in what a CLI answered instead of usage, that the
// account has no usable login. The wordings are those of the turns, see the
// adapters in internal/agent.
var notLoggedIn = regexp.MustCompile(`(?i)\bnot logged in\b|please run /login|failed to authenticate|\boauth (?:token|session) (?:has )?(?:been )?(?:expired|revoked)` +
	`|authentication required|log out and sign in again|sign(?:ing)? in again|access token could not be refreshed|401 unauthorized` +
	`|please sign in|not signed in|authentication failed or timed out`)

func nowOr(f func() time.Time) time.Time {
	if f != nil {
		return f()
	}
	return time.Now()
}

func binOr(bin, name string) string {
	if bin != "" {
		return bin
	}
	return name
}

// needRunner is the error for probes that have to run the CLI.
func needRunner(run Runner) error {
	if run == nil {
		return fmt.Errorf("%w: no runner given, and this provider's usage can only be read by running its CLI", ErrNotAvailable)
	}
	return nil
}

// excerpt shortens CLI output for an error message.
func excerpt(b []byte) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if len(s) > 240 {
		s = s[:240] + "…"
	}
	return s
}

// worse reports whether a newly read percentage should replace the one
// collected so far for the same period: several limits of one kind (model
// groups, model-specific weekly limits) collapse to the fullest one, because
// core.Usage has one number per period and the fullest limit is the one that
// ends a session first.
func worse(have, pct float64) bool { return have < 0 || pct > have }
