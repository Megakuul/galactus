package screencast

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if sock := os.Getenv(testClientEnv); sock != "" {
		err := runTestClient(sock, os.Getenv(testClientEnv+"_MODE"))
		fmt.Fprintln(os.Stderr, "test client:", err)
		os.Exit(1)
	}
	if kind := os.Getenv(testHelperEnv); kind != "" {
		// Stands in for a node helper that holds a display and then dies.
		d, err := VirtualDisplay(context.Background(), DisplayOptions{Kind: kind, Width: 640, Height: 480})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(d.cmd.Process.Pid, "dir="+d.Dir)
		select {}
	}
	os.Exit(m.Run())
}

const testHelperEnv = "GALACTUS_SCREENCAST_TESTHELPER"

// testKeymap is what the test client learned from the keymap the
// compositor sent it: the symbols of each key code.
type testKeymap struct{ syms map[uint32]string }

var keymapKeyRE = regexp.MustCompile(`key\s+<K(\d+)>\s*\{[^}]*?\[\s*([^\]]*)\]`)

func parseTestKeymap(text string) *testKeymap {
	k := &testKeymap{syms: map[uint32]string{}}
	for _, m := range keymapKeyRE.FindAllStringSubmatch(text, -1) {
		code, _ := strconv.Atoi(m[1])
		k.syms[uint32(code)] = strings.Join(strings.Fields(strings.ReplaceAll(m[2], ",", " ")), ",")
	}
	return k
}

func (k *testKeymap) symbols(code uint32) string {
	if k == nil || k.syms[code] == "" {
		return "?"
	}
	return k.syms[code]
}

func needTools(t *testing.T, tools ...string) {
	t.Helper()
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not on the PATH (run the tests inside `nix shell` with the packages listed in docs/spikes/screen-streaming.md)", tool)
		}
	}
}

// client is a running test client.
type client struct {
	cmd *exec.Cmd

	mu    sync.Mutex
	lines []string
	from  int // wait looks at lines[from:]
	seen  chan struct{}
}

// startClient shows the test client on a display and waits until its
// window is up.
func startClient(t *testing.T, d *Display, mode string) *client {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(d.Environ(os.Environ()), testClientEnv+"="+d.WaylandDisplay, testClientEnv+"_MODE="+mode)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c := &client{cmd: cmd, seen: make(chan struct{}, 1)}
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			c.mu.Lock()
			c.lines = append(c.lines, sc.Text())
			c.mu.Unlock()
			select {
			case c.seen <- struct{}{}:
			default:
			}
		}
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	c.wait(t, "that its window is up", func(l string) bool { return l == "ready" })
	return c
}

// mark makes wait ignore what was reported up to now.
func (c *client) mark() {
	c.mu.Lock()
	c.from = len(c.lines)
	c.mu.Unlock()
}

// wait returns the first reported line that matches, among those reported
// so far and those that follow.
func (c *client) wait(t *testing.T, what string, match func(line string) bool) string {
	t.Helper()
	deadline := time.After(15 * time.Second)
	for {
		c.mu.Lock()
		for _, l := range c.lines[c.from:] {
			if match(l) {
				c.mu.Unlock()
				return l
			}
		}
		got := strings.Join(c.lines, " | ")
		c.mu.Unlock()
		select {
		case <-c.seen:
		case <-time.After(100 * time.Millisecond):
		case <-deadline:
			t.Fatalf("the test client did not report %s; it reported: %s", what, got)
		}
	}
}

func newDisplay(t *testing.T, o DisplayOptions) *Display {
	t.Helper()
	if os.Getenv("GALACTUS_SCREENCAST_TEST_LOG") != "" {
		o.Log = os.Stderr
	}
	ctx, cancel := context.WithCancel(context.Background())
	d, err := VirtualDisplay(ctx, o)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.Close()
		cancel()
	})
	return d
}

// childProcesses lists the commands of this process's children.
func childProcesses(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			continue
		}
		// pid (comm) state ppid ...
		s := string(stat)
		open, close := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
		if open < 0 || close < open {
			continue
		}
		fields := strings.Fields(s[close+1:])
		if len(fields) < 2 || fields[0] == "Z" {
			continue
		}
		if ppid, _ := strconv.Atoi(fields[1]); ppid == os.Getpid() {
			out = append(out, s[open+1:close])
		}
	}
	return out
}

func groupAlive(pgid int) bool { return len(groupMembers(pgid)) > 0 }

// groupMembers names the processes of a group. Ended ones do not count that
// nobody has waited for, which in a container without an init is for ever.
func groupMembers(pgid int) []string {
	var out []string
	stats, _ := filepath.Glob("/proc/[0-9]*/stat")
	for _, p := range stats {
		b, _ := os.ReadFile(p)
		// pid (name) state ppid pgrp
		i := strings.LastIndexByte(string(b), ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(string(b[i+1:]))
		if len(f) > 2 && f[0] != "Z" && f[2] == strconv.Itoa(pgid) {
			out = append(out, string(b[:i+1])+" "+f[0])
		}
	}
	return out
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
