package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

var shutdownSignals = []os.Signal{os.Interrupt}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		// A process of another account, such as the service seen by the
		// person at the desktop, exists but cannot be opened.
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer windows.CloseHandle(h)
	var code uint32
	const stillActive = 259
	return windows.GetExitCodeProcess(h, &code) == nil && code == stillActive
}

// lockState makes sure only one helper serves a state directory. Windows
// refuses to open a file a second time when it was opened without sharing.
func lockState(dir string) (func(), error) {
	path, err := windows.UTF16PtrFromString(filepath.Join(dir, "run.lock"))
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(path, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, fmt.Errorf("another galactus-node already runs with state directory %s", dir)
	}
	return func() { windows.CloseHandle(h) }, nil
}

// reprobeSignal: Windows has no user signals; the periodic check is what
// notices changes there.
func reprobeSignal(ctx context.Context) <-chan struct{} { return nil }
