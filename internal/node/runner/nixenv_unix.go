//go:build linux || darwin

package runner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

var envShellRe = regexp.MustCompile(`(?m)^SHELL='([^']+)'$`)

// envShell finds the bash the dev environment was built with. The script
// nix prints is bash, and the environment's own shell is the one it is
// guaranteed to work with.
func envShell(script []byte) string {
	if m := envShellRe.FindSubmatch(script); m != nil {
		if fi, err := os.Stat(string(m[1])); err == nil && !fi.IsDir() {
			return string(m[1])
		}
	}
	return ""
}

// nixEnvMain is the first process of a job that runs in a flake's devShell:
//
//	__nixenv <cache-dir> <key> <ready-file> <nix> <flake-dir> -- argv...
//
// `nix develop` evaluates the flake on every start. Here the environment is
// evaluated once per key with `nix print-dev-env`, its script is kept, and
// every later job only sources that script, which takes milliseconds. The
// --profile link nix creates next to it is registered as a garbage collector
// root, so the store paths the script names stay.
//
// It runs inside the job (container, cgroup) so that evaluation and builds
// count against the job's limits and nix's progress is the job's stderr.
func nixEnvMain(args []string) int {
	if len(args) < 7 || args[5] != "--" {
		fmt.Fprintln(os.Stderr, "galactus-node: bad nixenv invocation")
		return 125
	}
	dir, key, ready, nix, flake, argv := args[0], args[1], args[2], args[3], args[4], args[6:]
	fail := func(code int, format string, a ...any) int {
		fmt.Fprintf(os.Stderr, "galactus-node: "+format+"\n", a...)
		return code
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fail(125, "%v", err)
	}
	// Two jobs of one workspace must not build the same profile at once.
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fail(125, "%v", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return fail(125, "lock the environment cache: %v", err)
	}
	script, shell := nixEnvCached(dir, ".", key)
	if shell == "" {
		profile := filepath.Join(dir, "profile")
		tmp := filepath.Join(dir, "env.sh.tmp")
		out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return fail(125, "%v", err)
		}
		cmd := exec.Command(nix, "--extra-experimental-features", "nix-command flakes", "print-dev-env", "--profile", profile, flake)
		cmd.Stdout, cmd.Stderr = out, os.Stderr
		err = cmd.Run()
		out.Close()
		if err != nil {
			os.Remove(tmp)
			if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() > 0 {
				return ee.ExitCode()
			}
			return fail(125, "nix print-dev-env: %v", err)
		}
		b, err := os.ReadFile(tmp)
		if err != nil {
			return fail(125, "%v", err)
		}
		if shell = envShell(b); shell == "" {
			// An environment without a usable SHELL (not stdenv based):
			// any bash will do to source the script.
			if shell, err = exec.LookPath("bash"); err != nil {
				os.Remove(tmp)
				return fail(127, "the dev environment names no shell and there is no bash on this node")
			}
		}
		// The key goes last: a crash in between leaves a cache that is
		// simply rebuilt.
		os.Remove(filepath.Join(dir, "key"))
		if err := os.Rename(tmp, filepath.Join(dir, "env.sh")); err != nil {
			return fail(125, "%v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "key"), []byte(key), 0o600); err != nil {
			return fail(125, "%v", err)
		}
		// Older generations would keep their store paths alive for ever.
		if cur, err := os.Readlink(profile); err == nil {
			gens, _ := filepath.Glob(profile + "-*-link")
			for _, g := range gens {
				if filepath.Base(g) != cur {
					os.Remove(g)
				}
			}
		}
		script = filepath.Join(dir, "env.sh")
	}
	lock.Close()
	if f, err := os.Create(ready); err == nil {
		f.Close()
	}
	// The script makes a scratch directory (NIX_BUILD_TOP) under TMPDIR
	// and nothing removes it. Inside the job's own scratch directory it
	// goes away with the job.
	if tmp := filepath.Join(filepath.Dir(ready), "tmp"); os.Getenv("TMPDIR") == "" || os.Getenv("TMPDIR") == os.TempDir() {
		if fi, err := os.Stat(tmp); err == nil && fi.IsDir() {
			os.Setenv("TMPDIR", tmp)
		}
	}
	// What `nix develop --command` does with the same script: source it
	// (which runs the shellHook), then become the command.
	sh := []string{shell, "--norc", "--noprofile", "-c", `source "$1" || exit 125; shift; exec "$@"`, "galactus-node", script}
	if err := syscall.Exec(shell, append(sh, argv...), os.Environ()); err != nil {
		return fail(126, "exec %s: %v", shell, err)
	}
	return 0
}

// nixEnvCached returns the cached script and its shell when the cache holds
// the environment for key and that environment still exists in the store. The
// cache is the directory rel below base; only base is out of the job's hands
// when the helper asks from outside.
func nixEnvCached(base, rel, key string) (script, shell string) {
	root, err := os.OpenRoot(base)
	if err != nil {
		return "", ""
	}
	defer root.Close()
	if b, err := readIn(root, filepath.Join(rel, "key"), maxNoteFile); err != nil || strings.TrimSpace(string(b)) != key {
		return "", ""
	}
	dir := filepath.Join(base, rel)
	// The profile is a GC root, but a store can be wiped behind it.
	if _, err := os.Stat(filepath.Join(dir, "profile")); err != nil {
		return "", ""
	}
	script = filepath.Join(dir, "env.sh")
	b, err := readIn(root, filepath.Join(rel, "env.sh"), maxEnvFile)
	if err != nil {
		return "", ""
	}
	if shell = envShell(b); shell == "" {
		if p, err := exec.LookPath("bash"); err == nil && !envShellRe.Match(b) {
			return script, p
		}
		return "", ""
	}
	return script, shell
}
