//go:build realcli

package usageprobe

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// TestRealProbe runs one prober against the installed CLI and prints what it
// read. It is how the shapes this package could not see without a login are
// checked once an account is signed in:
//
//	GALACTUS_PROBE_KIND=claude GALACTUS_PROBE_CONFIG_DIR=<account dir> \
//	  nix develop -c go test -tags realcli -run TestRealProbe -v ./internal/usageprobe/
//
// For antigravity, HOME must be a home directory whose .gemini is the
// account's (GALACTUS_PROBE_CONFIG_DIR is not used by agy). The command runs
// outside any sandbox, with this process's environment.
func TestRealProbe(t *testing.T) {
	kind := core.AgentKind(os.Getenv("GALACTUS_PROBE_KIND"))
	if kind == "" {
		t.Skip("GALACTUS_PROBE_KIND is not set")
	}
	p, ok := For(kind)
	if !ok {
		t.Fatalf("no prober for %q", kind)
	}
	acct := core.Account{ID: "real", Provider: kind, ConfigDir: os.Getenv("GALACTUS_PROBE_CONFIG_DIR"),
		Usage: core.Usage{WindowPercent: -1, WeeklyPercent: -1}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	u, err := p.Probe(ctx, acct, shRunner{})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("window %.1f%% (resets %s), weekly %.1f%% (resets %s), read at %s",
		u.WindowPercent, u.WindowResets.UTC().Format(time.RFC3339), u.WeeklyPercent, u.WeeklyResets.UTC().Format(time.RFC3339), u.UpdatedAt.UTC().Format(time.RFC3339))
}
