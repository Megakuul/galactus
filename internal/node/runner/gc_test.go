package runner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The workspaces of a deleted project go, one in use once its job has ended.
func TestRemoveWorkspaces(t *testing.T) {
	skipWindows(t)
	r := newRunner(t, Config{Mode: "native", Limiter: "soft"})
	rec := newRecorder()
	for _, ws := range []string{"mine", "busy", "other"} {
		tree, _ := r.WorkspaceDir(ws)
		writeFile(t, filepath.Join(tree, "data"), 10)
	}
	busy := sh("busy", "echo up; sleep 1")
	busy.WorkspaceID = "busy"
	if err := r.Start(busy, rec); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "the busy job", func() bool { return rec.output("busy", "stdout") != "" })
	gone, err := r.RemoveWorkspaces(context.Background(), []string{"mine", "busy", "never-seen", "../other"})
	if err == nil || len(gone) != 3 {
		t.Fatalf("%v %v", gone, err)
	}
	left, _ := os.ReadDir(r.cfg.WorkRoot)
	for _, e := range left {
		if e.Name() == "mine" || e.Name() == "busy" {
			t.Errorf("%s is still there", e.Name())
		}
	}
	if _, err := os.Stat(filepath.Join(r.cfg.WorkRoot, "other", "tree", "data")); err != nil {
		t.Error(err)
	}
}
