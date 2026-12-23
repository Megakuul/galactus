package main

import (
	"math"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// simulate starts everything that moves on its own: the running sessions,
// node load, job output, the deployment on its way, and the occasional
// question, idea, pull request and node outage.
func (s *server) simulate() {
	s.mu.Lock()
	s.startTurn("live", s.liveScript(0))
	s.startTurn("running-codex", s.codexLoopScript(0))
	s.startTurn("queued", &script{steps: s.resume["queued"]})
	s.mu.Unlock()
	go s.background()
}

// shutdown stops the background activity (tests).
func (s *server) shutdown() {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.done:
	default:
		close(s.done)
	}
	for id := range s.runners {
		s.stopRunner(id)
	}
}

func (s *server) background() {
	supervise := time.NewTicker(s.scaled(250 * time.Millisecond))
	load := time.NewTicker(s.scaled(2 * time.Second))
	usage := time.NewTicker(s.scaled(30 * time.Second))
	defer supervise.Stop()
	defer load.Stop()
	defer usage.Stop()
	// The first surprise comes soon, so a reviewer sees one without waiting.
	surprise := time.NewTimer(s.scaled(45 * time.Second))
	defer surprise.Stop()

	idleSince := map[string]time.Time{}
	turn := map[string]int{}
	var prodFree time.Time
	n := 0
	for {
		select {
		case <-s.done:
			return
		case now := <-supervise.C:
			s.mu.Lock()
			for sid, pause := range loopSessions {
				ss := s.sess[sid]
				if ss == nil || ss.State != core.SessionIdle || s.runners[sid] != nil {
					delete(idleSince, sid)
					continue
				}
				if idleSince[sid].IsZero() {
					idleSince[sid] = now
				}
				if now.Sub(idleSince[sid]) < s.scaled(pause) {
					continue
				}
				delete(idleSince, sid)
				turn[sid]++
				s.appendEvent(sid, core.EventUser, obj{"text": "Continue with the next item."})
				s.setState(sid, core.SessionRunning, "")
				if sid == "live" {
					s.startTurn(sid, s.liveScript(turn[sid]))
				} else {
					s.startTurn(sid, s.codexLoopScript(turn[sid]))
				}
			}
			// A new production deployment follows a while after the last.
			busy := false
			for _, d := range s.deployments {
				busy = busy || (d.ClusterID == hetzer && d.ProjectID == "orbit-notes" && !deployEnded(d.State))
			}
			switch {
			case busy:
				prodFree = time.Time{}
			case prodFree.IsZero():
				prodFree = now
			case now.Sub(prodFree) > s.scaled(100*time.Second) && s.clusters[hetzer] != nil && s.projects["orbit-notes"] != nil:
				prodFree = time.Time{}
				s.startDeployment(core.DeployRequest{ProjectID: "orbit-notes", Cluster: hetzer})
			}
			s.mu.Unlock()
		case <-load.C:
			s.mu.Lock()
			s.tickNodes()
			for id, line := range s.chatty {
				if j := s.jobs[id]; j != nil && j.State == core.JobRunning {
					s.chattyN[id]++
					s.logAppend(id, line(s.chattyN[id]))
				}
			}
			s.mu.Unlock()
		case <-usage.C:
			s.mu.Lock()
			for _, id := range []string{"acc-claude-max", "acc-codex"} {
				if a := s.accounts[id]; a != nil && !a.Disabled && a.Usage.WindowPercent >= 0 {
					a.Usage.WindowPercent = math.Round(clamp(a.Usage.WindowPercent+0.3+s.rng.Float64()*0.6, 0, 96)*10) / 10
					if !a.Usage.NoWeekly {
						a.Usage.WeeklyPercent = math.Round(clamp(a.Usage.WeeklyPercent+0.05+s.rng.Float64()*0.1, 0, 97)*10) / 10
					}
					a.Usage.UpdatedAt = time.Now().UTC()
					s.publish(core.TopicAccount, a)
				}
			}
			s.mu.Unlock()
		case <-surprise.C:
			s.mu.Lock()
			s.surprise(n)
			n++
			next := time.Duration(60+s.rng.IntN(120)) * time.Second
			s.mu.Unlock()
			surprise.Reset(s.scaled(next))
		}
	}
}

// tickNodes moves every online node's load a little towards where its jobs
// put it, so the graphs wander instead of jumping: locked.
func (s *server) tickNodes() {
	now := time.Now().UTC()
	running := map[string]int{}
	for _, j := range s.jobs {
		if j.State == core.JobRunning {
			running[j.NodeID]++
		}
	}
	for id, n := range s.nodes {
		if !n.Online {
			continue
		}
		n.LastSeen = now
		l := &n.Load
		l.Time = now
		jobs := running[id]
		limit := n.Limits.Cores
		if limit == 0 {
			limit = float64(n.Capabilities.CPU.Threads) / 2
		}
		memLimit := n.Limits.MemoryBytes
		if memLimit == 0 {
			memLimit = n.Capabilities.MemoryBytes / 2
		}
		if n.Limits.Paused {
			jobs = 0
		}
		wantCores := math.Min(limit, float64(jobs)*3.4)
		l.JobCores = math.Round(clamp(l.JobCores+(wantCores-l.JobCores)*0.3+s.rng.NormFloat64()*0.25, 0, limit)*10) / 10
		if jobs == 0 {
			l.JobCores = math.Round(l.JobCores*5) / 10 // decays to zero
		}
		l.RunningJobs = jobs
		wantMem := float64(jobs) * 4.2 * float64(gib)
		l.JobMemoryBytes = uint64(clamp(float64(l.JobMemoryBytes)+(wantMem-float64(l.JobMemoryBytes))*0.25+s.rng.NormFloat64()*float64(gib)/8, 0, float64(memLimit)))
		if jobs == 0 && l.JobMemoryBytes < gib/4 {
			l.JobMemoryBytes = 0
		}
		threads := math.Max(1, float64(n.Capabilities.CPU.Threads))
		wantCPU := s.nodeBase[id]*0.4 + l.JobCores/threads*100
		l.CPUPercent = math.Round(clamp(l.CPUPercent+(wantCPU-l.CPUPercent)*0.25+s.rng.NormFloat64()*2.2, 1, 99)*10) / 10
		total := float64(n.Capabilities.MemoryBytes)
		l.MemoryUsedBytes = uint64(clamp(float64(l.MemoryUsedBytes)+s.rng.NormFloat64()*total/400, total*0.08, total*0.93))
		for g := range l.GPUs {
			want := 4.0
			if jobs > 0 {
				want = 55 + 30*math.Sin(float64(now.Unix())/9)
			}
			l.GPUs[g].UtilPercent = math.Round(clamp(l.GPUs[g].UtilPercent+(want-l.GPUs[g].UtilPercent)*0.3+s.rng.NormFloat64()*3, 0, 100)*10) / 10
			vram := float64(n.Capabilities.GPUs[g].VRAMBytes)
			l.GPUs[g].VRAMUsedBytes = uint64(clamp(float64(l.GPUs[g].VRAMUsedBytes)+s.rng.NormFloat64()*vram/300, vram*0.03, vram*0.9))
		}
		s.publish(core.TopicNode, n)
	}
}

var surpriseQuestions = []core.Question{
	{Text: "The session cookie lasts 30 days. Should it be renewed on every request (sliding), or expire 30 days after the login no matter what?", Options: []string{"Sliding", "Fixed 30 days"}},
	{Text: "`callisto` has been offline for three days and two jobs are pinned to it. May I move them to `atlas`?", Options: []string{"Yes, move them", "No, keep waiting"}},
	{Text: "The dependency `golang.org/x/crypto` has a newer minor version with a fix for a certificate parsing bug. Update it in this branch or separately?"},
	{Text: "Two tests need a display server. Is it fine to run them on `atlas`' real screen, or should I set up a virtual one (`xvfb-run`)?", Options: []string{"Real screen is fine", "Use xvfb-run"}},
}

var surpriseIdeas = []string{
	"galactus: show a diff of the memory files after each session, so I see what the agent thinks changed",
	"notes: paste an image and have it uploaded + linked automatically",
	"what if a node could announce a maintenance window instead of just going offline",
	"pathtracer: a --compare flag that writes a heatmap of the difference to the reference",
}

// surprise does one unprompted thing: locked.
func (s *server) surprise(n int) {
	now := time.Now().UTC()
	switch n % 4 {
	case 0: // a question that does not block (galactus ask --no-wait)
		var running []*core.Session
		for _, ss := range sorted(s.sess, func(a, b *core.Session) bool { return a.ID < b.ID }) {
			if ss.State == core.SessionRunning {
				running = append(running, ss)
			}
		}
		if len(running) == 0 {
			return
		}
		ss := running[s.rng.IntN(len(running))]
		q := surpriseQuestions[(n/4)%len(surpriseQuestions)]
		q.ID, q.ProjectID, q.SessionID, q.AskedAt = core.NewID(), ss.ProjectID, ss.ID, now
		s.questions[q.ID] = &q
		s.publish(core.TopicQuestion, &q)
	case 1:
		i := &core.Idea{ID: core.NewID(), Text: surpriseIdeas[(n/4)%len(surpriseIdeas)], Source: "discord", CreatedAt: now}
		s.ideas[i.ID] = i
		s.publish(core.TopicIdea, i)
	case 2:
		// A session that has no pull request yet opens one.
		for _, id := range []string{"live", "queued", "running-codex", "waiting", "limited"} {
			ss := s.sess[id]
			if ss == nil {
				continue
			}
			open := false
			for _, p := range s.prs {
				open = open || p.SessionID == id
			}
			if !open {
				if _, err := s.openPR(ss, ss.Title, now); err == nil {
					return
				}
			}
		}
	case 3:
		// titan drops off the network for a moment.
		n := s.nodes["titan"]
		if n == nil || !n.Online {
			return
		}
		n.Online = false
		s.publish(core.TopicNode, n)
		s.after(25*time.Second, func() {
			if n := s.nodes["titan"]; n != nil {
				n.Online, n.LastSeen = true, time.Now().UTC()
				s.publish(core.TopicNode, n)
			}
		})
	}
}
