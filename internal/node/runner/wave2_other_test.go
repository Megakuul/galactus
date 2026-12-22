//go:build !linux

package runner

import "testing"

// Containers are a Linux feature.
func containerRunners(t *testing.T) map[string]*Runner { return nil }

func removeEmptyTestSlices() {}
