//go:build !linux

package project

// limitMemory does nothing here; galactusd runs on Linux.
func limitMemory(int, uint64) error { return nil }
