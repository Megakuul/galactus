package main

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/node/probe"
	"github.com/megakuul/galactus/internal/node/runner"
	"github.com/megakuul/galactus/internal/proto"
)

// describe is the capability report of this node: what the probe finds,
// corrected and annotated by what the runner knows. The probe only sees
// what is installed; the runner knows whether it works.
func describe(ctx context.Context, o probe.Options, info runner.Info, mode string, local localConfig) proto.Capabilities {
	o.Isolation, o.HardLimits = info.Isolation, info.HardLimits
	c := probe.Collect(ctx, o)
	c.EndsAtMemoryLimit = info.EndsAtLimit && !info.HardLimits
	c.IsolationLevel, c.IsolationUnavailable, c.JobsRefused = info.Level, info.Unavailable, info.Refused
	installed := c.ContainerRT
	switch {
	case info.Isolation == runner.IsolatedContainer:
		c.ContainerRT = info.ContainerRT
	case mode == "" && info.Level != proto.IsolationNone:
		// Containers were tried and did not work: a runtime that is
		// installed but unusable would mislead the scheduler.
		c.ContainerRT = ""
	}
	var notes []string
	switch {
	case info.HardLimits:
	case info.EndsAtLimit:
		notes = append(notes, "this system enforces no limits itself: the helper ends a job that holds more memory than it may, and cores are best effort: jobs are limited by "+info.Limiter)
	default:
		notes = append(notes, "core and memory limits are best effort on this node, not enforced by the kernel: jobs are limited by "+info.Limiter)
	}
	notes = append(notes, info.Notes...)
	if !info.Isolated() && installed != "" && mode == "native" {
		notes = append(notes, installed+" is installed but the helper was started with --mode native: jobs run without isolation")
	}
	if !info.Isolated() && installed != "" && c.OS == "linux" && runnerStartedWithout(info, installed) {
		notes = append(notes, installed+" was found after the helper had started without a usable container runtime: restart the helper to run jobs in containers")
	}
	notes = append(notes, local.notes()...)
	if info.Refused != "" {
		// First: it is the one note that explains every failed job.
		notes = append([]string{"NO JOBS RUN ON THIS NODE: " + info.Refused}, notes...)
	}
	c.Notes = append(notes, c.Notes...)
	c.Screenshots = onOff(local.AllowScreenshots && info.Level != proto.IsolationStrong)
	c.LiveScreen = local.report().LiveScreen
	if info.Level == proto.IsolationStrong {
		c.LiveScreen = proto.LiveScreenOff
	}
	c.VirtualDisplay = makesDisplays(c.Nix != "") && info.Level != proto.IsolationStrong
	c.KVM = c.KVM && info.Level != proto.IsolationStrong // jobs do not get it there
	c.KVMJobs = c.KVM
	c.Owner = local.report()
	return c
}

// runnerStartedWithout reports whether the runner decided against
// containers because no runtime was installed at the time, although one is
// now. The runner picks how jobs run once, when the helper starts.
func runnerStartedWithout(info runner.Info, installed string) bool {
	for _, n := range info.Notes {
		if strings.HasPrefix(n, "no container runtime") {
			return true
		}
	}
	return false
}

// capsWatcher keeps the capability report current. A full probe starts a
// dozen helper programs, so it runs only when a cheap signature of the
// machine changes, when asked by signal, and at a long interval for what
// the signature does not cover (tool versions).
type capsWatcher struct {
	signature func() string
	collect   func(ctx context.Context) proto.Capabilities

	// The intervals are fields so that tests need not wait for them.
	poll, full, reuse time.Duration

	mu      sync.Mutex
	last    proto.Capabilities
	lastSig string
	at      time.Time
}

func newCapsWatcher(signature func() string, collect func(ctx context.Context) proto.Capabilities) *capsWatcher {
	return &capsWatcher{signature: signature, collect: collect, poll: 15 * time.Second, full: 10 * time.Minute, reuse: 2 * time.Minute}
}

func (w *capsWatcher) probe(ctx context.Context) proto.Capabilities {
	// The signature first: a change during the probe is then seen as a
	// change by the next poll.
	sig := w.signature()
	c := w.collect(ctx)
	w.last, w.lastSig, w.at = c, sig, time.Now()
	return c
}

// current returns the report for a hello. During an outage the agent asks
// before every reconnect attempt, so a recent answer is reused.
func (w *capsWatcher) current(ctx context.Context) proto.Capabilities {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.at.IsZero() || time.Since(w.at) > w.reuse || w.signature() != w.lastSig {
		return w.probe(ctx)
	}
	return w.last
}

// watch probes again whenever the machine's signature changes, kick fires
// or the full interval has passed, and hands every report to publish, which
// decides whether it is news.
func (w *capsWatcher) watch(ctx context.Context, kick <-chan struct{}, publish func(proto.Capabilities)) {
	t := time.NewTicker(w.poll)
	defer t.Stop()
	for {
		forced := false
		select {
		case <-ctx.Done():
			return
		case <-kick:
			forced = true
		case <-t.C:
		}
		w.mu.Lock()
		if !forced && !w.at.IsZero() && time.Since(w.at) < w.full && w.signature() == w.lastSig {
			w.mu.Unlock()
			continue
		}
		c := w.probe(ctx)
		w.mu.Unlock()
		publish(c)
	}
}
