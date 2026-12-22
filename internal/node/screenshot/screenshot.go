// Package screenshot captures the screen of the machine the helper runs on,
// with whatever the platform offers. It is best effort by nature: a headless
// server has nothing to show, and the error says why.
package screenshot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

var pngMagic = []byte("\x89PNG\r\n\x1a\n")

// Capture returns a PNG of the whole screen.
func Capture(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	png, err := capture(ctx)
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(png, pngMagic) {
		return nil, errors.New("the screenshot tool did not produce a PNG image")
	}
	return png, nil
}

// attempt is one way of taking a screenshot.
type attempt struct {
	tool string
	// args produce the image on stdout, or in the file named by {file}.
	args []string
	env  []string
}

// try runs the attempts in order and returns the first image. The error
// lists what was tried, so the user knows what to install.
func try(ctx context.Context, attempts []attempt, none string) ([]byte, error) {
	var failures []string
	for _, a := range attempts {
		path, err := exec.LookPath(a.tool)
		if err != nil {
			continue
		}
		args := append([]string(nil), a.args...)
		file := ""
		for i, arg := range args {
			if strings.Contains(arg, "{file}") {
				if file == "" {
					dir, err := os.MkdirTemp("", "galactus-shot-")
					if err != nil {
						return nil, err
					}
					defer os.RemoveAll(dir)
					file = filepath.Join(dir, "screen.png")
				}
				args[i] = strings.ReplaceAll(arg, "{file}", file)
			}
		}
		cmd := exec.CommandContext(ctx, path, args...)
		cmd.Env = append(os.Environ(), a.env...)
		cmd.WaitDelay = time.Second
		hide(cmd)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err = cmd.Run()
		out := stdout.Bytes()
		if err == nil && file != "" {
			out, err = os.ReadFile(file)
		}
		if err == nil && bytes.HasPrefix(out, pngMagic) {
			return out, nil
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" && err != nil {
			msg = err.Error()
		}
		if msg == "" {
			msg = "no image produced"
		}
		if len(msg) > 200 {
			msg = msg[:200]
		}
		failures = append(failures, fmt.Sprintf("%s: %s", a.tool, msg))
	}
	if len(failures) == 0 {
		return nil, errors.New(none)
	}
	return nil, errors.New("screenshot failed: " + strings.Join(failures, "; "))
}
