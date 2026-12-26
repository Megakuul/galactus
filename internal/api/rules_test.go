package api

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func TestRulesInTheConsole(t *testing.T) {
	text, repo, fixed := "", "", &Rules{}
	e := newEnv(t, func(s *envSetup) {
		s.deps.Rules = &Rules{
			Get: func() (string, string) { return text, repo },
			Set: func(t, r string) error { text, repo = t, r; return nil },
			Check: func(_ context.Context, r string) error {
				if r != "me/defaults" {
					return fmt.Errorf("%w: cannot be read", core.ErrInvalid)
				}
				return nil
			},
			Problem: func(context.Context) string { return "" },
		}
		fixed = s.deps.Rules
	})
	e.admin()
	e.login()
	put := func(body string, status int) string {
		t.Helper()
		return wantStatus(t, e.do("PUT", "/api/v1/settings/rules", body), status)
	}
	if got := put(`{"text":" British spelling.\r\nSmall commits.\n"}`, 200); !strings.Contains(got, `"repository":""`) || text != "British spelling.\nSmall commits." {
		t.Fatalf("%s, %q", got, text)
	}
	put(`{"text":"`+strings.Repeat("x", maxRules+1)+`"}`, 400)
	// Refused as a whole: a mistyped repository stores nothing.
	put(`{"text":"other","repository":"me/typo"}`, 400)
	if repo != "" || text == "other" {
		t.Fatalf("%q %q", text, repo)
	}
	put(`{"repository":"https://github.com/me/defaults.git"}`, 200)
	if repo != "me/defaults" || !strings.HasPrefix(text, "British") {
		t.Fatalf("%q %q", text, repo)
	}
	fixed.Fixed = true
	put(`{"repository":"me/other"}`, 409)
	put(`{"text":"","repository":""}`, 409)
	fixed.Fixed = false
	put(`{"repository":""}`, 200)
	if got := wantStatus(t, e.do("GET", "/api/v1/settings/rules", ""), 200); repo != "" || !strings.Contains(got, `"repository_fixed":false`) {
		t.Fatal(got)
	}
}
