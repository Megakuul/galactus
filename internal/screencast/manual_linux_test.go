package screencast

import (
	"net"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"
)

// TestServeManually is for looking at a stream with one's own eyes and for
// the measurements of the spike: it runs a virtual display with the test
// client in it and serves the stream until the time is up.
//
//	GALACTUS_SCREENCAST_SERVE=127.0.0.1:8765 go test -run TestServeManually -timeout 0 ./internal/screencast/
//
// Further variables: _MODE=full (a full-screen animation instead of a
// desktop), _ENCODER, _FPS, _KIND (sway, xvfb), _SECONDS (default 600).
// With _WAYLAND=<socket> it streams that compositor as it is instead, the
// way the node's own session is streamed (view only unless _INPUT=1).
func TestServeManually(t *testing.T) {
	addr := os.Getenv("GALACTUS_SCREENCAST_SERVE")
	if addr == "" {
		t.Skip("set GALACTUS_SCREENCAST_SERVE=host:port to run")
	}
	env := func(name string) string { return os.Getenv("GALACTUS_SCREENCAST_SERVE_" + name) }
	fps, _ := strconv.Atoi(env("FPS"))
	o := Options{Encoder: env("ENCODER"), FPS: fps}
	if sock := env("WAYLAND"); sock != "" {
		o.AllowSession, o.WaylandDisplay, o.AllowSessionInput = true, sock, env("INPUT") == "1"
	} else {
		d := newDisplay(t, DisplayOptions{Kind: env("KIND"), Log: os.Stderr})
		t.Logf("display: %s, %s, env %v", d.Kind, d.Renderer, d.Env())
		if d.WaylandDisplay != "" {
			startClient(t, d, env("MODE"))
		}
		o.Display = d
	}
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: s.Handler()}
	go srv.Serve(ln)
	defer srv.Close()
	t.Logf("serving http://%s/ : %+v", ln.Addr(), s.Status())
	secs, _ := strconv.Atoi(env("SECONDS"))
	if secs <= 0 {
		secs = 600
	}
	time.Sleep(time.Duration(secs) * time.Second)
}
