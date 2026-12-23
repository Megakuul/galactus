package main

import (
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// demoInstalls is how many simulated installations run side by side; the
// next ones wait, as on a server that is short of memory.
const demoInstalls = 2

// installList: locked.
func (s *server) installList() []*core.MachineInstall {
	return sorted(s.machines, func(a, b *core.MachineInstall) bool { return a.StartedAt.After(b.StartedAt) })
}

// publishInstalls: locked.
func (s *server) publishInstalls() { s.publish(core.TopicMachines, s.installList()) }

// startInstalls starts what waits while there is room: locked.
func (s *server) startInstalls(owner string) {
	all, running := s.installList(), 0
	for _, m := range all {
		if m.State == core.MachineInstalling {
			running++
		}
	}
	for i := len(all) - 1; i >= 0 && running < demoInstalls; i-- {
		if all[i].State == core.MachineQueued {
			running++
			s.runInstall(all[i], owner)
		}
	}
}

// runInstall plays one installation; a host called bad-... fails: locked.
func (s *server) runInstall(m *core.MachineInstall, owner string) {
	m.State, m.StartedAt = core.MachineInstalling, time.Now().UTC()
	key := "machine:" + m.ID
	last, fails := m.Name+" is connected to the control plane.", strings.HasPrefix(m.Host, "bad-")
	if m.Role == core.MachineCluster {
		last = m.Name + " is in the cluster " + s.clusters[m.ClusterID].Name + "."
	}
	if fails {
		last = "FAILED: the machine has not come back within 5 minutes"
	}
	for i, line := range []string{"looking at root@" + m.Host, "### Gathering machine facts ###", "### Formatting hard drive with disko ###", "### Building the system closure ###", "### Installing NixOS ###", "### Rebooting ###", "waiting for " + m.Name + " to start", last} {
		s.after(time.Duration(i)*1500*time.Millisecond, func() { s.logAppend(key, line+"\n") })
	}
	s.after(12*time.Second, func() {
		m.State, m.EndedAt = core.MachineInstalled, time.Now().UTC()
		s.logs[key].done = true
		switch {
		case fails:
			m.State, m.Error = core.MachineFailed, "the machine has not come back within 5 minutes"
		case m.Role == core.MachineCluster:
			if c := s.clusters[m.ClusterID]; c != nil {
				s.joinCluster(c, m.Name, m.Host, m.KeyID)
			}
		default:
			s.enrolGanymede(owner)
		}
		s.startInstalls(owner)
		s.publishInstalls()
	})
}
