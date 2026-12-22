package main

import (
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// stdinTerminal returns the console on stdin, or nil when stdin is
// redirected.
func stdinTerminal() terminal {
	in := windows.Handle(os.Stdin.Fd())
	var mode uint32
	if windows.GetConsoleMode(in, &mode) != nil {
		return nil
	}
	return winTerm{in: in, out: windows.Handle(os.Stdout.Fd())}
}

type winTerm struct{ in, out windows.Handle }

func (t winTerm) Size() (int, int, error) {
	var info windows.ConsoleScreenBufferInfo
	if err := windows.GetConsoleScreenBufferInfo(t.out, &info); err != nil {
		return 0, 0, err
	}
	return int(info.Window.Right - info.Window.Left + 1), int(info.Window.Bottom - info.Window.Top + 1), nil
}

func (t winTerm) Raw() (func(), error) {
	var old uint32
	if err := windows.GetConsoleMode(t.in, &old); err != nil {
		return nil, err
	}
	raw := old &^ (windows.ENABLE_ECHO_INPUT | windows.ENABLE_PROCESSED_INPUT | windows.ENABLE_LINE_INPUT)
	raw |= windows.ENABLE_VIRTUAL_TERMINAL_INPUT
	if err := windows.SetConsoleMode(t.in, raw); err != nil {
		return nil, err
	}
	return func() { _ = windows.SetConsoleMode(t.in, old) }, nil
}

// Resized polls: the console has no resize signal that reaches a process
// reading its input as a byte stream.
func (t winTerm) Resized() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(ch)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		lc, lr, _ := t.Size()
		for {
			select {
			case <-tick.C:
				if c, r, err := t.Size(); err == nil && (c != lc || r != lr) {
					lc, lr = c, r
					select {
					case ch <- struct{}{}:
					default:
					}
				}
			case <-done:
				return
			}
		}
	}()
	return ch, func() { close(done) }
}
