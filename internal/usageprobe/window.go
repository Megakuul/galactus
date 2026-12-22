package usageprobe

import (
	"context"
	"encoding/json"
	"fmt"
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
// request that starts a window is not known.
func WindowStarterFor(kind core.AgentKind, bin string) (WindowStarter, bool) {
	if kind == core.AgentClaude {
		return Claude{Bin: bin}, true
	}
	return nil, false
}

// StartWindow asks Haiku for one word, with no tools and a one-line system
// prompt: about 600 tokens.
func (c Claude) StartWindow(ctx context.Context, acct core.Account, run Runner) error {
	if err := needRunner(run); err != nil {
		return err
	}
	argv := []string{binOr(c.Bin, "claude"), "-p", "OK?", "--model", "haiku", "--max-turns", "1", "--output-format", "json",
		"--no-session-persistence", "--system-prompt", "Reply with the single word OK.", "--tools", ""}
	env := map[string]string{"CLAUDE_CONFIG_DIR": acct.ConfigDir, "DISABLE_AUTOUPDATER": "1"}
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
