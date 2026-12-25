package usageprobe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// WindowLength is how long a usage window lasts from its first request, for
// the providers that have one.
const WindowLength = 5 * time.Hour

// WindowStarter starts an account's next usage window with one request to
// the provider's smallest model. Unlike everything else in this package it
// uses up a little of the subscription.
type WindowStarter interface {
	StartWindow(ctx context.Context, acct core.Account, run Runner) error
}

// WindowStarterFor returns the starter of a provider. ok is false where the
// provider does not support requests nobody asked for (Antigravity, see
// PolicyFor).
func WindowStarterFor(kind core.AgentKind, bin string) (WindowStarter, bool) {
	switch kind {
	case core.AgentClaude:
		return Claude{Bin: bin}, true
	case core.AgentCodex:
		return Codex{Bin: bin}, true
	}
	return nil, false
}

// WindowRunning reports whether the usage shows a window that runs at now. A
// full window's length ahead of an unused one is no window yet: it is what a
// provider answers that counts from the moment it is asked.
func WindowRunning(u core.Usage, now time.Time) bool {
	if u.NoWindow || !u.WindowResets.After(now) {
		return false
	}
	return u.WindowPercent != 0 || u.UpdatedAt.IsZero() || u.WindowResets.Sub(u.UpdatedAt) < WindowLength-30*time.Second
}

// StartWindow asks the smallest model for one word. The CLI sends its own
// instructions along, about 11,000 tokens, most of them cached. Seen with
// 0.179.0 on a Plus plan: the percentage did not move, and the reset is five
// hours after the first request and stays there.
func (c Codex) StartWindow(ctx context.Context, acct core.Account, run Runner) error {
	if err := needRunner(run); err != nil {
		return err
	}
	argv := []string{binOr(c.Bin, "codex"), "exec", "--json", "--ephemeral", "--skip-git-repo-check", "--sandbox", "read-only",
		"-c", "model_reasoning_effort=low", "-c", "analytics.enabled=false"}
	if m := codexSmallest(acct.Info.Models); m != "" {
		argv = append(argv, "-m", m)
	}
	argv = append(argv, "Reply with the single word OK. Do not use any tools.")
	stdout, stderr, code, err := run.Run(ctx, argv, map[string]string{"CODEX_HOME": acct.ConfigDir}, nil)
	if err != nil {
		return fmt.Errorf("usageprobe: running codex: %w", err)
	}
	if code != 0 || !bytes.Contains(stdout, []byte(`"type":"turn.completed"`)) {
		return fmt.Errorf("usageprobe: the request that starts a window failed (exit %d): %s", code, excerpt(append(stderr, stdout...)))
	}
	return nil
}

// codexSmallest is the newest model of the smallest kind in the account's
// catalogue, "" (the CLI's default) if none is known.
func codexSmallest(models []core.Model) string {
	for _, kind := range []string{"luna", "mini"} {
		for _, m := range models {
			if strings.Contains(m.ID, kind) {
				return m.ID
			}
		}
	}
	return ""
}

// StartWindow asks Haiku for one word, with no tools and a one-line system
// prompt: about 600 tokens.
func (c Claude) StartWindow(ctx context.Context, acct core.Account, run Runner) error {
	if err := needRunner(run); err != nil {
		return err
	}
	argv := []string{binOr(c.Bin, "claude"), "-p", "OK?", "--model", "haiku", "--max-turns", "1", "--output-format", "json",
		"--no-session-persistence", "--system-prompt", "Reply with the single word OK.", "--tools", ""}
	env := claudeEnv(acct)
	stdout, stderr, code, err := run.Run(ctx, argv, env, nil)
	if err != nil {
		return fmt.Errorf("usageprobe: running claude: %w", err)
	}
	var res struct {
		Type    string `json:"type"`
		IsError bool   `json:"is_error"`
	}
	if jerr := json.Unmarshal(stdout, &res); code != 0 || jerr != nil || res.Type != "result" || res.IsError {
		return fmt.Errorf("usageprobe: the request that starts a window failed (exit %d): %s", code, excerpt(append(stderr, stdout...)))
	}
	return nil
}
