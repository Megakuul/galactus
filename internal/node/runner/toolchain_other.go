//go:build !windows

package runner

// Linux and macOS nodes build the toolchain from the project's flake.
func platformToolchain() *pkgToolchain { return nil }
