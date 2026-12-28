package session

import (
	"context"
	"fmt"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// The project memory (R3.1) of a repository that came from GitHub, or of a
// project older than the memory files: one session writes those that are
// missing. That it overwrites nothing is not left to the agent: while the
// session has only this task, Projects.Deliver takes nothing else from it
// (core.WithMemoryOnly).

const (
	memoryTitle = "Write the project memory"
	// memoryOpening begins the message of such a session; see notAsked.
	memoryOpening = "Write the project memory files this repository lacks, from its code and the documents it has."
)

// WriteMemory starts the session. While an earlier one has not come to its
// end, it returns that instead, with started false. A project that has all
// files is refused with core.ErrConflict.
func (m *Manager) WriteMemory(ctx context.Context, projectID string) (s core.Session, started bool, err error) {
	project, err := m.deps.Projects.Get(ctx, projectID)
	if err != nil {
		return s, false, err
	}
	if project.Archived {
		return s, false, fmt.Errorf("%w: project %s is archived", core.ErrConflict, project.Slug)
	}
	m.resyncMu.Lock() // one session, not one per click
	defer m.resyncMu.Unlock()
	sessions, err := m.deps.Store.ListSessions(ctx, projectID)
	if err != nil {
		return s, false, err
	}
	if x, err := m.stillAt(ctx, sessions, func(meta sessionMeta) bool { return meta.Memory }); err != nil || x != nil {
		if x != nil {
			s = *x
		}
		return s, false, err
	}
	mem, err := m.deps.Projects.Memory(ctx, projectID)
	if err != nil {
		return s, false, err
	}
	missing := mem.Missing()
	if len(missing) == 0 {
		return s, false, fmt.Errorf("%w: %s has all its project memory files", core.ErrConflict, project.Name)
	}
	s, err = m.start(ctx, core.StartSession{ProjectID: projectID, Title: memoryTitle, Prompt: memoryPrompt(missing)}, startAs{memory: true})
	return s, err == nil, err
}

// MemoryOnly reports whether the session may deliver nothing but missing
// memory files.
func (m *Manager) MemoryOnly(ctx context.Context, sessionID string) bool {
	meta, err := m.loadMeta(ctx, sessionID)
	if err != nil {
		// Its delivery reads the same record and fails too.
		m.log.Error("session: what a session may deliver cannot be told", "session", sessionID, "err", err)
		return false
	}
	return meta.Memory
}

func memoryPrompt(missing []string) string {
	about := map[string]string{
		"docs/IDEA.md":         "what the project is, for whom and why it exists; a few paragraphs",
		"docs/REQUIREMENTS.md": "what it must do, as numbered requirements (R1, R1.1, ...) that the code and the documents show; for each whether it is there",
		"docs/STATUS.md":       "what works, what is in progress, what is broken or missing, how to build, run and test it, and what of that you ran",
		"docs/DECISIONS.md":    "the choices that shape it (language, frameworks, storage, structure, formats), as a table: number, decision, reason, what was rejected",
	}
	var b strings.Builder
	b.WriteString(memoryOpening + "\n\nMissing:\n")
	for _, f := range missing {
		fmt.Fprintf(&b, "- %s: %s\n", f, about[f])
	}
	b.WriteString(`
They let anybody, person or model, take the project over without a conversation to look back on.

1. Read what there is: README, everything under docs, comments that explain why, configuration, build files, tests, issues lists and the git history. Then the code itself, at least every part's entry point. For a large repository give parts to sub-agents that only read.
2. Write only what you found. Where the code and a document disagree, the code counts: say so in the status. A reason nobody wrote down is "not recorded", not one you made up; mark what you conclude yourself as such. Never copy a secret you come across.
3. Do not repeat a document that says it already, wherever it is and whatever it is called: write one or two sentences and link to it.
4. Try to build it and run its short check, or its tests if they take no more than some minutes, and write into the status what happened. Do not repair anything.
5. Create these files and nothing else. Every other file stays as it is, also the memory files that exist; a delivery that changes anything else is refused. What you would change goes into the status or your answer.
6. Write in the language of the existing documents, short and as the state of today, no diary.
7. Commit, have it checked and deliver it with ` + "`galactus ship`" + `.

Answer with what the project is in two sentences, what you could not find out, and the questions only the user can answer (as a list, do not wait for them).`)
	return b.String()
}
