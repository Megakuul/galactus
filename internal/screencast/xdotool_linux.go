package screencast

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// xdotoolInjector injects input into an X server with xdotool, which uses
// the XTEST extension. Each event is a process; pointer positions that
// pile up behind one are skipped.
type xdotoolInjector struct {
	env  []string
	path string
	w, h int

	mu      sync.Mutex
	cond    *sync.Cond
	queue   [][]string
	closed  bool
	held    map[string]string // KeyboardEvent.code -> keysym argument
	buttons map[int]bool
	scrollX float64
	scrollY float64
	done    chan struct{}
}

func xdotoolGeometry(env []string) (int, int) {
	path, err := exec.LookPath("xdotool")
	if err != nil {
		return 0, 0
	}
	cmd := exec.Command(path, "getdisplaygeometry")
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return 0, 0
	}
	var w, h int
	if _, err := fmt.Sscan(string(out), &w, &h); err != nil {
		return 0, 0
	}
	return w, h
}

func newXdotool(env []string) (injector, error) {
	path, err := exec.LookPath("xdotool")
	if err != nil {
		return nil, errors.New("xdotool is not installed on this node")
	}
	w, h := xdotoolGeometry(env)
	if w == 0 {
		return nil, errors.New("xdotool cannot reach the X server")
	}
	x := &xdotoolInjector{env: env, path: path, w: w, h: h, held: map[string]string{}, buttons: map[int]bool{}, done: make(chan struct{})}
	x.cond = sync.NewCond(&x.mu)
	go x.work()
	return x, nil
}

func (x *xdotoolInjector) work() {
	defer close(x.done)
	for {
		x.mu.Lock()
		for len(x.queue) == 0 && !x.closed {
			x.cond.Wait()
		}
		if len(x.queue) == 0 {
			x.mu.Unlock()
			return
		}
		// One process for everything that is waiting.
		// "type" takes the rest of the command line as text, so it ends one.
		var args []string
		n := 0
		for _, a := range x.queue {
			args = append(args, a...)
			n++
			if a[0] == "type" {
				break
			}
		}
		x.queue = x.queue[n:]
		x.mu.Unlock()
		cmd := exec.Command(x.path, args...)
		cmd.Env = x.env
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		_ = cmd.Run()
	}
}

func (x *xdotoolInjector) enqueue(args ...string) {
	x.mu.Lock()
	if n := len(x.queue); n > 0 && args[0] == "mousemove" && x.queue[n-1][0] == "mousemove" {
		x.queue[n-1] = args
	} else if !x.closed {
		x.queue = append(x.queue, args)
	}
	x.mu.Unlock()
	x.cond.Signal()
}

func (x *xdotoolInjector) err() error { return nil }

func (x *xdotoolInjector) move(fx, fy float64) {
	x.enqueue("mousemove", strconv.Itoa(int(clamp01(fx)*float64(x.w-1))), strconv.Itoa(int(clamp01(fy)*float64(x.h-1))))
}

func (x *xdotoolInjector) button(b int, down bool) {
	n := []string{"1", "2", "3"}[b] // X numbers them left, middle, right
	x.mu.Lock()
	was := x.buttons[b]
	x.buttons[b] = down
	x.mu.Unlock()
	if was == down {
		return
	}
	if down {
		x.enqueue("mousedown", n)
	} else {
		x.enqueue("mouseup", n)
	}
}

func (x *xdotoolInjector) wheel(dx, dy float64) {
	x.mu.Lock()
	x.scrollX += dx
	x.scrollY += dy
	nx, ny := int(x.scrollX/100), int(x.scrollY/100)
	x.scrollX -= float64(nx) * 100
	x.scrollY -= float64(ny) * 100
	x.mu.Unlock()
	click := func(n int, neg, pos string) {
		for ; n < 0; n++ {
			x.enqueue("click", neg)
		}
		for ; n > 0; n-- {
			x.enqueue("click", pos)
		}
	}
	click(ny, "4", "5")
	click(nx, "6", "7")
}

// keysymArg names a keysym the way XStringToKeysym reads it.
func keysymArg(sym uint32) string { return fmt.Sprintf("0x%x", sym) }

func (x *xdotoolInjector) key(sym uint32, phys string, down bool) {
	x.mu.Lock()
	arg, was := x.held[phys]
	if down {
		if was {
			x.mu.Unlock()
			return // the X server repeats by itself
		}
		arg = keysymArg(sym)
		x.held[phys] = arg
	} else {
		delete(x.held, phys)
	}
	x.mu.Unlock()
	if down {
		x.enqueue("keydown", arg)
	} else if was {
		x.enqueue("keyup", arg)
	}
}

func (x *xdotoolInjector) text(s string) {
	if s == "" || !utf8.ValidString(s) {
		return
	}
	for _, line := range strings.SplitAfter(s, "\n") {
		if t := strings.TrimSuffix(line, "\n"); t != "" {
			x.enqueue("type", "--delay", "0", "--", t)
		}
		if strings.HasSuffix(line, "\n") {
			x.enqueue("key", "Return")
		}
	}
}

func (x *xdotoolInjector) releaseAll() {
	x.mu.Lock()
	var args [][]string
	for phys, arg := range x.held {
		args = append(args, []string{"keyup", arg})
		delete(x.held, phys)
	}
	for b, down := range x.buttons {
		if down {
			args = append(args, []string{"mouseup", []string{"1", "2", "3"}[b]})
		}
		delete(x.buttons, b)
	}
	x.mu.Unlock()
	for _, a := range args {
		x.enqueue(a...)
	}
}

func (x *xdotoolInjector) close() {
	x.releaseAll()
	x.mu.Lock()
	x.closed = true
	x.mu.Unlock()
	x.cond.Signal()
	<-x.done
}
