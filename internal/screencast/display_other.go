//go:build !linux

package screencast

import (
	"context"
	"errors"
	"runtime"
)

func startDisplay(ctx context.Context, o DisplayOptions) (*Display, error) {
	return nil, errors.New("virtual displays are only implemented on Linux, not on " + runtime.GOOS)
}
