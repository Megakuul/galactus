package main

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/agentapi"
	"github.com/megakuul/galactus/internal/agentapi/agentapitest"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
	"github.com/megakuul/galactus/internal/testlog"
)

type testKV map[string][]byte

func (m testKV) KVGet(_ context.Context, _, key string) ([]byte, error) {
	if b, ok := m[key]; ok {
		return b, nil
	}
	return nil, core.ErrNotFound
}
func (m testKV) KVPut(_ context.Context, _, key string, v []byte) error { m[key] = v; return nil }
func (m testKV) KVDelete(_ context.Context, _, key string) error        { delete(m, key); return nil }

// Tests before the commit count for the commit, and what is known of a test is
// said where it fails.
func TestTestsAreRemembered(t *testing.T) {
	h := newHarnessWith(t, func(_ *harness, d *agentapi.Deps) {
		d.Tests = testlog.New(testKV{}, func(context.Context, string) bool { return false }, slog.New(slog.DiscardHandler))
	}, workstation())
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", h.dir, "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null", "-c", "user.name=x", "-c", "user.email=x@example.com"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(h.dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	code := 0
	during := func() {}
	h.nodes.SetScript(func(j *agentapitest.Job) {
		during()
		j.Phase(proto.PhaseRunning, "")
		j.Stdout("cart.spec.ts\n")
		j.Exit(code)
	})
	test := func() string {
		t.Helper()
		got, _, said := h.run(t, "run", "--", "npm", "test")
		if got != code {
			t.Fatalf("exit %d, want %d: %s", got, code, said)
		}
		return said
	}

	git("init", "-q")
	write("a.txt", "one\n")
	if said := test(); strings.Contains(said, "already") {
		t.Fatalf("the first run: %s", said)
	}
	if staged := git("status", "--porcelain"); staged != "?? a.txt" {
		t.Errorf("the index changed: %q", staged)
	}
	git("add", "-A")
	git("commit", "-qm", "one")
	if said := test(); !strings.Contains(said, "passed already on exactly this content") {
		t.Errorf("committed, and not the same content: %s", said)
	}
	if _, out, _ := h.run(t, "tests"); !strings.Contains(out, "THIS content: npm test") || !strings.Contains(out, "not in production") {
		t.Errorf("tests:\n%s", out)
	}

	// Changed while the job waited: nobody knows what it ran on.
	write("a.txt", "two\n")
	during = func() { write("a.txt", "three\n") }
	test()
	during = func() {}
	write("a.txt", "two\n")
	if said := test(); strings.Contains(said, "already") {
		t.Errorf("a result for other content: %s", said)
	}

	if got, _, _ := h.run(t, "tests", "--unreliable", "cart.spec.ts"); got != 2 {
		t.Errorf("without a reason: exit %d", got)
	}
	if got, _, said := h.run(t, "tests", "--unreliable", "cart.spec.ts", "--on", "workstation", "--why", "slow disk"); got != 0 {
		t.Fatalf("exit %d: %s", got, said)
	}
	code = 1
	if said := test(); !strings.Contains(said, "unreliable here: cart.spec.ts") || !strings.Contains(said, "slow disk") {
		t.Errorf("a known failure: %s", said)
	}
	jobs := h.nodes.AllJobs()
	if _, _, said := h.run(t, "logs", jobs[len(jobs)-1].Job().ID); !strings.Contains(said, "slow disk") {
		t.Errorf("logs do not say it: %s", said)
	}
}
