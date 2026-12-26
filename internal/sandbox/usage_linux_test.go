//go:build linux

package sandbox

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/config"
)

func TestUsageAndStop(t *testing.T) {
	t.Run("bubblewrap", func(t *testing.T) { testUsageAndStop(t, newRunner(t, config.Sandbox{})) })
	t.Run("plain", func(t *testing.T) { testUsageAndStop(t, newRunner(t, config.Sandbox{Disabled: true})) })
}

// A program with a helper in its own process group and a command in another,
// which is found, measured, and stopped alone.
func testUsageAndStop(t *testing.T, r *Runner) {
	l := newLayout(t)
	errFile := filepath.Join(l.work, "stderr")
	// The variable holds 40 MB; the loop burns processor time.
	spec := l.spec(`sleep 1000 &
set -m
sh -c 'x=$(head -c 40000000 /dev/zero | tr "\0" x); while :; do :; done' 2>` + errFile + ` &
wait $!
echo "command ended: $?"
read _`)
	spec.Env = []string{"PATH=" + r.VisiblePath(os.Getenv("PATH"))}
	p, err := r.Start(spec)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Kill()
	go io.Copy(io.Discard, p.Stderr())
	out := make(chan string, 1)
	go func() {
		b := make([]byte, 200)
		n, _ := p.Stdout().Read(b)
		out <- string(b[:n])
	}()

	var u Usage
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		table, err := Look()
		if err != nil {
			t.Fatal(err)
		}
		if u = p.Usage(table); len(u.Commands) == 1 && u.Commands[0].MemoryBytes > 30<<20 && u.Commands[0].CPU > 200*time.Millisecond {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%+v", u)
		}
	}
	if u.MemoryBytes < u.Commands[0].MemoryBytes {
		t.Errorf("the whole is less than its part: %+v", u)
	}
	if err := p.Stop(u.Commands[0], "because of this"); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-out:
		if !strings.HasPrefix(s, "command ended: 1") {
			t.Errorf("%q", s)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the command was not stopped, or the program with it")
	}
	if b, _ := os.ReadFile(errFile); !strings.Contains(string(b), "because of this") {
		t.Errorf("the command was not told why: %q", b)
	}
	if err := p.Stop(u.Commands[0], "again"); err != ErrNotRunning {
		t.Errorf("stopping it twice: %v", err)
	}
}
