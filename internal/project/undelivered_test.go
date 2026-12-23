package project

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/core"
)

func TestUndelivered(t *testing.T) { bothFormats(t, testUndelivered) }

func testUndelivered(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	e.remote("acme/app", "main", map[string]string{"a.txt": "a\n"})
	p, err := e.svc.Create(ctx, core.CreateProject{GitHubRepo: "acme/app"})
	if err != nil {
		t.Fatal(err)
	}
	sid := core.NewID()
	dir, _, err := e.svc.Checkout(ctx, p.ID, sid)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := e.svc.Undelivered(ctx, p.ID, sid, 1<<20); err != nil || got != "" {
		t.Errorf("fresh checkout: %q %v", got, err)
	}
	writeFile(t, filepath.Join(dir, "a.txt"), "changed\n")
	gitT(t, dir, "commit", "--quiet", "-am", "change a")
	writeFile(t, filepath.Join(dir, "draft.txt"), "not yet\n")
	// What others deliver meanwhile is not this session's work.
	e.commitTo("acme/app", "main", map[string]string{"z.txt": "z\n"})
	if _, err := e.svc.SyncCheckout(ctx, p.ID, sid); err != nil {
		t.Fatal(err)
	}
	marker, undo := hostile(t, dir)
	got, err := e.svc.Undelivered(ctx, p.ID, sid, 1<<20)
	noMarker(t, marker)
	undo()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"draft.txt"`, "change a", "-a\n+changed"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "z.txt") || strings.Contains(got, "not yet") {
		t.Errorf("too much in\n%s", got)
	}
	if got, err := e.svc.Undelivered(ctx, p.ID, sid, 40); err != nil || !strings.Contains(got, "after 40 bytes is left out") {
		t.Errorf("cut: %q %v", got, err)
	}
}
