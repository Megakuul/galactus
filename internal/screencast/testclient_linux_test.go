//go:build linux

package screencast

import (
	"encoding/binary"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// A small Wayland application for the tests and for the measurements in
// docs/spikes/screen-streaming.md. It is the test binary itself, started
// again with testClientEnv set (see TestMain), so the tests need no GUI
// toolkit.
//
// It shows an animation, draws the current time as a row of black and white
// blocks (read back from the decoded video to measure latency), and prints
// every pointer button and key event it receives on stdout.

const (
	testClientEnv = "GALACTUS_SCREENCAST_TESTCLIENT"
	// barcode: 48 blocks; 44 bits of Unix milliseconds, 4 bits checksum.
	barBlocks = 48
	barBlock  = 32
)

// runTestClient never returns normally; the compositor going away ends it.
// mode "full" repaints the whole window every frame (a game), anything else
// moves a box over a still background (a desktop).
func runTestClient(socket, mode string) error {
	conn, err := wlDial(socket)
	if err != nil {
		return err
	}
	var (
		mu         sync.Mutex
		width      = 640
		height     = 480
		pendW      int
		pendH      int
		configured = make(chan uint32, 16)
		px, py     float64
		clicks     int
		out        = os.Stdout
		bufs       = [2]*testBuffer{{}, {}}
		wantDraw   bool
		released   = make(chan struct{}, 4)
		frameDone  = make(chan struct{}, 1)
	)
	comp, ok1 := conn.global("wl_compositor")
	shm, ok2 := conn.global("wl_shm")
	wm, ok3 := conn.global("xdg_wm_base")
	if !ok1 || !ok2 || !ok3 {
		return fmt.Errorf("compositor lacks wl_compositor, wl_shm or xdg_wm_base")
	}
	compID, _ := conn.bind(comp, 4, nil)
	shmID, _ := conn.bind(shm, 1, nil)
	var wmID uint32
	wmID, _ = conn.bind(wm, 1, func(op uint16, m *wlMsg) {
		if op == 0 { // ping
			conn.send(wmID, 3, m.u32())
		}
	})
	if seat, ok := conn.global("wl_seat"); ok {
		var seatID uint32
		var havePointer, haveKeyboard bool
		seatID, _ = conn.bind(seat, 5, func(op uint16, m *wlMsg) {
			if op != 0 {
				return
			}
			caps := m.u32()
			// A capability that went away comes back as a new device.
			if caps&1 == 0 {
				havePointer = false
			}
			if caps&2 == 0 {
				haveKeyboard = false
			}
			if caps&1 != 0 && !havePointer {
				havePointer = true
				id := conn.newID(func(op uint16, m *wlMsg) {
					switch op {
					case 0: // enter
						m.u32()
						m.u32()
						mu.Lock()
						px, py = m.fixed(), m.fixed()
						mu.Unlock()
					case 2: // motion
						m.u32()
						mu.Lock()
						px, py = m.fixed(), m.fixed()
						mu.Unlock()
					case 3: // button
						m.u32()
						m.u32()
						button, state := m.u32(), m.u32()
						mu.Lock()
						if state == 1 {
							clicks++
						}
						fmt.Fprintf(out, "button %d %d %.0f %.0f\n", button, state, px, py)
						mu.Unlock()
					case 4: // axis
						m.u32()
						axis, value := m.u32(), m.fixed()
						fmt.Fprintf(out, "axis %d %.0f\n", axis, value)
					}
				})
				conn.send(seatID, 0, id) // get_pointer
			}
			if caps&2 != 0 && !haveKeyboard {
				haveKeyboard = true
				var keymap *testKeymap
				id := conn.newID(func(op uint16, m *wlMsg) {
					switch op {
					case 0: // keymap
						m.u32()
						fd := m.fd()
						size := m.u32()
						if fd >= 0 {
							f := os.NewFile(uintptr(fd), "keymap")
							b := make([]byte, size)
							n, _ := f.ReadAt(b, 0)
							f.Close()
							keymap = parseTestKeymap(string(b[:n]))
						}
					case 1: // enter: keys typed from now on arrive here
						fmt.Fprintln(out, "focus")
					case 3: // key
						m.u32()
						m.u32()
						key, state := m.u32(), m.u32()
						fmt.Fprintf(out, "key %d %d %s\n", key, state, keymap.symbols(key))
					case 4: // modifiers
						m.u32()
						fmt.Fprintf(out, "mods %d\n", m.u32())
					}
				})
				conn.send(seatID, 1, id) // get_keyboard
			}
		})
	}
	surface := conn.newID(nil)
	conn.send(compID, 0, surface)
	var xdgSurface uint32
	xdgSurface = conn.newID(func(op uint16, m *wlMsg) {
		if op == 0 {
			configured <- m.u32()
		}
	})
	conn.send(wmID, 2, xdgSurface, wlObj(surface))
	toplevel := conn.newID(func(op uint16, m *wlMsg) {
		switch op {
		case 0:
			w, h := int(m.i32()), int(m.i32())
			mu.Lock()
			pendW, pendH = w, h
			mu.Unlock()
		case 1:
			os.Exit(0)
		}
	})
	conn.send(xdgSurface, 1, toplevel)
	conn.send(toplevel, 2, "galactus screencast test client")
	conn.send(toplevel, 3, "galactus-screencast-test")
	conn.send(surface, 6) // commit

	draw := func() {
		mu.Lock()
		w, h, n, cx, cy := width, height, clicks, int(px), int(py)
		mu.Unlock()
		// A buffer belongs to the compositor from the commit until it
		// releases it; painting into it before would show half a frame.
		var b *testBuffer
		for _, c := range bufs {
			if !c.busy.Load() {
				b = c
				break
			}
		}
		if b == nil {
			wantDraw = true
			return
		}
		wantDraw = false
		if b.file == nil || b.w != w || b.h != h {
			if b.file != nil {
				conn.send(b.id, 0)
				conn.send(b.pool, 1)
				b.file.close()
			}
			b.file, err = newShmFile(w * h * 4)
			if err != nil {
				fmt.Fprintln(os.Stderr, "test client:", err)
				os.Exit(1)
			}
			b.pool = conn.newID(nil)
			conn.send(shmID, 0, b.pool, wlFD(b.file.f.Fd()), int32(w*h*4))
			b.id = conn.newID(func(op uint16, m *wlMsg) {
				if op == 0 { // release
					b.busy.Store(false)
					select {
					case released <- struct{}{}:
					default:
					}
				}
			})
			conn.send(b.pool, 0, b.id, int32(0), int32(w), int32(h), int32(w*4), uint32(1))
			b.w, b.h = w, h
		}
		paintTestFrame(b.file.data, w, h, mode, time.Now(), n, cx, cy)
		b.busy.Store(true)
		cb := conn.newID(func(uint16, *wlMsg) {
			select {
			case frameDone <- struct{}{}:
			default:
			}
		})
		conn.send(surface, 3, cb)
		conn.send(surface, 1, wlObj(b.id), int32(0), int32(0))
		conn.send(surface, 9, int32(0), int32(0), int32(w), int32(h))
		conn.send(surface, 6)
	}
	announced := false
	for {
		select {
		case serial := <-configured:
			mu.Lock()
			if pendW > 0 && pendH > 0 {
				width, height = pendW, pendH
			}
			mu.Unlock()
			conn.send(xdgSurface, 4, serial)
			draw()
			if !announced {
				announced = true
				fmt.Fprintln(out, "ready")
			}
		case <-frameDone:
			draw()
		case <-released:
			if wantDraw {
				draw()
			}
		case <-conn.done:
			return conn.error()
		}
	}
}

type testBuffer struct {
	file     *shmFile
	pool, id uint32
	w, h     int
	busy     atomic.Bool
}

// paintTestFrame fills an XRGB8888 buffer.
func paintTestFrame(p []byte, w, h int, mode string, now time.Time, clicks, cx, cy int) {
	ms := uint64(now.UnixMilli())
	t := int(ms / 16)
	if mode == "full" {
		// A scrolling pattern with detail everywhere: the worst case for an
		// encoder, as a game in motion is.
		for y := 0; y < h; y++ {
			row := p[y*w*4 : (y+1)*w*4]
			for x := 0; x < w; x++ {
				v := uint32((x+t*4)^(y+t*2)) & 0xff
				binary.LittleEndian.PutUint32(row[x*4:], 0xff000000|v<<16|uint32((x+y+t*3)&0xff)<<8|uint32(y*255/h))
			}
		}
	} else {
		// A still "document" of stripes, repainted only where the box was.
		bg := uint32(0xff20242c)
		if clicks%2 == 1 {
			bg = 0xff2c2420
		}
		for y := 0; y < h; y++ {
			row := p[y*w*4 : (y+1)*w*4]
			c := bg
			if y%24 < 2 {
				c = 0xff808890
			}
			for x := 0; x < w; x++ {
				binary.LittleEndian.PutUint32(row[x*4:], c)
			}
		}
		// A box that bounces through the window.
		const box = 200
		if w > box && h > box+2*barBlock {
			bx := tri(t*6, w-box)
			by := 2*barBlock + tri(t*4, h-box-2*barBlock)
			for y := by; y < by+box; y++ {
				row := p[y*w*4 : (y+1)*w*4]
				for x := bx; x < bx+box; x++ {
					binary.LittleEndian.PutUint32(row[x*4:], 0xff000000|uint32((x-bx)*255/box)<<16|uint32((y-by)*255/box)<<8|0x80)
				}
			}
		}
	}
	// Where the pointer was last seen: lets a person see input arrive.
	for y := max(cy-6, 0); y < min(cy+6, h); y++ {
		for x := max(cx-6, 0); x < min(cx+6, w); x++ {
			binary.LittleEndian.PutUint32(p[(y*w+x)*4:], 0xffff3030)
		}
	}
	// The time code.
	bits := ms<<4 | barChecksum(ms)
	for i := 0; i < barBlocks && (i+1)*barBlock <= w && barBlock <= h; i++ {
		c := uint32(0xff000000)
		if bits>>(barBlocks-1-i)&1 == 1 {
			c = 0xffffffff
		}
		for y := 0; y < barBlock; y++ {
			row := p[y*w*4:]
			for x := i * barBlock; x < (i+1)*barBlock; x++ {
				binary.LittleEndian.PutUint32(row[x*4:], c)
			}
		}
	}
}

func barChecksum(ms uint64) uint64 {
	var s uint64
	for v := ms; v != 0; v >>= 4 {
		s ^= v & 0xf
	}
	return s ^ 0x5
}

// tri bounces v between 0 and limit.
func tri(v, limit int) int {
	if limit <= 0 {
		return 0
	}
	v %= 2 * limit
	if v > limit {
		v = 2*limit - v
	}
	return v
}
