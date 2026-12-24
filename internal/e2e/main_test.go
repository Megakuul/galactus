// Package e2e runs the whole of Galactus together: the control plane wired
// as galactusd wires it, the real `galactus` CLI inside real sessions, the
// real node helper as a subprocess, a fake GitHub and a fake agent CLI.
//
// Everything a test starts lives under one directory (suiteRoot), which is
// what the leak check at the end of the run looks for in the process table.
package e2e

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/agent/fakecli"
)

var (
	// suiteRoot holds every stack, helper state dir and binary of this run.
	suiteRoot string
	// binDir holds the binaries built for the run and the fake CLI wrappers.
	binDir      string
	galactusBin string
	repoRoot    string
	nodeBin     string
	// haveBwrap says whether sessions can run in the real sandbox here.
	haveBwrap bool
	// fakeAgents maps an agent kind to the wrapper that turns this test
	// binary into the fake CLI of that kind.
	fakeAgents = map[string]string{}
	testBinary string
)

func TestMain(m *testing.M) {
	if os.Getenv(fakecli.Env) != "" {
		fakecli.Main()
	}
	if tool := os.Getenv(toolEnv); tool != "" {
		os.Exit(runTool(tool))
	}
	flag.Parse()
	// The fake agent CLIs do not answer the account checks.
	os.Setenv("GALACTUS_ACCOUNT_CHECKS", "manual")
	os.Exit(runSuite(m))
}

func runSuite(m *testing.M) int {
	var err error
	// A short root: unix socket paths (sessions, ssh control masters) are
	// limited to about 100 bytes.
	suiteRoot, err = os.MkdirTemp("/tmp", "ge2e")
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		return 1
	}
	if os.Getenv("GALACTUS_E2E_KEEP") == "" {
		defer os.RemoveAll(suiteRoot)
	}
	binDir = filepath.Join(suiteRoot, "bin")
	os.MkdirAll(binDir, 0o755)

	testBinary, err = filepath.Abs(os.Args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		return 1
	}
	repoRoot, err = filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		return 1
	}
	galactusBin = filepath.Join(binDir, "galactus")
	nodeBin = filepath.Join(binDir, "galactus-node")
	for out, pkg := range map[string]string{galactusBin: "./cmd/galactus", nodeBin: "./cmd/galactus-node"} {
		cmd := exec.Command("go", "build", "-o", out, pkg)
		cmd.Dir = repoRoot
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if b, err := cmd.CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "e2e: cannot build %s: %v\n%s\n", pkg, err, b)
			return 1
		}
	}
	for _, kind := range []string{"claude", "codex", "gemini", "antigravity"} {
		p, err := fakecli.Install(binDir, kind, testBinary)
		if err != nil {
			fmt.Fprintln(os.Stderr, "e2e:", err)
			return 1
		}
		fakeAgents[kind] = p
	}
	haveBwrap = probeBwrap()

	code := m.Run()

	if leaks := leakedProcesses(); len(leaks) > 0 {
		fmt.Fprintf(os.Stderr, "e2e: FINDING: %d process(es) started by the suite are still alive after every test cleaned up:\n", len(leaks))
		for _, l := range leaks {
			fmt.Fprintln(os.Stderr, "  "+l.String())
			syscall.Kill(l.pid, syscall.SIGKILL)
		}
		if code == 0 {
			code = 1
		}
	}
	return code
}

func probeBwrap() bool {
	bw, err := exec.LookPath("bwrap")
	if err != nil {
		return false
	}
	return exec.Command(bw, "--unshare-user", "--unshare-pid", "--unshare-uts", "--hostname", "galactus", "--ro-bind", "/", "/", "true").Run() == nil
}

type procInfo struct {
	pid, ppid int
	exe, cwd  string
	cmdline   string
	fake      string // value of GALACTUS_FAKE_CLI in its environment
}

func (p procInfo) String() string {
	s := fmt.Sprintf("pid %d (parent %d) exe=%s cwd=%s cmd=%q", p.pid, p.ppid, p.exe, p.cwd, p.cmdline)
	if p.fake != "" {
		s += " fake-cli=" + p.fake
	}
	return s
}

// suiteProcesses lists the processes that belong to this run: everything
// whose executable, working directory or command line is under suiteRoot,
// and every other instance of this test binary (the fake agent CLIs).
func suiteProcesses() []procInfo {
	ents, _ := os.ReadDir("/proc")
	self := os.Getpid()
	var out []procInfo
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		dir := filepath.Join("/proc", e.Name())
		exe, _ := os.Readlink(filepath.Join(dir, "exe"))
		cwd, _ := os.Readlink(filepath.Join(dir, "cwd"))
		raw, _ := os.ReadFile(filepath.Join(dir, "cmdline"))
		cmdline := strings.TrimSpace(strings.ReplaceAll(string(raw), "\x00", " "))
		exe = strings.TrimSuffix(exe, " (deleted)")
		if exe != testBinary && !strings.HasPrefix(exe, suiteRoot) && !strings.HasPrefix(cwd, suiteRoot) && !strings.Contains(cmdline, suiteRoot) {
			continue
		}
		p := procInfo{pid: pid, exe: exe, cwd: cwd, cmdline: cmdline}
		if st, err := os.ReadFile(filepath.Join(dir, "stat")); err == nil {
			// The field after the parenthesised command name and the state.
			if i := strings.LastIndexByte(string(st), ')'); i >= 0 {
				f := strings.Fields(string(st)[i+1:])
				if len(f) > 1 {
					p.ppid, _ = strconv.Atoi(f[1])
				}
			}
			if strings.Contains(string(st), ") Z ") {
				continue // a zombie holds nothing; its parent has not reaped it yet
			}
		}
		if env, err := os.ReadFile(filepath.Join(dir, "environ")); err == nil {
			for _, kv := range strings.Split(string(env), "\x00") {
				if v, ok := strings.CutPrefix(kv, fakecli.Env+"="); ok {
					p.fake = v
				}
			}
		}
		out = append(out, p)
	}
	return out
}

// leakedProcesses gives stragglers a moment to exit before reporting them.
func leakedProcesses() []procInfo {
	deadline := time.Now().Add(5 * time.Second)
	for {
		ps := suiteProcesses()
		if len(ps) == 0 || time.Now().After(deadline) {
			return ps
		}
		time.Sleep(100 * time.Millisecond)
	}
}
