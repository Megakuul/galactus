package session

import (
	"fmt"

	"github.com/megakuul/galactus/internal/core"
)

const diskFullPrompt = "Note from Galactus: the disk of the server you run on is filling up (%.1f GB free). If it goes on, Galactus stops you and the others until there is room, and nothing new starts. " +
	"Do not download or build anything in this sandbox; use `galactus run` for that. " +
	"Delete what you do not need any more: caches and downloads in your home directory and build outputs in the working tree that git ignores. " +
	diskFullRest

// furtherFullPrompt is for the sessions with files on a further disk.
const furtherFullPrompt = "Note from Galactus: the disk with your files on the server (%s) is filling up (%.1f GB free). If it goes on, Galactus stops you and the others on it until there is room. " +
	"Do not download or build anything in this sandbox; use `galactus run` for that. " +
	"Delete what you do not need any more: caches and downloads in your home directory and build outputs in the working tree that git ignores. " +
	diskFullRest

const diskFullRest = "Leave alone what you did not make. Then go on with your work; if it was finished, there is nothing else to do."

// usesDisk reports whether the session has files on a disk
// (core.DiskSpace.Dir). The database is on the main one, so all do there.
func (r *run) usesDisk(disk string) bool {
	return disk == "" || r.filesOn(disk)
}

// TellDiskFull tells every session at work that a disk it uses is nearly
// full and what that means for it: the user in its timeline at once, the
// agent as soon as its turn ends.
func (m *Manager) TellDiskFull(st core.DiskSpace) {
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
		if !works || !r.usesDisk(st.Dir) {
			continue
		}
		note := fmt.Sprintf("the server's disk is filling up (%.1f GB free), and the agent is asked to clean up after itself", free)
		prompt := fmt.Sprintf(diskFullPrompt, free)
		if st.Dir != "" {
			note = fmt.Sprintf("the disk with this session's files (%s) is filling up (%.1f GB free), and the agent is asked to clean up after itself", st.Name, free)
			prompt = fmt.Sprintf(furtherFullPrompt, st.Name, free)
		}
		r.note(note, nil)
		if _, err := r.enqueue(message{Text: prompt, Auto: true, NoMemory: true}, false); err != nil {
			m.log.Warn("session: telling a session about the full disk", "session", r.id, "err", err)
		}
	}
}
