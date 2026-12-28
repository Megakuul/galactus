package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// Commits are made as the user whose message the agent works on, who can
// change from one turn to the next while the CLI's process keeps running. So
// the identity is not in the process's environment: the environment names a
// file of the session's read-only directory, which every git reads anew and
// which is rewritten at the start of each turn.
const (
	gitConfigFile = "gitconfig"
	// The hook on commit messages and the configuration that names it.
	commitHookFile   = "commit-hook.sh"
	commitConfigFile = "gitconfig-commit"
	// GitSignProgram is the name under which git calls the galactus CLI for
	// a signature (cmd/galactus/sign.go).
	GitSignProgram = "galactus-git-sign"
)

// askedBy is the user a message under ctx comes from: whoever is logged in,
// otherwise (Discord) the user the session works for.
func (m *Manager) askedBy(ctx context.Context, sessionID string) string {
	if user := core.Actor(ctx); user != "" {
		return user
	}
	if m.deps.Access == nil {
		return ""
	}
	return m.deps.Access.SessionActor(ctx, sessionID)
}

// gitConfigEnv makes git read the session's gitconfig after, and so in
// preference to, that of the clone.
func gitConfigEnv(ro string) []string {
	return []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=include.path", "GIT_CONFIG_VALUE_0=" + filepath.Join(ro, gitConfigFile)}
}

func (m *Manager) identity(userID string) core.GitIdentity {
	var id core.GitIdentity
	if m.deps.Identity != nil {
		id = m.deps.Identity(userID)
	}
	if id.Name == "" {
		id.Name = m.cfg.GitName
	}
	if id.Email == "" {
		id.Email = m.cfg.GitEmail
	}
	return id
}

// gitConfigText is the session's gitconfig.
func gitConfigText(id core.GitIdentity, signProgram string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Written by Galactus: who asked for the current turn.\n[user]\n\tname = %s\n\temail = %s\n", gitQuote(id.Name), gitQuote(id.Email))
	if id.SigningKey != "" {
		fmt.Fprintf(&b, "\tsigningkey = %s\n[gpg]\n\tformat = ssh\n[gpg \"ssh\"]\n\tprogram = %s\n[commit]\n\tgpgsign = true\n",
			gitQuote("key::"+id.SigningKey), gitQuote(signProgram))
	}
	return b.String()
}

// commitHookConfig is the end of the session's gitconfig when commits get a
// hook. Hooks in the configuration run besides those of the project, wherever
// core.hooksPath points (git 2.54 and later). They are for the session's
// checkout alone, not for repositories its tests make.
func commitHookConfig(ro, dir string) (include, hooks string) {
	for _, gitdir := range []string{dir + "/.git", dir + "/.git/worktrees/"} {
		include += fmt.Sprintf("[includeIf %s]\n\tpath = %s\n", gitQuote("gitdir:"+gitdir), gitQuote(filepath.Join(ro, commitConfigFile)))
	}
	hooks = "# Written by Galactus: this project's commits name it.\n"
	script := "'" + strings.ReplaceAll(filepath.Join(ro, commitHookFile), "'", `'\''`) + "'"
	for _, event := range []string{"prepare-commit-msg", "commit-msg"} {
		hooks += fmt.Sprintf("[hook \"galactus-%s\"]\n\tevent = %s\n\tcommand = %s\n", event, event, gitQuote(script+" "+event))
	}
	return include, hooks
}

// gitQuote is a value or subsection of a git configuration file.
func gitQuote(v string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", " ", "\r", " ").Replace(v) + `"`
}

// placeGitConfig writes the identity of the user the session works for now,
// and records them as the one whose rights bound it (core.SessionMayUse).
func (r *run) placeGitConfig() error {
	r.gitMu.Lock()
	defer r.gitMu.Unlock()
	acc := r.m.deps.Access
	owner := ""
	if acc != nil {
		owner = acc.SessionActor(context.Background(), r.id)
	}
	r.mu.Lock()
	if old := r.meta.Owner; old != owner {
		// Somebody goes on in the session of a user who was removed, and
		// answers for what that user had asked.
		if old != "" && r.meta.Prompter == old {
			r.meta.Prompter = owner
		}
		r.meta.Owner = owner
		r.saveMetaLocked()
	}
	user, writers := r.prompterLocked(), r.writersLocked()
	r.mu.Unlock()
	if acc != nil {
		// Before the agent reads what they wrote.
		if err := acc.WroteTo(context.Background(), r.id, writers); err != nil {
			r.m.log.Error("session: who wrote to it could not be stored", "session", r.id, "err", err)
		}
	}
	ro := filepath.Join(r.base, "ro")
	program := filepath.Join(ro, "bin", GitSignProgram)
	if _, err := os.Lstat(program); errors.Is(err, os.ErrNotExist) {
		if err := os.Symlink("galactus", program); err != nil {
			return err
		}
	}
	text := gitConfigText(r.m.identity(user), program)
	if r.m.deps.CommitHook != nil {
		script, err := r.m.deps.CommitHook(context.Background(), r.s.ProjectID)
		if err != nil {
			return fmt.Errorf("the line that names Galactus: %w", err)
		}
		if script != "" {
			include, hooks := commitHookConfig(ro, r.dir)
			text += include
			if err := replaceFile(filepath.Join(ro, commitHookFile), script, 0o755); err != nil {
				return err
			}
			if err := replaceFile(filepath.Join(ro, commitConfigFile), hooks, 0o644); err != nil {
				return err
			}
		}
	}
	return replaceFile(filepath.Join(ro, gitConfigFile), text, 0o644)
}

// replaceFile renames the new file into place: a git that runs right now
// reads one or the other.
func replaceFile(path, text string, mode os.FileMode) error {
	if err := os.WriteFile(path+".new", []byte(text), mode); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// RefreshIdentity gives running sessions the commit identity that was just
// changed, or the line their project's commits end with, instead of at their
// next turn: a signature asked for with a
// setting that is gone would be refused, and so would a commit that names Galactus in
// a project that hides AI traces.
func (m *Manager) RefreshIdentity() {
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
			continue // it reads the new one at its first turn
		}
		if r.err != nil {
			continue
		}
		if err := r.placeGitConfig(); err != nil {
			m.log.Warn("session: the changed git identity could not be placed", "session", r.id, "err", err)
		}
	}
}

// Prompter returns the user whose request an active session works on, "" for
// nobody in particular.
func (m *Manager) Prompter(sessionID string) string {
	r := m.lookup(sessionID)
	if r == nil {
		return ""
	}
	<-r.ready
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.prompterLocked()
}

// prompterLocked is who answers for what is being done: the user at the
// terminal while one is attached, otherwise who asked for the turn.
func (r *run) prompterLocked() string { return firstNonEmpty(r.typing, r.meta.Prompter) }

// alsoLocked records further users whose words the session works on, until the
// next message. It never takes one away: an answer adds what somebody says, and
// not their rights. It reports whether that changed anything.
func (r *run) alsoLocked(users ...string) (changed bool) {
	for _, u := range users {
		if u != "" && u != r.meta.Prompter && !slices.Contains(r.meta.Others, u) {
			r.meta.Others, changed = append(r.meta.Others, u), true
		}
	}
	return changed
}

// writersLocked are all whose words it works on.
func (r *run) writersLocked() []string {
	if user := r.prompterLocked(); user != "" {
		return append([]string{user}, r.meta.Others...)
	}
	return slices.Clone(r.meta.Others)
}
