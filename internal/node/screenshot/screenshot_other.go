//go:build !linux && !darwin && !windows

package screenshot

import (
	"context"
	"errors"
	"os/exec"
)

func hide(*exec.Cmd) {}

func capture(ctx context.Context) ([]byte, error) {
	return nil, errors.New("screenshots are not implemented on this operating system")
}
