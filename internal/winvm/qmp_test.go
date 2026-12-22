package winvm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// fakeQMP is a scripted QEMU monitor. It models just enough of a guest to
// exercise the client and the balloon logic without QEMU.
type fakeQMP struct {
	t    *testing.T
	path string
	ln   net.Listener

	mu       sync.Mutex
	commands []string
	// balloon is what query-balloon answers; a balloon command sets it
	// when obeyBalloon is true, like a guest with a working driver.
	balloon     uint64
	obeyBalloon bool
	// hang names a command that never gets an answer.
	hang string
	// eventBeforeReply makes every reply follow an event, which is how
	// QEMU interleaves them.
	eventBeforeReply bool
}

func newFakeQMP(t *testing.T) *fakeQMP {
	t.Helper()
	f := &fakeQMP{t: t, path: filepath.Join(t.TempDir(), "qmp.sock")}
	var err error
	if f.ln, err = net.Listen("unix", f.path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.ln.Close() })
	go func() {
		for {
			conn, err := f.ln.Accept()
			if err != nil {
				return
			}
			go f.serve(conn)
		}
	}()
	return f
}

func (f *fakeQMP) serve(conn net.Conn) {
	defer conn.Close()
	enc := json.NewEncoder(conn)
	enc.Encode(map[string]any{"QMP": map[string]any{"version": map[string]any{}, "capabilities": []string{}}})
	sc := bufio.NewScanner(conn)
	for sc.Scan() {
		var req struct {
			Execute   string         `json:"execute"`
			Arguments map[string]any `json:"arguments"`
			ID        string         `json:"id"`
		}
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			f.t.Errorf("fake qmp: bad request %q", sc.Text())
			return
		}
		f.mu.Lock()
		f.commands = append(f.commands, req.Execute)
		hang, event := f.hang == req.Execute, f.eventBeforeReply
		var ret any = map[string]any{}
		var qerr map[string]any
		switch req.Execute {
		case "query-status":
			ret = map[string]any{"status": "running", "running": true}
		case "balloon":
			if f.obeyBalloon {
				f.balloon = uint64(req.Arguments["value"].(float64))
			}
		case "query-balloon":
			ret = map[string]any{"actual": f.balloon}
		case "query-cpus-fast":
			ret = []any{map[string]any{"cpu-index": 0}, map[string]any{"cpu-index": 1}}
		case "nonsense":
			qerr = map[string]any{"class": "CommandNotFound", "desc": "The command nonsense has not been found"}
		}
		f.mu.Unlock()
		if hang {
			continue
		}
		if event {
			enc.Encode(map[string]any{"event": "RTC_CHANGE", "data": map[string]any{"offset": 1}, "timestamp": map[string]any{}})
		}
		if qerr != nil {
			enc.Encode(map[string]any{"error": qerr, "id": req.ID})
		} else {
			enc.Encode(map[string]any{"return": ret, "id": req.ID})
		}
		if req.Execute == "quit" {
			return
		}
	}
}

func (f *fakeQMP) dial(t *testing.T) *QMP {
	t.Helper()
	q, err := DialQMP(context.Background(), f.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { q.Close() })
	return q
}

func TestQMPCommandsAndErrors(t *testing.T) {
	f := newFakeQMP(t)
	f.eventBeforeReply = true
	q := f.dial(t)
	ctx := context.Background()

	if s, err := q.RunState(ctx); err != nil || s != "running" {
		t.Errorf("RunState = %q, %v", s, err)
	}
	if n, err := q.CPUCount(ctx); err != nil || n != 2 {
		t.Errorf("CPUCount = %d, %v", n, err)
	}
	err := q.Execute(ctx, "nonsense", nil, nil)
	var qe *QMPError
	if !errors.As(err, &qe) || qe.Class != "CommandNotFound" {
		t.Errorf("want a QMPError of class CommandNotFound, got %v", err)
	}
	// Events sent between replies must reach the channel and must not be
	// mistaken for replies.
	select {
	case ev := <-q.Events():
		if ev.Event != "RTC_CHANGE" {
			t.Errorf("event %q", ev.Event)
		}
	case <-time.After(time.Second):
		t.Error("no event delivered")
	}
	if f.commands[0] != "qmp_capabilities" {
		t.Errorf("first command was %q: QEMU rejects everything before capability negotiation", f.commands[0])
	}
}

func TestQMPConcurrentCommands(t *testing.T) {
	f := newFakeQMP(t)
	f.balloon = 42
	q := f.dial(t)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if n, err := q.BalloonActual(context.Background()); err != nil || n != 42 {
				t.Errorf("BalloonActual = %d, %v", n, err)
			}
		}()
	}
	wg.Wait()
}

func TestQMPContextAndClose(t *testing.T) {
	f := newFakeQMP(t)
	f.hang = "query-status"
	q := f.dial(t)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := q.RunState(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("hanging command: got %v, want deadline exceeded", err)
	}
	// The connection stays usable after an abandoned command.
	if _, err := q.CPUCount(context.Background()); err != nil {
		t.Errorf("command after timeout: %v", err)
	}

	if err := q.Quit(context.Background()); err != nil {
		t.Errorf("Quit: %v", err)
	}
	select {
	case <-q.Done():
	case <-time.After(time.Second):
		t.Fatal("Done not closed after QEMU went away")
	}
	if _, err := q.RunState(context.Background()); err == nil {
		t.Error("command on a closed connection succeeded")
	}
}

func TestQMPDialFailures(t *testing.T) {
	if _, err := DialQMP(context.Background(), filepath.Join(t.TempDir(), "absent.sock")); err == nil {
		t.Error("dialling a missing socket succeeded")
	}

	// A server that accepts but never greets must not block past the context.
	path := filepath.Join(t.TempDir(), "mute.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := DialQMP(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("mute server: got %v, want deadline exceeded", err)
	}
}

func TestBalloonTo(t *testing.T) {
	c := testConfig(t)
	c.Cgroup = CgroupNone
	v := &VM{cfg: c}
	ctx := context.Background()
	const gib = 1 << 30

	t.Run("guest gives memory back", func(t *testing.T) {
		f := newFakeQMP(t)
		f.balloon, f.obeyBalloon = 8*gib, true
		if err := v.balloonTo(ctx, f.dial(t), 4*gib, time.Second); err != nil {
			t.Fatal(err)
		}
		if f.balloon != 4*gib {
			t.Errorf("balloon at %d", f.balloon)
		}
	})
	t.Run("guest without balloon driver", func(t *testing.T) {
		f := newFakeQMP(t)
		f.balloon = 8 * gib
		err := v.balloonTo(ctx, f.dial(t), 4*gib, 300*time.Millisecond)
		if !errors.Is(err, ErrGuestUnresponsive) {
			t.Fatalf("got %v, want ErrGuestUnresponsive", err)
		}
		// The request must be withdrawn: two balloon commands, the
		// second restoring the old size.
		n := 0
		for _, cmd := range f.commands {
			if cmd == "balloon" {
				n++
			}
		}
		if n != 2 {
			t.Errorf("balloon commands sent: %d, want 2 (request and withdrawal)", n)
		}
	})
	t.Run("growing does not wait", func(t *testing.T) {
		f := newFakeQMP(t)
		f.balloon = 4 * gib
		if err := v.balloonTo(ctx, f.dial(t), 8*gib, 0); err != nil {
			t.Fatal(err)
		}
	})
}
