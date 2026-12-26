package nodes

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/megakuul/galactus/internal/proto"
)

// A connection that has not said hello gets no room for large messages, and
// one that has does.
func TestLargeMessageBeforeHello(t *testing.T) {
	r := newRig(t, nil)
	n := r.enrol("laptop")
	ws, err := n.dial()
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	// The control plane hangs up in the middle of it, so writing may fail.
	_ = ws.Write(ctx, websocket.MessageText, []byte(`{"type":"hello","payload":{"helper_version":"`+strings.Repeat("x", 8<<20)+`"}}`))
	if _, _, err := ws.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("got %v, want the connection closed", err)
	} else if got := websocket.CloseStatus(err); got != -1 && got != websocket.StatusMessageTooBig {
		t.Fatalf("closed with %v, want too big", got)
	}

	n.connect(testCaps())
	n.send("a-later-version", "", strings.Repeat("x", 8<<20))
	n.send(proto.MsgLoad, "", proto.Load{CPUPercent: 42})
	eventually(t, func() bool {
		got, err := r.svc.Get(context.Background(), n.id)
		return err == nil && got.Online && got.Load.CPUPercent == 42
	})
}

// Connections that never say hello push out each other, not the helper.
func TestHandshakesPerNode(t *testing.T) {
	r := newRig(t, func(s *Service) { s.helloTimeout = time.Minute })
	n := r.enrol("laptop")
	other := r.enrol("desktop")
	pending := func(id string) int {
		r.svc.hsmu.Lock()
		defer r.svc.hsmu.Unlock()
		return len(r.svc.handshakes[id])
	}
	quiet, err := other.dial()
	if err != nil {
		t.Fatal(err)
	}
	defer quiet.CloseNow()
	var conns []*websocket.Conn
	for i := range maxHandshakes + 3 {
		ws, err := n.dial()
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()
		conns = append(conns, ws)
		eventually(t, func() bool { return pending(n.id) == min(i+1, maxHandshakes) })
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	for _, ws := range conns[:3] {
		if _, _, err := ws.Read(ctx); err == nil || ctx.Err() != nil {
			t.Fatalf("an old connection is still open: %v", err)
		}
	}
	if got := pending(other.id); got != 1 {
		t.Errorf("another node has %d connections waiting, want its one", got)
	}
	n.connect(testCaps())
	for _, ws := range conns {
		ws.CloseNow()
	}
	eventually(t, func() bool { return pending(n.id) == 0 })
	if got, _ := r.svc.Get(context.Background(), n.id); !got.Online {
		t.Error("the node went offline with them")
	}
}

func TestOversizedPhase(t *testing.T) {
	h := newBareHub(t, nil)
	job := h.run(t, basicReq())
	id := job.Job().ID
	for _, phase := range []string{strings.Repeat("p", 1<<20), "warming"} {
		h.c.handleFrame(mustEnvelope(proto.MsgJobState, id, proto.JobStateUpdate{Phase: proto.JobPhase(phase)}))
	}
	timeout := time.After(wait)
	long := false
	for {
		select {
		case m := <-job.Output():
			if m.State == nil {
				continue
			}
			if n := len(m.State.Phase); n > maxPhaseBytes+len("…") {
				t.Fatalf("a phase of %d bytes was kept", n)
			}
			long = long || strings.HasPrefix(string(m.State.Phase), "ppp")
			// A newer helper's phase still arrives.
			if m.State.Phase == "warming" {
				if !long {
					t.Error("the long phase was dropped, not shortened")
				}
				if a, b := stateSize(proto.JobStateUpdate{}), stateSize(*m.State); b != a+len("warming") {
					t.Errorf("counts for %d bytes, an empty one for %d", b, a)
				}
				return
			}
		case <-timeout:
			t.Fatal("the phases did not arrive")
		}
	}
}
