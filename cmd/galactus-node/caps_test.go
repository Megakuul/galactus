package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/node/probe"
	"github.com/megakuul/galactus/internal/node/runner"
	"github.com/megakuul/galactus/internal/proto"
)

// TestCapsWatcher: the expensive probe runs when the machine's signature
// changes, when asked, and at the long interval, not on every poll.
func TestCapsWatcher(t *testing.T) {
	var mu sync.Mutex
	sig, probes := "a", 0
	w := newCapsWatcher(
		func() string { mu.Lock(); defer mu.Unlock(); return sig },
		func(context.Context) proto.Capabilities {
			mu.Lock()
			defer mu.Unlock()
			probes++
			return proto.Capabilities{Hostname: sig}
		},
	)
	w.poll, w.full, w.reuse = 5*time.Millisecond, time.Hour, time.Hour
	count := func() int { mu.Lock(); defer mu.Unlock(); return probes }

	if c := w.current(context.Background()); c.Hostname != "a" || count() != 1 {
		t.Fatalf("first report: %+v after %d probes", c, count())
	}
	w.current(context.Background())
	if count() != 1 {
		t.Fatal("an unchanged machine was probed again for a reconnect")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	kick := make(chan struct{}, 1)
	published := make(chan proto.Capabilities, 16)
	go w.watch(ctx, kick, func(c proto.Capabilities) { published <- c })
	time.Sleep(60 * time.Millisecond)
	if count() != 1 {
		t.Fatalf("polling probed an unchanged machine %d times", count()-1)
	}
	// A GPU driver was loaded.
	mu.Lock()
	sig = "b"
	mu.Unlock()
	select {
	case c := <-published:
		if c.Hostname != "b" {
			t.Fatalf("published %+v", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a changed signature did not lead to a new report")
	}
	time.Sleep(40 * time.Millisecond)
	if count() != 2 {
		t.Fatalf("%d probes for one change", count()-1)
	}
	// On request (SIGUSR1).
	kick <- struct{}{}
	select {
	case <-published:
	case <-time.After(5 * time.Second):
		t.Fatal("a requested probe did not happen")
	}
	// A hello right after uses the fresh report.
	if c := w.current(context.Background()); c.Hostname != "b" || count() != 3 {
		t.Fatalf("%+v after %d probes", c, count())
	}
}

// TestDescribeNotes: the report says why limits are soft and why an
// installed runtime is not used.
func TestDescribeNotes(t *testing.T) {
	ctx := context.Background()
	soft := runner.Info{Isolation: "none", Limiter: "soft (duty-cycle CPU throttling, memory reported only)",
		Notes: []string{"no container runtime (podman, or rootless docker) is installed: jobs run as this user without isolation", "no delegated cgroup: the helper's cgroup is not delegated to it"}}
	c := describe(ctx, probe.Options{WorkDir: t.TempDir()}, soft, "", localConfig{})
	if c.Screenshots != "off" || !strings.Contains(strings.Join(c.Notes, "\n"), "tunnels to this node's own localhost are refused") {
		t.Fatalf("the defaults must be reported: screenshots %q, notes %q", c.Screenshots, c.Notes)
	}
	if c.Isolation != "none" || c.HardLimits || c.ContainerRT != "" {
		t.Fatalf("%+v", c)
	}
	if len(c.Notes) < 3 || !strings.Contains(c.Notes[0], "best effort") || !strings.Contains(c.Notes[0], "duty-cycle") || !strings.Contains(c.Notes[2], "delegated") {
		t.Fatalf("notes: %q", c.Notes)
	}
	ends := soft
	ends.EndsAtLimit = true
	if c := describe(ctx, probe.Options{WorkDir: t.TempDir()}, ends, "", localConfig{}); !c.EndsAtMemoryLimit || c.HardLimits || !strings.Contains(c.Notes[0], "ends a job that holds more memory") {
		t.Fatalf("a helper that ends jobs at their memory limit: %+v", c)
	}
	hard := runner.Info{Isolation: "container", HardLimits: true, ContainerRT: "podman 5.4.0", Limiter: "rootless podman (cgroup v2)"}
	c = describe(ctx, probe.Options{WorkDir: t.TempDir()}, hard, "", localConfig{AllowScreenshots: true, AllowLocalTunnels: true, AllowDisplay: true, MaxCores: 4})
	if all := strings.Join(c.Notes, "\n"); c.Screenshots != "on" || !strings.Contains(all, "allows tunnels to its own localhost") || !strings.Contains(all, "real display session") || !strings.Contains(all, "cores 4.00") {
		t.Fatalf("what the owner allowed must be reported: screenshots %q, notes %q", c.Screenshots, c.Notes)
	}
	if c.ContainerRT != "podman 5.4.0" || !c.HardLimits {
		t.Fatalf("%+v", c)
	}
	for _, n := range c.Notes {
		if strings.Contains(n, "best effort") {
			t.Fatalf("hard limits reported as soft: %q", n)
		}
	}
	// Two reports of an unchanged machine are equal apart from free disk
	// space, or every poll would look like a change.
	a, b := describe(ctx, probe.Options{WorkDir: t.TempDir()}, hard, "", localConfig{}), describe(ctx, probe.Options{WorkDir: t.TempDir()}, hard, "", localConfig{})
	if strings.Join(a.Notes, "|") != strings.Join(b.Notes, "|") || len(a.GPUs) != len(b.GPUs) || len(a.Tools) != len(b.Tools) {
		t.Fatalf("reports differ:\n%+v\n%+v", a, b)
	}
}
