//go:build !linux && !darwin

package main

import (
	"errors"
	"runtime"
)

// Windows runs the helper from a scheduled task with a small supervisor
// script and a log file beside it (packaging/windows/install.ps1). That is
// more than this command does yet, so it points there instead of installing
// half of it.
func platformSupported() error {
	if runtime.GOOS == "windows" {
		return errors.New(`"galactus-node service" is not supported on Windows by this command yet. The installer registers the scheduled task "Galactus node", which starts the helper at your logon: powershell -ExecutionPolicy Bypass -File packaging\windows\install.ps1 -Binary <path to galactus-node.exe> (docs/node-install.md, Windows). Owner settings are stored with "galactus-node config" and apply to the task's helper too`)
	}
	return errors.New(`"galactus-node service" knows systemd (Linux) and launchd (macOS) only. On this system, start "galactus-node run" from your service manager as the user who enrolled`)
}

func platformPreflight(e *svcEnv) error { return platformSupported() }
func platformActive(e *svcEnv) bool     { return false }
func platformInstall(e *svcEnv) error   { return platformSupported() }
func platformUninstall(e *svcEnv) error { return platformSupported() }

func platformStatus(e *svcEnv) svcState {
	if runtime.GOOS == "windows" {
		return svcState{notes: []string{`not managed by this command on Windows; the installer's scheduled task is shown by: schtasks /Query /TN "Galactus node"`}}
	}
	return svcState{notes: []string{"not managed by this command on this system"}}
}
