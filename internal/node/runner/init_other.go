//go:build !linux && !darwin

package runner

import (
	"fmt"
	"os"
)

func nixEnvMain(args []string) int {
	fmt.Fprintln(os.Stderr, "galactus-node: nix dev environments are not used on this platform")
	return 125
}

func nixEnvCached(base, rel, key string) (script, shell string) { return "", "" }

func initMain(args []string) int {
	fmt.Fprintln(os.Stderr, "galactus-node: the init wrapper is not used on this platform")
	return 125
}
