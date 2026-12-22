//go:build linux

package screencast

import (
	"errors"
	"os"
	"sync"
	"time"
)

// wlInput injects pointer and keyboard events into a compositor through
// the wlr-virtual-pointer and virtual-keyboard protocols.
type wlInput struct {
	conn     *wlConn
	pointer  uint32
	keyboard uint32
	start    time.Time

	mu      sync.Mutex
	keys    *keyTable
	shift   int               // shift keys held
	byPhys  map[string]uint32 // KeyboardEvent.code -> key code pressed for it
	buttons map[uint32]bool
	scrollX float64
	scrollY float64
}

const (
	wlVirtualPointer  = "zwlr_virtual_pointer_manager_v1"
	wlVirtualKeyboard = "zwp_virtual_keyboard_manager_v1"
)

func newWlInput(socket string) (*wlInput, error) {
	conn, err := wlDial(socket)
	if err != nil {
		return nil, err
	}
	pm, ok1 := conn.global(wlVirtualPointer)
	km, ok2 := conn.global(wlVirtualKeyboard)
	seat, ok3 := conn.global("wl_seat")
	if !ok1 || !ok2 || !ok3 {
		conn.close()
		return nil, errors.New("the compositor does not offer the virtual pointer and virtual keyboard protocols (wlroots compositors do; GNOME and KDE do not)")
	}
	in := &wlInput{conn: conn, start: time.Now(), keys: newKeyTable(), byPhys: map[string]uint32{}, buttons: map[uint32]bool{}}
	seatID, _ := conn.bind(seat, 1, nil)
	pmID, pmVer := conn.bind(pm, 2, nil)
	// Object IDs must reach the compositor in the order they were taken.
	if out, ok := conn.global("wl_output"); ok && pmVer >= 2 {
		// Bound to the output that is streamed, so that absolute positions
		// mean that output and not the whole layout.
		outID, _ := conn.bind(out, 1, nil)
		in.pointer = conn.newID(nil)
		conn.send(pmID, 2, wlObj(seatID), wlObj(outID), in.pointer)
	} else {
		in.pointer = conn.newID(nil)
		conn.send(pmID, 0, wlObj(seatID), in.pointer)
	}
	kmID, _ := conn.bind(km, 1, nil)
	in.keyboard = conn.newID(nil)
	conn.send(kmID, 0, wlObj(seatID), in.keyboard)
	if err := in.sendKeymap(); err != nil {
		conn.close()
		return nil, err
	}
	if err := conn.roundtrip(); err != nil {
		conn.close()
		return nil, err
	}
	return in, nil
}

func (in *wlInput) sendKeymap() error {
	text := append([]byte(in.keys.keymap()), 0)
	f, err := newShmFile(len(text))
	if err != nil {
		return err
	}
	defer f.close()
	copy(f.data, text)
	in.conn.send(in.keyboard, 0, uint32(1), wlFD(f.f.Fd()), uint32(len(text))) // keymap, xkb_v1
	return nil
}

func (in *wlInput) now() uint32 { return uint32(time.Since(in.start).Milliseconds()) }

func (in *wlInput) err() error { return in.conn.error() }

func (in *wlInput) move(x, y float64) {
	const extent = 1 << 16
	in.conn.send(in.pointer, 1, in.now(), uint32(clamp01(x)*extent), uint32(clamp01(y)*extent), uint32(extent), uint32(extent))
	in.conn.send(in.pointer, 4) // frame
}

func (in *wlInput) button(b int, down bool) {
	code := uint32(0x110) // BTN_LEFT
	switch b {
	case 1:
		code = 0x112 // BTN_MIDDLE
	case 2:
		code = 0x111 // BTN_RIGHT
	}
	in.mu.Lock()
	was := in.buttons[code]
	in.buttons[code] = down
	in.mu.Unlock()
	if was == down {
		return
	}
	state := uint32(0)
	if down {
		state = 1
	}
	in.conn.send(in.pointer, 2, in.now(), code, state)
	in.conn.send(in.pointer, 4)
}

// wheel takes distances in CSS pixels, of which browsers report about 100
// per notch of a mouse wheel, and emits whole notches.
func (in *wlInput) wheel(dx, dy float64) {
	in.mu.Lock()
	in.scrollX += dx
	in.scrollY += dy
	nx, ny := int(in.scrollX/100), int(in.scrollY/100)
	in.scrollX -= float64(nx) * 100
	in.scrollY -= float64(ny) * 100
	in.mu.Unlock()
	for axis, n := range []int{ny, nx} { // axis 0 is vertical
		if n == 0 {
			continue
		}
		in.conn.send(in.pointer, 5, uint32(0)) // axis_source wheel
		in.conn.send(in.pointer, 7, in.now(), uint32(axis), wlFixed(15*n), int32(n))
		in.conn.send(in.pointer, 4)
	}
}

func (in *wlInput) key(sym uint32, phys string, down bool) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if !down {
		code, ok := in.byPhys[phys]
		if !ok {
			return
		}
		delete(in.byPhys, phys)
		in.release(code, sym)
		return
	}
	if _, held := in.byPhys[phys]; held && phys != "" {
		return // auto-repeat of the browser: the compositor repeats by itself
	}
	code, ok := in.press(sym)
	if ok && phys != "" {
		in.byPhys[phys] = code
	} else if ok {
		in.release(code, sym)
	}
}

// press and release are called with in.mu held.
func (in *wlInput) press(sym uint32) (uint32, bool) {
	code, changed := in.keys.resolve(sym, in.shift > 0)
	if code == 0 {
		return 0, false
	}
	if changed {
		if err := in.sendKeymap(); err != nil {
			return 0, false
		}
	}
	in.keys.held[code]++
	if isShift(sym) {
		in.shift++
	}
	in.conn.send(in.keyboard, 1, in.now(), code, uint32(1))
	return code, true
}

func (in *wlInput) release(code, sym uint32) {
	if in.keys.held[code] > 0 {
		in.keys.held[code]--
	}
	if code == 42 || code == 54 {
		if in.shift > 0 {
			in.shift--
		}
	}
	in.conn.send(in.keyboard, 1, in.now(), code, uint32(0))
}

func (in *wlInput) text(s string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	for _, r := range s {
		sym := runeKeysym(r)
		if code, ok := in.press(sym); ok {
			in.release(code, sym)
		}
	}
}

// releaseAll lets go of everything a viewer left pressed when it went
// away, so that no key or button stays stuck.
func (in *wlInput) releaseAll() {
	in.mu.Lock()
	for phys, code := range in.byPhys {
		delete(in.byPhys, phys)
		in.release(code, 0)
	}
	var down []uint32
	for code, d := range in.buttons {
		if d {
			down = append(down, code)
		}
		delete(in.buttons, code)
	}
	in.mu.Unlock()
	for _, code := range down {
		in.conn.send(in.pointer, 2, in.now(), code, uint32(0))
		in.conn.send(in.pointer, 4)
	}
}

func (in *wlInput) close() {
	in.releaseAll()
	// Destroying the devices removes them from the seat.
	in.conn.send(in.keyboard, 3)
	in.conn.send(in.pointer, 8)
	_ = in.conn.roundtrip()
	in.conn.close()
}

// waylandSocketExists is used to find a session the helper was not started
// from.
func waylandSocketExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode()&os.ModeSocket != 0
}
