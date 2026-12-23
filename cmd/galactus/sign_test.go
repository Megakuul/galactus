package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/megakuul/galactus/internal/agentapi"
	"github.com/megakuul/galactus/internal/core"
)

// git gives the file to sign last and reads the signature beside it.
func TestGitSign(t *testing.T) {
	h := newHarnessWith(t, func(_ *harness, d *agentapi.Deps) {
		d.SignCommit = func(session string, commit []byte) (string, error) {
			if string(commit) != "a commit" {
				return "", fmt.Errorf("%w: not yours", core.ErrForbidden)
			}
			return "signed for " + session, nil
		}
	})
	file := filepath.Join(t.TempDir(), "buffer")
	sign := func(text string) (int, string) {
		os.WriteFile(file, []byte(text), 0o600)
		inv := h.app("", false)
		return inv.a.gitSign([]string{"-Y", "sign", "-n", "git", "-f", "/tmp/key", "-U", file}), inv.stderr.String()
	}
	if code, errOut := sign("a commit"); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if b, err := os.ReadFile(file + ".sig"); err != nil || string(b) != "signed for s1" {
		t.Fatalf("signature %q, %v", b, err)
	}
	if code, errOut := sign("something else"); code == 0 {
		t.Fatal("a refused signature succeeded")
	} else {
		contains(t, "stderr", errOut, "not signed", "not yours")
	}
}
