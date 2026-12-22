//go:build linux

package sandbox

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"syscall"
)

// netfwdArg makes this executable act as the forwarder of a sandbox with
// egress filtering instead of whatever it normally is:
//
//	<exe> __galactus-netfwd exec <listen addr> <proxy socket> -- <command...>
//	<exe> __galactus-netfwd serve <proxy socket>      (listener on fd 3)
//
// "exec" opens the listener (so it exists before the command's first
// request), starts "serve" as a child that carries each TCP connection to
// the proxy's unix socket, and then becomes the command. The command keeps
// its place in the process tree, which Process.Interrupt depends on.
//
// It is hooked in from init, before main: the sandbox starts the forwarder
// by running os.Executable(), and that must work for galactusd and for
// every test binary without each main having to know about it.
const netfwdArg = "__galactus-netfwd"

func init() {
	if len(os.Args) < 4 || os.Args[1] != netfwdArg {
		return
	}
	err := netfwd(os.Args[2:])
	fmt.Fprintln(os.Stderr, "galactus sandbox forwarder:", err)
	os.Exit(125)
}

func netfwd(args []string) error {
	switch args[0] {
	case "exec":
		if len(args) < 5 || args[3] != "--" {
			return fmt.Errorf("usage: exec <addr> <socket> -- <command...>")
		}
		l, err := net.Listen("tcp", args[1])
		if err != nil {
			return err
		}
		f, err := l.(*net.TCPListener).File()
		if err != nil {
			return err
		}
		child := exec.Command(os.Args[0], netfwdArg, "serve", args[2])
		child.ExtraFiles = []*os.File{f}
		// No stdio of the command: its pipes must reach end of file when
		// the command exits, not when the forwarder does.
		if err := child.Start(); err != nil {
			return err
		}
		f.Close()
		l.Close()
		return syscall.Exec(args[4], args[4:], os.Environ())
	case "serve":
		l, err := net.FileListener(os.NewFile(3, "listener"))
		if err != nil {
			return err
		}
		for {
			c, err := l.Accept()
			if err != nil {
				return err
			}
			go func() {
				defer c.Close()
				up, err := net.Dial("unix", args[1])
				if err != nil {
					return
				}
				defer up.Close()
				go func() {
					_, _ = io.Copy(up, c)
					_ = up.(*net.UnixConn).CloseWrite()
				}()
				_, _ = io.Copy(c, up)
			}()
		}
	}
	return fmt.Errorf("unknown mode %q", args[0])
}
