package project

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

// A session that is to write the missing memory files gets nothing else into
// the repository, whichever way the project delivers.
func TestDeliverMemoryOnly(t *testing.T) {
	for _, mode := range []string{core.DeliveryPush, core.DeliveryPullRequest} {
		t.Run(mode, func(t *testing.T) {
			e := newEnv(t, nil)
			ctx := context.Background()
			e.remote("acme/app", "main", map[string]string{"README.md": "app\n", "docs/DECISIONS.md": "ours\n", "docs/IDEA.md": "\n"})
			p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app", Delivery: mode})
			if err != nil {
				t.Fatal(err)
			}
			mem, err := e.svc.Memory(ctx, p.ID)
			if err != nil || strings.Join(mem.Missing(), " ") != "docs/IDEA.md docs/REQUIREMENTS.md docs/STATUS.md" {
				t.Fatalf("missing %v, %v", mem.Missing(), err)
			}
			only := core.WithMemoryOnly(ctx)
			dir, _, err := e.svc.Checkout(ctx, p.ID, "sess0001")
			if err != nil {
				t.Fatal(err)
			}
			for path, text := range map[string]string{"docs/DECISIONS.md": "mine\n", "README.md": "better\n", "docs/more.md": "new\n"} {
				commitIn(t, dir, "Change "+path, map[string]string{path: text, "docs/STATUS.md": "works\n"})
				if _, err := e.svc.Deliver(only, p.ID, "sess0001", "", "Memory", ""); !errors.Is(err, core.ErrInvalid) || !strings.Contains(err.Error(), "change "+path+".") {
					t.Errorf("%s: %v", path, err)
				}
				gitT(t, dir, "reset", "--quiet", "--hard", "HEAD~1")
			}
			commitIn(t, dir, "Add the project memory", map[string]string{"docs/IDEA.md": "an app\n", "docs/REQUIREMENTS.md": "R1\n", "docs/STATUS.md": "works\n"})
			if _, err := e.svc.Deliver(only, p.ID, "sess0001", "", "Memory", ""); err != nil {
				t.Errorf("only what was missing: %v", err)
			}
		})
	}
}
