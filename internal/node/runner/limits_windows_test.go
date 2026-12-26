package runner

import (
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

// The test binary run as a job: it holds memory, or spins on every core.
func init() {
	if n, _ := strconv.Atoi(os.Getenv("GALACTUS_TEST_EAT_MB")); n > 0 {
		var held [][]byte
		for i := 0; i < n; i += 16 {
			b := make([]byte, 16<<20)
			for k := range b {
				b[k] = byte(k)
			}
			held = append(held, b)
		}
		fmt.Println("holds", len(held)*16)
		time.Sleep(3 * time.Second)
		os.Exit(0)
	}
	if os.Getenv("GALACTUS_TEST_SPIN") != "" {
		for range 8 {
			go func() {
				for {
				}
			}()
		}
		time.Sleep(time.Minute)
		os.Exit(0)
	}
}

func selfJob(id string, env ...string) proto.JobSpec {
	exe, _ := os.Executable()
	return proto.JobSpec{JobID: id, WorkspaceID: "ws", Toolchain: proto.ToolchainNone, Argv: []string{exe}, Env: map[string]string{env[0]: env[1]}}
}

func TestJobObjectMemory(t *testing.T) {
	r := newRunner(t, Config{Threads: 4, MemoryBytes: 8 << 30})
	r.SetLimits(proto.Limits{Cores: 4, MemoryBytes: 512 << 20})
	for mb, ok := range map[string]bool{"200": true, "900": false} {
		rec := newRecorder()
		if err := r.Start(selfJob("eat"+mb, "GALACTUS_TEST_EAT_MB", mb), rec); err != nil {
			t.Fatal(err)
		}
		e := rec.wait(t, "eat"+mb, 60*time.Second)
		t.Logf("%s MB under a limit of 512: %+v", mb, e)
		if (e.ExitCode == 0) != ok {
			t.Errorf("%s MB: exit %+v", mb, e)
		}
		if !ok && e.Reason != ReasonOOM {
			t.Errorf("%s MB: does not say that it was the memory limit: %+v", mb, e)
		}
	}
}

// The cores of a running job follow the limit at once.
func TestJobObjectCoresLive(t *testing.T) {
	r := newRunner(t, Config{MemoryBytes: 8 << 30})
	rec := newRecorder()
	r.SetLimits(proto.Limits{Cores: 3, MemoryBytes: 1 << 30})
	if err := r.Start(selfJob("spin", "GALACTUS_TEST_SPIN", "1"), rec); err != nil {
		t.Fatal(err)
	}
	for _, cores := range []float64{3, 1, 2} {
		r.SetLimits(proto.Limits{Cores: cores, MemoryBytes: 1 << 30})
		time.Sleep(1500 * time.Millisecond)
		c0, _, _ := jobUsage(r, "spin")
		t0 := time.Now()
		time.Sleep(3 * time.Second)
		c1, _, ok := jobUsage(r, "spin")
		used := (c1 - c0) / time.Since(t0).Seconds()
		t.Logf("limit %.0f cores: uses %.2f", cores, used)
		if !ok || used > cores*1.25 || used < cores*0.6 {
			t.Errorf("limit %.0f cores: uses %.2f", cores, used)
		}
	}
	r.Cancel("spin")
	rec.wait(t, "spin", 20*time.Second)
}
