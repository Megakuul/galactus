// Package probe reports what a machine can do (proto.Capabilities) and what
// it is doing right now (proto.Load). A probe never fails: whatever cannot be
// determined stays at its zero value, and every external tool it consults is
// optional and bounded by a timeout.
package probe

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

// Options are the facts the probe cannot know by itself.
type Options struct {
	// WorkDir is where workspaces live; its disk is reported first.
	WorkDir string
	// Isolation and HardLimits describe the runner that will execute jobs
	// on this node and are copied into the report.
	Isolation  string
	HardLimits bool
}

// toolTimeout bounds every helper program. A hung vulkaninfo on a broken
// driver must not keep a node from connecting.
const toolTimeout = 5 * time.Second

// Collect builds the capability report.
func Collect(ctx context.Context, o Options) proto.Capabilities {
	c := proto.Capabilities{
		OS:         runtime.GOOS,
		Arch:       runtime.GOARCH,
		Isolation:  o.Isolation,
		HardLimits: o.HardLimits,
		Disks:      []proto.Disk{},
		GPUs:       []proto.GPU{},
		Displays:   []string{},
	}
	if c.Isolation == "" {
		c.Isolation = "none"
	}
	c.Hostname, _ = os.Hostname()
	c.CPU.Threads = runtime.NumCPU()
	c.CPU.Flags = []string{}

	var wg sync.WaitGroup
	var tools map[string]string
	wg.Add(1)
	go func() {
		defer wg.Done()
		tools = collectTools(ctx)
	}()
	collectPlatform(ctx, o, &c)
	wg.Wait()

	c.Tools = tools
	if v, ok := tools["nix"]; ok {
		c.Nix = v
	}
	if c.ContainerRT == "" {
		for _, rt := range []string{"podman", "docker"} {
			if v, ok := tools[rt]; ok {
				c.ContainerRT = rt + " " + v
				break
			}
		}
	}
	ran := applyGPUTools(ctx, &c)
	// Notes take part in the caller's change detection: they are appended
	// in a fixed order and carry nothing that varies between two probes of
	// an unchanged machine.
	c.Notes = append(c.Notes, platformGPUFiles(&c, ran)...)
	if c.CPU.Flags == nil {
		c.CPU.Flags = []string{}
	}
	sort.Strings(c.CPU.Flags)
	if c.CPU.Sockets == 0 && c.CPU.Threads > 0 {
		c.CPU.Sockets = 1
	}
	if c.CPU.Cores == 0 {
		c.CPU.Cores = c.CPU.Threads
	}
	return c
}

// run executes a helper program if it is on PATH and returns its stdout.
// ok is false when the program is missing, fails or times out.
func run(ctx context.Context, name string, args ...string) (string, bool) {
	out, _, ok := runEnv(ctx, nil, name, args...)
	return out, ok
}

func runEnv(ctx context.Context, env []string, name string, args ...string) (stdout, stderr string, ok bool) {
	return runTimeout(ctx, toolTimeout, env, name, args...)
}

func runTimeout(ctx context.Context, timeout time.Duration, env []string, name string, args ...string) (stdout, stderr string, ok bool) {
	path, err := exec.LookPath(name)
	if err != nil {
		return "", "", false
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	var so, se cappedBuffer
	cmd.Stdout, cmd.Stderr = &so, &se
	// A tool that leaves a child holding the pipe must not block Wait.
	cmd.WaitDelay = time.Second
	hideWindow(cmd)
	err = cmd.Run()
	return so.String(), se.String(), err == nil
}

// cappedBuffer keeps the first megabyte; a tool gone wild cannot exhaust memory.
type cappedBuffer struct{ bytes.Buffer }

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := 1<<20 - b.Len(); room > 0 {
		if len(p) > room {
			b.Buffer.Write(p[:room])
		} else {
			b.Buffer.Write(p)
		}
	}
	return len(p), nil
}

var versionRe = regexp.MustCompile(`\d+(\.\d+)+([-+._a-zA-Z0-9]*)?`)

// firstVersion extracts the first dotted version number from tool output.
func firstVersion(s string) string {
	return versionRe.FindString(s)
}

// schedTools are the programs whose presence decides where a job can run.
// name -> arguments that print the version.
var schedTools = map[string][]string{
	"git":                {"--version"},
	"nix":                {"--version"},
	"podman":             {"--version"},
	"docker":             {"--version"},
	"go":                 {"version"},
	"cargo":              {"--version"},
	"rustc":              {"--version"},
	"gcc":                {"--version"},
	"clang":              {"--version"},
	"cmake":              {"--version"},
	"make":               {"--version"},
	"ninja":              {"--version"},
	"node":               {"--version"},
	"python3":            {"--version"},
	"java":               {"-version"},
	"dotnet":             {"--version"},
	"xcodebuild":         {"-version"},
	"bazel":              {"--version"},
	"qemu-system-x86_64": {"--version"},
}

func collectTools(ctx context.Context) map[string]string {
	out := map[string]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for name, args := range schedTools {
		if _, err := exec.LookPath(name); err != nil {
			continue
		}
		// macOS ships stubs for developer tools that pop up an installer
		// dialog when run without the command line tools.
		if runtime.GOOS == "darwin" && !darwinToolUsable(name) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			so, se, ok := runEnv(ctx, nil, name, args...)
			if !ok {
				return
			}
			v := firstVersion(so)
			if v == "" {
				v = firstVersion(se) // java prints to stderr
			}
			if v == "" {
				v = "unknown"
			}
			mu.Lock()
			out[name] = v
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

func darwinToolUsable(name string) bool {
	switch name {
	case "git", "gcc", "clang", "make", "python3", "xcodebuild":
		p, _ := exec.LookPath(name)
		if !strings.HasPrefix(p, "/usr/bin/") {
			return true
		}
		// xcode-select -p succeeds only when developer tools are installed.
		_, ok := run(context.Background(), "xcode-select", "-p")
		return ok
	}
	return true
}

func field(line, sep string) (string, string, bool) {
	k, v, ok := strings.Cut(line, sep)
	return strings.TrimSpace(k), strings.TrimSpace(v), ok
}

func addDisplay(c *proto.Capabilities, d string) {
	for _, x := range c.Displays {
		if x == d {
			return
		}
	}
	c.Displays = append(c.Displays, d)
}
