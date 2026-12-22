package main

import (
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
)

// The tray icon is a program of its own (`galactus-node tray`) in the
// desktop session, because the helper often runs where there is no desktop:
// from boot, or as a Windows service. It only reads status.json, so it needs
// no connection to the helper and nothing it does can disturb a job.

const (
	trayExeName = "galactus-node-tray.exe" // Windows, see tray_windows.go
	trayPoll    = 3 * time.Second
	trayMaxLine = 80
	// Quitting ends the helper too, not only its icon: whoever wants the
	// machine for themselves for a while finds the switch here.
	trayQuit = "Quit until the next start"
)

type trayState string

const (
	trayOff  trayState = "off"  // not connected
	trayIdle trayState = "idle" // connected
	trayBusy trayState = "busy" // jobs are running
)

// trayView is what the icon and its menu show.
type trayView struct {
	State trayState `json:"state"`
	Lines []string  `json:"lines"`
	URL   string    `json:"url"`
}

func readTray(stateDir string, alive func(pid int) bool) trayView {
	s, err := readStatus(stateDir)
	if err != nil {
		return trayView{State: trayOff, Lines: []string{"Galactus: this node has not run yet"}}
	}
	v := trayView{State: trayOff}
	switch {
	case !alive(s.PID):
		v.Lines = append(v.Lines, "Galactus: not running")
	case !s.Connected:
		v.Lines = append(v.Lines, "Galactus: not connected")
		if s.LastError != "" {
			v.Lines = append(v.Lines, s.LastError)
		}
	case s.Jobs > 0:
		v.State = trayBusy
		v.Lines = append(v.Lines, fmt.Sprintf("Galactus: %d job(s) running", s.Jobs))
	case s.Limits.Paused:
		v.State = trayIdle
		v.Lines = append(v.Lines, "Galactus: connected, paused")
	default:
		v.State = trayIdle
		v.Lines = append(v.Lines, "Galactus: connected, no jobs")
	}
	if s.Name != "" {
		v.Lines = append(v.Lines, "Node: "+s.Name)
	}
	for i, l := range v.Lines {
		l = strings.Join(strings.Fields(l), " ")
		if r := []rune(l); len(r) > trayMaxLine {
			l = string(r[:trayMaxLine-1]) + "…"
		}
		v.Lines[i] = l
	}
	// The console is on the standard port of the host that nodes connect to.
	if u, err := url.Parse(s.URL); err == nil && u.Hostname() != "" {
		host := u.Hostname()
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		v.URL = "https://" + host + "/"
	}
	return v
}

// replacedCheck reports when this program's file is gone or another one: the
// helper was removed or updated, and this copy should make way. Call it first
// thing: what is replaced before that goes unnoticed.
func replacedCheck() func() bool {
	exe, err := os.Executable()
	if err != nil {
		return func() bool { return false }
	}
	was, err := os.Stat(exe)
	if err != nil {
		return func() bool { return os.IsNotExist(err) }
	}
	return func() bool {
		now, err := os.Stat(exe)
		return err != nil || now.Size() != was.Size() || !now.ModTime().Equal(was.ModTime())
	}
}
