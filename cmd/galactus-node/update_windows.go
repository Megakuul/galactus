package main

import (
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

// apartFromTerminal: Ctrl+C reaches only the installed program, which then
// ends the build it runs in good order. Under the service manager there is no
// console, and none is opened.
func apartFromTerminal() *syscall.SysProcAttr {
	a := &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
	if h, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleWindow").Call(); h == 0 {
		a.CreationFlags |= windows.CREATE_NO_WINDOW
	}
	return a
}

func killGroup(p *os.Process) { p.Kill() }

func passSignals(*os.Process) (stop func()) { return func() {} }
