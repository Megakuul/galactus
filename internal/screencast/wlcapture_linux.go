//go:build linux

package screencast

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// wl_shm formats the capture understands, as ffmpeg pixel format names.
// The first two are enum values, the others DRM fourcc codes.
var wlPixFmts = map[uint32]string{
	0:          "bgra", // ARGB8888
	1:          "bgr0", // XRGB8888
	0x34324241: "rgba", // ABGR8888
	0x34324258: "rgb0", // XBGR8888
}

// wlCapture reads the pixels of one output of a wlroots-style compositor
// through wlr-screencopy with shared memory buffers. The compositor only
// answers a frame request when the output has changed, so a still screen
// costs nothing.
type wlCapture struct {
	conn   *wlConn
	mgr    uint32
	mgrVer uint32
	shm    uint32
	output uint32

	mu     sync.Mutex
	w, h   int // mode of the output as announced, before the first frame
	closed bool

	// The buffer shared with the compositor; reused while the format holds.
	file   *shmFile
	pool   uint32
	buffer uint32
	format uint32
	stride int
	first  bool
}

const wlScreencopy = "zwlr_screencopy_manager_v1"

// newWlCapture connects to a compositor and prepares capturing its first
// output.
func newWlCapture(socket string) (*wlCapture, error) {
	conn, err := wlDial(socket)
	if err != nil {
		return nil, err
	}
	c := &wlCapture{conn: conn, first: true}
	mgr, ok := conn.global(wlScreencopy)
	if !ok {
		conn.close()
		return nil, errors.New("the compositor does not offer wlr-screencopy (sway, Hyprland, niri, river, labwc, cage and wayfire do; GNOME and KDE only offer the portal, which needs a consent dialog)")
	}
	shm, ok := conn.global("wl_shm")
	out, ok2 := conn.global("wl_output")
	if !ok || !ok2 {
		conn.close()
		return nil, errors.New("the compositor has no output to capture")
	}
	c.mgr, c.mgrVer = conn.bind(mgr, 3, nil)
	c.shm, _ = conn.bind(shm, 1, nil)
	c.output, _ = conn.bind(out, 2, func(op uint16, m *wlMsg) {
		if op == 1 { // mode
			flags := m.u32()
			w, h := int(m.i32()), int(m.i32())
			if flags&1 != 0 { // current
				c.mu.Lock()
				c.w, c.h = w, h
				c.mu.Unlock()
			}
		}
	})
	if err := conn.roundtrip(); err != nil {
		conn.close()
		return nil, err
	}
	return c, nil
}

func (c *wlCapture) size() (int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.w, c.h
}

func (c *wlCapture) close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.conn.close()
	// The mapping stays until the process ends when a reader may still hold
	// it; the capture loop is the only reader and has stopped by now.
	c.file.close()
	c.file = nil
}

type wlFrameEvent struct {
	kind                 int // 0 buffer, 1 ready, 2 failed, 3 buffer_done
	format, w, h, stride uint32
	flags                uint32
}

// next waits for the output to change and returns its pixels. The slice is
// the shared buffer and only valid until the following call. With fresh
// set, or on the first call, it returns the current content at once.
func (c *wlCapture) next(ctx context.Context, fresh bool, wake <-chan struct{}) (rawFrame, error) {
	events := make(chan wlFrameEvent, 8)
	var flags uint32
	frame := c.conn.newID(func(op uint16, m *wlMsg) {
		switch op {
		case 0:
			events <- wlFrameEvent{kind: 0, format: m.u32(), w: m.u32(), h: m.u32(), stride: m.u32()}
		case 1:
			flags = m.u32()
		case 2:
			events <- wlFrameEvent{kind: 1, flags: flags}
		case 3:
			events <- wlFrameEvent{kind: 2}
		case 6:
			events <- wlFrameEvent{kind: 3}
		}
	})
	destroy := func() {
		c.conn.mute(frame)
		c.conn.send(frame, 1) // destroy
	}
	c.conn.send(c.mgr, 0, frame, int32(1), wlObj(c.output)) // capture_output, with cursor
	var spec wlFrameEvent
	copied := false
	for {
		var ev wlFrameEvent
		select {
		case ev = <-events:
		case <-ctx.Done():
			destroy()
			return rawFrame{}, ctx.Err()
		case <-wake:
			destroy()
			return rawFrame{}, errWoken
		case <-c.conn.done:
			return rawFrame{}, c.conn.error()
		}
		switch ev.kind {
		case 0:
			spec = ev
			if c.mgrVer >= 3 {
				continue // wait for buffer_done
			}
		case 3:
		case 1:
			destroy()
			if !copied {
				return rawFrame{}, errors.New("screencopy: frame ready before it was requested")
			}
			c.first = false
			f := rawFrame{
				data: c.file.data[:c.stride*int(spec.h)], width: int(spec.w), height: int(spec.h),
				stride: c.stride, pixFmt: wlPixFmts[c.format], at: time.Now(),
			}
			if ev.flags&1 != 0 { // y_invert
				flipRows(f.data, f.stride, f.height)
			}
			c.mu.Lock()
			c.w, c.h = f.width, f.height
			c.mu.Unlock()
			return f, nil
		case 2:
			destroy()
			return rawFrame{}, errors.New("the compositor failed to copy the frame (output gone or resized)")
		}
		if copied || spec.w == 0 {
			continue
		}
		if _, ok := wlPixFmts[spec.format]; !ok {
			destroy()
			return rawFrame{}, fmt.Errorf("screencopy: unsupported pixel format 0x%08x", spec.format)
		}
		if err := c.ensureBuffer(spec); err != nil {
			destroy()
			return rawFrame{}, err
		}
		if fresh || c.first || c.mgrVer < 2 {
			c.conn.send(frame, 0, wlObj(c.buffer)) // copy
		} else {
			c.conn.send(frame, 2, wlObj(c.buffer)) // copy_with_damage
		}
		copied = true
	}
}

func (c *wlCapture) ensureBuffer(spec wlFrameEvent) error {
	size := int(spec.stride) * int(spec.h)
	if c.file != nil && c.format == spec.format && c.stride == int(spec.stride) && len(c.file.data) == size {
		return nil
	}
	if size <= 0 || size > 1<<30 {
		return fmt.Errorf("screencopy: implausible frame size %dx%d", spec.w, spec.h)
	}
	if c.file != nil {
		c.conn.send(c.buffer, 0) // wl_buffer.destroy
		c.conn.send(c.pool, 1)   // wl_shm_pool.destroy
		c.file.close()
		c.file = nil
	}
	f, err := newShmFile(size)
	if err != nil {
		return fmt.Errorf("screencopy: shared memory: %w", err)
	}
	c.file, c.format, c.stride = f, spec.format, int(spec.stride)
	c.pool = c.conn.newID(nil)
	c.conn.send(c.shm, 0, c.pool, wlFD(f.f.Fd()), int32(size)) // create_pool
	c.buffer = c.conn.newID(nil)
	c.conn.send(c.pool, 0, c.buffer, int32(0), int32(spec.w), int32(spec.h), int32(spec.stride), spec.format)
	return nil
}
