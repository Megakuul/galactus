package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func trayIcon(s trayState) []byte { return iconPNG(64, s, false) }

func trayPreflight(stateDir string, _ func() bool) (func(), error) {
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		if _, err := os.Stat(filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "bus")); err != nil {
			return nil, errors.New("there is no desktop session here to show an icon in (no session bus)")
		}
	}
	return oneTray(stateDir)
}

func openURL(u string) error {
	cmd := exec.Command("xdg-open", u)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

const trayUnit = "galactus-node-tray"

func trayDesktopFile(e *svcEnv) string {
	base := e.getenv("XDG_CONFIG_HOME")
	if base == "" || !filepath.IsAbs(base) {
		base = filepath.Join(e.home, ".config")
	}
	return filepath.Join(base, "autostart", trayUnit+".desktop")
}

// desktopWord quotes one word of a desktop file's Exec line. The line is
// unescaped twice: as a string of the file, then as a command.
func desktopWord(s string) string {
	s = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", `$`, `\$`).Replace(s)
	s = strings.ReplaceAll(s, `\`, `\\`)
	return `"` + strings.ReplaceAll(s, "%", "%%") + `"`
}

func installTray(e *svcEnv) error {
	path := trayDesktopFile(e)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	text := fmt.Sprintf(`[Desktop Entry]
Type=Application
Name=Galactus node
Comment=Shows whether this machine is connected to Galactus
Exec=%s tray --autostart --state-dir %s
NoDisplay=true
X-GNOME-Autostart-enabled=true
`, desktopWord(e.exe), desktopWord(e.stateDir))
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		return err
	}
	if e.getenv("WAYLAND_DISPLAY") == "" && e.getenv("DISPLAY") == "" {
		e.say("The tray icon appears at the next desktop login (%s).", path)
		return nil
	}
	e.systemctl("stop", trayUnit+".service")
	args := []string{"--user", "--collect", "--quiet", "--unit=" + trayUnit, e.exe, "tray", "--state-dir", e.stateDir}
	if out, err := e.run("systemd-run", args...); err != nil {
		return fmt.Errorf("it starts at the next login, but not now: %w", commandFailed(out, err, "systemd-run", args...))
	}
	e.say("The node is in the notification area, now and at every login. GNOME shows such icons only with the AppIndicator extension.")
	return nil
}

func removeTray(e *svcEnv) {
	if err := os.Remove(trayDesktopFile(e)); err != nil {
		return
	}
	e.systemctl("stop", trayUnit+".service")
	e.say("Removed the tray icon.")
}
