package winenv

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRealScoop has the real Scoop install what a project lists. It changes
// the user's Scoop installation, so it runs only where it is asked for.
func TestRealScoop(t *testing.T) {
	if os.Getenv("GALACTUS_TEST_SCOOP") == "" {
		t.Skip("installs Scoop, git and jq for this user: set GALACTUS_TEST_SCOOP=1 where that is all right")
	}
	tree := t.TempDir()
	os.WriteFile(filepath.Join(tree, scoopfileName), []byte(`{"buckets":[{"Name":"main","Source":"https://github.com/ScoopInstaller/Main"}],"apps":[{"Name":"jq","Version":"1.7.1","Source":"main"}]}`), 0o644)
	o := Options{Tree: tree, CacheDir: t.TempDir(), Env: os.Environ(), Exec: Run, Note: func(s string) { t.Log(s) }, Output: os.Stderr}
	start := time.Now()
	env, err := Ensure(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("ready after %v", time.Since(start).Round(time.Second))
	out, err := exec.Command(winJoin(env["SCOOP"], "shims", "jq.exe"), "--version").CombinedOutput()
	if v := strings.TrimSpace(string(out)); err != nil || v != "jq-1.7.1" {
		t.Errorf("the pinned jq says %q %v", v, err)
	}
	start = time.Now()
	if _, err := Ensure(context.Background(), o); err != nil || time.Since(start) > time.Second {
		t.Errorf("again: %v after %v", err, time.Since(start))
	}
}

// TestRealVSConfig asks for the compiler: what is there is found, what is not
// is named together with what the owner has to do.
func TestRealVSConfig(t *testing.T) {
	tree := t.TempDir()
	os.WriteFile(filepath.Join(tree, vsconfigName), []byte(`{"version":"1.0","components":["Microsoft.VisualStudio.Component.VC.Tools.x86.x64"]}`), 0o644)
	env, err := Ensure(context.Background(), Options{Tree: tree, CacheDir: t.TempDir(), Env: os.Environ(), Exec: Run})
	t.Logf("%v %v", env, err)
	if errors.Is(err, ErrBuildToolsMissing) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(env[VsDevCmdVar]); err != nil {
		t.Error(err)
	}
}
