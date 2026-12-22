//go:build !linux

package probe

import "github.com/megakuul/galactus/internal/proto"

// platformGPUFiles has nothing to add outside Linux: macOS and Windows
// report their graphics APIs from the system's own inventory, which needs
// no optional tool.
func platformGPUFiles(c *proto.Capabilities, ran toolRuns) []string { return nil }

// NvidiaCDISpec returns the path of the CDI specification that declares the
// NVIDIA GPUs to container runtimes. CDI specifications are a Linux
// mechanism, so it is always empty here.
func NvidiaCDISpec() string { return "" }
