package e2e

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// rssKB reads VmRSS and VmHWM (the peak) of this process in KiB.
func rssKB() (rss, peak int) {
	b, _ := os.ReadFile("/proc/self/status")
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		switch f[0] {
		case "VmRSS:":
			rss, _ = strconv.Atoi(f[1])
		case "VmHWM:":
			peak, _ = strconv.Atoi(f[1])
		}
	}
	return
}

// Scenario 18: many sessions at once on one small node.
func TestManySessions(t *testing.T) {
	if testing.Short() {
		t.Skip("8 sessions with 24 jobs")
	}
	const (
		nSessions   = 8
		jobsEach    = 3
		jobSeconds  = 0.4
		nodeCores   = 2
		maxParallel = 2 // nodeCores / the 1 core each job reserves
	)
	s := newStack(t, Opts{Sandbox: haveBwrap})
	c := s.login()
	for i := 0; i < 3; i++ {
		c.addAccount(core.AgentClaude, fmt.Sprintf("acct-%d", i))
	}
	var projects []core.Project
	for i := 0; i < 3; i++ {
		projects = append(projects, c.createProject(core.CreateProject{Name: fmt.Sprintf("Load %d", i)}))
	}
	h := s.startHelper(c, "small")
	c.want(200, "PUT", "/nodes/"+h.NodeID+"/limits", proto.Limits{Cores: nodeCores, MemoryBytes: 2 << 30})

	rssBefore, _ := rssKB()
	stopSampling := make(chan struct{})
	var maxRSS int
	var sampler sync.WaitGroup
	sampler.Add(1)
	go func() {
		defer sampler.Done()
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			if r, _ := rssKB(); r > maxRSS {
				maxRSS = r
			}
			select {
			case <-stopSampling:
				return
			case <-tick.C:
			}
		}
	}()

	var sessions []core.Session
	for i := 0; i < nSessions; i++ {
		sessions = append(sessions, c.startSession(core.StartSession{ProjectID: projects[i%len(projects)].ID, Title: fmt.Sprintf("load-%d", i), Prompt: "say:ready"}))
	}
	for _, se := range sessions {
		c.waitSettled(se.ID, 0, turnTimeout)
	}

	script := fmt.Sprintf(`for i in 1 2 3; do
  galactus run --no-nix --cores 1 -- sh -c "sleep %.1f; echo job-$i-of-$GALACTUS_SESSION"
  echo rc_$i=$?
done`, jobSeconds)
	began := time.Now()
	after := map[string]int64{}
	for _, se := range sessions {
		after[se.ID] = lastSeq(c.events(se.ID, 0))
	}
	// All at once, as a user's evening batch of ideas would start.
	var wg sync.WaitGroup
	for _, se := range sessions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code, body := c.try("POST", "/sessions/"+se.ID+"/messages", map[string]any{"text": shPrompt(script)}, nil); code != 200 {
				t.Errorf("message to session %s: status %d: %s", se.ID, code, body)
			}
		}()
	}
	wg.Wait()
	for _, se := range sessions {
		evs := c.waitSettled(se.ID, after[se.ID], 3*time.Minute)
		out, _ := shOutput(evs)
		for i := 1; i <= jobsEach; i++ {
			if field(out, fmt.Sprintf("rc_%d", i)) != "0" || !strings.Contains(out, fmt.Sprintf("job-%d-of-%s", i, se.ID)) {
				t.Errorf("session %s (%s): job %d did not complete with its own output: %s", se.ID, se.Title, i, out)
			}
		}
		if st := c.session(se.ID).State; st != core.SessionIdle {
			t.Errorf("session %s is %s after the load", se.ID, st)
		}
	}
	total := time.Since(began)
	close(stopSampling)
	sampler.Wait()

	// What the scheduler did.
	type span struct {
		session    string
		start, end time.Time
	}
	var spans []span
	firstStart, lastStart := map[string]time.Time{}, map[string]time.Time{}
	for _, se := range sessions {
		jobs := c.jobs(se.ID)
		if len(jobs) != jobsEach {
			t.Errorf("session %s has %d jobs, want %d", se.ID, len(jobs), jobsEach)
		}
		for _, j := range jobs {
			if j.State != core.JobDone || j.Exit == nil || j.Exit.ExitCode != 0 {
				t.Errorf("job %s of session %s: state %s exit %s", j.ID, se.ID, j.State, mustJSON(j.Exit))
				continue
			}
			start := j.EndedAt.Add(-time.Duration(j.Exit.WallSeconds * float64(time.Second)))
			spans = append(spans, span{se.ID, start, j.EndedAt})
			if f, ok := firstStart[se.ID]; !ok || start.Before(f) {
				firstStart[se.ID] = start
			}
			if start.After(lastStart[se.ID]) {
				lastStart[se.ID] = start
			}
		}
	}
	// The limit holds: never more jobs at once than the node's cores allow.
	type edge struct {
		at    time.Time
		delta int
	}
	var edges []edge
	for _, sp := range spans {
		// Shrunk a little: start is derived from the node's wall time and
		// the control plane's clock for the end.
		edges = append(edges, edge{sp.start.Add(60 * time.Millisecond), 1}, edge{sp.end.Add(-60 * time.Millisecond), -1})
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].at.Equal(edges[j].at) {
			return edges[i].delta < edges[j].delta
		}
		return edges[i].at.Before(edges[j].at)
	})
	running, peak := 0, 0
	for _, e := range edges {
		running += e.delta
		if running > peak {
			peak = running
		}
	}
	if peak > maxParallel {
		t.Errorf("%d jobs ran at once on a node limited to %d cores with jobs reserving 1 core each", peak, nodeCores)
	}
	if peak < maxParallel {
		t.Errorf("at most %d job(s) ran at once although the limits allow %d: the node was not used", peak, maxParallel)
	}
	// Fairness: nobody starts their last job before everybody has started
	// their first.
	var latestFirst, earliestLast time.Time
	var starved string
	for id, f := range firstStart {
		if f.After(latestFirst) {
			latestFirst, starved = f, id
		}
	}
	for _, l := range lastStart {
		if earliestLast.IsZero() || l.Before(earliestLast) {
			earliestLast = l
		}
	}
	if latestFirst.After(earliestLast) {
		t.Errorf("the queue is not fair: session %s started its first job %v after another session had already started its last",
			starved, latestFirst.Sub(earliestLast).Round(time.Millisecond))
	}
	secs := float64(nSessions*jobsEach) * jobSeconds / maxParallel
	ideal := time.Duration(secs * float64(time.Second))
	if total > 4*ideal+20*time.Second {
		t.Errorf("%d jobs of %.1fs took %v on %d slots; the ideal is %v", nSessions*jobsEach, jobSeconds, total.Round(time.Millisecond), maxParallel, ideal)
	}

	rssAfter, hwm := rssKB()
	t.Logf("%d sessions x %d jobs on %d slots: %v (ideal %v); peak parallel jobs %d; first job of the last-served session started %v after the load began",
		nSessions, jobsEach, maxParallel, total.Round(time.Millisecond), ideal, peak, latestFirst.Sub(began).Round(time.Millisecond))
	t.Logf("control plane process (this test binary: control plane, fake GitHub and harness): RSS %d MiB before, max %d MiB during, %d MiB after; process peak (VmHWM) %d MiB",
		rssBefore>>10, maxRSS>>10, rssAfter>>10, hwm>>10)
	if grown := (maxRSS - rssBefore) >> 10; grown > 512 {
		t.Errorf("the control plane's memory grew by %d MiB under 8 sessions with 24 small jobs", grown)
	}
	if ps := h.jobProcesses(); len(ps) != 0 {
		t.Errorf("job processes left on the node after the load: %v", ps)
	}
}
