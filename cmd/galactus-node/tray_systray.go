//go:build linux || windows

package main

import (
	"flag"
	"log"
	"slices"
	"time"

	"fyne.io/systray"
)

func cmdTray(args []string) error {
	replaced := replacedCheck()
	fs := flag.NewFlagSet("tray", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "state directory of the node to show (default: the background service's)")
	auto := fs.Bool("autostart", false, "started at login: end without a word on a machine whose user has no node")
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
	if *auto {
		if _, err := readStatus(*stateDir); err != nil {
			return nil
		}
	}
	unlock, err := trayPreflight(*stateDir, replaced)
	if err != nil {
		return err
	}
	defer unlock()
	systray.Run(func() { trayMenu(*stateDir, replaced) }, nil)
	return nil
}

func trayMenu(stateDir string, replaced func() bool) {
	var lines []*systray.MenuItem
	for range 3 {
		m := systray.AddMenuItem("", "")
		m.Disable()
		m.Hide()
		lines = append(lines, m)
	}
	systray.AddSeparator()
	open := systray.AddMenuItem("Open Galactus", "Open the control panel in the browser")
	quit := systray.AddMenuItem(trayQuit, "Ends the running jobs and takes this node offline; it is back at the next start")

	var shown trayView
	show := func() {
		v := readTray(stateDir, processAlive)
		if v.State == shown.State && v.URL == shown.URL && slices.Equal(v.Lines, shown.Lines) {
			return
		}
		if v.State != shown.State {
			systray.SetIcon(trayIcon(v.State))
		}
		for i, m := range lines {
			if i < len(v.Lines) {
				m.SetTitle(v.Lines[i])
				m.Show()
			} else {
				m.Hide()
			}
		}
		systray.SetTooltip(v.Lines[0])
		if v.URL == "" {
			open.Disable()
		} else {
			open.Enable()
		}
		shown = v
	}
	show()
	go func() {
		t := time.NewTicker(trayPoll)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				if replaced() {
					systray.Quit()
					return
				}
				show()
			case <-open.ClickedCh:
				if err := openURL(shown.URL); err != nil {
					log.Printf("cannot open %s: %v", shown.URL, err)
				}
			case <-quit.ClickedCh:
				if err := trayStop(stateDir); err != nil {
					log.Printf("cannot stop the node: %v", err)
					continue
				}
				systray.Quit()
				return
			}
		}
	}()
}
