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

func TestWhyNotIsolated(t *testing.T) {
	why := Info{Isolation: NotIsolated, Notes: []string{
		"no container runtime (podman, or rootless docker) is installed: jobs run as this user without isolation",
		"no delegated cgroup: not in a delegated cgroup",
	}}.WhyNotIsolated()
	// Only the notes that answer "why no containers" are quoted.
	if !strings.Contains(why, "no container runtime (podman, or rootless docker) is installed") || strings.Contains(why, "delegated cgroup") {
		t.Errorf("%q", why)
	}
	// Without such a note there is still a reason.
	if why := (Info{Isolation: NotIsolated}).WhyNotIsolated(); why == "" {
		t.Error("no reason without notes")
	}
	// An Info without a word on isolation (a platform this was never
	// written for) is not isolated.
	if (Info{}).Isolated() {
		t.Error("unknown isolation counts as isolation")
	}
}

// TestIsolationLevels: the stricter of the owner's and the console's level is
// in force, and a refusal says which of the two has to give.
func TestIsolationLevels(t *testing.T) {
	skipWindows(t)
	var owner atomic.Value
	owner.Store(proto.IsolationNone)
	changes := 0
	r := newRunner(t, Config{Mode: "native", Limiter: "soft", IsolationChanged: func() { changes++ },
		Policy: func() Policy {
			return Policy{Isolation: owner.Load().(proto.Isolation), AllowDisplay: true, AllowLocalTunnels: true}
		}})
	if i := r.Info(); i.Level != proto.IsolationNone || i.Refused != "" || i.Unavailable[proto.IsolationStandard] == "" || i.Unavailable[proto.IsolationStrong] == "" {
		t.Fatalf("%+v", i)
	}
	r.SetIsolation(proto.IsolationStrong)
	r.SetIsolation(proto.IsolationStrong)
	if changes != 1 {
		t.Errorf("%d changes announced, want 1", changes)
	}
	err := r.Start(sh("a", "true"), newRecorder())
	if err == nil || !strings.Contains(err.Error(), "in the console") || !strings.Contains(r.Info().Refused, "in the console") {
		t.Errorf("refusal by the console's level: %v", err)
	}
	// Strong takes back what would lead around it.
	if p := r.policy(); p.AllowDisplay || p.AllowLocalTunnels {
		t.Errorf("%+v", p)
	}
	if _, err := r.Dial(context.Background(), "", 1); err != errLocalTunnels {
		t.Errorf("tunnel to the machine under strong isolation: %v", err)
	}
	owner.Store(proto.IsolationStandard)
	r.SetIsolation(proto.IsolationNone)
	err = r.Start(sh("b", "true"), newRecorder())
	if err == nil || !strings.Contains(err.Error(), "galactus-node config --isolation=") {
		t.Errorf("the console lowered the owner's level: %v", err)
	}
	// Limits that come with a level do not set it: they are applied late.
	r.SetLimits(proto.Limits{Isolation: proto.IsolationStrong})
	if l := r.Level(); l != proto.IsolationStandard {
		t.Errorf("level %q", l)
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
			level := proto.IsolationNone
			if strict.Load() {
				level = proto.IsolationStandard
			}
			return Policy{Isolation: level, AllowDisplay: true, AllowLocalTunnels: true}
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
		if !strings.Contains(err.Error(), "only runs isolated jobs") || !strings.Contains(err.Error(), FlagIsolation+"=") {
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
	if e.Reason != ReasonStartFailed || e.ExitCode != -1 || !strings.Contains(e.Error, "only runs isolated jobs") {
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
	r.launchers.standard = always(claimsContainers{r.launchers.auto})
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
