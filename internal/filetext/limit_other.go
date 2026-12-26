//go:build !linux

package filetext

// limitSelf does nothing here; galactusd runs on Linux.
func limitSelf(uint64) error { return nil }
