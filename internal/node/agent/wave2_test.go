package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/node/nodetest"
	"github.com/megakuul/galactus/internal/node/runner"
	"github.com/megakuul/galactus/internal/proto"
)

func waitUntil(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func spoolFiles(n *node) []string {
	m, _ := filepath.Glob(filepath.Join(n.state, "spool", "*"))
	return m
}

// TestReattach: after a dropped connection the hello names the job, output
// that may not have arrived is sent again under the sequence numbers it had,
// and a receiver applying the Seq rule ends up with every byte exactly once.
func TestReattach(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("jobs use sh")
	}
	cp := nodetest.New(t)
	writeSrc(t, cp, "ws", "f", "x")
	n := startNode(t, cp, time.Minute)
	c := cp.Conn(t, 10*time.Second)

	c.Send(proto.MsgJobStart, "count", shJob("count", "ws", `i=0; while [ $i -lt 150 ]; do echo "line $i"; i=$((i+1)); sleep 0.02; done; exit 3`))
	// What the control plane has when the connection dies.
	var got bytes.Buffer
	var last uint64
	for last < 20 {
		e := c.Next(t, 10*time.Second, "output", func(e proto.Envelope) bool { return e.Type == proto.MsgJobOutput && e.ID == "count" })
		var o proto.JobOutput
		json.Unmarshal(e.Payload, &o)
		if o.Seq != last+1 {
			t.Fatalf("sequence numbers must count from 1 without gaps: got %d after %d", o.Seq, last)
		}
		last = o.Seq
		got.Write(o.Data)
	}
	cp.Refuse.Store(true)
	c.Drop()
	time.Sleep(700 * time.Millisecond) // the job keeps printing into the helper's buffer
	cp.Refuse.Store(false)

	c2 := cp.Conn(t, 15*time.Second)
	if len(c2.Hello.Jobs) != 1 || c2.Hello.Jobs[0] != "count" {
		t.Fatalf("hello after the reconnect lists %v, want the surviving job", c2.Hello.Jobs)
	}
	// Re-attach: continue after the last chunk the first connection saw.
	c2.Resume("count", last)
	r := c2.Job(t, "count", 30*time.Second)
	got.WriteString(r.Stdout)
	var want strings.Builder
	for i := 0; i < 150; i++ {
		fmt.Fprintf(&want, "line %d\n", i)
	}
	if got.String() != want.String() {
		t.Fatalf("output across the reconnect is not exactly once and in order (%d duplicates dropped):\n%q", r.Duplicates, got.String())
	}
	for i, s := range r.Seqs {
		if s != last+1+uint64(i) {
			t.Fatalf("sequence numbers after the reconnect: %v, want consecutive from %d", r.Seqs, last+1)
		}
	}
	if r.Exit.ExitCode != 3 || r.Exit.Reason != "" {
		t.Fatalf("exit %+v", r.Exit)
	}
	t.Logf("%d chunks before the drop, %d after, %d resent chunks recognised by Seq", last, len(r.Seqs), r.Duplicates)
	waitUntil(t, 5*time.Second, "the delivered job to be forgotten", func() bool { return len(n.agent.pending()) == 0 })
}

// TestResendKeepsSeq checks the outbox directly: what was written but not
// acknowledged goes out again, byte for byte, after a connection loss.
func TestResendKeepsSeq(t *testing.T) {
	a := &Agent{cfg: Config{MemLimit: 1 << 20, SpillLimit: 1 << 20, AckWindow: 1 << 20, Logf: t.Logf}, jobs: map[string]*outbox{}, wake: make(chan struct{}, 1)}
	a.space = sync.NewCond(&a.mu)
	a.mu.Lock()
	a.outboxFor("j", false)
	a.mu.Unlock()
	a.JobOutput("j", proto.JobOutput{Stream: "stdout", Data: []byte("one")})
	a.JobOutput("j", proto.JobOutput{Stream: "stderr", Data: []byte("two")})
	a.JobOutput("j", proto.JobOutput{Stream: "stdout", Data: []byte("three")})
	first := [][]byte{a.nextDurable(), a.nextDurable()}
	mark := a.ackMark()
	third := a.nextDurable()
	a.acked(mark) // a pong: the first two were read
	a.requeue()   // the connection died with the third in flight
	again := a.nextDurable()
	if !bytes.Equal(third, again) || a.nextDurable() != nil {
		t.Fatalf("resent %s, first sent %s", again, third)
	}
	var e proto.Envelope
	var o proto.JobOutput
	json.Unmarshal(again, &e)
	json.Unmarshal(e.Payload, &o)
	if e.Type != proto.MsgJobOutput || e.ID != "j" || o.Seq != 3 || o.Stream != "stdout" || string(o.Data) != "three" {
		t.Fatalf("resent chunk %+v %+v", e, o)
	}
	json.Unmarshal(first[1], &e)
	json.Unmarshal(e.Payload, &o)
	if o.Seq != 2 || o.Stream != "stderr" || string(o.Data) != "two" {
		t.Fatalf("second chunk %+v", o)
	}
}

// TestSpillKeepsJobsRunning: while the control plane is away a job's output
// goes to a file on disk instead of stalling the job, and arrives intact
// afterwards; nothing is left in the spool.
func TestSpillKeepsJobsRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("jobs use sh")
	}
	cp := nodetest.New(t)
	writeSrc(t, cp, "ws", "f", "x")
	n := startNode(t, cp, time.Minute)
	c := cp.Conn(t, 10*time.Second)

	// 12 MiB against 4 MiB of memory per job: without the spool the job
	// would block on its pipe until the connection returned.
	const blocks = 120
	c.Send(proto.MsgJobStart, "big", shJob("big", "ws", `read go; i=0; while [ $i -lt 120 ]; do head -c 100000 /dev/zero | tr '\0' "$(printf %d $((i % 10)))"; i=$((i+1)); done`))
	c.Next(t, 10*time.Second, "running", func(e proto.Envelope) bool {
		return e.Type == proto.MsgJobState && e.ID == "big" && strings.Contains(string(e.Payload), "running")
	})
	c.Send(proto.MsgJobStdin, "big", proto.JobInput{Data: []byte("go\n")})
	cp.Refuse.Store(true)
	c.Drop()
	waitUntil(t, 30*time.Second, "the job to finish while disconnected", func() bool { return len(n.agent.running()) == 0 })
	if len(spoolFiles(n)) != 1 {
		t.Fatalf("spool holds %v, want one file for the job", spoolFiles(n))
	}
	cp.Refuse.Store(false)
	c2 := cp.Conn(t, 15*time.Second)
	// It has ended, so the hello does not list it; what it left is sent
	// first thing, which is what re-attaches it.
	if len(c2.Hello.Jobs) != 0 {
		t.Fatalf("the hello lists a job that is no longer running: %v", c2.Hello.Jobs)
	}
	r := c2.Job(t, "big", 60*time.Second)
	if r.Exit.ExitCode != 0 || len(r.Stdout) != blocks*100000 {
		t.Fatalf("exit %+v, %d bytes", r.Exit, len(r.Stdout))
	}
	for i := 0; i < blocks; i++ {
		want := string(rune('0' + i%10))
		if strings.Count(r.Stdout[i*100000:(i+1)*100000], want) != 100000 {
			t.Fatalf("block %d is out of order or damaged", i)
		}
	}
	waitUntil(t, 5*time.Second, "the spool to be emptied", func() bool { return len(spoolFiles(n)) == 0 })
}

// TestDetachedNeverBlocks: a detached job whose output nobody reads and
// that has filled its buffer keeps running; the loss is reported.
func TestDetachedNeverBlocks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("jobs use sh")
	}
	cp := nodetest.New(t)
	writeSrc(t, cp, "ws", "f", "x")
	n := startNode(t, cp, time.Minute)
	n.agent.cfg.MemLimit, n.agent.cfg.SpillLimit = 256<<10, 1<<20
	c := cp.Conn(t, 10*time.Second)

	// It writes 6 MiB into a 1.25 MiB buffer, then proves it got through
	// by creating a file.
	srv := shJob("srv", "ws", `read go; head -c 6000000 /dev/zero | tr '\0' x; touch through; read more; echo; echo end; sleep 100`)
	srv.Detach = true
	c.Send(proto.MsgJobStart, "srv", srv)
	c.Next(t, 10*time.Second, "running", func(e proto.Envelope) bool {
		return e.Type == proto.MsgJobState && e.ID == "srv" && strings.Contains(string(e.Payload), "running")
	})
	cp.Refuse.Store(true)
	c.Drop()
	waitUntil(t, 5*time.Second, "the helper to notice the drop", func() bool { return !n.agent.Status().Connected })
	tree, _ := n.runner.WorkspaceDir("ws")
	if err := n.runner.Stdin("srv", proto.JobInput{Data: []byte("go\n")}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 30*time.Second, "the detached job to get past its output", func() bool {
		_, err := os.Stat(filepath.Join(tree, "through"))
		return err == nil
	})
	if fi, err := os.Stat(spoolFiles(n)[0]); err != nil || fi.Size() > 1<<20 {
		t.Fatalf("spool file %v %v exceeds its limit", fi, err)
	}
	cp.Refuse.Store(false)
	c2 := cp.Conn(t, 15*time.Second)
	// Once the backlog is delivered the job's output flows again; what
	// comes next carries the gap.
	var early nodetest.JobResult
	asked := false
	for deadline := time.Now().Add(60 * time.Second); !strings.HasSuffix(early.Stdout, "end\n"); {
		if time.Now().After(deadline) {
			t.Fatalf("the job's output did not resume after the backlog (%d bytes so far)", len(early.Stdout))
		}
		if !asked && early.Stdout != "" && !n.agent.undelivered() {
			n.runner.Stdin("srv", proto.JobInput{Data: []byte("more\n")})
			asked = true
		}
		e, ok := c2.Recv(100 * time.Millisecond)
		if !ok || e.ID != "srv" {
			continue
		}
		var o proto.JobOutput
		if e.Type == proto.MsgJobOutput && json.Unmarshal(e.Payload, &o) == nil && c2.Accept("srv", o) {
			early.Seqs = append(early.Seqs, o.Seq)
			early.Stdout += string(o.Data)
		}
		var u proto.JobStateUpdate
		if e.Type == proto.MsgJobState && json.Unmarshal(e.Payload, &u) == nil && u.Notice {
			early.Notices = append(early.Notices, u.Detail)
		}
	}
	c2.Send(proto.MsgJobCancel, "srv", nil)
	r := c2.Job(t, "srv", 30*time.Second)
	r.Seqs, r.Stdout, r.Notices = append(early.Seqs, r.Seqs...), early.Stdout+r.Stdout, append(early.Notices, r.Notices...)
	if r.Exit.Reason != runner.ReasonCancelled {
		t.Fatalf("exit %+v", r.Exit)
	}
	dropped := false
	for _, d := range r.Notices {
		dropped = dropped || strings.Contains(d, "bytes of the job's output were dropped")
	}
	// The loss shows as a gap in the sequence numbers, and only there.
	gaps := 0
	for i := 1; i < len(r.Seqs); i++ {
		if r.Seqs[i] != r.Seqs[i-1]+1 {
			gaps++
		}
	}
	if gaps != 1 || r.Seqs[0] != 1 {
		t.Fatalf("%d gaps in the sequence numbers (first %d), want exactly one where output was dropped", gaps, r.Seqs[0])
	}
	if !dropped || len(r.Stdout) >= 6000000 || len(r.Stdout) < 1<<20 {
		t.Fatalf("got %d bytes, notices %v: want a partial stream and a notice about the loss", len(r.Stdout), r.Notices)
	}
	if !strings.HasPrefix(r.Stdout, "xxxx") {
		t.Fatal("the kept part is not the beginning of the stream")
	}
}

// TestCancelForUnknownJob: a job that ended during an outage is announced
// in the hello; when the control plane answers with job.cancel because it
// no longer tracks it, the helper drops what it kept. A job that is still
// running is stopped by the same message.
func TestCancelForUnknownJob(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("jobs use sh")
	}
	cp := nodetest.New(t)
	writeSrc(t, cp, "ws", "f", "x")
	n := startNode(t, cp, time.Minute)
	c := cp.Conn(t, 10*time.Second)
	c.Send(proto.MsgJobStart, "done", shJob("done", "ws", `read go; echo finished`))
	c.Send(proto.MsgJobStart, "runs", shJob("runs", "ws", `echo up; sleep 100`))
	// Both in one pass: Next discards what it skips.
	up, started := false, false
	c.Next(t, 10*time.Second, "both jobs to run", func(e proto.Envelope) bool {
		up = up || e.Type == proto.MsgJobOutput && e.ID == "runs"
		started = started || e.Type == proto.MsgJobState && e.ID == "done" && strings.Contains(string(e.Payload), "running")
		return up && started
	})
	cp.Refuse.Store(true)
	c.Drop()
	waitUntil(t, 5*time.Second, "the helper to notice the drop", func() bool { return !n.agent.Status().Connected })
	n.runner.Stdin("done", proto.JobInput{Data: []byte("go\n")})
	waitUntil(t, 10*time.Second, "the job to end during the outage", func() bool { return len(n.agent.running()) == 1 })
	cp.Refuse.Store(false)

	c2 := cp.Conn(t, 15*time.Second)
	if strings.Join(c2.Hello.Jobs, ",") != "runs" {
		t.Fatalf("hello lists %v", c2.Hello.Jobs)
	}
	// The control plane has forgotten both.
	c2.Send(proto.MsgJobCancel, "done", nil)
	c2.Send(proto.MsgJobCancel, "runs", nil)
	c2.Send(proto.MsgJobCancel, "never-existed", nil)
	r := c2.Job(t, "runs", 20*time.Second)
	if r.Exit.Reason != runner.ReasonCancelled {
		t.Fatalf("running job: %+v", r.Exit)
	}
	waitUntil(t, 5*time.Second, "both jobs to be forgotten", func() bool { return len(n.agent.pending()) == 0 && len(n.runner.Jobs()) == 0 })
	// And a second job.start for a job the node holds does not end it.
	c2.Send(proto.MsgJobStart, "twice", shJob("twice", "ws", `echo a; sleep 0.5; echo b`))
	c2.Send(proto.MsgJobStart, "twice", shJob("twice", "ws", `echo a; sleep 0.5; echo b`))
	if r := c2.Job(t, "twice", 20*time.Second); r.Stdout != "a\nb\n" || r.Exit.Error != "" {
		t.Fatalf("duplicate start: %+v", r)
	}
}

// TestTunnelFlowControl: the helper sends one window and then waits for
// credit, grants credit for what the service consumed, and closes a tunnel
// whose peer ignores the window.
func TestTunnelFlowControl(t *testing.T) {
	cp := nodetest.New(t)
	startNode(t, cp, time.Minute).localTunnels.Store(true) // the node's own ports, by its owner's leave
	c := cp.Conn(t, 10*time.Second)
	const total = 3*proto.TunnelInitialWindow + 12345
	payload := make([]byte, total)
	rand.Read(payload)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	received := make(chan []byte, 1)
	hold := make(chan struct{})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				var mode [1]byte
				if _, err := io.ReadFull(conn, mode[:]); err != nil {
					return
				}
				switch mode[0] {
				case 'S': // send everything at once
					conn.Write(payload)
				case 'R': // read everything, then report
					b := make([]byte, total)
					io.ReadFull(conn, b)
					received <- b
				case 'H': // never read
					<-hold
				}
			}()
		}
	}()
	defer close(hold)
	port := ln.Addr().(*net.TCPAddr).Port
	tun := func(id string) func(d time.Duration) (proto.Envelope, bool) {
		return func(d time.Duration) (proto.Envelope, bool) {
			deadline := time.Now().Add(d)
			for time.Now().Before(deadline) {
				e, ok := c.Recv(time.Until(deadline))
				if !ok {
					return e, false
				}
				if e.ID == id {
					return e, true
				}
			}
			return proto.Envelope{}, false
		}
	}

	// Node to control plane.
	c.Send(proto.MsgTunnelOpen, "out", proto.TunnelOpen{Port: port})
	c.Send(proto.MsgTunnelData, "out", proto.TunnelData{Data: []byte("S")})
	next := tun("out")
	var got []byte
	read := func(until int) {
		t.Helper()
		for len(got) < until {
			e, ok := next(10 * time.Second)
			if !ok {
				t.Fatalf("stalled at %d of %d bytes", len(got), until)
			}
			switch e.Type {
			case proto.MsgTunnelData:
				var d proto.TunnelData
				json.Unmarshal(e.Payload, &d)
				got = append(got, d.Data...)
			case proto.MsgTunnelClose:
				t.Fatalf("tunnel closed early: %s", e.Payload)
			}
		}
	}
	read(proto.TunnelInitialWindow)
	if e, ok := next(500 * time.Millisecond); ok && e.Type == proto.MsgTunnelData {
		t.Fatalf("the helper sent beyond the initial window of %d bytes without credit", proto.TunnelInitialWindow)
	}
	if len(got) != proto.TunnelInitialWindow {
		t.Fatalf("got %d bytes in the first window", len(got))
	}
	c.Send(proto.MsgTunnelWindow, "out", proto.TunnelWindow{Bytes: 1000})
	read(proto.TunnelInitialWindow + 1000)
	if e, ok := next(300 * time.Millisecond); ok && e.Type == proto.MsgTunnelData {
		t.Fatal("more than the granted 1000 bytes arrived")
	}
	c.Send(proto.MsgTunnelWindow, "out", proto.TunnelWindow{Bytes: total})
	read(total)
	if !bytes.Equal(got, payload) {
		t.Fatal("tunnel data damaged")
	}
	// The service closes after sending: with no way to close one direction
	// in the protocol, that ends the tunnel, after all data.
	if e, ok := next(10 * time.Second); !ok || e.Type != proto.MsgTunnelClose {
		t.Fatalf("want tunnel.close after the service's EOF, got %v %v", e.Type, ok)
	}

	// Control plane to node: send within the window, wait for grants.
	c.Send(proto.MsgTunnelOpen, "in", proto.TunnelOpen{Port: port})
	next = tun("in")
	credit := proto.TunnelInitialWindow
	send := func(b []byte) {
		for len(b) > 0 {
			for credit == 0 {
				e, ok := next(10 * time.Second)
				if !ok {
					t.Fatal("no credit from the helper")
				}
				if e.Type == proto.MsgTunnelWindow {
					var w proto.TunnelWindow
					json.Unmarshal(e.Payload, &w)
					credit += w.Bytes
				}
			}
			k := min(len(b), credit, 60000)
			c.Send(proto.MsgTunnelData, "in", proto.TunnelData{Data: b[:k]})
			b, credit = b[k:], credit-k
		}
	}
	send([]byte("R"))
	send(payload)
	select {
	case b := <-received:
		if !bytes.Equal(b, payload) {
			t.Fatal("data to the service damaged")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the service did not receive everything")
	}
	// Everything sent was granted back: 1 + total bytes in all.
	granted := credit
	for granted < proto.TunnelInitialWindow {
		e, ok := next(10 * time.Second)
		if !ok {
			t.Fatalf("grants add up to %d, want %d", granted, proto.TunnelInitialWindow)
		}
		if e.Type == proto.MsgTunnelWindow {
			var w proto.TunnelWindow
			json.Unmarshal(e.Payload, &w)
			granted += w.Bytes
		}
	}
	if granted != proto.TunnelInitialWindow {
		t.Fatalf("the helper granted more than it consumed: window is %d", granted)
	}
	c.Send(proto.MsgTunnelClose, "in", proto.TunnelClose{})

	// A peer that ignores the window is cut off instead of being buffered.
	c.Send(proto.MsgTunnelOpen, "flood", proto.TunnelOpen{Port: port})
	c.Send(proto.MsgTunnelData, "flood", proto.TunnelData{Data: []byte("H")})
	next = tun("flood")
	chunk := make([]byte, 256<<10)
	go func() {
		for i := 0; i < 256; i++ { // 64 MiB, far beyond what socket buffers absorb
			c.Send(proto.MsgTunnelData, "flood", proto.TunnelData{Data: chunk})
		}
	}()
	for {
		e, ok := next(60 * time.Second)
		if !ok {
			t.Fatal("a flooded tunnel was not closed")
		}
		if e.Type == proto.MsgTunnelClose {
			if !strings.Contains(string(e.Payload), "flow control") {
				t.Fatalf("close reason %s", e.Payload)
			}
			break
		}
	}
}

// TestTTYSizeAndResize: the terminal has the size the job asked for and
// follows job.resize.
func TestTTYSizeAndResize(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no pseudo-terminal on Windows")
	}
	cp := nodetest.New(t)
	writeSrc(t, cp, "ws", "f", "x")
	startNode(t, cp, time.Minute)
	c := cp.Conn(t, 10*time.Second)
	spec := shJob("tty", "ws", `stty size; trap 'stty size; exit 0' WINCH; while :; do sleep 0.05; done`)
	spec.TTY, spec.TTYCols, spec.TTYRows = true, 100, 30
	c.Send(proto.MsgJobStart, "tty", spec)
	c.Next(t, 10*time.Second, "the initial size", func(e proto.Envelope) bool {
		return e.Type == proto.MsgJobOutput && e.ID == "tty" && strings.Contains(decodeOut(e), "30 100")
	})
	time.Sleep(200 * time.Millisecond) // the trap must be installed
	c.Send(proto.MsgJobResize, "tty", proto.JobResize{Cols: 132, Rows: 50})
	r := c.Job(t, "tty", 15*time.Second)
	if !strings.Contains(r.Stdout, "50 132") || r.Exit.ExitCode != 0 {
		t.Fatalf("after resize: %q %+v", r.Stdout, r.Exit)
	}
	// Defaults: 120 columns, 40 rows.
	def := shJob("tty2", "ws", `stty size`)
	def.TTY = true
	c.Send(proto.MsgJobStart, "tty2", def)
	if r := c.Job(t, "tty2", 15*time.Second); !strings.Contains(r.Stdout, "40 120") {
		t.Fatalf("default size: %q", r.Stdout)
	}
}

func decodeOut(e proto.Envelope) string {
	var o proto.JobOutput
	json.Unmarshal(e.Payload, &o)
	return string(o.Data)
}

// TestQueuedNoticesCapabilitiesAndManifestJob covers the smaller revisions:
// PhaseQueued while paused, Notice on limit messages, MsgCapabilities when
// the report changes, and the job parameter of the manifest request.
func TestQueuedNoticesCapabilitiesAndManifestJob(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("jobs use sh")
	}
	cp := nodetest.New(t)
	cp.Limits = proto.Limits{Paused: true}
	writeSrc(t, cp, "ws", "f", "x")
	n := startNode(t, cp, time.Minute)
	c := cp.Conn(t, 10*time.Second)
	waitUntil(t, 5*time.Second, "the pause to apply", func() bool { return n.runner.Limits().Paused })

	c.Send(proto.MsgJobStart, "held", shJob("held", "ws", `echo ran; sleep 0.3; echo again; sleep 100`))
	e := c.Next(t, 10*time.Second, "a state of the held job", func(e proto.Envelope) bool { return e.Type == proto.MsgJobState && e.ID == "held" })
	var u proto.JobStateUpdate
	json.Unmarshal(e.Payload, &u)
	if u.Phase != proto.PhaseQueued || u.Notice || !strings.Contains(u.Detail, "paused") {
		t.Fatalf("a job on a paused node must be queued, got %+v", u)
	}
	// A reconnect while it is queued: the hello lists the job, which the
	// control plane takes as "running", so its real phase follows at once.
	time.Sleep(300 * time.Millisecond)
	c.Drop()
	c = cp.Conn(t, 15*time.Second)
	if len(c.Hello.Jobs) != 1 || c.Hello.Jobs[0] != "held" {
		t.Fatalf("hello lists %v", c.Hello.Jobs)
	}
	e, ok := c.Recv(5 * time.Second)
	json.Unmarshal(e.Payload, &u)
	if !ok || e.Type != proto.MsgJobState || e.ID != "held" || u.Phase != proto.PhaseQueued {
		t.Fatalf("first message after the welcome is %s %s, want the queued job's state", e.Type, e.Payload)
	}
	if jobs := cp.SyncJobs(); len(jobs) != 0 {
		t.Fatalf("a queued job synced its workspace while the node was paused: %v", jobs)
	}
	c.Send(proto.MsgLimits, "", proto.Limits{Cores: 2, MemoryBytes: 1 << 30})
	c.Next(t, 10*time.Second, "output after the pause", func(e proto.Envelope) bool { return e.Type == proto.MsgJobOutput && e.ID == "held" })
	if jobs := cp.SyncJobs(); len(jobs) != 1 || jobs[0] != "held" {
		t.Fatalf("manifest requests carried job=%v, want [held]", jobs)
	}
	// A limit change is a notice, not a phase.
	c.Send(proto.MsgLimits, "", proto.Limits{Cores: 1, MemoryBytes: 512 << 20})
	e = c.Next(t, 10*time.Second, "the limits notice", func(e proto.Envelope) bool {
		return e.Type == proto.MsgJobState && e.ID == "held" && strings.Contains(string(e.Payload), "limits now")
	})
	json.Unmarshal(e.Payload, &u)
	if !u.Notice || u.Phase != proto.PhaseRunning {
		t.Fatalf("limit message %+v: want a notice in phase running", u)
	}
	c.Send(proto.MsgJobCancel, "held", nil)
	r := c.Job(t, "held", 15*time.Second)
	if r.Exit.Reason != runner.ReasonCancelled {
		t.Fatalf("%+v", r.Exit)
	}

	// Capabilities: an unchanged report is not sent again, a changed one is.
	base := proto.Capabilities{Hostname: "test-host", OS: runtime.GOOS, Isolation: "none", Disks: []proto.Disk{{Mount: "/", FreeBytes: 1}}}
	n.agent.UpdateCapabilities(base)
	c.Next(t, 5*time.Second, "capabilities", func(e proto.Envelope) bool { return e.Type == proto.MsgCapabilities })
	same := base
	same.Disks = []proto.Disk{{Mount: "/", FreeBytes: 999}} // free space alone is not news
	if n.agent.UpdateCapabilities(same) {
		t.Fatal("an unchanged report was sent again")
	}
	changed := base
	changed.GPUs = []proto.GPU{{Vendor: "nvidia", Driver: "nvidia 565.77"}}
	changed.Displays = []string{"wayland"}
	if !n.agent.UpdateCapabilities(changed) {
		t.Fatal("a changed report was not sent")
	}
	e = c.Next(t, 5*time.Second, "changed capabilities", func(e proto.Envelope) bool { return e.Type == proto.MsgCapabilities })
	var caps proto.Capabilities
	json.Unmarshal(e.Payload, &caps)
	if len(caps.GPUs) != 1 || caps.GPUs[0].Driver != "nvidia 565.77" || len(caps.Displays) != 1 {
		t.Fatalf("capabilities %+v", caps)
	}
}

// TestArtifactStream is the way build results come back: a 200 MiB binary
// streamed through a job's stdout over the TLS WebSocket arrives intact, in
// order, at a speed worth reporting.
func TestArtifactStream(t *testing.T) {
	if testing.Short() {
		t.Skip("streams 200 MiB")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the test's second half uses cat")
	}
	cp := nodetest.New(t)
	writeSrc(t, cp, "ws", "f", "x")
	n := startNode(t, cp, time.Minute)
	c := cp.Conn(t, 10*time.Second)

	// The artifact is a build output: it exists on the node only.
	size := int64(200 << 20)
	if raceDetector {
		size = 24 << 20
	}
	tree, _ := n.runner.WorkspaceDir("ws")
	os.MkdirAll(filepath.Join(tree, "build"), 0o755)
	f, err := os.Create(filepath.Join(tree, "build", "app"))
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	if _, err := io.CopyN(io.MultiWriter(f, h), rand.Reader, size); err != nil {
		t.Fatal(err)
	}
	f.Close()
	want := h.Sum(nil)

	for _, argv := range [][]string{{"galactus-node", "cat", "build/app"}, {"cat", "build/app"}} {
		id := "fetch-" + argv[0]
		c.Send(proto.MsgJobStart, id, proto.JobSpec{JobID: id, WorkspaceID: "ws", Argv: argv, Toolchain: proto.ToolchainNone})
		got := sha256.New()
		var n, chunks int64
		var first time.Time
		var exit proto.JobExit
	stream:
		for {
			e, ok := c.Recv(120 * time.Second)
			if !ok {
				t.Fatalf("%v: stream stalled after %d bytes", argv, n)
			}
			if e.ID != id {
				continue
			}
			switch e.Type {
			case proto.MsgJobOutput:
				// Decoded the way a control plane would: encoding/json.
				var o proto.JobOutput
				if err := json.Unmarshal(e.Payload, &o); err != nil {
					t.Fatal(err)
				}
				if o.Stream != "stdout" {
					t.Fatalf("%v: stderr: %s", argv, o.Data)
				}
				if !c.Accept(id, o) {
					continue
				}
				if first.IsZero() {
					first = time.Now()
				}
				got.Write(o.Data)
				n += int64(len(o.Data))
				chunks++
			case proto.MsgJobExit:
				json.Unmarshal(e.Payload, &exit)
				break stream
			}
		}
		d := time.Since(first)
		if exit.ExitCode != 0 || n != size || !bytes.Equal(got.Sum(nil), want) {
			t.Fatalf("%v: exit %+v, %d of %d bytes, checksum match %v", argv, exit, n, size, bytes.Equal(got.Sum(nil), want))
		}
		speed := float64(n) / (1 << 20) / d.Seconds()
		t.Logf("%-28v %d MiB in %v: %.0f MiB/s, %d chunks of %.0f KiB on average", argv, n>>20, d.Round(time.Millisecond), speed, chunks, float64(n)/float64(chunks)/1024)
		if speed < 5 && !raceDetector {
			t.Errorf("%v: %.1f MiB/s is too slow to fetch artifacts with", argv, speed)
		}
	}
	_ = context.Background
}

// BenchmarkOutputEnvelope compares the two ways to render a job.output
// message: encoding/json twice (payload, then envelope), and by hand.
func BenchmarkOutputEnvelope(b *testing.B) {
	data := make([]byte, 32<<10)
	rand.Read(data)
	b.Run("json", func(b *testing.B) {
		b.SetBytes(int64(len(data)))
		for i := 0; i < b.N; i++ {
			e := proto.Envelope{Type: proto.MsgJobOutput, ID: "job"}
			e.Payload, _ = json.Marshal(proto.JobOutput{Stream: "stdout", Seq: uint64(i), Data: data})
			json.Marshal(e)
		}
	})
	b.Run("direct", func(b *testing.B) {
		b.SetBytes(int64(len(data)))
		id := []byte(`"job"`)
		for i := 0; i < b.N; i++ {
			e := entry{kind: kindStdout, seq: uint64(i), data: data}
			e.wire(id)
		}
	})
	b.Run("decode-json", func(b *testing.B) {
		e := entry{kind: kindStdout, seq: 1, data: data}
		wire := e.wire([]byte(`"job"`))
		b.SetBytes(int64(len(data)))
		for i := 0; i < b.N; i++ {
			var env proto.Envelope
			var o proto.JobOutput
			json.Unmarshal(wire, &env)
			json.Unmarshal(env.Payload, &o)
		}
	})
}

// TestOwnerConsent is security finding H3 and the tunnel restriction: what
// is on the owner's screen and what the machine serves to itself are the
// owner's, and the node hands them out only if the owner said so there.
func TestOwnerConsent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("jobs use sh")
	}
	cp := nodetest.New(t)
	writeSrc(t, cp, "ws", "f", "x")
	n := startNode(t, cp, time.Minute)
	c := cp.Conn(t, 10*time.Second)
	shot := func(id string) proto.Screenshot {
		t.Helper()
		c.Send(proto.MsgScreenshot, id, nil)
		e := c.Next(t, 10*time.Second, "screenshot result", func(e proto.Envelope) bool { return e.Type == proto.MsgScreenshotResult && e.ID == id })
		var s proto.Screenshot
		json.Unmarshal(e.Payload, &s)
		return s
	}
	// Default: refused, with an error that names the flag.
	if s := shot("s1"); len(s.PNG) != 0 || s.Error != ScreenshotsOff || !strings.Contains(s.Error, "--allow-screenshots") {
		t.Fatalf("screenshot without the owner's consent: %d bytes, error %q", len(s.PNG), s.Error)
	}
	// The owner's decision applies at once, both ways.
	n.screenshots.Store(true)
	if s := shot("s2"); !bytes.HasPrefix(s.PNG, []byte("\x89PNG")) || s.Error != "" {
		t.Fatalf("screenshot with consent: %+v", s)
	}
	n.screenshots.Store(false)
	if s := shot("s3"); len(s.PNG) != 0 || s.Error != ScreenshotsOff {
		t.Fatalf("screenshot after consent was withdrawn: %+v", s)
	}
	// Tunnels. A service of the machine itself:
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(conn, conn); conn.Close() }()
		}
	}()
	machinePort := ln.Addr().(*net.TCPAddr).Port
	open := func(id string, o proto.TunnelOpen) proto.Envelope {
		t.Helper()
		c.Send(proto.MsgTunnelOpen, id, o)
		return c.Next(t, 15*time.Second, "answer to tunnel.open", func(e proto.Envelope) bool { return e.ID == id })
	}
	closeError := func(e proto.Envelope) string {
		var tc proto.TunnelClose
		json.Unmarshal(e.Payload, &tc)
		return tc.Error
	}
	// Without a job: the node's own localhost, refused by default.
	if e := open("t-local", proto.TunnelOpen{Port: machinePort}); e.Type != proto.MsgTunnelClose || !strings.Contains(closeError(e), "--allow-local-tunnels") {
		t.Fatalf("tunnel to the node's localhost without consent: %s %s", e.Type, e.Payload)
	}
	// With a job: only what the job itself listens on.
	probe, _ := net.Listen("tcp", "127.0.0.1:0")
	jobPort := probe.Addr().(*net.TCPAddr).Port
	probe.Close()
	c.Send(proto.MsgJobStart, "srv", proto.JobSpec{JobID: "srv", WorkspaceID: "ws", Toolchain: proto.ToolchainNone, Detach: true,
		Argv: []string{os.Args[0], "__test-echo", fmt.Sprint(jobPort)}})
	c.Next(t, 20*time.Second, "the job to listen", func(e proto.Envelope) bool {
		return e.Type == proto.MsgJobOutput && e.ID == "srv" && strings.Contains(decodeOut(e), "listening")
	})
	if e := open("t-other", proto.TunnelOpen{JobID: "srv", Port: machinePort}); e.Type != proto.MsgTunnelClose || !strings.Contains(closeError(e), "no process of the job listens on port") {
		t.Fatalf("a tunnel into a job reached another service of the machine: %s %s", e.Type, e.Payload)
	}
	if e := open("t-nojob", proto.TunnelOpen{JobID: "no-such-job", Port: machinePort}); e.Type != proto.MsgTunnelClose || closeError(e) == "" {
		t.Fatalf("tunnel into an unknown job: %s %s", e.Type, e.Payload)
	}
	if e := open("t-job", proto.TunnelOpen{JobID: "srv", Port: jobPort}); e.Type != proto.MsgTunnelOpened {
		t.Fatalf("tunnel to the job's own port: %s %s", e.Type, e.Payload)
	}
	c.Send(proto.MsgTunnelData, "t-job", proto.TunnelData{Data: []byte("through")})
	e := c.Next(t, 10*time.Second, "echo", func(e proto.Envelope) bool { return e.ID == "t-job" && e.Type == proto.MsgTunnelData })
	var td proto.TunnelData
	json.Unmarshal(e.Payload, &td)
	if string(td.Data) != "through" {
		t.Fatalf("echo %q", td.Data)
	}
	c.Send(proto.MsgTunnelClose, "t-job", proto.TunnelClose{})
	// Screens are answered by the helper, which asks the owner itself, and
	// not by whatever listens on that port.
	if e := open("t-noscreen", proto.TunnelOpen{Port: proto.ScreenPort}); e.Type != proto.MsgTunnelClose {
		t.Fatalf("a screen from a helper without any: %s", e.Type)
	}
	n.agent.cfg.ScreenDial = func(jobID string) (io.ReadWriteCloser, error) {
		if jobID != "srv" {
			return nil, errors.New("the owner said no")
		}
		return net.Dial("tcp", ln.Addr().String())
	}
	if e := open("t-screen", proto.TunnelOpen{JobID: "srv", Port: proto.ScreenPort}); e.Type != proto.MsgTunnelOpened {
		t.Fatalf("tunnel to a job's screen: %s %s", e.Type, e.Payload)
	}
	if e := open("t-ownscreen", proto.TunnelOpen{Port: proto.ScreenPort}); e.Type != proto.MsgTunnelClose || closeError(e) != "the owner said no" {
		t.Fatalf("refused screen: %s %s", e.Type, e.Payload)
	}
	// The owner allows local tunnels: now, and only now, the machine's
	// service is reachable, and only without naming a job.
	n.localTunnels.Store(true)
	if e := open("t-local2", proto.TunnelOpen{Port: machinePort}); e.Type != proto.MsgTunnelOpened {
		t.Fatalf("local tunnel with consent: %s %s", e.Type, e.Payload)
	}
	if e := open("t-other2", proto.TunnelOpen{JobID: "srv", Port: machinePort}); e.Type != proto.MsgTunnelClose {
		t.Fatalf("consent to local tunnels widened a job's tunnel: %s", e.Type)
	}
	c.Send(proto.MsgJobCancel, "srv", nil)
	c.Job(t, "srv", 20*time.Second)
}
