//go:build linux

package screencast

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// A minimal Wayland client: the wire protocol, the registry and nothing
// else. It exists because the helper may not use cgo (libwayland) and the
// three protocols needed here (screencopy, virtual pointer, virtual
// keyboard) are a handful of messages each. Shelling out to grim, wlrctl and
// wtype instead would cost a process per frame and per key.

// wlFixed is the protocol's 24.8 fixed point number.
type wlFixed float64

// wlObj is an object argument; 0 is the null object.
type wlObj uint32

type wlGlobal struct {
	name    uint32
	iface   string
	version uint32
}

type wlConn struct {
	c *net.UnixConn

	wmu sync.Mutex // serialises requests

	mu       sync.Mutex
	nextID   uint32
	free     []uint32
	handlers map[uint32]func(op uint16, m *wlMsg)
	globals  []wlGlobal
	err      error

	done chan struct{} // closed when the connection is gone
	fds  []int         // received, not yet claimed by an event
}

// wlSocketPath resolves a WAYLAND_DISPLAY value the way libwayland does.
func wlSocketPath(display, runtimeDir string) (string, error) {
	if display == "" {
		return "", errors.New("no Wayland display given")
	}
	if filepath.IsAbs(display) {
		return display, nil
	}
	if runtimeDir == "" {
		runtimeDir = os.Getenv("XDG_RUNTIME_DIR")
	}
	if runtimeDir == "" {
		runtimeDir = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	return filepath.Join(runtimeDir, display), nil
}

// wlDial connects and fetches the list of globals.
func wlDial(socket string) (*wlConn, error) {
	uc, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("connect to the Wayland compositor at %s: %w", socket, err)
	}
	c := &wlConn{
		c:        uc,
		nextID:   2,
		handlers: map[uint32]func(uint16, *wlMsg){},
		done:     make(chan struct{}),
	}
	c.handlers[1] = c.displayEvent
	reg := c.newID(func(op uint16, m *wlMsg) {
		if op != 0 { // global_remove: outputs coming and going are not followed
			return
		}
		g := wlGlobal{name: m.u32(), iface: m.str(), version: m.u32()}
		c.mu.Lock()
		c.globals = append(c.globals, g)
		c.mu.Unlock()
	})
	go c.read()
	c.send(1, 1, reg) // wl_display.get_registry
	if err := c.roundtrip(); err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

func (c *wlConn) close() {
	c.fail(errors.New("connection closed"))
}

func (c *wlConn) fail(err error) {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return
	}
	c.err = err
	c.mu.Unlock()
	c.c.Close()
	close(c.done)
}

func (c *wlConn) error() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *wlConn) displayEvent(op uint16, m *wlMsg) {
	switch op {
	case 0: // error
		obj, code, msg := m.u32(), m.u32(), m.str()
		c.fail(fmt.Errorf("Wayland protocol error on object %d (code %d): %s", obj, code, msg))
	case 1: // delete_id: the server has forgotten the object, the ID is free
		id := m.u32()
		c.mu.Lock()
		delete(c.handlers, id)
		c.free = append(c.free, id)
		c.mu.Unlock()
	}
}

// newID allocates an object ID. IDs are reused once the server confirmed
// the deletion, because the server keeps a table as large as the highest ID
// and a capture creates an object per frame.
func (c *wlConn) newID(h func(op uint16, m *wlMsg)) uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	var id uint32
	if n := len(c.free); n > 0 {
		id = c.free[n-1]
		c.free = c.free[:n-1]
	} else {
		id = c.nextID
		c.nextID++
	}
	if h == nil {
		h = func(uint16, *wlMsg) {}
	}
	c.handlers[id] = h
	return id
}

// mute drops further events of an object that the client has destroyed.
func (c *wlConn) mute(id uint32) {
	c.mu.Lock()
	if _, ok := c.handlers[id]; ok {
		c.handlers[id] = func(uint16, *wlMsg) {}
	}
	c.mu.Unlock()
}

// global returns the first global of an interface.
func (c *wlConn) global(iface string) (wlGlobal, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, g := range c.globals {
		if g.iface == iface {
			return g, true
		}
	}
	return wlGlobal{}, false
}

func (c *wlConn) globalsOf(iface string) []wlGlobal {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []wlGlobal
	for _, g := range c.globals {
		if g.iface == iface {
			out = append(out, g)
		}
	}
	return out
}

// bind binds a global at no more than maxVersion.
func (c *wlConn) bind(g wlGlobal, maxVersion uint32, h func(op uint16, m *wlMsg)) (uint32, uint32) {
	v := min(g.version, maxVersion)
	id := c.newID(h)
	c.send(2, 0, g.name, g.iface, v, id) // wl_registry.bind
	return id, v
}

// roundtrip waits until the server has processed everything sent so far.
func (c *wlConn) roundtrip() error {
	ch := make(chan struct{})
	cb := c.newID(func(uint16, *wlMsg) { close(ch) })
	c.send(1, 0, cb) // wl_display.sync
	select {
	case <-ch:
		return nil
	case <-c.done:
		return c.error()
	}
}

// wlFD is a file descriptor argument.
type wlFD int

// send marshals a request. Arguments: uint32, int32, int (as int32), wlObj,
// wlFixed, string, []byte (array) and wlFD.
func (c *wlConn) send(obj uint32, op uint16, args ...any) {
	b := make([]byte, 8, 64)
	var fds []int
	for _, a := range args {
		switch v := a.(type) {
		case uint32:
			b = binary.LittleEndian.AppendUint32(b, v)
		case int32:
			b = binary.LittleEndian.AppendUint32(b, uint32(v))
		case int:
			b = binary.LittleEndian.AppendUint32(b, uint32(int32(v)))
		case wlObj:
			b = binary.LittleEndian.AppendUint32(b, uint32(v))
		case wlFixed:
			b = binary.LittleEndian.AppendUint32(b, uint32(int32(math.Round(float64(v)*256))))
		case string:
			b = binary.LittleEndian.AppendUint32(b, uint32(len(v)+1))
			b = append(b, v...)
			b = append(b, 0)
			for len(b)%4 != 0 {
				b = append(b, 0)
			}
		case []byte:
			b = binary.LittleEndian.AppendUint32(b, uint32(len(v)))
			b = append(b, v...)
			for len(b)%4 != 0 {
				b = append(b, 0)
			}
		case wlFD:
			fds = append(fds, int(v))
		default:
			panic(fmt.Sprintf("screencast: unsupported Wayland argument %T", a))
		}
	}
	binary.LittleEndian.PutUint32(b[0:], obj)
	binary.LittleEndian.PutUint32(b[4:], uint32(len(b))<<16|uint32(op))
	var oob []byte
	if len(fds) > 0 {
		oob = syscall.UnixRights(fds...)
	}
	c.wmu.Lock()
	_, _, err := c.c.WriteMsgUnix(b, oob, nil)
	c.wmu.Unlock()
	if err != nil {
		// The compositor usually said why it hung up; give the reader a
		// moment to get to that message, which is the better error.
		go func() {
			time.Sleep(200 * time.Millisecond)
			c.fail(fmt.Errorf("Wayland connection: %w", err))
		}()
	}
}

func (c *wlConn) read() {
	buf := make([]byte, 0, 1<<16)
	chunk := make([]byte, 1<<16)
	oob := make([]byte, 256)
	for {
		n, oobn, _, _, err := c.c.ReadMsgUnix(chunk, oob)
		if oobn > 0 {
			if msgs, perr := syscall.ParseSocketControlMessage(oob[:oobn]); perr == nil {
				for _, m := range msgs {
					if fds, ferr := syscall.ParseUnixRights(&m); ferr == nil {
						c.fds = append(c.fds, fds...)
					}
				}
			}
		}
		if n > 0 {
			buf = append(buf, chunk[:n]...)
		}
		for len(buf) >= 8 {
			obj := binary.LittleEndian.Uint32(buf[0:])
			word := binary.LittleEndian.Uint32(buf[4:])
			size := int(word >> 16)
			if size < 8 {
				c.fail(errors.New("Wayland connection: malformed message"))
				return
			}
			if len(buf) < size {
				break
			}
			c.mu.Lock()
			h := c.handlers[obj]
			c.mu.Unlock()
			if h != nil {
				h(uint16(word), &wlMsg{c: c, b: buf[8:size]})
			}
			buf = buf[size:]
		}
		if err != nil || n == 0 {
			for _, fd := range c.fds {
				syscall.Close(fd)
			}
			c.fds = nil
			if err == nil {
				err = errors.New("the compositor closed the connection")
			}
			c.fail(fmt.Errorf("Wayland connection: %w", err))
			return
		}
		if len(buf) == 0 {
			buf = buf[:0]
		}
	}
}

// wlMsg reads the arguments of one event. Reads past the end yield zero
// values: a malformed event must not take the helper down.
type wlMsg struct {
	c *wlConn
	b []byte
}

func (m *wlMsg) u32() uint32 {
	if len(m.b) < 4 {
		m.b = nil
		return 0
	}
	v := binary.LittleEndian.Uint32(m.b)
	m.b = m.b[4:]
	return v
}

func (m *wlMsg) i32() int32 { return int32(m.u32()) }

func (m *wlMsg) fixed() float64 { return float64(m.i32()) / 256 }

func (m *wlMsg) bytes() []byte {
	n := int(m.u32())
	padded := (n + 3) &^ 3
	if n < 0 || padded > len(m.b) {
		m.b = nil
		return nil
	}
	v := m.b[:n]
	m.b = m.b[padded:]
	return v
}

func (m *wlMsg) str() string {
	b := m.bytes()
	if len(b) > 0 && b[len(b)-1] == 0 {
		b = b[:len(b)-1]
	}
	return string(b)
}

// fd claims the next received descriptor; -1 when there is none. Only
// called from event handlers, which run on the reader goroutine.
func (m *wlMsg) fd() int {
	if len(m.c.fds) == 0 {
		return -1
	}
	fd := m.c.fds[0]
	m.c.fds = m.c.fds[1:]
	return fd
}

// shmFile is an unlinked, memory-mapped file to share with the compositor.
type shmFile struct {
	f    *os.File
	data []byte
}

func newShmFile(size int) (*shmFile, error) {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = os.TempDir()
	}
	f, err := os.CreateTemp(dir, "galactus-screencast-")
	if err != nil {
		f, err = os.CreateTemp("", "galactus-screencast-")
		if err != nil {
			return nil, err
		}
	}
	// Nobody else needs the name: the descriptor travels over the socket.
	os.Remove(f.Name())
	if err := f.Truncate(int64(size)); err != nil {
		f.Close()
		return nil, err
	}
	data, err := syscall.Mmap(int(f.Fd()), 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		f.Close()
		return nil, err
	}
	return &shmFile{f: f, data: data}, nil
}

func (s *shmFile) close() {
	if s == nil {
		return
	}
	syscall.Munmap(s.data)
	s.f.Close()
}
