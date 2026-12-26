package agentapi_test

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/megakuul/galactus/internal/agentapi/agentapitest"
	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/proto"
)

func TestScreens(t *testing.T) {
	f := newFixture(t, workstation(), laptop())
	f.nodes.Script = func(j *agentapitest.Job) {
		j.Phase(proto.PhaseRunning, "")
		<-j.Canceled()
	}
	pathA, _ := f.open(t, "sA", "p1")
	pathB, _ := f.open(t, "sB", "p1")
	a, b := cl{pathA}, cl{pathB}
	start := func() {
		s := a.run(t, wire.RunRequest{Argv: []string{"game"}, Cwd: f.dir, Detach: true})
		s.next(t)
		s.next(t)
		s.conn.Close()
	}
	start()
	start()
	plain, game := f.nodes.AllJobs()[0].Job().ID, f.nodes.AllJobs()[1].Job().ID
	defer f.nodes.AllJobs()[0].Cancel()
	defer f.nodes.AllJobs()[1].Cancel()

	create := func(c cl, req wire.ScreenRequest) (wire.ScreenView, int, string) {
		t.Helper()
		var pv wire.ScreenView
		code, we, _ := c.call(t, "POST", wire.PathScreens, jsonBody(req), &pv)
		return pv, code, we.Message
	}
	if _, code, msg := create(a, wire.ScreenRequest{}); code != 400 || !strings.Contains(msg, "run --display") {
		t.Fatalf("no job with a display: %d %s", code, msg)
	}

	still := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/still.png" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, "\x89PNGgame")
	}))
	defer still.Close()
	f.nodes.Screens = func(job string) (io.ReadWriteCloser, error) {
		if job != game {
			return nil, io.ErrUnexpectedEOF
		}
		return net.Dial("tcp", still.Listener.Addr().String())
	}
	// Without --job: the one with a display, though two jobs run.
	pv, code, msg := create(a, wire.ScreenRequest{})
	if code != 200 || pv.JobID != game || pv.Port != proto.ScreenPort || pv.URL == "" || pv.Warning != "" {
		t.Fatalf("screen: %d %s %+v", code, msg, pv)
	}
	if _, code, msg := create(a, wire.ScreenRequest{Job: plain}); code != 400 || !strings.Contains(msg, "shows no screen") {
		t.Fatalf("a job without a display: %d %s", code, msg)
	}
	if _, code, _ := create(b, wire.ScreenRequest{Job: game}); code != 404 {
		t.Fatalf("another session's job: %d", code)
	}
	// No port of a job, whatever is asked for (D159).
	if code, _, _ := a.call(t, "POST", wire.PathScreens, jsonBody(map[string]any{"job": game, "port": 3000}), &pv); code == 200 && pv.Port != proto.ScreenPort {
		t.Fatalf("a port was opened: %+v", pv)
	}

	if code, _, raw := a.call(t, "GET", wire.PathScreenshot+"?job="+game, nil, nil); code != 200 || string(raw) != "\x89PNGgame" {
		t.Fatalf("picture of the job's display: %d %q", code, raw)
	}
	if code, _, _ := a.call(t, "GET", wire.PathScreenshot+"?job="+plain, nil, nil); code != http.StatusBadGateway {
		t.Fatalf("picture of a job without a display: %d", code)
	}
	if code, _, _ := b.call(t, "GET", wire.PathScreenshot+"?job="+game, nil, nil); code != 404 {
		t.Fatalf("picture of another session's job: %d", code)
	}

	// A machine's own screen: only with its owner's word, and only where the
	// session works.
	ws := workstation()
	for _, l := range []proto.LiveScreen{"", proto.LiveScreenOff} {
		ws.Capabilities.LiveScreen, ws.Capabilities.Screenshots = l, "on"
		f.nodes.SetNode(ws)
		if _, code, _ := create(a, wire.ScreenRequest{Node: "workstation"}); code != http.StatusForbidden {
			t.Fatalf("real screen with %q: %d", l, code)
		}
	}
	ws.Capabilities.LiveScreen = proto.LiveScreenView
	f.nodes.SetNode(ws)
	if pv, code, msg := create(a, wire.ScreenRequest{Node: "workstation"}); code != 200 || pv.JobID != "" || pv.Port != proto.ScreenPort {
		t.Fatalf("allowed real screen: %d %s %+v", code, msg, pv)
	}
	if _, code, msg := create(b, wire.ScreenRequest{Node: "workstation"}); code != http.StatusForbidden || !strings.Contains(msg, "has not run a job there") {
		t.Fatalf("real screen of a machine the session does not use: %d %s", code, msg)
	}

	// Closing takes the link away, and only from the session it belongs to.
	path := strings.Replace(wire.PathScreen, "{id}", pv.ID, 1)
	if code, _, _ := b.call(t, "DELETE", path, nil, nil); code != 404 {
		t.Fatalf("closing another session's screen: %d", code)
	}
	if code, _, _ := a.call(t, "DELETE", path, nil, nil); code != 200 {
		t.Fatalf("closing: %d", code)
	}
	if code, _, _ := a.call(t, "DELETE", path, nil, nil); code != 404 {
		t.Fatalf("closing twice: %d", code)
	}
}
