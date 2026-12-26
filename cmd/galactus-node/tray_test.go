package main

import (
	"bytes"
	"context"
	le "encoding/binary"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/node/agent"
	"github.com/megakuul/galactus/internal/proto"
)

func TestReadTray(t *testing.T) {
	dir := t.TempDir()
	yes, no := func(int) bool { return true }, func(int) bool { return false }
	if v := readTray(dir, yes); v.State != trayOff || len(v.Lines) != 1 || v.URL != "" {
		t.Errorf("without a status: %+v", v)
	}
	put := func(s agent.Status) {
		publishStatus(dir, helperStatus{Status: s, PID: 1, Updated: time.Now(), Name: "bench", URL: "https://galactus.example.org:8421"})
	}
	check := func(alive func(int) bool, state trayState, want ...string) {
		t.Helper()
		v := readTray(dir, alive)
		if v.State != state || strings.Join(v.Lines, "|") != strings.Join(want, "|") || v.URL != "https://galactus.example.org/" {
			t.Errorf("got %+v, want %s %q", v, state, want)
		}
	}
	put(agent.Status{Connected: true})
	check(yes, trayIdle, "Galactus: connected, no jobs", "Node: bench")
	check(no, trayOff, "Galactus: not running", "Node: bench")
	put(agent.Status{Connected: true, Jobs: 2})
	check(yes, trayBusy, "Galactus: 2 job(s) running", "Node: bench")
	put(agent.Status{Connected: true, Limits: proto.Limits{Paused: true}})
	check(yes, trayIdle, "Galactus: connected, paused", "Node: bench")
	put(agent.Status{LastError: "dial tcp:\nno route " + strings.Repeat("é", 200)})
	v := readTray(dir, yes)
	if v.State != trayOff || len(v.Lines) != 3 || len([]rune(v.Lines[1])) != trayMaxLine || strings.Contains(v.Lines[1], "\n") {
		t.Errorf("a long error: %+v", v)
	}
}

func TestTrayIcons(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range []trayState{trayOff, trayIdle, trayBusy} {
		for _, template := range []bool{false, true} {
			b := iconPNG(44, s, template)
			img, err := png.Decode(bytes.NewReader(b))
			if err != nil || img.Bounds().Dx() != 44 {
				t.Fatalf("%s: %v", s, err)
			}
			if _, _, _, a := img.At(0, 0).RGBA(); a != 0 {
				t.Errorf("%s: the corner is not transparent", s)
			}
			if seen[string(b)] {
				t.Errorf("%s (template %v) looks like another icon", s, template)
			}
			seen[string(b)] = true
		}
		b := iconICO(32, s)
		if size, off := le.LittleEndian.Uint32(b[14:]), le.LittleEndian.Uint32(b[18:]); int(size+off) != len(b) || off != 22 {
			t.Errorf("%s: the icon directory says %d bytes at %d, the file has %d", s, size, off, len(b))
		}
	}
}

func TestGUIProgram(t *testing.T) {
	pe := make([]byte, 0x200)
	copy(pe, "MZ")
	le.LittleEndian.PutUint32(pe[0x3c:], 0x80)
	copy(pe[0x80:], "PE\x00\x00")
	le.LittleEndian.PutUint16(pe[0x80+92:], 3)
	if err := guiProgram(pe); err != nil || pe[0x80+92] != 2 {
		t.Errorf("%v, subsystem %d", err, pe[0x80+92])
	}
	for _, bad := range [][]byte{nil, []byte("MZ"), pe, bytes.Repeat([]byte{0xff}, 0x200)} {
		if guiProgram(bad) == nil {
			t.Errorf("accepted %d bytes that are no console program", len(bad))
		}
	}
}

func TestStayAwake(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows nodes change the power plans instead")
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "held")
	refused := awakeRequest{"everything", []string{"sh", "-c", "echo denied >&2; exit 1"}}
	granted := awakeRequest{"sleep", []string{"sh", "-c", "echo $$ >'" + marker + "'; cat; sleep 1; rm '" + marker + "'"}}
	var mu sync.Mutex
	var log []string
	want := true
	logf := func(f string, a ...any) { mu.Lock(); defer mu.Unlock(); log = append(log, f) }
	set := func(v bool) { mu.Lock(); defer mu.Unlock(); want = v }
	// Withdrawn at once means killed, which leaves the file.
	held := func() bool {
		b, err := os.ReadFile(marker)
		pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return err == nil && processAlive(pid)
	}
	wait := func(v bool, what string) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); held() != v; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal(what)
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		stayAwake(ctx, []awakeRequest{refused, granted}, func() bool { mu.Lock(); defer mu.Unlock(); return want }, 10*time.Millisecond, 50*time.Millisecond, logf)
	}()
	wait(true, "the second request was not tried")
	set(false)
	wait(false, "the request was not withdrawn when the owner changed the setting")
	set(true)
	wait(true, "the request was not made again")
	cancel()
	<-done
	if !held() {
		t.Error("the request ends with the helper: a laptop with a closed lid sleeps at every restart")
	}
	// This process lives on, as the installed program does after an update.
	wait(false, "the request stays for as long as the process lives")
}

// TestAwakeHolder ends as the helper does when it is killed: nothing withdraws
// the request, it only sees the end of its input.
func TestAwakeHolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows nodes change the power plans instead")
	}
	cmd := exec.Command("sh", untilGone(2 * time.Second)[1:]...)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	over := make(chan struct{})
	go func() { cmd.Wait(); close(over) }()
	select {
	case <-over:
		t.Fatal("ends while the helper runs")
	case <-time.After(3 * time.Second):
	}
	in.Close()
	select {
	case <-over:
		t.Fatal("ends with the helper")
	case <-time.After(time.Second):
	}
	select {
	case <-over:
	case <-time.After(20 * time.Second):
		t.Fatal("stays for good")
	}
}
