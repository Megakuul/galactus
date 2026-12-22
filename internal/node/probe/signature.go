package probe

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// gpuQueryTools are the optional programs Collect asks about graphics APIs.
// Installing one changes the report from "found in a manifest" to the
// device's own answer.
var gpuQueryTools = []string{"vulkaninfo", "glxinfo", "eglinfo", "clinfo", "nvidia-smi"}

// Signature is a cheap digest (no helper programs started, a few stats and
// readdirs) of the inputs whose change means the capability report is
// stale, so that a caller can poll it often and run Collect only when it
// differs from the previous value. Equal signatures do not prove an equal
// report: they cover what changes on a running machine without a reboot.
//
// On every platform it covers the host name, the resolved work directory
// and, for each scheduling tool (schedTools) and graphics query tool, the
// path it resolves to on PATH with symbolic links followed, which on
// store-based systems changes with the tool's version.
//
// On Linux it also covers: the kernel driver bound to each display-class
// PCI device, whether the NVIDIA driver is loaded, the DRM devices and
// /dev/dri nodes with their accessibility, the display servers (the same
// sources as Capabilities.Displays), whether /dev/kvm is accessible,
// battery presence, cgroup v2, the driver's CUDA library, and the listings
// (names, sizes, modification times, link targets) of the CDI directories
// and of the Vulkan, EGL and OpenCL driver manifest directories.
//
// On macOS it covers the OS version and whether the developer tools are
// installed; on Windows battery presence and the session kind.
//
// The value is opaque and comparable only within one process run of the
// same build.
func Signature(o Options) string {
	sum := sha256.Sum256([]byte(strings.Join(signatureLines(host, o), "\n")))
	return hex.EncodeToString(sum[:])
}

// signatureLines is the readable form of the signature: one "key=value"
// line per input, sorted.
func signatureLines(h hostFS, o Options) []string {
	var lines []string
	add := func(key string, values ...string) {
		lines = append(lines, key+"="+strings.Join(values, ","))
	}
	name, _ := os.Hostname()
	add("hostname", name)
	if o.WorkDir != "" {
		// Creating the work directory can move it to another disk.
		add("workdir", existingPath(o.WorkDir))
	}
	tools := append([]string{}, gpuQueryTools...)
	for name := range schedTools {
		tools = append(tools, name)
	}
	for _, name := range tools {
		path := ""
		if h.lookPath != nil {
			if p, err := h.lookPath(name); err == nil {
				path = p
				if real, err := filepath.EvalSymlinks(p); err == nil {
					path = real
				}
			}
		}
		add("tool:"+name, path)
	}
	platformSignature(h, add)
	sort.Strings(lines)
	return lines
}
