package screencast

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

func startDisplay(ctx context.Context, o DisplayOptions) (*Display, error) {
	kind := o.Kind
	_, swayErr := lookPath("sway")
	_, xvfbErr := lookPath("Xvfb")
	if kind == "" {
		switch {
		case swayErr == nil:
			kind = "sway"
		case xvfbErr == nil:
			kind = "xvfb"
		default:
			return nil, errors.New("no virtual display available: neither sway nor Xvfb is installed on this node")
		}
	}
	switch kind {
	case "sway":
		if swayErr != nil {
			return nil, errors.New("sway is not installed on this node")
		}
		return startSway(ctx, o)
	case "xvfb":
		if xvfbErr != nil {
			return nil, errors.New("Xvfb is not installed on this node")
		}
		return startXvfb(ctx, o)
	}
	return nil, fmt.Errorf("unknown kind of virtual display %q", kind)
}

// startBound starts a display server in its own process group and so that
// it does not outlive this process: the kernel sends it SIGTERM when the
// helper ends, however it ends, and the server takes what it started with
// it. The signal is tied to the thread that started the child, not to the
// process, so that thread is kept for as long as the child lives.
func startBound(cmd *exec.Cmd) (chan struct{}, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
	started := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		err := cmd.Start()
		started <- err
		if err == nil {
			_ = cmd.Wait()
			close(done)
		}
		// Not unlocked: the thread ends with this goroutine.
	}()
	if err := <-started; err != nil {
		return nil, err
	}
	return done, nil
}

// displayDir makes the private directory of a display. It is short because
// a socket path may not exceed 107 bytes.
func displayDir() (string, error) {
	base := os.Getenv("XDG_RUNTIME_DIR")
	if fi, err := os.Stat(base); base == "" || err != nil || !fi.IsDir() {
		base = os.TempDir()
	}
	return os.MkdirTemp(base, "galactus-display-")
}

// startSway runs sway on wlroots' headless backend: a complete compositor
// (several windows, xdg-shell, layer-shell, Xwayland, the capture and
// virtual input protocols) with no connection to any hardware but, if
// wanted, the GPU's render node.
func startSway(ctx context.Context, o DisplayOptions) (*Display, error) {
	renderers := []string{"gles2", "pixman"}
	nodes := renderNodes(o.RenderNode)
	if o.Software || len(nodes) == 0 {
		renderers = renderers[1:]
	}
	var firstErr error
	for _, renderer := range renderers {
		node := ""
		if renderer == "gles2" {
			node = nodes[0]
		}
		d, err := startSwayWith(ctx, o, renderer, node)
		if err == nil {
			return d, nil
		}
		if firstErr == nil {
			firstErr = err
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, firstErr
}

func startSwayWith(ctx context.Context, o DisplayOptions, renderer, node string) (*Display, error) {
	dir, err := displayDir()
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*Display, error) {
		os.RemoveAll(dir)
		return nil, err
	}
	xwayland := !o.NoXwayland
	if _, err := lookPath("Xwayland"); err != nil {
		xwayland = false
	}
	x11File := filepath.Join(dir, "x11-display")
	conf := fmt.Sprintf("output HEADLESS-1 resolution %dx%d position 0 0 scale %g\n", o.Width, o.Height, o.Scale) +
		// One program filling the display is the common case; borders and
		// title bars would only take room from it.
		"default_border none\ndefault_floating_border none\nfocus_follows_mouse no\nswaybg_command -\n"
	if xwayland {
		// sway picks the X display number; its children are told in DISPLAY.
		conf += "xwayland enable\nexec echo \"$DISPLAY\" > " + x11File + "\n"
	} else {
		conf += "xwayland disable\n"
	}
	confPath := filepath.Join(dir, "sway.conf")
	if err := os.WriteFile(confPath, []byte(conf), 0o600); err != nil {
		return fail(err)
	}
	// --unsupported-gpu only silences the refusal to start when the NVIDIA
	// module is loaded, which is beside the point without a DRM backend.
	sway, err := lookPath("sway")
	if err != nil {
		return fail(err)
	}
	cmd := exec.Command(sway, "--unsupported-gpu", "-c", confPath)
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch {
		case name == "WAYLAND_DISPLAY", name == "DISPLAY", name == "SWAYSOCK", name == "I3SOCK",
			name == "XDG_RUNTIME_DIR", name == "DBUS_SESSION_BUS_ADDRESS", strings.HasPrefix(name, "WLR_"):
			// Must not find the session of the person using the machine.
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "XDG_RUNTIME_DIR="+dir, "WLR_BACKENDS=headless", "WLR_LIBINPUT_NO_DEVICES=1",
		"WLR_HEADLESS_OUTPUTS=1", "WLR_RENDERER="+renderer)
	// It has no business on that person's bus either. Without any address the
	// start script of Nix's sway would put dbus-run-session in between, which
	// ends on the signal of startBound and leaves sway running.
	env = append(env, "DBUS_SESSION_BUS_ADDRESS=disabled:")
	rendererName := "pixman (software)"
	if node != "" {
		env = append(env, "WLR_RENDER_DRM_DEVICE="+node)
		rendererName = "gles2 on " + node
	}
	cmd.Env = env
	tail := &tailBuffer{}
	cmd.Stdout, cmd.Stderr = tail, tail
	if o.Log != nil {
		cmd.Stdout, cmd.Stderr = io.MultiWriter(tail, o.Log), io.MultiWriter(tail, o.Log)
	}
	done, err := startBound(cmd)
	if err != nil {
		return fail(fmt.Errorf("start sway: %w", err))
	}
	d := &Display{
		Kind: "sway", Width: o.Width, Height: o.Height, Scale: o.Scale, Renderer: rendererName, Dir: dir,
		cmd: cmd, done: done, cleanup: func() { os.RemoveAll(dir) },
	}
	abort := func(err error) (*Display, error) {
		killGroup(cmd, d.done)
		return fail(err)
	}
	// Ready when the socket accepts a client and the output exists.
	deadline := time.Now().Add(15 * time.Second)
	for {
		select {
		case <-d.done:
			return abort(fmt.Errorf("sway (%s) ended while starting: %s", rendererName, lastLine(tail.String())))
		case <-ctx.Done():
			return abort(ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return abort(fmt.Errorf("sway (%s) did not come up: %s", rendererName, lastLine(tail.String())))
		}
		socks, _ := filepath.Glob(filepath.Join(dir, "wayland-*"))
		for _, s := range socks {
			if strings.HasSuffix(s, ".lock") || !waylandSocketExists(s) {
				continue
			}
			c, err := newWlCapture(s)
			if err != nil {
				continue
			}
			w, _ := c.size()
			c.close()
			if w > 0 {
				d.WaylandDisplay = s
			}
		}
		if d.WaylandDisplay == "" {
			continue
		}
		if !xwayland {
			return d, nil
		}
		if b, err := os.ReadFile(x11File); err == nil && strings.HasSuffix(string(b), "\n") {
			d.X11Display = strings.TrimSpace(string(b))
			return d, nil
		}
	}
}

// startXvfb runs an X server that draws into memory. No GPU: programs
// render with Mesa's software rasteriser.
func startXvfb(ctx context.Context, o DisplayOptions) (*Display, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	// -displayfd: the server picks a free display number and writes it to
	// the descriptor once it accepts connections.
	xvfb, err := lookPath("Xvfb")
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(xvfb, "-displayfd", "3", "-screen", "0", fmt.Sprintf("%dx%dx24", o.Width, o.Height), "-nolisten", "tcp")
	cmd.ExtraFiles = []*os.File{w}
	tail := &tailBuffer{}
	cmd.Stdout, cmd.Stderr = tail, tail
	if o.Log != nil {
		cmd.Stdout, cmd.Stderr = io.MultiWriter(tail, o.Log), io.MultiWriter(tail, o.Log)
	}
	done, err := startBound(cmd)
	w.Close()
	if err != nil {
		r.Close()
		return nil, fmt.Errorf("start Xvfb: %w", err)
	}
	d := &Display{
		Kind: "xvfb", Width: o.Width, Height: o.Height, Scale: 1, Renderer: "xvfb (software)",
		cmd: cmd, done: done, cleanup: func() {},
	}
	number := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(r).ReadString('\n')
		r.Close()
		number <- strings.TrimSpace(line)
	}()
	select {
	case n := <-number:
		if n == "" {
			killGroup(cmd, d.done)
			return nil, fmt.Errorf("Xvfb ended while starting: %s", lastLine(tail.String()))
		}
		d.X11Display = ":" + n
		return d, nil
	case <-ctx.Done():
		killGroup(cmd, d.done)
		return nil, ctx.Err()
	case <-time.After(15 * time.Second):
		killGroup(cmd, d.done)
		return nil, errors.New("Xvfb did not come up")
	}
}
