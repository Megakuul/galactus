package runner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

// TestMain runs the test binary as this when the variable is set.
func init() {
	n, _ := strconv.Atoi(os.Getenv("GALACTUS_TEST_EAT_MB"))
	if n == 0 {
		return
	}
	var held [][]byte
	for i := 0; i < n; i += 16 {
		b := make([]byte, 16<<20)
		for k := range b { // not compressible to nothing
			b[k] = byte(k * (i + 7) >> 3)
		}
		held = append(held, b)
		time.Sleep(5 * time.Millisecond)
	}
	fmt.Println("holds", len(held)*16)
	time.Sleep(30 * time.Second)
	os.Exit(0)
}

func eat(mb int) string {
	exe, _ := os.Executable()
	return fmt.Sprintf("GALACTUS_TEST_EAT_MB=%d '%s'", mb, exe)
}

// detached starts a command in a session of its own whose parent ends at
// once, as daemons do. macOS has no setsid command.
func detached(cmd string) string {
	return `perl -MPOSIX -e 'exit if fork; POSIX::setsid(); exit if fork; exec "/bin/sh", "-c", $ARGV[0]' "` + strings.ReplaceAll(cmd, `"`, `\"`) + `"`
}

func TestMemoryLimit(t *testing.T) {
	for name, tc := range map[string]struct {
		script string
		ends   bool
	}{
		"above":             {eat(900), true},
		"children together": {eat(250) + " & " + eat(250) + " & " + eat(250) + " & wait", true},
		"left the group":    {detached(eat(900)) + "; sleep 25", true},
		"below":             {eat(200) + " & sleep 4", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRunner(t, Config{Mode: "native", Threads: 4, MemoryBytes: 8 << 30})
			r.SetLimits(proto.Limits{Cores: 4, MemoryBytes: 512 << 20})
			rec := newRecorder()
			start := time.Now()
			if err := r.Start(sh("eat", tc.script), rec); err != nil {
				t.Fatal(err)
			}
			e := rec.wait(t, "eat", 40*time.Second)
			t.Logf("after %v: %+v", time.Since(start).Round(time.Millisecond), e)
			if ended := e.Reason == ReasonOOM && e.ExitCode != 0; ended != tc.ends {
				t.Errorf("exit %+v, want ended at the limit: %v", e, tc.ends)
			}
			if tc.ends && (e.PeakMemoryBytes < 512<<20 || e.PeakMemoryBytes > 900<<20) {
				t.Errorf("peak %s", human(e.PeakMemoryBytes))
			}
		})
	}
}

// Lowering the limit below what a job holds must not end it.
func TestLoweredLimitSparesJob(t *testing.T) {
	r := newRunner(t, Config{Mode: "native", Threads: 4, MemoryBytes: 8 << 30})
	r.SetLimits(proto.Limits{Cores: 4, MemoryBytes: 2 << 30})
	rec := newRecorder()
	if err := r.Start(sh("eat", eat(600)+" & sleep 6"), rec); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "memory", func() bool { _, m, _ := jobUsage(r, "eat"); return m > 600<<20 })
	r.SetLimits(proto.Limits{Cores: 4, MemoryBytes: 300 << 20})
	if e := rec.wait(t, "eat", 20*time.Second); e.ExitCode != 0 || e.Reason != "" {
		t.Errorf("exit %+v", e)
	}
}

// What a job left running in the background ends with it, and what an
// earlier helper's job left is ended by the next one.
func TestNothingStaysBehind(t *testing.T) {
	dir := t.TempDir()
	note := func(name string) string { return filepath.Join(dir, name) }
	t.Setenv("GALACTUS_TEST_NOTE", note("one")) // its path may have spaces
	pidIn := func(name string) (pid int) {
		waitFor(t, 5*time.Second, name, func() bool {
			b, _ := os.ReadFile(note(name))
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			return pid > 0
		})
		return pid
	}
	r := newRunner(t, Config{Mode: "native", Threads: 4, MemoryBytes: 8 << 30})
	rec := newRecorder()
	if err := r.Start(sh("d", detached("echo \\$\\$ > \"\\$GALACTUS_TEST_NOTE\"; exec sleep 300")+"; sleep 1"), rec); err != nil {
		t.Fatal(err)
	}
	pid := pidIn("one")
	if e := rec.wait(t, "d", 20*time.Second); e.ExitCode != 0 {
		t.Errorf("exit %+v", e)
	}
	waitFor(t, 5*time.Second, "the daemon to end", func() bool { return !alive(pid) })

	root := t.TempDir()
	start := func(tmp string) *exec.Cmd {
		c := exec.Command("/bin/sleep", "300")
		// What helpers up to now left. /bin/sleep itself is one of Apple's
		// protected programs, whose environment macOS may keep to itself.
		c.Path, _ = os.Executable()
		c.Env = []string{"GALACTUS_TEST_EAT_MB=1", "TMPDIR=" + tmp}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Process.Kill() })
		return c
	}
	old, other := start(root+"/ws-1/run/j/tmp"), start(root+"-of-somebody-else/ws-1/run/j/tmp")
	time.Sleep(500 * time.Millisecond)
	endLeftovers(root, t.Logf)
	done := make(chan struct{})
	go func() { old.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("the leftover is still there")
	}
	if !alive(other.Process.Pid) {
		t.Error("ended a process of somebody else")
	}
}

// Looking ten times a second must not cost anything worth mentioning.
func BenchmarkLook(b *testing.B) {
	tree := newProcTree(os.Getpid(), b.TempDir())
	for b.Loop() {
		tree.usage()
	}
}
