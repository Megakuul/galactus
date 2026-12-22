package screenshot

// Written from the screencapture(1) manual; not run on a real Mac. macOS
// asks the user once to grant the helper "Screen Recording" permission;
// until then the image shows only the desktop background.

import (
	"context"
	"os/exec"
)

func hide(*exec.Cmd) {}

func capture(ctx context.Context) ([]byte, error) {
	return try(ctx, []attempt{
		// -x: no shutter sound.
		{tool: "screencapture", args: []string{"-x", "-t", "png", "{file}"}},
	}, "screencapture is missing")
}
