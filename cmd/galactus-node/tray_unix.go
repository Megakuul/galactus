//go:build linux || darwin

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// oneTray makes this the only tray icon of the node, ending the one before
// it: after an update or a new login that one is the outdated one.
func oneTray(stateDir string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(stateDir, "tray.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(end) {
			f.Close()
			return nil, fmt.Errorf("another tray icon for %s does not make way: %w", stateDir, err)
		}
		// The file is locked, so whoever wrote its process ID is alive.
		b := make([]byte, 32)
		n, _ := f.ReadAt(b, 0)
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b[:n]))); err == nil && pid > 1 && pid != os.Getpid() {
			syscall.Kill(pid, syscall.SIGTERM)
		}
	}
	f.Truncate(0)
	f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	return func() { f.Close() }, nil
}

func trayStop(stateDir string) error {
	e, err := newSvcEnv(stateDir)
	if err != nil {
		return err
	}
	return platformStop(e)
}
