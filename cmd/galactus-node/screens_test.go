package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/node/probe"
	"github.com/megakuul/galactus/internal/node/runner"
	"github.com/megakuul/galactus/internal/proto"
	"github.com/megakuul/galactus/internal/screencast"
)

type testOwner struct {
	mu sync.Mutex
	c  localConfig
}

func (o *testOwner) get() localConfig { o.mu.Lock(); defer o.mu.Unlock(); return o.c }
func (o *testOwner) set(l proto.LiveScreen) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.c.LiveScreen = l
}

func newTestScreens(t *testing.T, o *testOwner, level proto.Isolation) *screens {
	return newScreens(t.TempDir(), o.get, func() proto.Isolation { return level }, func() string { return "" }, t.Logf)
}

func screenStatus(t *testing.T, s *screens) screencast.Status {
	t.Helper()
	c, err := s.dial("")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "GET /status HTTP/1.1\r\nHost: localhost:1\r\nConnection: close\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var st screencast.Status
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

// TestOwnScreenConsent: the real display is shown only while its owner allows
// it; the permission for screenshots is another one.
func TestOwnScreenConsent(t *testing.T) {
	o := &testOwner{c: localConfig{AllowScreenshots: true, AllowDisplay: true, AllowLocalTunnels: true}}
	s := newTestScreens(t, o, proto.IsolationStandard)
	if st := screenStatus(t, s); !strings.Contains(st.Error, "--live-screen") {
		t.Fatalf("not allowed, yet: %+v", st)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.watch(ctx, 5*time.Millisecond); close(done) }()
	o.set(proto.LiveScreenControl)
	if st := screenStatus(t, s); strings.Contains(st.Error, "--live-screen") {
		t.Fatalf("allowed, yet: %+v", st)
	}
	c, err := s.dial("")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// Taken back: the connection that is open ends too.
	o.set(proto.LiveScreenOff)
	ended := make(chan struct{})
	go func() { io.Copy(io.Discard, c); close(ended) }()
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the stream outlived the permission")
	}
	if st := screenStatus(t, s); !strings.Contains(st.Error, "--live-screen") {
		t.Fatalf("taken back, yet: %+v", st)
	}
	cancel()
	<-done
	if s.own != nil {
		t.Fatal("the stream outlived the helper")
	}
}

func TestOwnScreenNeverWithStrongIsolation(t *testing.T) {
	o := &testOwner{c: localConfig{LiveScreen: proto.LiveScreenControl}}
	if got := newTestScreens(t, o, proto.IsolationStrong).allowed(); got != proto.LiveScreenOff {
		t.Fatalf("allowed: %s", got)
	}
	c := describe(context.Background(), probe.Options{WorkDir: t.TempDir()}, runner.Info{Isolation: "container", Level: proto.IsolationStrong}, "", o.c)
	if c.LiveScreen != proto.LiveScreenOff || c.VirtualDisplay {
		t.Fatalf("reported: %q %v", c.LiveScreen, c.VirtualDisplay)
	}
}

func TestJobWithoutDisplayHasNoScreen(t *testing.T) {
	s := newTestScreens(t, &testOwner{c: localConfig{LiveScreen: proto.LiveScreenControl}}, proto.IsolationStandard)
	if c, err := s.dial("j1"); err == nil || c != nil {
		t.Fatalf("got %v, %v; never the real display instead", c, err)
	}
}

func TestLiveScreenFlag(t *testing.T) {
	set := func(c *localConfig, args ...string) error {
		fs := flag.NewFlagSet("config", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		apply := consentFlags(fs)
		if err := fs.Parse(args); err != nil {
			return err
		}
		_, err := apply(c)
		return err
	}
	c := localConfig{AllowScreenshots: true}
	if got := c.report().LiveScreen; got != proto.LiveScreenOff {
		t.Fatalf("default %q", got)
	}
	if err := set(&c, "--live-screen=view"); err != nil || c.report().LiveScreen != proto.LiveScreenView {
		t.Fatalf("%v %+v", err, c)
	}
	// Another setting leaves it alone.
	if err := set(&c, "--allow-screenshots=false"); err != nil || c.LiveScreen != proto.LiveScreenView {
		t.Fatalf("%v %+v", err, c)
	}
	if err := set(&c, "--live-screen=control"); (err == nil) != (runtime.GOOS == "linux") {
		t.Fatalf("control on %s: %v", runtime.GOOS, err)
	}
	if err := set(&c, "--live-screen=yes"); err == nil {
		t.Fatal("yes is not a level")
	}
}
