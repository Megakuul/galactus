package runner

import (
	"context"
	"io"
	"strings"
)

// pkgToolchain makes a project's package-manager toolchain present before a
// job runs and returns the environment the job needs for it. Windows nodes
// use it with Scoop (requirement R8.2); the indirection exists so that the
// runner's side of it can be tested where there is no Windows.
type pkgToolchain struct {
	detect func(tree string) bool
	ensure func(ctx context.Context, tree, cacheDir string, note func(string), out io.Writer) (map[string]string, error)
}

// setEnv sets a variable of a job's environment. With fold the name is
// matched without regard to case, as Windows does: a job must not end up
// with both "Path" and "PATH".
func setEnv(env map[string]string, k, v string, fold bool) {
	if fold {
		for old := range env {
			if old != k && strings.EqualFold(old, k) {
				delete(env, old)
			}
		}
	}
	env[k] = v
}
