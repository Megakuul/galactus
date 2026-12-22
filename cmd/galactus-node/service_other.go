//go:build !linux && !darwin && !windows

package main

import "errors"

func platformSupported() error {
	return errors.New(`"galactus-node service" knows systemd (Linux), launchd (macOS) and Windows services only. On this system, start "galactus-node run" from your service manager as the user who enrolled`)
}

func platformPreflight(e *svcEnv) error { return platformSupported() }
func platformActive(e *svcEnv) bool     { return false }
func platformInstall(e *svcEnv) error   { return platformSupported() }
func platformUninstall(e *svcEnv) error { return platformSupported() }

func platformStatus(e *svcEnv) svcState {
	return svcState{notes: []string{"not managed by this command on this system"}}
}

func preventSleep(e *svcEnv)      {}
func restoreSleep(e *svcEnv)      {}
func installTray(e *svcEnv) error { return nil }
func removeTray(e *svcEnv)        {}

func cmdTray([]string) error {
	return errors.New("there is no tray icon on this system")
}

func platformStop(e *svcEnv) error  { return platformSupported() }
func platformStart(e *svcEnv) error { return platformSupported() }
