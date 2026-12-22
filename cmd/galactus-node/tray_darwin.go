package main

import (
	"bytes"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// A menu bar icon needs Cocoa, which Go reaches only through cgo, and the
// helper is built without it (every release is cross-compiled). macOS brings
// an interpreter that speaks to Cocoa: osascript with JavaScript. The script
// draws what this process writes to a file.
//
//go:embed tray_darwin.js
var trayScript string

const trayLabel = agentLabel + ".tray"

func cmdTray(args []string) error {
	fs := flag.NewFlagSet("tray", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "state directory of the node to show (default: the background service's)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *stateDir == "" {
		dir, err := serviceStateDir()
		if err != nil {
			return err
		}
		*stateDir = dir
	}
	unlock, err := oneTray(*stateDir)
	if err != nil {
		return err
	}
	defer unlock()
	tmp, err := os.MkdirTemp("", "galactus-tray-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	file := filepath.Join(tmp, "view.json")
	var last []byte
	write := func() error {
		v := readTray(*stateDir, processAlive)
		b, err := json.Marshal(struct {
			trayView
			Icon string `json:"icon"`
		}{v, base64.StdEncoding.EncodeToString(iconPNG(44, v.State, true))})
		if err != nil || bytes.Equal(b, last) {
			return err
		}
		last = b
		if err := os.WriteFile(file+".tmp", b, 0o600); err != nil {
			return err
		}
		return os.Rename(file+".tmp", file)
	}
	if err := write(); err != nil {
		return err
	}
	var out strings.Builder
	cmd := exec.Command("/usr/bin/osascript", "-l", "JavaScript", "-e", trayScript, file, fmt.Sprint(os.Getpid()), trayQuit)
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	replaced := replacedCheck()
	t := time.NewTicker(trayPoll)
	defer t.Stop()
	for {
		select {
		case err := <-done:
			if err != nil {
				return fmt.Errorf("the menu bar icon ended: %w: %s", err, strings.TrimSpace(out.String()))
			}
			// It ends by itself only when somebody chose to quit.
			return trayStop(*stateDir)
		case <-t.C:
			if replaced() {
				cmd.Process.Kill()
				<-done
				return nil
			}
			write() // the next tick tries again
		}
	}
}

func trayPlistPath(e *svcEnv) string {
	return filepath.Join(e.home, "Library", "LaunchAgents", trayLabel+".plist")
}

// KeepAlive only after a failure: quitting is a normal end.
const trayPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- Shows the Galactus node of this Mac in the menu bar. Written by
     "galactus-node setup"; "galactus-node service uninstall" removes it. -->
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
		<string>tray</string>
		<string>--state-dir</string>
		<string>%s</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>ThrottleInterval</key>
	<integer>60</integer>
	<key>LimitLoadToSessionType</key>
	<string>Aqua</string>
</dict>
</plist>
`

func installTray(e *svcEnv) error {
	path := trayPlistPath(e)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	text := fmt.Sprintf(trayPlist, trayLabel, html.EscapeString(e.exe), html.EscapeString(e.stateDir))
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		return err
	}
	e.run("launchctl", "bootout", "gui/"+e.uid+"/"+trayLabel)
	if out, err := e.run("launchctl", "bootstrap", "gui/"+e.uid, path); err != nil {
		return fmt.Errorf("it starts at the next login, but not now: %w", commandFailed(out, err, "launchctl", "bootstrap", "gui/"+e.uid, path))
	}
	e.say("The node is in the menu bar, now and at every login.")
	return nil
}

func removeTray(e *svcEnv) {
	if err := os.Remove(trayPlistPath(e)); err != nil {
		return
	}
	e.run("launchctl", "bootout", "gui/"+e.uid+"/"+trayLabel)
	e.say("Removed the menu bar icon.")
}
