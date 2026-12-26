// Package sandbox runs an agent CLI for one session inside bubblewrap.
//
// The sandbox guards against a confused or prompt-injected agent (decision
// D3), not a hostile one: it hides other projects, other accounts, the data
// directory and the host home, and caps CPU and memory. It deliberately does
// not restrict what the agent can do inside its own working tree. A Spec
// with Egress set gets a network namespace of its own whose only way out is
// a proxy (egress.go); internal/session sets it for every session unless
// told otherwise.
//
// Three things are read from the environment until config.Sandbox has
// fields for them:
//
//	GALACTUS_SANDBOX_PATH    the PATH inside the sandbox (default: galactusd's)
//	GALACTUS_SANDBOX_NIX     "on" exposes the host's nix daemon socket
//	                         (default off)
//	GALACTUS_SANDBOX_EGRESS  the sessions' network: "open" (default),
//	                         "allowlist" or "shared" (read by
//	                         internal/session, which runs the proxies)
//
// Every path is mounted at the same location inside the sandbox as on the
// host. The agent CLIs key their conversation storage on the working
// directory, and identical paths also keep sandboxed and unsandboxed
// (cfg.Sandbox.Disabled) runs interchangeable.
package sandbox

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// ErrUnsupported is returned on platforms without an implementation.
var ErrUnsupported = errors.New("sandbox: sessions can only be run on Linux")

// ErrUnavailable wraps the reason bubblewrap cannot be used on this host
// (not installed, or unprivileged user namespaces are disabled).
var ErrUnavailable = errors.New("sandbox: bubblewrap is not usable on this host")

// ErrNotRunning is returned when signalling a process that has ended.
var ErrNotRunning = errors.New("sandbox: process is not running")

// Winsize is a terminal size in character cells.
type Winsize struct {
	Cols, Rows int
}

// Spec describes one process to run for a session.
type Spec struct {
	// Name identifies the session in cgroup/unit names. Characters outside
	// [a-zA-Z0-9] are replaced.
	Name string
	// Argv is the command. Argv[0] must be an absolute path that is visible
	// inside the sandbox (under /nix/store, a system directory, or RO/RW).
	Argv []string
	// Env is the complete environment. Nothing is inherited from galactusd.
	// HOME is set by the sandbox.
	Env []string

	// WorkDir is the session's working tree: read-write, and the process's
	// current directory.
	WorkDir string
	// ReadOnly mounts WorkDir read-only, for a process that only looks.
	// Without effect when the sandbox is disabled.
	ReadOnly bool
	// ConfigDir is the account's CLI config/credential directory: read-write.
	// Empty mounts nothing.
	ConfigDir string
	// Home is a host directory used as the private home: read-write. Empty
	// gives the process an empty in-memory home that dies with it.
	Home string
	// SocketPath is the session's agent socket. Empty mounts nothing.
	SocketPath string
	// RW and RO are further host paths to expose (for example the git
	// directory a linked worktree points to, or the CLI's own files).
	RW []string
	RO []string
	// Binds show a directory at another path, read-write and over whatever
	// is mounted there. Without effect when the sandbox is disabled.
	Binds []Bind

	// PTY, if set, runs the process on a pseudo terminal of that size instead
	// of piped stdio.
	PTY *Winsize

	// Egress, if set, gives the process a network namespace of its own whose
	// only way out is the proxy behind Egress.ProxySocket. Nil shares the
	// host's network. Ignored (with a warning) when the sandbox is disabled.
	Egress *Egress
	// NoNetwork leaves the process without any network.
	NoNetwork bool
}

// Bind shows the host directory Source at Target. Target must exist.
type Bind struct{ Source, Target string }

// Toolbox is what an agent expects to find on its PATH. Runner.MissingTools
// reports which of them the sandbox's PATH lacks.
var Toolbox = []string{"sh", "git", "ls", "cat", "sed", "grep", "find", "rg", "curl", "jq", "nix"}

// Exit is how a process ended.
type Exit struct {
	// Code is the exit status, or -1 if the process was killed by a signal.
	Code int
	// Signal names the signal that ended the process, if any.
	Signal string
}

func (e Exit) String() string {
	if e.Signal != "" {
		return "killed by " + e.Signal
	}
	return fmt.Sprintf("exit status %d", e.Code)
}

func (s Spec) validate() error {
	if len(s.Argv) == 0 {
		return errors.New("sandbox: empty command")
	}
	if !filepath.IsAbs(s.Argv[0]) {
		return fmt.Errorf("sandbox: command %q must be an absolute path", s.Argv[0])
	}
	if s.WorkDir == "" {
		return errors.New("sandbox: no working directory")
	}
	check := map[string]string{"working directory": s.WorkDir, "config directory": s.ConfigDir, "home": s.Home, "socket": s.SocketPath}
	if s.Egress != nil {
		if s.Egress.ProxySocket == "" {
			return errors.New("sandbox: egress filtering needs a proxy socket")
		}
		check["egress proxy socket"] = s.Egress.ProxySocket
	}
	for i, p := range s.RW {
		check[fmt.Sprintf("rw path %d", i)] = p
	}
	for i, p := range s.RO {
		check[fmt.Sprintf("ro path %d", i)] = p
	}
	for i, b := range s.Binds {
		if b.Source == "" || b.Target == "" {
			return fmt.Errorf("sandbox: bind %d needs a source and a target", i)
		}
		check[fmt.Sprintf("source of bind %d", i)] = b.Source
		check[fmt.Sprintf("target of bind %d", i)] = b.Target
	}
	for what, p := range check {
		if p == "" {
			continue
		}
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return fmt.Errorf("sandbox: %s %q must be a clean absolute path", what, p)
		}
		if p == "/" {
			return fmt.Errorf("sandbox: %s must not be the root directory", what)
		}
	}
	for _, kv := range s.Env {
		if !strings.Contains(kv, "=") {
			return fmt.Errorf("sandbox: malformed environment entry %q", kv)
		}
	}
	return nil
}

func sanitizeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	if b.Len() == 0 {
		return "session"
	}
	if b.Len() > 64 {
		return b.String()[:64]
	}
	return b.String()
}
