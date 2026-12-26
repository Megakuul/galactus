package api

import (
	"context"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func TestChecksInTheConsole(t *testing.T) {
	var stored []core.DeliveryCheck
	e := newEnv(t, func(s *envSetup) {
		s.deps.Checks = &Checks{
			Console:    func() []core.DeliveryCheck { return stored },
			SetConsole: func(l []core.DeliveryCheck) error { stored = l; return nil },
			Shared:     func(context.Context) ([]core.DeliveryCheck, error) { return stored, nil },
			Project: func(context.Context, string) ([]core.ProjectCheck, error) {
				return core.MergeChecks(stored, nil, func(string) (bool, error) { return false, nil })
			},
		}
	})
	e.admin()
	e.login()
	if got := wantStatus(t, e.do("GET", "/api/v1/settings/checks", ""), 200); !strings.Contains(got, `"checks":[]`) || !strings.Contains(got, `"in_force":[]`) {
		t.Error(got)
	}
	wantStatus(t, e.do("PUT", "/api/v1/settings/checks", `{"checks":[{"name":"a b","run":"x"}]}`), 400)
	wantStatus(t, e.do("PUT", "/api/v1/settings/checks", `{"checks":[{"name":"go-test","run":"go test ./...","if":"go.mod"}]}`), 200)
	if len(stored) != 1 || stored[0].If != "go.mod" {
		t.Fatalf("%+v", stored)
	}
	if got := wantStatus(t, e.do("GET", "/api/v1/projects/p1/checks", ""), 200); !strings.Contains(got, `"name":"go-test"`) || !strings.Contains(got, `"applies":false`) || !strings.Contains(got, `"from":"shared"`) {
		t.Error(got)
	}
}
