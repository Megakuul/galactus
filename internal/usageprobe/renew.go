package usageprobe

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// ErrRefused: the provider refused to renew the login.
var ErrRefused = errors.New("the login was refused")

// Renewer has an account's CLI renew its login. Whether it did is seen by the
// credential file it leaves behind; the error says what is not seen there.
// Nobody else may run with the same login meanwhile: a refresh token works
// once.
type Renewer func(ctx context.Context, acct core.Account, run Runner) error

// RenewerFor returns how the CLI at bin renews a login, if there is a way
// that starts no model turn.
func RenewerFor(kind core.AgentKind, bin string) (Renewer, bool) {
	switch kind {
	case core.AgentClaude:
		// /usage needs a login, so Claude Code first renews one that has
		// expired (agent.Claude.DueCredential says so). It wipes the file
		// when that is refused and leaves it when nobody answers.
		return func(ctx context.Context, acct core.Account, run Runner) error {
			_, err := Claude{Bin: bin}.Probe(ctx, acct, run)
			return err
		}, true
	case core.AgentCodex:
		return Codex{Bin: bin}.renew, true
	}
	return nil, false
}

const codexRenewRequests = `{"method":"initialize","id":"galactus-init","params":{"clientInfo":{"name":"galactus","title":"Galactus","version":"0"}}}
{"method":"initialized"}
{"method":"account/read","id":"galactus-usage","params":{"refreshToken":true}}
`

// renew: codex answers without an account when the renewal was refused, and
// with an error when nobody answered it (both seen with 0.179.0).
func (c Codex) renew(ctx context.Context, acct core.Account, run Runner) error {
	wait := c.Wait
	if wait <= 0 {
		wait = 20 * time.Second
	}
	argv := []string{"/bin/sh", "-c", codexWrapper, "galactus-renew", fmt.Sprint(int(wait.Seconds()) + 1), binOr(c.Bin, "codex"), "app-server", "-c", "analytics.enabled=false"}
	stdout, stderr, code, err := run.Run(ctx, argv, map[string]string{"CODEX_HOME": acct.ConfigDir}, []byte(codexRenewRequests))
	if err != nil {
		return fmt.Errorf("usageprobe: running codex app-server: %w", err)
	}
	sc := bufio.NewScanner(bytes.NewReader(stdout))
	sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
	for sc.Scan() {
		var msg struct {
			ID     string `json:"id"`
			Result *struct {
				Account json.RawMessage `json:"account"`
			} `json:"result"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(sc.Bytes(), &msg) != nil || msg.ID != "galactus-usage" {
			continue
		}
		switch {
		case msg.Error != nil:
			return fmt.Errorf("usageprobe: codex could not renew the login: %s", excerpt([]byte(msg.Error.Message)))
		case msg.Result != nil && (len(msg.Result.Account) == 0 || string(msg.Result.Account) == "null"):
			return fmt.Errorf("usageprobe: codex has no account after renewing: %w", ErrRefused)
		}
		return nil
	}
	return fmt.Errorf("usageprobe: codex app-server (exit %d) did not answer account/read: %s", code, excerpt(stderr))
}
