package nodes

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// scriptSocket is a node connection that delivers a fixed list of frames and
// then ends, and swallows what is written to it.
type scriptSocket struct {
	frames [][]byte
	next   int
	*nullSocket
}

func (s *scriptSocket) Reader(context.Context) (websocket.MessageType, io.Reader, error) {
	if s.next >= len(s.frames) {
		return 0, nil, io.EOF
	}
	s.next++
	return websocket.MessageText, bytes.NewReader(s.frames[s.next-1]), nil
}

// hostileHub is a hub with one authenticated node, two jobs on it (the
// handle of the first is never read, the second has a reader and a follower)
// and an open tunnel nobody reads: everything a node can write into.
type hostileHub struct {
	*bareHub
	tb      testing.TB
	unread  core.JobHandle
	drained core.JobHandle
	tunnel  io.ReadWriteCloser
	tunID   string
	goBase  int
}

const (
	hostileLogBytes    = 64 << 10
	hostileBufferBytes = 16 << 10
)

func newHostileHub(tb testing.TB) *hostileHub {
	goBase := runtime.NumGoroutine()
	h := &hostileHub{tb: tb, goBase: goBase, bareHub: newBareHub(tb, func(s *Service) {
		// Small caps so that a small input reaches them; long waits so
		// that nothing ends by a timer in the middle of an input.
		s.JobLogBytes = hostileLogBytes
		s.JobLogDirBytes = 4 * hostileLogBytes
		s.outputBufferBytes = hostileBufferBytes
		s.tunnelBufferBytes = hostileBufferBytes
		s.stallWait = 0
		s.DetailInterval = 0
		s.pruneEvery = 0
		s.ReconnectGrace = time.Hour
		s.ReattachSettle = time.Hour
		s.cancelGrace = time.Hour
		s.helloTimeout = time.Second
	})}
	h.unread = h.run(tb, basicReq())
	req := basicReq()
	req.Detach = true
	h.drained = h.run(tb, req)
	go func() {
		for range h.drained.Output() {
		}
	}()
	if follow, err := h.svc.Output(context.Background(), h.drained.Job().ID, true); err == nil {
		go func() {
			for range follow {
			}
		}()
	}
	dialed := make(chan io.ReadWriteCloser, 1)
	go func() {
		conn, err := h.svc.Dial(context.Background(), h.ns.node.ID, "", 8080)
		if err != nil {
			tb.Errorf("Dial: %v", err)
		}
		dialed <- conn
	}()
	deadline := time.Now().Add(wait)
	for h.tunID == "" {
		h.c.tmu.Lock()
		for id := range h.c.tunnels {
			h.tunID = id
		}
		h.c.tmu.Unlock()
		if time.Now().After(deadline) {
			tb.Fatal("tunnel was not registered")
		}
		runtime.Gosched()
	}
	h.c.handleFrame(mustEnvelope(proto.MsgTunnelOpened, h.tunID, nil))
	h.tunnel = <-dialed
	return h
}

// play feeds the node's side of one or more connections to the hub. The
// first list arrives on the connection the jobs were started on; every
// further list is a reconnect and must start with a hello to get anywhere.
func (h *hostileHub) play(connections ...[][]byte) {
	for i, frames := range connections {
		if i == 0 {
			h.sock.frames = frames
			reason := h.c.readLoop()
			h.svc.dropConn(h.c, reason)
			h.c.cancel()
			continue
		}
		h.svc.serveNode(h.ns.node.ID, &scriptSocket{frames: frames, nullSocket: newNullSocket()})
	}
}

// check asserts what must hold whatever the node sent, and shuts down.
func (h *hostileHub) check() {
	tb, s := h.tb, h.svc
	// Nothing the node sends may create or remove jobs or nodes.
	h.store.mu.Lock()
	jobs, nodes := len(h.store.jobs), len(h.store.nodes)
	h.store.mu.Unlock()
	s.mu.Lock()
	open, recent, known := len(s.jobs), len(s.recent), len(s.nodes)
	node := h.ns.node
	s.mu.Unlock()
	if jobs != 2 || open+recent > 2 || known != 1 || nodes > 1 {
		tb.Fatalf("%d job records, %d open and %d recent jobs, %d nodes (%d stored)", jobs, open, recent, known, nodes)
	}
	// What the hub keeps of a node's reports stays small.
	if raw, _ := json.Marshal(node); len(raw) > 2*maxReportBytes {
		tb.Fatalf("node record is %d bytes", len(raw))
	}
	// Memory: an unread handle and an unread tunnel hold at most their
	// buffer and one message.
	for _, handle := range []core.JobHandle{h.unread, h.drained} {
		j := handle.(*job)
		j.q.mu.Lock()
		held, items := j.q.bytes, len(j.q.items)
		j.q.mu.Unlock()
		if held > hostileBufferBytes+maxMessageBytes || items > hostileBufferBytes+2 {
			tb.Fatalf("job queue holds %d bytes in %d messages", held, items)
		}
		if rec := handle.Job(); len(rec.Detail) > maxDetailBytes+8 || (rec.Exit != nil && len(rec.Exit.Error) > maxExitErrorBytes+8) {
			tb.Fatalf("job record carries %d bytes of detail", len(rec.Detail))
		}
	}
	if t, ok := h.tunnel.(*tunnel); ok {
		t.mu.Lock()
		size := t.size
		t.mu.Unlock()
		if size > hostileBufferBytes {
			tb.Fatalf("tunnel buffers %d bytes, cap %d", size, hostileBufferBytes)
		}
	}

	if h.tunnel != nil {
		h.tunnel.Close()
	}
	s.Close()
	for _, handle := range []core.JobHandle{h.unread, h.drained} {
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		if _, err := handle.Wait(ctx); err != nil {
			// A detached job the node had started is kept for the next
			// process: its handle ends without the job ending.
			if rec := handle.Job(); !survivesRestart(rec) || ctx.Err() != nil {
				tb.Fatalf("job did not end with the service: %v", err)
			}
		}
		cancel()
	}
	for range h.unread.Output() {
	}

	// Disk: only the logs of the two jobs, under the job log directory,
	// within the cap (a record may overshoot a file by its own size).
	ids := map[string]bool{h.unread.Job().ID: true, h.drained.Job().ID: true}
	root := s.cfg.DataDir
	var total int64
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		dir, name := filepath.Split(rel)
		id, _, _ := strings.Cut(name, ".")
		if dir != "joblogs/" || !ids[id] {
			return fmt.Errorf("unexpected file %s", rel)
		}
		total += info.Size()
		return nil
	})
	if err != nil {
		tb.Fatal(err)
	}
	if limit := int64(2*hostileLogBytes + 4*(maxDetailBytes+hostileBufferBytes)); total > limit {
		tb.Fatalf("job logs take %d bytes, cap %d", total, limit)
	}

	// Goroutines: none left behind.
	deadline := time.Now().Add(wait)
	for runtime.NumGoroutine() > h.goBase+2 {
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<16)
			tb.Fatalf("%d goroutines left, %d before:\n%s", runtime.NumGoroutine(), h.goBase, buf[:runtime.Stack(buf, true)])
		}
		time.Sleep(time.Millisecond)
	}
}

// fuzzScript turns fuzz input into connections: one frame per line, a line
// of only "~" starts a new connection. $J1 and $J2 stand for the IDs of the
// two jobs, $T for the tunnel.
func (h *hostileHub) fuzzScript(data []byte) [][][]byte {
	repl := strings.NewReplacer("$J1", h.unread.Job().ID, "$J2", h.drained.Job().ID, "$T", h.tunID)
	conns := [][][]byte{nil}
	for _, line := range strings.Split(string(data), "\n") {
		if line == "~" {
			conns = append(conns, nil)
			continue
		}
		conns[len(conns)-1] = append(conns[len(conns)-1], []byte(repl.Replace(line)))
	}
	return conns
}

var fuzzSeeds = []string{
	// An ordinary life of a job.
	`{"type":"job.state","id":"$J1","payload":{"phase":"syncing"}}
{"type":"job.state","id":"$J1","payload":{"phase":"running","detail":"x"}}
{"type":"job.output","id":"$J1","payload":{"stream":"stdout","seq":1,"data":"aGVsbG8="}}
{"type":"job.output","id":"$J1","payload":{"stream":"stderr","seq":3,"data":"d29ybGQ="}}
{"type":"job.exit","id":"$J1","payload":{"exit_code":1,"reason":"oom","error":"killed"}}
{"type":"job.exit","id":"$J1","payload":{"exit_code":0}}
{"type":"job.output","id":"$J1","payload":{"stream":"stdout","seq":4,"data":"bGF0ZQ=="}}`,
	// Reports.
	`{"type":"load","payload":{"cpu_percent":50,"job_cores":1.5,"running_jobs":2,"on_battery":true,"gpus":[{"util_percent":1}]}}
{"type":"capabilities","payload":{"hostname":"h","os":"linux","arch":"amd64","cpu":{"threads":-4,"flags":["avx2"]},"memory_bytes":1,"gpus":[{"vendor":"nvidia","apis":{"cuda":"12"}}]}}
{"type":"capabilities","payload":{"os":"windows","cpu":{"threads":4611686018427387904}}}
{"type":"something.new","id":"x","payload":[1,2,3]}`,
	// Tunnel and screenshot traffic.
	`{"type":"tunnel.data","id":"$T","payload":{"data":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=="}}
{"type":"tunnel.window","id":"$T","payload":{"bytes":2147483647}}
{"type":"tunnel.window","id":"$T","payload":{"bytes":-5}}
{"type":"tunnel.opened","id":"$T"}
{"type":"tunnel.close","id":"$T","payload":{"error":"refused"}}
{"type":"tunnel.data","id":"nope","payload":{"data":"AA=="}}
{"type":"screenshot.result","id":"nope","payload":{"png":"AA=="}}`,
	// Unknown jobs, odd IDs, odd shapes.
	`{"type":"job.output","id":"../../../etc/passwd","payload":{"stream":"stdout","seq":1,"data":"eA=="}}
{"type":"job.output","id":"unknown1","payload":{"stream":"../x","seq":18446744073709551615,"data":""}}
{"type":"job.state","id":"","payload":{"phase":"running"}}
{"type":"job.exit","id":"$J2","payload":"not an object"}
{"type":"job.output","id":"$J2","payload":{"stream":"stdout","seq":0,"data":null}}
{"type":"job.output","id":"$J2","payload":{"data":"!!!","seq":2,"stream":"stdout"}}
{"type":"job.output" , "id":"$J2","payload":{"stream":"stdout","seq":2,"data":"eA=="}}`,
	// A reconnect that lists one job, an unknown one and junk; then a bad hello.
	`{"type":"job.state","id":"$J2","payload":{"phase":"queued","detail":"node is paused"}}
~
{"type":"hello","payload":{"protocol":1,"helper_version":"f","jobs":["$J2","ghost","../x",""],"capabilities":{"os":"linux","arch":"amd64","cpu":{"threads":8},"memory_bytes":8589934592}}}
{"type":"job.output","id":"$J1","payload":{"stream":"stdout","seq":9,"data":"eA=="}}
{"type":"job.output","id":"ghost","payload":{"stream":"stdout","seq":1,"data":"eA=="}}
{"type":"job.exit","id":"ghost","payload":{"reason":"cancelled"}}
~
{"type":"hello","payload":{"protocol":2}}
~
{"type":"load"}
~
{"type":"hello","payload":{"protocol":1,"jobs":[]}}
not json at all
{"type":"job.exit","id":"$J2","payload":{}}`,
}

// FuzzNodeMessages feeds arbitrary frame sequences from an enrolled,
// connected node into the hub. Whatever a buggy or malicious helper sends, it
// must not crash galactusd, make it hold memory without bound, leave
// goroutines behind, create or end anything but its own jobs, or write
// outside the job log directory.
//
//	nix develop -c go test ./internal/nodes -run xxx -fuzz FuzzNodeMessages -fuzztime 3m -fuzzminimizetime 5x
//
// The hub runs goroutines, so the coverage of one input varies from run to
// run; without the bound on minimizing, the fuzzer spends its time trying to
// minimize inputs that only looked new (about 60 inputs per second instead
// of thousands).
func FuzzNodeMessages(f *testing.F) {
	for _, seed := range fuzzSeeds {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		h := newHostileHub(t)
		h.play(h.fuzzScript(data)...)
		h.check()
	})
}

// FuzzFrameCodec checks the direct decoders of codec.go against
// encoding/json: whenever they accept a frame, the general decoder must
// accept it too and yield the same message.
func FuzzFrameCodec(f *testing.F) {
	for _, seed := range []string{
		`{"type":"job.output","id":"abc","payload":{"stream":"stdout","seq":1,"data":"aGVsbG8="}}`,
		`{"type":"job.output","id":"abc","payload":{"stream":"stderr","seq":18446744073709551615,"data":""}}`,
		`{"type":"job.output","id":"abc","payload":{"stream":"stdout","seq":01,"data":"aGVsbG8="}}`,
		`{"type":"job.output","id":"abc","payload":{"stream":"stdout","seq":1,"data":"aGVs\nbG8="}}`,
		`{"type":"job.output","id":"abc","payload":{"stream":"stdout","seq":1,"data":"aGVsbG8"}}`,
		`{"type":"job.output","id":"abc","payload":{"stream":"stdout","seq":1,"data":"aGVsbA=="}}x`,
		`{"type":"tunnel.data","id":"abc","payload":{"data":"aGVsbG8="}}`,
		`{"type":"tunnel.data","id":"a\"c","payload":{"data":"aGk="}}`,
		`{"type":"tunnel.data","id":"abc","payload":{"data":"a==="}}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var env proto.Envelope
		jsonErr := json.Unmarshal(data, &env)
		if id, o, ok := parseOutputFrame(data); ok {
			var want proto.JobOutput
			if jsonErr != nil || json.Unmarshal(env.Payload, &want) != nil {
				t.Fatalf("direct decoder accepted what encoding/json rejects: %q", data)
			}
			if env.Type != proto.MsgJobOutput || env.ID != id || want.Stream != o.Stream || want.Seq != o.Seq ||
				!bytes.Equal(want.Data, o.Data) || (want.Data == nil) != (o.Data == nil) {
				t.Fatalf("direct decoder read %q as %q %+v, encoding/json as %q %+v", data, id, o, env.ID, want)
			}
		}
		if id, d, ok := parseTunnelFrame(data); ok {
			var want proto.TunnelData
			if jsonErr != nil || json.Unmarshal(env.Payload, &want) != nil {
				t.Fatalf("direct decoder accepted what encoding/json rejects: %q", data)
			}
			if env.Type != proto.MsgTunnelData || env.ID != id || !bytes.Equal(want.Data, d) || (want.Data == nil) != (d == nil) {
				t.Fatalf("direct decoder read %q as %q %x, encoding/json as %q %x", data, id, d, env.ID, want.Data)
			}
		}
	})
}

// The direct encoder writes what encoding/json writes.
func TestEncodeEnvelopeMatchesJSON(t *testing.T) {
	for _, tc := range []struct {
		t       proto.MsgType
		id      string
		payload any
	}{
		{proto.MsgJobCancel, "job1", nil},
		{proto.MsgScreenshot, "", nil},
		{proto.MsgTunnelData, "t1", proto.TunnelData{Data: []byte("hello")}},
		{proto.MsgTunnelData, "t1", proto.TunnelData{}},
		{proto.MsgTunnelData, "t1", proto.TunnelData{Data: []byte{}}},
		{proto.MsgJobStdin, "j", proto.JobInput{Data: []byte("x"), EOF: true}},
		{proto.MsgJobStdin, "j", proto.JobInput{}},
		{proto.MsgJobOutput, "j", proto.JobOutput{Stream: "stdout", Seq: 7, Data: []byte{0, 1, 2, 255}}},
		{proto.MsgJobOutput, "j", proto.JobOutput{Stream: "a\"b<", Seq: 1}},
		{proto.MsgJobOutput, `j"<&>` + "\n\u00e9", proto.JobOutput{Stream: "stdout"}},
		{proto.MsgLimits, "", proto.Limits{Cores: 1.5, Paused: true}},
		{proto.MsgJobStart, "j", proto.JobSpec{JobID: "j", Argv: []string{"a<b", "c&d"}, Env: map[string]string{"K": "v"}}},
		{proto.MsgTunnelWindow, "t", proto.TunnelWindow{Bytes: 5}},
		{proto.MsgJobResize, "j", proto.JobResize{Cols: 80, Rows: 24}},
	} {
		got, err := encodeEnvelope(tc.t, tc.id, tc.payload)
		want, werr := encodeEnvelopeJSON(tc.t, tc.id, tc.payload)
		if err != nil || werr != nil || string(got) != string(want) {
			t.Errorf("%s %q %+v:\n got %s (%v)\nwant %s (%v)", tc.t, tc.id, tc.payload, got, err, want, werr)
		}
	}
}

// A hostile node at volume, which the fuzzer cannot produce: floods that
// would grow memory, goroutines or the disk without bound if anything were
// unbounded. hostileHub.check holds the bounds.
func TestHostileNodeIsBounded(t *testing.T) {
	big := strings.Repeat("x", 64<<10)
	flood := func(n int, frame func(i int) []byte) [][]byte {
		out := make([][]byte, n)
		for i := range out {
			out[i] = frame(i)
		}
		return out
	}
	for name, frames := range map[string]func(h *hostileHub) [][]byte{
		"state updates to an unread handle": func(h *hostileHub) [][]byte {
			return flood(20000, func(i int) []byte {
				return mustEnvelope(proto.MsgJobState, h.unread.Job().ID, proto.JobStateUpdate{Phase: proto.PhaseRunning, Detail: big[:2000+i%100], Notice: i%2 == 0})
			})
		},
		"oversized details and errors": func(h *hostileHub) [][]byte {
			return [][]byte{
				mustEnvelope(proto.MsgJobState, h.unread.Job().ID, proto.JobStateUpdate{Phase: proto.PhaseQueued, Detail: big}),
				mustEnvelope(proto.MsgJobExit, h.drained.Job().ID, proto.JobExit{Error: big + big, Reason: big}),
			}
		},
		"empty output chunks": func(h *hostileHub) [][]byte {
			return flood(50000, func(i int) []byte {
				return mustEnvelope(proto.MsgJobOutput, h.unread.Job().ID, proto.JobOutput{Stream: "stdout", Seq: uint64(i + 1), Data: []byte{}})
			})
		},
		"output with gaps": func(h *hostileHub) [][]byte {
			return flood(50000, func(i int) []byte {
				return mustEnvelope(proto.MsgJobOutput, h.unread.Job().ID, proto.JobOutput{Stream: "stdout", Seq: uint64(2*i + 2), Data: []byte("x")})
			})
		},
		"output beyond the log cap": func(h *hostileHub) [][]byte {
			return flood(400, func(i int) []byte {
				return mustEnvelope(proto.MsgJobOutput, h.drained.Job().ID, proto.JobOutput{Stream: "stdout", Seq: uint64(i + 1), Data: []byte(big[:8<<10])})
			})
		},
		"unknown jobs": func(h *hostileHub) [][]byte {
			return flood(50000, func(i int) []byte {
				return mustEnvelope(proto.MsgJobOutput, fmt.Sprint("ghost", i), proto.JobOutput{Stream: "stdout", Seq: 1, Data: []byte("x")})
			})
		},
		"huge IDs": func(h *hostileHub) [][]byte {
			return flood(2000, func(i int) []byte {
				return mustEnvelope(proto.MsgJobState, fmt.Sprint(big, i), proto.JobStateUpdate{Phase: proto.PhaseRunning})
			})
		},
		"tunnel data beyond the window": func(h *hostileHub) [][]byte {
			return flood(2000, func(i int) []byte {
				return mustEnvelope(proto.MsgTunnelData, h.tunID, proto.TunnelData{Data: []byte(big[:1024])})
			})
		},
		"reports": func(h *hostileHub) [][]byte {
			caps := soakCaps()
			caps.Notes = []string{strings.Repeat(big, 20)} // above maxReportBytes
			frames := flood(5000, func(i int) []byte {
				return mustEnvelope(proto.MsgLoad, "", proto.Load{RunningJobs: i, GPUs: make([]proto.GPULoad, 100)})
			})
			return append(frames, mustEnvelope(proto.MsgCapabilities, "", caps))
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHostileHub(t)
			h.play(frames(h))
			h.check()
		})
	}
	// A hello that lists more jobs than a node can run is refused.
	t.Run("hello with too many jobs", func(t *testing.T) {
		h := newHostileHub(t)
		jobs := make([]string, maxHelloJobs+1)
		for i := range jobs {
			jobs[i] = fmt.Sprint("ghost", i)
		}
		h.play(nil, [][]byte{mustEnvelope(proto.MsgHello, "", proto.Hello{Protocol: proto.Version, Jobs: jobs, Capabilities: soakCaps()})})
		h.svc.mu.Lock()
		online := h.ns.conn != nil
		h.svc.mu.Unlock()
		if online {
			t.Fatal("the hello was accepted")
		}
		h.check()
	})
}
