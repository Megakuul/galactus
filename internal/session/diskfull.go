package session

import (
	"fmt"

	"github.com/megakuul/galactus/internal/core"
)

const diskFullPrompt = "Note from Galactus: the disk of the server you run on is nearly full (%.1f GB free). If it fills up, every session stops. " +
	"Until there is room again no new session, idea, delegate or handoff starts. Do not download or build anything in this sandbox; use `galactus run` for that. " +
	"Delete what you do not need any more: caches and downloads in your home directory and build outputs in the working tree that git ignores. " +
	"Leave alone what you did not make. Then go on with your work; if it was finished, there is nothing else to do."

// TellDiskFull tells every session at work that the disk is nearly full and
// what that means for it: the user in its timeline at once, the agent as
// soon as its turn ends.
func (m *Manager) TellDiskFull(st core.DiskStatus) {
	free := float64(st.FreeBytes) / (1 << 30)
	m.mu.Lock()
	runs := make([]*run, 0, len(m.runs))
	for _, r := range m.runs {
		runs = append(runs, r)
	}
	m.mu.Unlock()
	for _, r := range runs {
		select {
		case <-r.ready:
		default:
			continue
		}
		if r.err != nil {
			continue
		}
		r.mu.Lock()
		works := !r.closed && !r.moving && r.meta.Pause == nil && (r.turn != nil || r.selfTurn || len(r.tasks) > 0)
		r.mu.Unlock()
		if !works {
			continue
		}
		r.note(fmt.Sprintf("the server's disk is nearly full (%.1f GB free): nothing new starts until there is room, and the agent is asked to clean up after itself", free), nil)
		if _, err := r.enqueue(message{Text: fmt.Sprintf(diskFullPrompt, free), Auto: true, NoMemory: true}, false); err != nil {
			m.log.Warn("session: telling a session about the full disk", "session", r.id, "err", err)
		}
	}
}
