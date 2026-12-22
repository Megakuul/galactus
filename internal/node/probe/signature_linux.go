package probe

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/sys/unix"
)

func boolString(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// accessible reports whether this process may open a device for reading
// and writing, without opening it.
func accessible(path string) bool {
	return unix.Access(path, unix.R_OK|unix.W_OK) == nil
}

// listingSignature describes a directory's content without reading files.
// The resolved location is part of it because store-based systems keep
// every modification time at the epoch: there an update shows only as a
// different link target.
func listingSignature(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "-"
	}
	real, _ := filepath.EvalSymlinks(dir)
	parts := []string{real}
	for _, e := range entries { // sorted by name
		part := e.Name()
		if fi, err := e.Info(); err == nil {
			part += fmt.Sprintf("/%d/%d", fi.Size(), fi.ModTime().UnixNano())
			if fi.Mode()&os.ModeSymlink != 0 {
				target, _ := os.Readlink(filepath.Join(dir, e.Name()))
				part += "/" + target
			}
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, " ")
}

func fileSignature(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return "-"
	}
	return fmt.Sprintf("%d/%d", fi.Size(), fi.ModTime().UnixNano())
}

func platformSignature(h hostFS, add func(key string, values ...string)) {
	devs, _ := filepath.Glob(h.p("/sys/bus/pci/devices/*"))
	for _, d := range devs {
		class, ok := readUint(filepath.Join(d, "class"))
		if !ok || class>>16 != 0x03 {
			continue
		}
		driver := ""
		if l, err := os.Readlink(filepath.Join(d, "driver")); err == nil {
			driver = filepath.Base(l)
		}
		add("pci:"+filepath.Base(d), readTrim(filepath.Join(d, "vendor")), readTrim(filepath.Join(d, "device")), driver)
	}
	add("nvidia", boolString(h.exists("/proc/driver/nvidia/version")))

	// Connectors (card1-DP-1) are left out: plugging in a monitor does
	// not change what the machine can do.
	var drm []string
	for _, n := range dirNames(h.p("/sys/class/drm"), -1) {
		if (strings.HasPrefix(n, "card") || strings.HasPrefix(n, "renderD")) && !strings.Contains(n, "-") {
			drm = append(drm, n)
		}
	}
	sort.Strings(drm)
	add("drm", drm...)
	var nodes []string
	for _, n := range dirNames(h.p("/dev/dri"), -1) {
		if strings.HasPrefix(n, "card") || strings.HasPrefix(n, "renderD") {
			nodes = append(nodes, n+":"+boolString(accessible(h.p("/dev/dri/"+n))))
		}
	}
	sort.Strings(nodes)
	add("dri", nodes...)

	add("displays", linuxDisplays(h)...)
	add("kvm", boolString(accessible(h.p("/dev/kvm"))))
	battery, _ := linuxBattery(h)
	add("battery", boolString(battery))
	add("cgroup2", boolString(h.exists("/sys/fs/cgroup/cgroup.controllers")))
	add("libcuda", cudaLibrary(h))

	for _, d := range cdiDirs {
		add("cdi:"+d, listingSignature(h.p(d)))
	}
	vkFiles, vkDirs := vulkanManifestSources(h)
	eglFiles, eglDirs := eglVendorSources(h)
	for _, f := range append(vkFiles, eglFiles...) {
		add("manifest:"+f, fileSignature(h.p(f)))
	}
	for _, d := range append(append(vkDirs, eglDirs...), openCLVendorDirs(h)...) {
		add("manifests:"+d, listingSignature(h.p(d)))
	}
}
