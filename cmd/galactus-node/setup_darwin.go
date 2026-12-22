package main

import (
	"os"
	"path/filepath"
	"strings"
)

// The helper's own request (caffeinate, awake.go) stops a Mac from sleeping
// when idle. A MacBook still sleeps when its lid closes; the one switch
// against that is `pmset disablesleep`, which Apple does not document in
// pmset(1) and which needs root. This file records that setup turned it on.
const lidMarker = "lid-sleep-disabled"

func preventSleep(e *svcEnv) {
	lid, err := e.run("ioreg", "-r", "-k", "AppleClamshellState", "-d", "1")
	if err != nil || !strings.Contains(lid, "AppleClamshellState") {
		e.say("This Mac now stays awake while the helper runs (it has no lid to close).")
		return
	}
	if out, _ := e.run("pmset", "-g"); !sleepDisabled(out) {
		if !e.asRoot("Keeping this Mac awake with its lid closed.", "pmset -a disablesleep 1") {
			e.say("Until then it stays awake while the helper runs, but not with its lid closed.")
			return
		}
		if err := os.WriteFile(filepath.Join(e.stateDir, lidMarker), nil, 0o600); err != nil {
			e.say("warning: `service uninstall` will not know that it has to undo this (sudo pmset -a disablesleep 0): %v", err)
		}
	}
	e.say("This Mac now stays awake, also with its lid closed. Do not carry it running in a bag: it gets hot.")
}

func sleepDisabled(pmset string) bool {
	for _, l := range strings.Split(pmset, "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[0] == "SleepDisabled" {
			return f[1] == "1"
		}
	}
	return false
}

func restoreSleep(e *svcEnv) {
	marker := filepath.Join(e.stateDir, lidMarker)
	if _, err := os.Stat(marker); err != nil {
		return
	}
	if e.asRoot("Letting this Mac sleep again when its lid closes.", "pmset -a disablesleep 0") {
		os.Remove(marker)
		e.say("Restored the sleep settings.")
	}
}
