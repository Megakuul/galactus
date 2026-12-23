//go:build !linux

package runner

func bwrapMain([]string) int     { return 125 }
func bwrapInitMain([]string) int { return 125 }
