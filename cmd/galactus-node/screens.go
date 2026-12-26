package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/node/runner"
	"github.com/megakuul/galactus/internal/proto"
	"github.com/megakuul/galactus/internal/screencast"
)

// screens are the live screens this machine offers (requirement R9.3): the
// display made for each job that asked for one, and the machine's real one.
// The first shows only what its job draws. The second is the owner's: what
// may be done with it is asked for every connection and once a second while
// it is shown, so taking the permission back ends what is running.
type screens struct {
	owner func() localConfig
	level func() proto.Isolation
	tools *displayTools
	logf  func(string, ...any)

	mu   sync.Mutex
	jobs map[string]*jobScreen
	own  *ownScreen
}

type jobScreen struct {
	display *screencast.Display
	once    sync.Once // the stream is made when somebody looks
	srv     *screencast.Server
	err     error
}

type ownScreen struct {
	srv     *screencast.Server
	allowed proto.LiveScreen
	used    time.Time
}

// ownIdle is how long the stream of the real display is kept with nobody
// watching. A new one finds a session that was started meanwhile.
const ownIdle = time.Minute

func newScreens(stateDir string, owner func() localConfig, level func() proto.Isolation, nix func() string, logf func(string, ...any)) *screens {
	s := &screens{owner: owner, level: level, logf: logf, jobs: map[string]*jobScreen{}, tools: &displayTools{nix: nix, dir: filepath.Join(stateDir, "display-tools"), logf: logf}}
	s.tools.load()
	return s
}

// makesDisplays reports whether jobs can get a display of their own here.
func makesDisplays(nix bool) bool {
	return runtime.GOOS == "linux" && (nix || screencast.HasTool("sway") || screencast.HasTool("Xvfb"))
}

// jobDisplay is runner.Config.VirtualDisplay.
func (s *screens) jobDisplay(ctx context.Context, jobID string, note func(string)) (*runner.JobDisplay, error) {
	if runtime.GOOS != "linux" {
		return nil, nil
	}
	if !screencast.HasTool("sway") && !screencast.HasTool("Xvfb") {
		note("fetching the programs for a display (the first time only)")
		if err := s.tools.fetch(ctx, "sway"); err != nil {
			if errors.Is(err, errNoNix) && s.owner().AllowDisplay {
				return nil, nil
			}
			return nil, err
		}
	}
	// For the video of whoever will watch; without it there are pictures.
	s.tools.fetchLater("ffmpeg")
	// Not ctx: a cancelled job may still say goodbye on its display.
	d, err := screencast.VirtualDisplay(context.WithoutCancel(ctx), screencast.DisplayOptions{})
	if err != nil {
		return nil, err
	}
	js := &jobScreen{display: d}
	s.mu.Lock()
	s.jobs[jobID] = js
	s.mu.Unlock()
	s.logf("job %s has a display of its own (%s, %s)", jobID, d.Kind, d.Renderer)
	// What the helper has of the real display must not be inherited by a job
	// that runs as the user.
	env := map[string]string{}
	for _, k := range []string{"WAYLAND_DISPLAY", "DISPLAY", "XAUTHORITY", "SWAYSOCK", "I3SOCK", "NIRI_SOCKET", "HYPRLAND_INSTANCE_SIGNATURE"} {
		if os.Getenv(k) != "" {
			env[k] = ""
		}
	}
	for _, kv := range d.Env() {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	return &runner.JobDisplay{Env: env, Mounts: d.Mounts(), Close: func() {
		s.mu.Lock()
		delete(s.jobs, jobID)
		s.mu.Unlock()
		js.once.Do(func() { js.err = errors.New("the job has ended") })
		if js.srv != nil {
			js.srv.Close()
		}
		_ = d.Close()
	}}, nil
}

// dial is agent.Config.ScreenDial.
func (s *screens) dial(jobID string) (io.ReadWriteCloser, error) {
	if jobID == "" {
		return s.dialOwn()
	}
	s.mu.Lock()
	js := s.jobs[jobID]
	s.mu.Unlock()
	if js == nil && runtime.GOOS != "linux" {
		return nil, fmt.Errorf("jobs on this machine have no display of their own: windows of job %s are on the machine's own screen (galactus screen --node, if its owner allowed that)", jobID)
	}
	if js == nil {
		return nil, fmt.Errorf("job %s has no display of its own: it was not started with --display, it has not begun yet, or it has ended", jobID)
	}
	js.once.Do(func() {
		js.srv, js.err = screencast.New(screencast.Options{Display: js.display, StartedBy: screencast.OriginJob, Log: s.slog()})
	})
	if js.err != nil {
		return nil, js.err
	}
	return conn(js.srv)
}

func conn(srv *screencast.Server) (io.ReadWriteCloser, error) {
	c, err := srv.Dial()
	if err != nil {
		return nil, err // not a nil net.Conn in an interface
	}
	return c, nil
}

func (s *screens) slog() *slog.Logger {
	return slog.New(slog.NewTextHandler(logfWriter(s.logf), &slog.HandlerOptions{Level: slog.LevelWarn}))
}

type logfWriter func(string, ...any)

func (w logfWriter) Write(p []byte) (int, error) {
	w("screen: %s", strings.TrimSpace(string(p)))
	return len(p), nil
}

// allowed is what may be done with the real display now.
func (s *screens) allowed() proto.LiveScreen {
	if s.level() == proto.IsolationStrong {
		return proto.LiveScreenOff
	}
	return cmp.Or(s.owner().LiveScreen, proto.LiveScreenOff).On(runtime.GOOS)
}

// dialOwn is refused by the page, which says how the owner allows it, and
// not here: an error would only read "bad gateway".
func (s *screens) dialOwn() (io.ReadWriteCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.allowed()
	if s.own != nil && s.own.allowed != now {
		s.closeOwn("what its owner allows changed")
	}
	if s.own == nil {
		if now.Shown() {
			s.tools.fetchLater("ffmpeg")
			s.logf("this machine's real display is shown live to a user of the control plane (allowed: %s)", now)
		}
		srv, err := screencast.New(screencast.Options{AllowSession: now.Shown(), AllowSessionInput: now == proto.LiveScreenControl, Log: s.slog()})
		if err != nil {
			return nil, err
		}
		s.own = &ownScreen{srv: srv, allowed: now}
	}
	s.own.used = time.Now()
	return conn(s.own.srv)
}

// closeOwn is called with s.mu held.
func (s *screens) closeOwn(why string) {
	if s.own.allowed.Shown() {
		s.logf("this machine's real display is not shown any more: %s", why)
	}
	s.own.srv.Close()
	s.own = nil
}

// watch ends the stream of the real display when it is no longer allowed or
// watched, and at the end of ctx.
func (s *screens) watch(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			s.mu.Lock()
			if s.own != nil {
				s.closeOwn("the helper stops")
			}
			s.mu.Unlock()
			return
		case <-t.C:
		}
		s.mu.Lock()
		if s.own != nil {
			switch viewers := s.own.srv.Status().Viewers; {
			case s.own.allowed != s.allowed():
				s.closeOwn("what its owner allows changed")
			case viewers > 0:
				s.own.used = time.Now()
			case time.Since(s.own.used) > ownIdle:
				s.closeOwn("nobody is watching")
			}
		}
		s.mu.Unlock()
	}
}

// displayTools fetches with Nix the programs that make and stream displays,
// so that nobody has to install them. They stay out of the PATH: a job must
// not come to depend on them.
type displayTools struct {
	nix  func() string
	dir  string
	logf func(string, ...any)

	mu      sync.Mutex // one fetch at a time
	lmu     sync.Mutex
	pending map[string]bool
}

// displayNixpkgs is where they come from: a fixed revision, whose builds are
// in the public cache.
const displayNixpkgs = "23bf3288d87fd6d46b0f2ef6e7050b770839f5d6"

var errNoNix = errors.New("this machine has neither sway, which makes displays, nor Nix to fetch it with")

// displayPackages are the packages for each program.
func displayPackages(tool string) []string {
	switch {
	case tool == "sway":
		return []string{"sway", "xwayland"}
	case runtime.GOOS == "linux":
		return []string{"ffmpeg-headless"}
	}
	return []string{"ffmpeg"}
}

func (t *displayTools) links(tool string) string {
	return filepath.Join(t.dir, displayNixpkgs[:12], tool)
}

// load finds what was fetched before, and drops what an older helper fetched.
func (t *displayTools) load() {
	old, _ := filepath.Glob(filepath.Join(t.dir, "*"))
	for _, d := range old {
		if filepath.Base(d) != displayNixpkgs[:12] {
			_ = os.RemoveAll(d) // links into the store
		}
	}
	for _, tool := range []string{"sway", "ffmpeg"} {
		bins, _ := filepath.Glob(filepath.Join(t.links(tool), "*", "bin"))
		screencast.AddToolDirs(bins...)
	}
}

func (t *displayTools) fetch(ctx context.Context, tool string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if screencast.HasTool(tool) {
		return nil
	}
	nix := t.nix()
	if nix == "" {
		return errNoNix
	}
	if err := os.MkdirAll(t.links(tool), 0o700); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	args := []string{"--extra-experimental-features", "nix-command flakes", "build", "--out-link", filepath.Join(t.links(tool), "result")}
	for _, p := range displayPackages(tool) {
		args = append(args, "github:NixOS/nixpkgs/"+displayNixpkgs+"#"+p)
	}
	started := time.Now()
	out, err := exec.CommandContext(ctx, nix, args...).CombinedOutput()
	if err != nil {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		return fmt.Errorf("%s could not be fetched with Nix: %w: %s", tool, err, lines[len(lines)-1])
	}
	t.load()
	if !screencast.HasTool(tool) {
		return fmt.Errorf("%s was fetched with Nix but is not in %s", tool, t.links(tool))
	}
	t.logf("fetched %s for displays in %s", tool, time.Since(started).Round(time.Second))
	return nil
}

// fetchLater fetches without anybody waiting for it.
func (t *displayTools) fetchLater(tool string) {
	if screencast.HasTool(tool) || t.nix() == "" {
		return
	}
	t.lmu.Lock()
	defer t.lmu.Unlock()
	if t.pending[tool] {
		return
	}
	if t.pending == nil {
		t.pending = map[string]bool{}
	}
	t.pending[tool] = true
	go func() {
		if err := t.fetch(context.Background(), tool); err != nil {
			t.logf("live screens go without video for now: %v", err)
		}
		t.lmu.Lock()
		delete(t.pending, tool)
		t.lmu.Unlock()
	}()
}
