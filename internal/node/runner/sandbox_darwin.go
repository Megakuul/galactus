package runner

// Standard isolation on macOS: the job runs under the system's own sandbox
// (sandbox-exec, the mechanism behind App Sandbox), as the helper's user but
// without that user's files. Apple calls the command deprecated and gives no
// replacement; Nix, Bazel and browsers rely on it as well.
//
// The profile allows by default and takes away what matters, because Xcode's
// tools talk to dozens of undocumented system services. It guards against
// accidents and prompt injection (decision D3), not against a program written
// to break out. The network is not restricted: the sandbox can only tell
// "this machine" from "anything else".

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const sandboxExec = "/usr/bin/sandbox-exec"

type sandboxLauncher struct {
	cfg   *Config
	notes []string
}

func detectSandbox(cfg *Config, notes []string) (launcher, error) {
	l := &sandboxLauncher{cfg: cfg, notes: append([]string{
		"isolation is macOS's own sandbox: jobs cannot read the users' home directories or other volumes and write only to their workspace and temporary files; the network is not restricted, and programs that start a sandbox themselves (swift build without --disable-sandbox) do not work",
	}, notes...)}
	dir, err := os.MkdirTemp(cfg.WorkRoot, ".trial-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	ls := launchSpec{argv: []string{cfg.HelperPath, helperOK}, tree: dir, dir: dir, home: dir, runDir: dir}
	cmd, _, err := l.prepare(ls)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	trial := exec.CommandContext(ctx, cmd.Path, cmd.Args[1:]...)
	trial.Env, trial.Dir = cmd.Env, cmd.Dir
	out, err := trial.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "ok") {
		return nil, fmt.Errorf("macOS's sandbox does not work here: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return l, nil
}

func (l *sandboxLauncher) info() Info {
	return Info{Isolation: IsolatedSandbox, EndsAtLimit: softEnforces, Limiter: softLimiter, Notes: l.notes}
}

func (l *sandboxLauncher) rusage() bool { return true }

func (l *sandboxLauncher) prepare(ls launchSpec) (*exec.Cmd, control, error) {
	if len(ls.argv) == 0 {
		return nil, nil, errors.New("empty argv")
	}
	env := l.environment(ls)
	path, err := lookPathIn(ls.argv[0], ls.dir, env)
	if err != nil {
		return nil, nil, err
	}
	profile, err := l.profile(ls)
	if err != nil {
		return nil, nil, err
	}
	cmd := &exec.Cmd{Path: sandboxExec, Args: append([]string{sandboxExec, "-p", profile, path}, ls.argv[1:]...), Dir: ls.dir}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	return cmd, newSoftCtl(ls.lim.cores, ls.lim.mem, ls.runDir, ls.note), nil
}

// environment is that of a container: the helper's own may hold secrets, and
// its HOME is out of reach.
func (l *sandboxLauncher) environment(ls launchSpec) map[string]string {
	env := map[string]string{"HOME": ls.home, "TMPDIR": filepath.Join(ls.runDir, "tmp") + "/", "SHELL": "/bin/sh", jobDirVar: ls.runDir}
	for _, k := range []string{"USER", "LOGNAME", "LANG", "LC_ALL", "LC_CTYPE", "TZ", "SSL_CERT_FILE", "NIX_SSL_CERT_FILE", "NIX_PATH", "DEVELOPER_DIR", "SDKROOT", "__CF_USER_TEXT_ENCODING",
		"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "no_proxy", "all_proxy"} {
		if v := os.Getenv(k); v != "" {
			env[k] = v
		}
	}
	if ls.tty {
		env["TERM"] = "xterm-256color"
	}
	var path []string
	for _, d := range append(filepath.SplitList(os.Getenv("PATH")), "/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin") {
		if d != "" && !strings.HasPrefix(d, "/Users/") && !contains(path, d) {
			path = append(path, d)
		}
	}
	env["PATH"] = strings.Join(path, ":")
	for k, v := range ls.env {
		env[k] = v
	}
	return env
}

func contains(l []string, s string) bool {
	for _, e := range l {
		if e == s {
			return true
		}
	}
	return false
}

// profile writes the job's rules. In this language the last rule that
// matches decides, and paths are compared after resolving symbolic links.
func (l *sandboxLauncher) profile(ls launchSpec) (string, error) {
	real := func(p string) (string, error) {
		r, err := filepath.EvalSymlinks(p)
		if err == nil && strings.ContainsAny(r, "\"\\\n") {
			err = fmt.Errorf("the sandbox cannot be told about the path %q", r)
		}
		return r, err
	}
	var own, readable []string
	for _, d := range []string{ls.tree, ls.home, ls.runDir} {
		r, err := real(d)
		if err != nil {
			return "", err
		}
		own = append(own, r)
	}
	for _, d := range append([]string{l.cfg.HelperPath}, ls.readOnly...) {
		r, err := real(d)
		if err != nil {
			return "", err
		}
		readable = append(readable, r)
	}
	hidden := []string{"/Users", "/Volumes"}
	if h, err := os.UserHomeDir(); err == nil {
		if h, err := real(h); err == nil && !strings.HasPrefix(h, "/Users/") && h != "/" {
			hidden = append(hidden, h)
		}
	}
	// The other workspaces, wherever they are.
	root, err := real(l.cfg.WorkRoot)
	if err != nil {
		return "", err
	}
	hidden = append(hidden, root)

	var b strings.Builder
	rule := func(verdict, filter string, paths []string) {
		b.WriteString("(" + verdict)
		for _, p := range paths {
			b.WriteString("\n  (" + filter + " " + strconv.Quote(p) + ")")
		}
		b.WriteString(")\n")
	}
	b.WriteString("(version 1)\n(allow default)\n")
	b.WriteString("(deny file-write*)\n")
	rule("deny file-read* network-outbound", "subpath", hidden)
	// The agents that hold keys listen here.
	b.WriteString("(deny file-read* network-outbound (regex #\"^/private/tmp/com\\.apple\\.launchd\\.\"))\n")
	b.WriteString("(allow file-write* (subpath \"/dev\") (subpath \"/private/tmp\") (subpath \"/private/var/tmp\"))\n")
	if !dirExists("/nix/var/nix/daemon-socket") && dirExists("/nix") {
		b.WriteString("(allow file-write* (subpath \"/nix\"))\n") // a single user's Nix works on the store itself
	}
	// Compilers keep caches in the user's own temporary directories; the
	// rest of those belongs to other programs.
	b.WriteString("(deny file-read-data (regex #\"^/private/var/folders/[^/]+/[^/]+/[TC]/\"))\n")
	b.WriteString("(allow file-read* file-write* (regex #\"^/private/var/folders/[^/]+/[^/]+/[TC]/(clang|org\\.llvm\\.clang|xcrun_db|com\\.apple\\.DeveloperTools|swift)\"))\n")
	// Looking up a path takes the attributes of every directory on the way.
	b.WriteString("(allow file-read-metadata")
	for _, p := range append(append([]string{}, own...), readable...) {
		for d := filepath.Dir(p); d != "/"; d = filepath.Dir(d) {
			b.WriteString("\n  (literal " + strconv.Quote(d) + ")")
		}
	}
	b.WriteString(")\n")
	rule("allow file-read*", "subpath", readable)
	rule("allow file-read* file-write* network-outbound", "subpath", own)
	// Ways to have another process, outside of the sandbox, do the work.
	b.WriteString(`(deny appleevent-send)
(deny job-creation)
(deny lsopen)
(deny signal)
(allow signal (target same-sandbox))
(deny mach-priv-task-port)
(deny process-exec (literal "/usr/bin/crontab") (literal "/usr/bin/at") (literal "/usr/bin/sudo") (literal "/usr/bin/su") (literal "/usr/bin/login"))
(deny mach-lookup (global-name "com.apple.pasteboard.1"))
`)
	if !ls.display {
		b.WriteString("(deny mach-lookup (global-name-regex #\"^com\\.apple\\.windowserver\"))\n")
	}
	return b.String(), nil
}

func dirExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}
