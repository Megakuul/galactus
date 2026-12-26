package agent

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func soon(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatalf("%s hangs", what)
	}
}

var hostilePlants = map[string]func(string) error{
	"FIFO": func(p string) error { return syscall.Mkfifo(p, 0o600) },
	"sparse": func(p string) error {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			return err
		}
		return os.Truncate(p, 1<<40)
	},
}

func TestChangeAccountHostileState(t *testing.T) {
	for kind, plant := range hostilePlants {
		account, private := t.TempDir(), t.TempDir()
		if err := plant(filepath.Join(private, ".claude.json")); err != nil {
			t.Skip(err)
		}
		soon(t, "ChangeAccount with a "+kind, func() {
			if err := (Claude{}).ChangeAccount(account, private); err == nil || !strings.Contains(err.Error(), ".claude.json") {
				t.Errorf("%s: %v", kind, err)
			}
		})
	}
}

// A FIFO in place of a directory on the way to the rollout files.
func TestCodexUsageHostileDirectories(t *testing.T) {
	const ref = "0199-abc"
	const line = `{"payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":12,"window_minutes":300}}}}` + "\n"
	for _, name := range []string{"sessions", "sessions/2027", "sessions/2026/12", "sessions/2026/01/31"} {
		dir := t.TempDir()
		day := filepath.Join(dir, "sessions/2026/01/02")
		if name != "sessions" {
			if err := os.MkdirAll(day, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, f := range []string{"rollout-2026-01-02T03-04-05-" + ref + ".jsonl", "rollout-2026-01-02T09-04-05-other.jsonl"} {
				if err := os.WriteFile(filepath.Join(day, f), []byte(line), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := syscall.Mkfifo(filepath.Join(dir, name), 0o600); err != nil {
			t.Fatal(err)
		}
		soon(t, "Usage with a FIFO at "+name, func() {
			u, ok := Codex{}.Usage(Session{Ref: ref, ConfigDir: dir})
			if ok != (name != "sessions") || ok && u.WindowPercent != 12 {
				t.Errorf("%s: %v %+v", name, ok, u)
			}
		})
	}
}

// Agents could once write to the account's directory, whose files are copied
// into a session's or searched when a project is deleted.
func TestAccountDirectoryHostileFiles(t *testing.T) {
	for kind, plant := range hostilePlants {
		dir := t.TempDir()
		if err := plant(filepath.Join(dir, "f")); err != nil {
			t.Skip(err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		soon(t, "reading a "+kind, func() {
			if found, err := contains(root, "f", []string{"x"}); !found && err == nil {
				t.Errorf("%s: counted as a file that mentions nothing", kind)
			}
			err := copyTree(root, "f", filepath.Join(dir, "copy"))
			if kind == "sparse" && err == nil {
				t.Error("copied a terabyte")
			}
		})
	}
}
