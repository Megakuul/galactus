//go:build !linux && !darwin && !windows

package screencast

import (
	"errors"
	"runtime"
)

func openSource(o Options) (*source, error) {
	return nil, errors.New("screen streaming is not implemented on " + runtime.GOOS)
}
