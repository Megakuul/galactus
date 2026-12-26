package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func trayIcon(s trayState) []byte { return iconICO(32, s) }

// trayPreflight waits for the icon of an earlier version to notice that its
// program was replaced (replacedCheck), then takes its place.
func trayPreflight(_ string, replaced func() bool) (func(), error) {
	name, err := windows.UTF16PtrFromString(`Local\GalactusNodeTray`)
	if err != nil {
		return nil, err
	}
	for end := time.Now().Add(3 * trayPoll); ; time.Sleep(200 * time.Millisecond) {
		h, err := windows.CreateMutex(nil, false, name)
		if err == nil {
			return func() { windows.CloseHandle(h) }, nil
		}
		if h != 0 {
			windows.CloseHandle(h)
		}
		if replaced() {
			// Waiting any longer would only keep the old file in use.
			return nil, errors.New("this version of the tray icon was replaced")
		}
		if !errors.Is(err, windows.ERROR_ALREADY_EXISTS) || time.Now().After(end) {
			return nil, fmt.Errorf("the tray icon is already there: %w", err)
		}
	}
}

func openURL(u string) error {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	return exec.Command(filepath.Join(dir, "rundll32.exe"), "url.dll,FileProtocolHandler", u).Start()
}

// trayStop asks for administrator rights: stopping a service needs them.
func trayStop(string) error {
	dir, err := programDir()
	if err != nil {
		return err
	}
	return runElevated(filepath.Join(dir, winExeName), []string{"service", "stop"}, windows.SW_HIDE)
}

// letTrayRead lets the machine's users read the service's status, and only
// that: the directory it lies in stays closed to them.
func letTrayRead(stateDir, file string) {
	if dir, err := serviceStateDir(); err != nil || !strings.EqualFold(dir, stateDir) {
		return
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FR;;;BU)(A;;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return
	}
	if dacl, _, err := sd.DACL(); err == nil {
		windows.SetNamedSecurityInfo(file, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
	}
}

const trayRunKey = `SOFTWARE\Microsoft\Windows\CurrentVersion\Run`

// retireTray removes the icon's program. A running one cannot be deleted, but
// renamed: it notices that (replacedCheck) and ends.
func retireTray(exe string) error {
	old := fmt.Sprintf("%s.old-%d", exe, time.Now().UnixNano())
	if err := os.Rename(exe, old); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	removeOld(exe+".old-*", 4*trayPoll)
	return nil
}

func installTray(e *svcEnv) error {
	dir, err := programDir()
	if err != nil {
		return err
	}
	pe, err := os.ReadFile(filepath.Join(dir, winExeName))
	if err != nil {
		return err
	}
	if err := guiProgram(pe); err != nil {
		return err
	}
	exe := filepath.Join(dir, trayExeName)
	if err := os.WriteFile(exe+".new", pe, 0o755); err != nil {
		return err
	}
	if err := retireTray(exe); err != nil {
		return err
	}
	if err := os.Rename(exe+".new", exe); err != nil {
		return err
	}
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, trayRunKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if err := k.SetStringValue(winServiceName, `"`+exe+`"`); err != nil {
		return err
	}
	// Through Explorer, so that it runs as the person at the desktop and not
	// with this program's administrator rights.
	// The system, for which the installer package runs this, has no desktop; the
	// package starts the icon itself.
	if u, err := windows.GetCurrentProcessToken().GetTokenUser(); err == nil && u.User.Sid.IsWellKnown(windows.WinLocalSystemSid) {
		return nil
	}
	if win, err := windows.GetWindowsDirectory(); err == nil {
		exec.Command(filepath.Join(win, "explorer.exe"), exe).Start()
	}
	e.say("The node is in the notification area of everyone who logs in to this machine.")
	return nil
}

func removeTray(e *svcEnv) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, trayRunKey, registry.SET_VALUE)
	if err == nil {
		k.DeleteValue(winServiceName)
		k.Close()
	}
	if dir, err := programDir(); err == nil {
		if err := retireTray(filepath.Join(dir, trayExeName)); err != nil {
			e.say("warning: the tray icon stays: %v", err)
		}
	}
}

// Uninstalling the service restores the power plans (service_windows.go).
func restoreSleep(e *svcEnv) {}
