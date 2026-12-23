package e2e

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// sessionConfigDir is the CLI configuration home of a session: a private
// copy of its account's, which is where the fake CLI keeps its records.
func (s *Stack) sessionConfigDir(sessionID string) string {
	return filepath.Join(s.cfg.SessionsDir(), sessionID, "config")
}

// invocations returns how the fake CLI of a session was started, oldest
// first.
func invocations(t *testing.T, s *Stack, sessionID string) [][]string {
	t.Helper()
	f, err := os.Open(filepath.Join(s.sessionConfigDir(sessionID), "fake-invocations.log"))
	if err != nil {
		t.Fatalf("the fake CLI's invocation log: %v", err)
	}
	defer f.Close()
	var out [][]string
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var l struct {
			Args []string `json:"args"`
		}
		if json.Unmarshal(sc.Bytes(), &l) == nil {
			out = append(out, l.Args)
		}
	}
	return out
}

// agentProcesses lists the stack's agent CLI processes (the fake and what it
// started).
func (s *Stack) agentProcesses() []procInfo {
	var out []procInfo
	hp := map[int]bool{}
	s.mu.Lock()
	for _, h := range s.helpers {
		hp[h.pid()] = true
	}
	helpers := append([]*Helper(nil), s.helpers...)
	s.mu.Unlock()
next:
	for _, p := range s.processes(0) {
		if hp[p.pid] || (s.proc != nil && p.pid == s.proc.Process.Pid) {
			continue
		}
		for _, h := range helpers {
			if strings.HasPrefix(p.cwd, h.StateDir) || strings.Contains(p.cmdline, h.StateDir) {
				continue next // a job on the node
			}
		}
		out = append(out, p)
	}
	return out
}

func (s *Stack) waitNoAgentProcesses(what string, within time.Duration) {
	s.t.Helper()
	deadline := time.Now().Add(within)
	for {
		ps := s.agentProcesses()
		if len(ps) == 0 {
			return
		}
		if time.Now().After(deadline) {
			var b strings.Builder
			for _, p := range ps {
				b.WriteString("\n  " + p.String())
				killProcess(p.pid)
			}
			s.t.Errorf("%s: agent processes are still alive %v later:%s", what, within, b.String())
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// restartScenario is scenario 12. With hard=false the control plane is shut
// down in an orderly way in the middle of a turn (in process, App.Close);
// with hard=true the real galactusd binary is killed with SIGKILL.
func restartScenario(t *testing.T, hard, sandbox bool) {
	s := newStack(t, Opts{Sandbox: sandbox, Process: hard})
	c := s.login()
	c.addAccount(core.AgentClaude, "one")
	p := c.createProject(core.CreateProject{Name: "Restart"})
	h := s.startHelper(c, "bench")
	se := c.startSession(core.StartSession{ProjectID: p.ID, Prompt: "say:ready"})
	c.waitSettled(se.ID, 0, turnTimeout)

	// A detached job: a dev server the user is looking at.
	out := c.agentSh(se.ID, `JOB=$(galactus run --detach --no-nix -- sh -c 'i=0; while :; do echo beat-$i; i=$((i+1)); sleep 0.1; done'); echo rc=$?; echo job=$JOB`)
	jobID := field(out, "job")
	if field(out, "rc") != "0" || jobID == "" {
		t.Fatalf("`galactus run --detach`: %s", out)
	}
	c.await("output of the detached job", jobTimeout, func() (bool, string) {
		log := c.jobLog(jobID)
		return strings.Contains(log, "beat-3\n"), clip(log, 100)
	})
	refBefore := c.session(se.ID).AgentRef

	// The agent is in the middle of a turn, inside a shell command.
	after := lastSeq(c.events(se.ID, 0))
	c.call("POST", "/sessions/"+se.ID+"/messages", map[string]any{"text": "say:working " + shPrompt("echo started > marker.txt; sleep 120")}, nil)
	c.await("the turn to be under way", turnTimeout, func() (bool, string) {
		evs := c.events(se.ID, after)
		for _, e := range evs {
			if e.Kind == core.EventAssistant && eventText(e) == "working" {
				return true, ""
			}
		}
		return false, describeEvents(evs)
	})
	// The shell command is running when its sleep shows in the process
	// table; that also proves the leak checks below can see such processes.
	c.await("the agent's shell command to be running", turnTimeout, func() (bool, string) {
		ps := s.agentProcesses()
		for _, p := range ps {
			if p.cmdline == "sleep 120" {
				return true, ""
			}
		}
		return false, fmt.Sprint(ps)
	})

	if hard {
		s.kill()
		// Nobody is left to stop the agent: it must not outlive galactusd.
		t.Run("no-orphans-after-sigkill", func(t *testing.T) {
			left := s.agentProcesses()
			for deadline := time.Now().Add(5 * time.Second); len(left) > 0 && time.Now().Before(deadline); left = s.agentProcesses() {
				time.Sleep(50 * time.Millisecond)
			}
			var b strings.Builder
			for _, p := range left {
				b.WriteString("\n  " + p.String())
				killProcess(p.pid)
			}
			if len(left) > 0 {
				t.Errorf("agent processes are still alive 5s after galactusd was killed with SIGKILL in the middle of a turn:%s", b.String())
			}
		})
	} else {
		took := s.stop()
		t.Logf("orderly shutdown in the middle of a turn took %v", took.Round(time.Millisecond))
		if took > 20*time.Second {
			t.Errorf("shutdown took %v", took)
		}
		s.waitNoAgentProcesses("after an orderly shutdown", 2*time.Second)
	}
	// The helper and the detached job live on.
	if !processAlive(h.pid()) {
		t.Fatalf("the helper died with the control plane:\n%s", tail(h.Log(), 2000))
	}
	if len(h.jobProcesses()) == 0 {
		t.Errorf("the detached job's process ended on the node when the control plane went away:\n%s", tail(h.Log(), 2000))
	}

	s.start()

	// The login survives, the session is there, and says what happened.
	if code, body := c.try("GET", "/sessions/"+se.ID, nil, nil); code != 200 {
		t.Fatalf("the login cookie from before the restart: status %d: %s", code, body)
	}
	got := c.session(se.ID)
	if got.AgentRef != refBefore || refBefore == "" {
		t.Errorf("the conversation reference changed over the restart: %q -> %q", refBefore, got.AgentRef)
	}
	evs := c.events(se.ID, after)
	explained := false
	for _, e := range evs {
		if d, ok := eventState(e); ok && d.State == core.SessionIdle && d.Detail != "" {
			explained = true
		}
	}
	if !explained {
		t.Errorf("no state event tells the user that the turn was cut off by the restart:%s", describeEvents(evs))
	}

	// The turn that was cut off continues by itself. Its command sleeps
	// again, so the user stops it.
	c.await("the cut off turn to continue", turnTimeout, func() (bool, string) {
		evs := c.events(se.ID, after)
		resumed := false
		for _, e := range evs {
			resumed = resumed || e.Kind == core.EventUser && strings.Contains(string(e.Data), "Galactus was restarted while you were working")
			if resumed && e.Kind == core.EventAssistant && eventText(e) == "working" {
				return true, ""
			}
		}
		return false, describeEvents(evs)
	})
	c.want(200, "POST", "/sessions/"+se.ID+"/interrupt", nil)
	c.await("the continued turn to stop", turnTimeout, func() (bool, string) {
		st := c.session(se.ID).State
		return st == core.SessionIdle, string(st)
	})

	// The helper reconnects by itself and the detached job is still the
	// same job, with its output continuing.
	h.waitOnline(c)
	var job core.Job
	c.call("GET", "/jobs/"+jobID, nil, &job)
	survived := t.Run("detached-job-survives", func(t *testing.T) {
		if job.State != core.JobRunning {
			t.Fatalf("the detached job after the restart: state %s (%s), exit %s", job.State, job.Detail, mustJSON(job.Exit))
		}
		before := strings.Count(c.jobLog(jobID), "\n")
		c.await("the detached job's output to continue after the restart", jobTimeout, func() (bool, string) {
			n := strings.Count(c.jobLog(jobID), "\n")
			return n >= before+5, fmt.Sprintf("%d lines, were %d", n, before)
		})
		// Nothing lost or doubled across the restart.
		lines := strings.Split(strings.TrimSpace(c.jobLog(jobID)), "\n")
		for i, l := range lines {
			if l != fmt.Sprintf("beat-%d", i) {
				t.Errorf("the detached job's log across the restart: line %d is %q, want beat-%d (lost or doubled output)", i, l, i)
				break
			}
		}
	})

	// The conversation continues by resume.
	nInv := len(invocations(t, s, se.ID))
	evs = c.send(se.ID, "say:after_the_restart")
	said := false
	for _, e := range evs {
		if e.Kind == core.EventAssistant && eventText(e) == "after the restart" {
			said = true
		}
	}
	if !said || c.session(se.ID).State != core.SessionIdle {
		t.Errorf("the session does not continue after the restart:%s", describeEvents(evs))
	}
	inv := invocations(t, s, se.ID)
	if len(inv) <= nInv {
		t.Fatalf("no new CLI process was started for the message after the restart")
	}
	last := strings.Join(inv[len(inv)-1], " ")
	if !strings.Contains(last, "--resume "+refBefore) {
		t.Errorf("the CLI was not resumed on its conversation %s after the restart: %s", refBefore, last)
	}
	// The working tree is the one from before.
	if out := c.agentSh(se.ID, "cat marker.txt"); !strings.Contains(out, "started") {
		t.Errorf("the working tree after the restart lacks what the cut-off turn wrote: %s", out)
	}
	// New jobs run.
	if out := c.agentSh(se.ID, "galactus run --no-nix -- echo node-works; echo rc=$?"); !strings.Contains(out, "node-works") || field(out, "rc") != "0" {
		t.Errorf("`galactus run` after the restart: %s", out)
	}

	// The user stops the detached job; nothing is left behind.
	c.call("GET", "/jobs/"+jobID, nil, &job)
	if survived && job.State == core.JobRunning {
		c.want(200, "POST", "/jobs/"+jobID+"/cancel", nil)
		c.await("the detached job to be canceled", jobTimeout, func() (bool, string) {
			c.call("GET", "/jobs/"+jobID, nil, &job)
			return job.State == core.JobCanceled, string(job.State)
		})
	}
	c.await("the job's processes on the node to be gone", jobTimeout, func() (bool, string) {
		ps := h.jobProcesses()
		return len(ps) == 0, fmt.Sprint(ps)
	})
}

func TestRestart(t *testing.T) {
	t.Run("orderly", func(t *testing.T) { restartScenario(t, false, haveBwrap) })
	t.Run("orderly-nosandbox", func(t *testing.T) {
		if testing.Short() {
			t.Skip("variant of the orderly restart")
		}
		restartScenario(t, false, false)
	})
	t.Run("sigkill", func(t *testing.T) {
		if testing.Short() {
			t.Skip("builds and kills the galactusd binary")
		}
		restartScenario(t, true, haveBwrap)
	})
	t.Run("sigkill-nosandbox", func(t *testing.T) {
		if testing.Short() {
			t.Skip("builds and kills the galactusd binary")
		}
		restartScenario(t, true, false)
	})
}
