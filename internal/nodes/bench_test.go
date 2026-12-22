package nodes

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// nullSocket is a node connection that sends nothing and swallows what is
// written to it.
type nullSocket struct {
	closed chan struct{}
	once   sync.Once
}

func newNullSocket() *nullSocket { return &nullSocket{closed: make(chan struct{})} }

func (s *nullSocket) Reader(ctx context.Context) (websocket.MessageType, io.Reader, error) {
	select {
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	case <-s.closed:
		return 0, nil, io.EOF
	}
}
func (s *nullSocket) Write(context.Context, websocket.MessageType, []byte) error { return nil }
func (s *nullSocket) Ping(context.Context) error                                 { return nil }
func (s *nullSocket) Close(websocket.StatusCode, string) error                   { return s.CloseNow() }
func (s *nullSocket) CloseNow() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

// bareHub is a Service with one connected node that has no network under
// it: frames are handed to the connection directly. The benchmarks and the
// fuzz target use it to exercise exactly the hub's own code.
type bareHub struct {
	svc   *Service
	store *memStore
	ns    *nodeState
	c     *conn
	sock  *scriptSocket // of c; delivers nothing until it is given frames
}

func newBareHub(tb testing.TB, tune func(*Service)) *bareHub {
	tb.Helper()
	cfg := config.Default()
	cfg.DataDir = tb.TempDir()
	store := newMemStore()
	svc, err := New(cfg, store, discardBus{})
	if err != nil {
		tb.Fatal(err)
	}
	svc.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	if tune != nil {
		tune(svc)
	}
	tb.Cleanup(func() { svc.Close() })
	n := core.Node{ID: "node-1", Name: "bare", Capabilities: soakCaps()}
	ns := newNodeState(n, "serial")
	svc.mu.Lock()
	svc.nodes[n.ID] = ns
	svc.mu.Unlock()
	h := &bareHub{svc: svc, store: store, ns: ns}
	h.connect()
	return h
}

// connect registers a connection for the node the way serveNode does after
// the hello, without a read loop.
func (h *bareHub) connect() *conn {
	ctx, cancel := context.WithCancel(h.svc.bg)
	h.sock = &scriptSocket{nullSocket: newNullSocket()}
	c := &conn{
		s: h.svc, nodeID: h.ns.node.ID, nodeName: h.ns.node.Name, ns: h.ns, ws: h.sock, ctx: ctx, cancel: cancel,
		async:   make(chan []byte, asyncSendBacklog),
		orphans: map[string]bool{},
		tunnels: map[string]*tunnel{},
		shots:   map[string]chan proto.Screenshot{},
	}
	go c.asyncLoop()
	h.svc.mu.Lock()
	h.ns.conn = c
	h.ns.node.Online = true
	h.svc.mu.Unlock()
	h.c = c
	h.svc.kick()
	return c
}

// run starts a job on the node and returns its handle.
func (h *bareHub) run(tb testing.TB, req core.JobRequest) core.JobHandle {
	tb.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	handle, err := h.svc.Run(ctx, req)
	if err != nil {
		tb.Fatal(err)
	}
	return handle
}

// binaryOutputFrame is the frame proposed in the report for job output: one
// WebSocket binary message of
//
//	kind (1) | stream (1) | seq (8, big endian) | id length (1) | id | data
//
// It exists here only to measure what the JSON and base64 framing costs.
func binaryOutputFrame(id string, o proto.JobOutput) []byte {
	b := make([]byte, 0, 11+len(id)+len(o.Data))
	stream := byte(1)
	if o.Stream == "stderr" {
		stream = 2
	}
	b = append(b, 1, stream)
	b = binary.BigEndian.AppendUint64(b, o.Seq)
	b = append(b, byte(len(id)))
	b = append(b, id...)
	return append(b, o.Data...)
}

func parseBinaryOutputFrame(b []byte) (id string, o proto.JobOutput, ok bool) {
	if len(b) < 11 || b[0] != 1 || len(b) < 11+int(b[10]) {
		return "", o, false
	}
	o.Stream = "stdout"
	if b[1] == 2 {
		o.Stream = "stderr"
	}
	o.Seq = binary.BigEndian.Uint64(b[2:10])
	id = string(b[11 : 11+int(b[10])])
	// Copied: the read buffer is reused for the next frame.
	o.Data = append([]byte(nil), b[11+int(b[10]):]...)
	return id, o, true
}

// BenchmarkOutputFrame measures the hub's own cost per chunk of job output,
// from the bytes of the frame to the stored log and the handle's queue,
// without TLS and sockets:
//
//	json    the general decoder (encoding/json), as before the fast path
//	fast    the direct decoder of codec.go
//	binary  the proposed binary frame, which needs no base64
//	decode  only the decoding of the three, without log and queue
func BenchmarkOutputFrame(b *testing.B) {
	for _, size := range []int{1 << 10, 32 << 10} {
		for _, mode := range []string{"json", "fast", "binary", "decode-json", "decode-fast", "decode-binary"} {
			b.Run(fmt.Sprintf("%s/%dKiB", mode, size>>10), func(b *testing.B) {
				h := newBareHub(b, func(s *Service) { s.JobLogBytes = 64 << 20 })
				handle := h.run(b, basicReq())
				go func() {
					for range handle.Output() {
					}
				}()
				j := handle.(*job)
				const n = 512
				frames := make([][]byte, n)
				for i := range frames {
					o := proto.JobOutput{Stream: "stdout", Seq: uint64(i + 1), Data: soakChunk(uint64(i+1), size)}
					if mode == "binary" || mode == "decode-binary" {
						frames[i] = binaryOutputFrame(j.id, o)
					} else {
						frames[i], _ = encodeEnvelopeJSON(proto.MsgJobOutput, j.id, o)
					}
				}
				b.SetBytes(int64(size))
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					k := i % n
					if k == 0 {
						j.omu.Lock()
						j.lastSeq = 0
						j.omu.Unlock()
					}
					switch mode {
					case "json":
						h.c.handleFrameJSON(frames[k])
					case "fast":
						h.c.handleFrame(frames[k])
					case "binary":
						id, o, _ := parseBinaryOutputFrame(frames[k])
						if j := h.c.jobFor(id, true); j != nil {
							h.svc.onJobOutput(h.ns, j, o)
						}
					case "decode-json":
						var env proto.Envelope
						var o proto.JobOutput
						if jsonUnmarshal(frames[k], &env) != nil || jsonUnmarshal(env.Payload, &o) != nil || len(o.Data) != size {
							b.Fatal("decode failed")
						}
					case "decode-fast":
						if _, o, ok := parseOutputFrame(frames[k]); !ok || len(o.Data) != size {
							b.Fatal("decode failed")
						}
					case "decode-binary":
						if _, o, ok := parseBinaryOutputFrame(frames[k]); !ok || len(o.Data) != size {
							b.Fatal("decode failed")
						}
					}
				}
				b.StopTimer()
				h.c.handleFrame(mustEnvelope(proto.MsgJobExit, j.id, proto.JobExit{}))
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				handle.Wait(ctx)
			})
		}
	}
}

// BenchmarkEncodeData measures writing a tunnel.data frame of 32 KiB, the
// largest the hub sends: with encoding/json as before, directly as now, and
// as the proposed binary frame.
func BenchmarkEncodeData(b *testing.B) {
	data := soakChunk(1, tunnelChunk)
	id := core.NewID()
	for _, mode := range []string{"json", "fast", "binary"} {
		b.Run(mode, func(b *testing.B) {
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				switch mode {
				case "json":
					encodeEnvelopeJSON(proto.MsgTunnelData, id, proto.TunnelData{Data: data})
				case "fast":
					encodeEnvelope(proto.MsgTunnelData, id, proto.TunnelData{Data: data})
				case "binary":
					binaryOutputFrame(id, proto.JobOutput{Data: data})
				}
			}
		})
	}
}

// BenchmarkSchedule measures one scheduling pass over a long queue when
// nothing can be placed, which is what most passes are.
func BenchmarkSchedule(b *testing.B) {
	for _, queued := range []int{100, 2000} {
		b.Run(fmt.Sprint(queued), func(b *testing.B) {
			h := newBareHub(b, nil)
			s := h.svc
			s.mu.Lock()
			defer s.mu.Unlock()
			for i := 0; i < 30; i++ {
				n := core.Node{ID: fmt.Sprint("id-", i), Name: fmt.Sprint("n", i), Online: true, Capabilities: soakCaps()}
				ns := newNodeState(n, "")
				ns.conn = &conn{s: s, nodeID: n.ID, ws: newNullSocket(), cancel: func() {}}
				s.nodes[n.ID] = ns
			}
			for i := 0; i < queued+124; i++ {
				queueJob(s, fmt.Sprint("s", i%20), 0, core.JobNeeds{})
			}
			s.scheduleLocked() // fills the nodes
			if len(s.queue) != queued {
				b.Fatalf("%d queued, want %d", len(s.queue), queued)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				s.scheduleLocked()
			}
		})
	}
}
