package probe

import (
	"os/exec"
	"syscall"
)

// hideWindow keeps helper programs from flashing a console window while the
// user works on the machine.
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}
