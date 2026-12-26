package session

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

func returns(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatalf("%s hangs", what)
	}
}

func plantHuge(t *testing.T, name string) {
	t.Helper()
	if err := os.WriteFile(name, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(name, 1<<40); err != nil {
		t.Skip(err)
	}
}

// TestHostileCredentialFile: reading a session's login holds the lock all
// sessions wait for. The agent swaps the file while it is read, so that the
// look before the open does not see what is opened.
func TestHostileCredentialFile(t *testing.T) {
	pc := agent.Claude{}
	dir := t.TempDir()
	file := filepath.Join(dir, pc.CredentialFile())
	pipe, plain := filepath.Join(dir, "pipe"), filepath.Join(dir, "plain")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plain, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	stop, swapped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(swapped)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			tmp := filepath.Join(dir, "tmp")
			os.Link([]string{pipe, plain}[i%2], tmp)
			os.Rename(tmp, file)
			os.Remove(tmp) // renaming one name of a file to another does nothing
		}
	}()
	returns(t, "readCredential", func() {
		for range 20_000 {
			if c, err := readCredential(pc, dir, pc.CredentialFile()); err != nil || c.valid {
				t.Errorf("%+v %v", c, err)
				return
			}
		}
	})
	close(stop)
	<-swapped
	os.Remove(file)
	plantHuge(t, file)
	returns(t, "readCredential of a sparse file", func() {
		if c, err := readCredential(pc, dir, pc.CredentialFile()); err != nil || c.valid || !c.found {
			t.Errorf("%+v %v", c, err)
		}
	})
}

func TestReadHandoverSparse(t *testing.T) {
	dir := t.TempDir()
	plantHuge(t, filepath.Join(dir, handoverFile))
	returns(t, "readHandover", func() {
		if n := len(readHandover(dir)); n > maxHandover {
			t.Errorf("read %d bytes", n)
		}
	})
}

// A pipe where a skill goes does not keep the session from its next turn.
func TestSkillOverFIFO(t *testing.T) {
	h := newHarness(t, config.Sandbox{Disabled: true})
	h.shutdown(h.m)
	h.agentPolicy = func(context.Context, string) (AgentPolicy, error) {
		return AgentPolicy{Skills: []SkillFile{{RelPath: "release/SKILL.md", Content: "x"}}}, nil
	}
	h.open()
	s := h.start(core.StartSession{Prompt: "say:hi"})
	h.waitState(s.ID, core.SessionIdle)
	file := filepath.Join(h.cfg.SessionsDir(), s.ID, "config", "skills", "release", "SKILL.md")
	h.shutdown(h.m)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(file, 0o600); err != nil {
		t.Fatal(err)
	}
	h.open()
	returns(t, "the next turn", func() { h.send(s.ID, "say:again") })
	h.waitEvent(s.ID, 0, core.EventAssistant, `"again"`)
}
