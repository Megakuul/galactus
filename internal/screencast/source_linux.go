package screencast

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
)

// openSource finds the screen to stream: the virtual display given, or the
// node's own session.
func openSource(o Options) (*source, error) {
	if d := o.Display; d != nil {
		if d.WaylandDisplay != "" {
			return wlSource(d.WaylandDisplay)
		}
		return x11Source(o, d.X11Display)
	}
	rt := os.Getenv("XDG_RUNTIME_DIR")
	if rt == "" {
		rt = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	wayland := o.WaylandDisplay
	x11 := o.X11Display
	if wayland == "" && x11 == "" {
		wayland = os.Getenv("WAYLAND_DISPLAY")
		if wayland == "" {
			// A helper running as a service has no session environment.
			if m, _ := filepath.Glob(filepath.Join(rt, "wayland-[0-9]")); len(m) > 0 {
				wayland = m[0]
			}
		}
		x11 = os.Getenv("DISPLAY")
		if x11 == "" {
			if m, _ := filepath.Glob("/tmp/.X11-unix/X[0-9]*"); len(m) > 0 {
				x11 = ":" + filepath.Base(m[0])[1:]
			}
		}
	}
	if wayland != "" {
		// Not X11 as a second try: on a Wayland session the X server is
		// Xwayland, whose root window shows nothing.
		socket, err := wlSocketPath(wayland, rt)
		if err != nil {
			return nil, err
		}
		return wlSource(socket)
	}
	if x11 != "" {
		return x11Source(o, x11)
	}
	return nil, errors.New("no display server: this node has neither a Wayland nor an X11 session the helper can reach")
}

// wlSource streams an output of a compositor with wlr-screencopy and
// injects input through its virtual input protocols.
func wlSource(socket string) (*source, error) {
	// Opened once now, to learn the size and to fail early with the reason.
	probe, err := newWlCapture(socket)
	if err != nil {
		return nil, err
	}
	var mu sync.Mutex
	w, h := probe.size()
	probe.close()
	return &source{
		name: "wlr-screencopy",
		frames: func() (frameSource, error) {
			c, err := newWlCapture(socket)
			if err != nil {
				return nil, err
			}
			return &sizedCapture{wlCapture: c, report: func(nw, nh int) {
				mu.Lock()
				w, h = nw, nh
				mu.Unlock()
			}}, nil
		},
		size: func() (int, int) {
			mu.Lock()
			defer mu.Unlock()
			return w, h
		},
		inputProbe: func() (string, string) {
			conn, err := wlDial(socket)
			if err != nil {
				return "", err.Error()
			}
			defer conn.close()
			_, ok1 := conn.global(wlVirtualPointer)
			_, ok2 := conn.global(wlVirtualKeyboard)
			if !ok1 || !ok2 {
				return "", "the compositor does not offer the virtual pointer and virtual keyboard protocols"
			}
			return "wlr-virtual-pointer", ""
		},
		input: func() (injector, error) { return newWlInput(socket) },
	}, nil
}

// sizedCapture reports the size of each frame, for the status.
type sizedCapture struct {
	*wlCapture
	report func(w, h int)
}

func (s *sizedCapture) close() {
	if w, h := s.size(); w > 0 {
		s.report(w, h)
	}
	s.wlCapture.close()
}

// x11Source streams an X server's root window with ffmpeg's x11grab and
// injects input with xdotool (XTEST).
func x11Source(o Options, display string) (*source, error) {
	if display == "" {
		return nil, errors.New("no X11 display given")
	}
	if err := grabDeviceError(o, "x11grab", " (in nixpkgs, ffmpeg-full has it and ffmpeg does not)"); err != nil {
		return nil, err
	}
	env := append(os.Environ(), "DISPLAY="+display)
	var mu sync.Mutex
	w, h := 0, 0
	return &source{
		name: "x11grab",
		grab: func(fps int) []string {
			return []string{"-f", "x11grab", "-framerate", fmt.Sprint(fps), "-draw_mouse", "1", "-i", display}
		},
		size: func() (int, int) {
			mu.Lock()
			defer mu.Unlock()
			if w == 0 {
				w, h = xdotoolGeometry(env)
			}
			return w, h
		},
		inputProbe: func() (string, string) {
			if _, err := exec.LookPath("xdotool"); err != nil {
				return "", "xdotool is not installed on this node"
			}
			return "xdotool", ""
		},
		input: func() (injector, error) { return newXdotool(env) },
	}, nil
}
