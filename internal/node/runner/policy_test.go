package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

// claimsContainers is a launcher that runs jobs like the one it wraps but
// reports them as isolated, so the tests need no container runtime to show
// what a node with one does.
type claimsContainers struct{ launcher }

func (c claimsContainers) info() Info {
	i := c.launcher.info()
	i.Isolation, i.ContainerRT = "container", "fake 1.0"
	return i
}

func TestIsolationRefusalText(t *testing.T) {
	strict := Policy{RequireIsolation: true}
	if err := IsolationRefusal(Policy{}, Info{Isolation: "none"}); err != nil {
		t.Errorf("refused without the requirement: %v", err)
	}
	if err := IsolationRefusal(strict, Info{Isolation: "container"}); err != nil {
		t.Errorf("refused although jobs are isolated: %v", err)
	}
	// An Info without a word on isolation (a platform this was never
	// written for) is not isolated.
	if err := IsolationRefusal(strict, Info{}); err == nil {
		t.Error("unknown isolation accepted")
	}
	err := IsolationRefusal(strict, Info{Isolation: "none", Notes: []string{
		"no container runtime (podman, or rootless docker) is installed: jobs run as this user without isolation",
		"no delegated cgroup: not in a delegated cgroup",
	}})
	if err == nil {
		t.Fatal("not refused")
	}
	for _, want := range []string{"only allows isolated jobs", "no container runtime (podman, or rootless docker) is installed", "galactus-node config --require-isolation=false"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal lacks %q:\n%v", want, err)
		}
	}
	if fix := isolationFix("linux", true); !strings.Contains(fix, "virtualisation.podman.enable = true;") {
		t.Errorf("no NixOS option in %q", fix)
	}
	// Only the notes that answer "why no containers" are quoted.
	if strings.Contains(err.Error(), "delegated cgroup") {
		t.Errorf("refusal quotes a note about limits:\n%v", err)
	}
	// Without such a note there is still a reason.
	if why := (Info{Isolation: "none"}).WhyNotIsolated(); why == "" {
		t.Error("no reason without notes")
	}
}

// TestRequireIsolation: on a runner without containers the owner's
// requirement refuses every job before anything is done for it, whatever
// the job asks for, and stops applying the moment jobs are isolated or the
// owner takes it back.
func TestRequireIsolation(t *testing.T) {
	skipWindows(t)
	var strict atomic.Bool
	strict.Store(true)
	var synced atomic.Int32
	root := t.TempDir()
	r := newRunner(t, Config{Mode: "native", Limiter: "soft", WorkRoot: root,
		Policy: func() Policy {
			return Policy{RequireIsolation: strict.Load(), AllowDisplay: true, AllowLocalTunnels: true}
		},
		Sync: func(ctx context.Context, ws, job, dir string) ([]string, error) {
			synced.Add(1)
			return nil, nil
		}})
	rec := newRecorder()
	marker := filepath.Join(t.TempDir(), "ran")

	// Nothing a job can say about itself changes the answer.
	specs := map[string]proto.JobSpec{
		"plain":   sh("plain", "touch "+marker),
		"auto":    {JobID: "auto", WorkspaceID: "ws", Argv: []string{"touch", marker}},
		"none":    {JobID: "none", WorkspaceID: "ws", Argv: []string{"touch", marker}, Toolchain: proto.ToolchainNone},
		"nix":     {JobID: "nix", WorkspaceID: "ws", Argv: []string{"touch", marker}, Toolchain: proto.ToolchainNix},
		"env":     {JobID: "env", WorkspaceID: "ws", Argv: []string{"touch", marker}, Toolchain: proto.ToolchainNone, Env: map[string]string{"GALACTUS_MODE": "native", "GALACTUS_NODE_MODE": "native", EnvNixFresh: "1"}},
		"display": {JobID: "display", WorkspaceID: "ws", Argv: []string{"touch", marker}, Toolchain: proto.ToolchainNone, Display: true, GPU: true},
		"tty":     {JobID: "tty", WorkspaceID: "ws", Argv: []string{"touch", marker}, Toolchain: proto.ToolchainNone, TTY: true, Detach: true},
		"helper":  {JobID: "helper", WorkspaceID: "ws", Argv: []string{"galactus-node", "cat", "/etc/hostname"}, Toolchain: proto.ToolchainNone},
	}
	for id, spec := range specs {
		err := r.Start(spec, rec)
		if err == nil {
			t.Fatalf("%s: accepted", id)
		}
		if !strings.Contains(err.Error(), "only allows isolated jobs") || !strings.Contains(err.Error(), FlagIsolation+"=false") {
			t.Errorf("%s: refusal does not say why or what to do: %v", id, err)
		}
	}
	if len(r.Jobs()) != 0 || synced.Load() != 0 {
		t.Errorf("refused jobs left traces: jobs %v, %d sync(s)", r.Jobs(), synced.Load())
	}
	if _, err := os.Stat(filepath.Join(root, "ws")); err == nil {
		t.Error("a workspace was created for a refused job")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a refused job ran")
	}

	// The requirement set while a job waits: it is refused when its turn
	// comes, as a failed start with the same words.
	strict.Store(false)
	r.SetLimits(proto.Limits{Paused: true})
	if err := r.Start(sh("held", "touch "+marker), rec); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	strict.Store(true)
	r.SetLimits(proto.Limits{})
	e := rec.wait(t, "held", 20*time.Second)
	if e.Reason != ReasonStartFailed || e.ExitCode != -1 || !strings.Contains(e.Error, "only allows isolated jobs") {
		t.Fatalf("held job: %+v", e)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a job held across the change ran")
	}

	// Taken back: jobs run again, natively.
	strict.Store(false)
	if err := r.Start(sh("free", "echo ran"), rec); err != nil {
		t.Fatal(err)
	}
	if e := rec.wait(t, "free", 20*time.Second); e.ExitCode != 0 || rec.output("free", "stdout") != "ran\n" {
		t.Fatalf("after revoking: %+v", e)
	}

	// With isolation the requirement is met and changes nothing.
	strict.Store(true)
	r.launcher = claimsContainers{r.launcher}
	if err := r.Start(sh("boxed", "echo ran"), rec); err != nil {
		t.Fatal(err)
	}
	if e := rec.wait(t, "boxed", 20*time.Second); e.ExitCode != 0 || rec.output("boxed", "stdout") != "ran\n" {
		t.Fatalf("isolated job under the requirement: %+v", e)
	}
}

func TestNixLimits(t *testing.T) {
	for _, tc := range []struct {
		config string
		cores  float64
		want   string
	}{
		{"", 0.5, "max-jobs = 1\ncores = 1\n"},
		{"", 3.9, "max-jobs = 1\ncores = 3\n"},
		{"", 8, "max-jobs = 2\ncores = 4\n"},
		// The last value counts: a job's own settings stay, except these two.
		{"cores = 0\nsandbox = true", 2, "cores = 0\nsandbox = true\nmax-jobs = 1\ncores = 2\n"},
	} {
		if got := nixLimits(tc.config, tc.cores); got != tc.want {
			t.Errorf("nixLimits(%q, %v) = %q, want %q", tc.config, tc.cores, got, tc.want)
		}
	}
}
