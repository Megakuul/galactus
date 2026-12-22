package session

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/sandbox"
)

// passthroughEnv are host variables that describe the host rather than
// galactusd and are needed for TLS and time to work the same inside.
var passthroughEnv = []string{"SSL_CERT_FILE", "SSL_CERT_DIR", "NIX_SSL_CERT_FILE", "TZ", "TZDIR", "LOCALE_ARCHIVE"}

// baseEnv is the environment of every process run for a session or a login.
// It is built from nothing: no API key, token or other variable of
// galactusd's own environment reaches an agent, which also keeps the CLIs on
// their subscription login (an API key in the environment would win).
func (m *Manager) baseEnv(tty bool) []string {
	name, email := m.cfg.GitName, m.cfg.GitEmail
	if m.deps.Identity != nil {
		n, e := m.deps.Identity()
		if n != "" {
			name = n
		}
		if e != "" {
			email = e
		}
	}
	env := []string{
		"PATH=" + m.sb.Path(),
		"LANG=C.UTF-8",
		"GIT_AUTHOR_NAME=" + name,
		"GIT_AUTHOR_EMAIL=" + email,
		"GIT_COMMITTER_NAME=" + name,
		"GIT_COMMITTER_EMAIL=" + email,
	}
	if tty {
		env = append(env, "TERM=xterm-256color", "COLORTERM=truecolor")
	} else {
		env = append(env, "TERM=dumb")
	}
	if m.sb.Enabled() {
		// Matches the passwd entry the sandbox generates, and tells Claude
		// Code that skipping its permission prompts happens in a sandbox
		// (it otherwise refuses that mode for root).
		env = append(env, "USER=agent", "LOGNAME=agent", "IS_SANDBOX=1")
	}
	for _, k := range passthroughEnv {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// testAgentEnv is added to the environment of session processes. Only the
// verification against the real CLIs sets it (realcli_test.go), to point a
// CLI at a stand-in for its model API.
var testAgentEnv []string

func withPath(env []string, dir string) []string {
	for i, kv := range env {
		if rest, ok := strings.CutPrefix(kv, "PATH="); ok {
			env[i] = "PATH=" + dir + string(filepath.ListSeparator) + rest
			return env
		}
	}
	return append(env, "PATH="+dir)
}

// spec describes a process of this session for the sandbox.
func (r *run) spec(argv, extraEnv []string, pty *sandbox.Winsize) sandbox.Spec {
	ro := filepath.Join(r.base, "ro")
	env := withPath(r.m.baseEnv(pty != nil), filepath.Join(ro, "bin"))
	env = append(env,
		"GALACTUS_SOCKET="+r.socket,
		"GALACTUS_SESSION="+r.id,
	)
	env = append(env, extraEnv...)
	env = append(env, testAgentEnv...)
	spec := sandbox.Spec{
		Name:       r.id,
		Argv:       argv,
		Env:        env,
		WorkDir:    r.dir,
		ConfigDir:  r.configDir,
		Home:       filepath.Join(r.base, "home"),
		SocketPath: r.socket,
		RW:         []string{filepath.Join(r.base, "state")},
		RO:         append([]string{ro, r.uploadsDir()}, r.extraRO...),
		PTY:        pty,
		Egress:     r.egress.spec(),
	}
	r.mu.Lock()
	gitDir := r.meta.GitDir
	r.mu.Unlock()
	if gitDir != "" {
		spec.RW = append(spec.RW, gitDir)
	}
	return spec
}

// hook runs the memory-check script in the session's sandbox and returns
// what it printed. It runs there and not in galactusd because it runs git on
// a repository the agent controls.
func (r *run) hook(mode string) (string, error) {
	p, err := r.m.sb.Start(r.spec(agent.HookArgv(r.agentSession(), mode), nil, nil))
	if err != nil {
		return "", err
	}
	p.Stdin().Close()
	go io.Copy(io.Discard, p.Stderr())
	out := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(io.LimitReader(p.Stdout(), 4<<10))
		io.Copy(io.Discard, p.Stdout())
		out <- strings.TrimSpace(string(b))
	}()
	select {
	case <-p.Done():
	case <-time.After(r.m.hookTimeout):
		p.Kill()
		<-p.Done()
		return "", errors.New("the memory check timed out")
	case <-r.stopped:
		p.Kill()
		<-p.Done()
		return "", errors.New("session stopped")
	}
	return <-out, nil
}

// usageByCommand asks a CLI that reports subscription usage through a
// command of its own. It runs in the session's sandbox like everything else
// of the CLI.
func (r *run) usageByCommand() (core.Usage, bool) {
	uc, ok := r.adapter.(agent.UsageCommand)
	if !ok {
		return core.Usage{}, false
	}
	cmd, ok := uc.UsageCommand(r.agentSession())
	if !ok {
		return core.Usage{}, false
	}
	p, err := r.m.sb.Start(r.spec(cmd.Argv, cmd.Env, nil))
	if err != nil {
		return core.Usage{}, false
	}
	p.Stdin().Close()
	go io.Copy(io.Discard, p.Stderr())
	out := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(io.LimitReader(p.Stdout(), 1<<20))
		io.Copy(io.Discard, p.Stdout())
		out <- b
	}()
	select {
	case <-p.Done():
	case <-time.After(30 * time.Second):
		p.Kill()
		<-p.Done()
		return core.Usage{}, false
	case <-r.stopped:
		p.Kill()
		<-p.Done()
		return core.Usage{}, false
	}
	return uc.ParseUsage(<-out)
}

// memoryFollowUp enforces requirement R3.3 at the end of a turn that went
// well: if the turn changed files without touching the project memory, it
// returns the reminder to send as one automatic turn. Where the CLI ran its
// own end-of-turn hook, that hook has already done exactly this inside the
// turn, and nothing is sent.
func (r *run) memoryFollowUp() *message {
	if agent.HookRan(r.agentSession()) {
		return nil
	}
	verdict, err := r.hook("check")
	if err != nil {
		r.m.log.Warn("session: memory check failed", "session", r.id, "err", err)
		return nil
	}
	if verdict != "nag" {
		return nil
	}
	// NoMemory: never more than one reminder per user turn. The script
	// keeps the same promise on its own, this is the second lock.
	return &message{Text: agent.MemoryReminder, Auto: true, NoMemory: true}
}
