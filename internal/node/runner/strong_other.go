//go:build !linux

package runner

func strongMain([]string) int { return 125 }
