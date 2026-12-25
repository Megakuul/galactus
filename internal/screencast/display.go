package screencast

import (
	"context"
	"io"
	"os/exec"
	"strings"
	"sync"
)

// DisplayOptions describe a virtual display.
type DisplayOptions struct {
	// Kind is "sway" (a headless Wayland compositor, with Xwayland for X11
	// programs when it is installed) or "xvfb" (a bare X server in memory).
	// Empty: sway if it is installed, else xvfb.
	Kind string
	// Width and Height in pixels (default 1920x1080).
	Width, Height int
	// Scale is the output scale of a Wayland display (default 1). At 2 a
	// 1920x1080 display is 960x540 to the programs in it.
	Scale float64
	// Software forces software rendering. Otherwise the compositor renders
	// with the GPU through RenderNode (empty: the first render node) and
	// falls back to software when that fails. Programs in the display pick
	// their own renderer; with the render node visible to them they use
	// the GPU regardless of how the compositor composes.
	Software   bool
	RenderNode string
	// NoXwayland leaves X11 support out of a Wayland display.
	NoXwayland bool
	// Log receives the compositor's own output; nil discards it.
	Log io.Writer
}

func (o DisplayOptions) withDefaults() DisplayOptions {
	if o.Width <= 0 {
		o.Width = 1920
	}
	if o.Height <= 0 {
		o.Height = 1080
	}
	if o.Scale <= 0 {
		o.Scale = 1
	}
	return o
}

// Display is a running virtual display: a place where a job's GUI lives
// without a monitor and without touching the session of whoever uses the
// machine. Stream it with New(Options{Display: d}).
type Display struct {
	// Kind is "sway" or "xvfb".
	Kind          string
	Width, Height int
	Scale         float64
	// Renderer says how the display is composed: "gles2 on
	// /dev/dri/renderD128", "pixman (software)", "xvfb (software)".
	Renderer string
	// WaylandDisplay is the absolute path of the Wayland socket; empty for
	// an X11-only display. X11Display is like ":7"; empty without X11.
	WaylandDisplay string
	X11Display     string
	// Dir holds the Wayland socket and sway's command socket; nothing of it
	// but Mounts may be shown to a job.
	Dir string

	cmd     *exec.Cmd
	done    chan struct{}
	cleanup func()

	mu       sync.Mutex
	isClosed bool
}

// Env returns the variables a program needs to appear on the display.
// WAYLAND_DISPLAY is an absolute path, which every libwayland since 1.15
// accepts, so XDG_RUNTIME_DIR stays what it is.
func (d *Display) Env() []string {
	var env []string
	if d.WaylandDisplay != "" {
		env = append(env, "WAYLAND_DISPLAY="+d.WaylandDisplay, "XDG_SESSION_TYPE=wayland")
	} else {
		env = append(env, "XDG_SESSION_TYPE=x11")
	}
	if d.X11Display != "" {
		env = append(env, "DISPLAY="+d.X11Display)
	}
	return env
}

// Environ returns base (for instance os.Environ()) with the display's
// variables in place of any that pointed to another display. Use it rather
// than appending Env: a DISPLAY left over from the node's own session
// would put X11 programs on the screen of the person using the machine.
func (d *Display) Environ(base []string) []string {
	out := make([]string, 0, len(base)+3)
	for _, kv := range base {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "WAYLAND_DISPLAY", "DISPLAY", "XDG_SESSION_TYPE", "WAYLAND_SOCKET", "SWAYSOCK", "I3SOCK", "NIRI_SOCKET", "HYPRLAND_INSTANCE_SIGNATURE":
			continue
		}
		out = append(out, kv)
	}
	return append(out, d.Env()...)
}

// Mounts lists the paths a container has to see for Env to work in it.
func (d *Display) Mounts() []string {
	var m []string
	if d.WaylandDisplay != "" {
		// The socket and not its directory: sway's own command socket is in
		// there too, through which a job could start programs outside of its
		// container.
		m = append(m, d.WaylandDisplay)
	}
	if d.X11Display != "" {
		m = append(m, "/tmp/.X11-unix/X"+strings.TrimPrefix(d.X11Display, ":"))
	}
	return m
}

// Done is closed when the display server has ended, by Close or by itself.
func (d *Display) Done() <-chan struct{} { return d.done }

func (d *Display) closed() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.isClosed
}

// Close ends the display server and everything it started, and waits until
// they are gone. Programs shown on the display lose their connection; they
// are the caller's to end. Streams of the display should be closed first.
func (d *Display) Close() error {
	d.mu.Lock()
	if d.isClosed {
		d.mu.Unlock()
		return nil
	}
	d.isClosed = true
	d.mu.Unlock()
	killGroup(d.cmd, d.done)
	d.cleanup()
	return nil
}

// VirtualDisplay starts a virtual display and returns when programs can
// connect to it. Cancelling ctx closes the display.
//
// It needs sway (and optionally Xwayland) or Xvfb on the PATH and is only
// implemented on Linux; elsewhere, and when the tools are missing, the
// error says what to install.
func VirtualDisplay(ctx context.Context, opts DisplayOptions) (*Display, error) {
	d, err := startDisplay(ctx, opts.withDefaults())
	if err != nil {
		return nil, err
	}
	go func() {
		select {
		case <-ctx.Done():
			_ = d.Close()
		case <-d.done:
		}
	}()
	return d, nil
}
