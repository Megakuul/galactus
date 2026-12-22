//go:build !linux && !darwin && !windows

package main

// stdinTerminal: raw terminal mode is not implemented for this platform, so
// `run -t` behaves as it does without a local terminal.
func stdinTerminal() terminal { return nil }
