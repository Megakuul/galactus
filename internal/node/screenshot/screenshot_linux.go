package screenshot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

func hide(*exec.Cmd) {}

func capture(ctx context.Context) ([]byte, error) {
	rt := os.Getenv("XDG_RUNTIME_DIR")
	if rt == "" {
		rt = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	wayland := os.Getenv("WAYLAND_DISPLAY")
	if wayland == "" {
		// A helper running as a service has no session environment.
		if m, _ := filepath.Glob(filepath.Join(rt, "wayland-[0-9]")); len(m) > 0 {
			wayland = filepath.Base(m[0])
		}
	}
	x11 := os.Getenv("DISPLAY")
	if x11 == "" {
		if m, _ := filepath.Glob("/tmp/.X11-unix/X[0-9]*"); len(m) > 0 {
			x11 = ":" + filepath.Base(m[0])[1:]
		}
	}
	if wayland == "" && x11 == "" {
		return nil, errors.New("no display server: this node has neither a Wayland nor an X11 session the helper can reach")
	}
	var attempts []attempt
	if wayland != "" {
		env := []string{"WAYLAND_DISPLAY=" + wayland, "XDG_RUNTIME_DIR=" + rt}
		attempts = append(attempts,
			// wlroots compositors (sway, Hyprland, niri, river, ...).
			attempt{tool: "grim", args: []string{"-t", "png", "-"}, env: env},
			// The big desktops do not implement the wlroots protocol.
			attempt{tool: "spectacle", args: []string{"--background", "--nonotify", "--fullscreen", "--output", "{file}"}, env: env},
			attempt{tool: "gnome-screenshot", args: []string{"--file", "{file}"}, env: env},
		)
	}
	if x11 != "" {
		env := []string{"DISPLAY=" + x11}
		attempts = append(attempts,
			attempt{tool: "import", args: []string{"-silent", "-window", "root", "png:-"}, env: env},
			attempt{tool: "maim", args: []string{"--format", "png"}, env: env},
			attempt{tool: "scrot", args: []string{"--overwrite", "{file}"}, env: env},
		)
	}
	return try(ctx, attempts, "no screenshot tool installed: grim (Wayland, wlroots), spectacle (KDE), gnome-screenshot (GNOME), or ImageMagick import / maim / scrot (X11)")
}
