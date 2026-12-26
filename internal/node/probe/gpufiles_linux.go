package probe

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

// splitList splits a colon separated environment value, dropping empties.
func splitList(s string) []string {
	var out []string
	for _, e := range strings.Split(s, ":") {
		if e != "" {
			out = append(out, e)
		}
	}
	return out
}

// vulkanManifestSources returns where the Vulkan loader looks for driver
// manifests, as explicitly named files and as directories, following the
// loader's own rules (LoaderDriverInterface.md): VK_DRIVER_FILES, or its
// old name VK_ICD_FILENAMES, replaces the search path altogether.
func vulkanManifestSources(h hostFS) (files, dirs []string) {
	override := h.env("VK_DRIVER_FILES")
	if override == "" {
		override = h.env("VK_ICD_FILENAMES")
	}
	if override != "" {
		for _, e := range splitList(override) {
			if fi, err := os.Stat(h.p(e)); err == nil && fi.IsDir() {
				dirs = append(dirs, e)
			} else {
				files = append(files, e)
			}
		}
		return files, dirs
	}
	files = splitList(h.env("VK_ADD_DRIVER_FILES"))
	home := h.env("HOME")
	var bases []string
	addBase := func(b string) {
		if b != "" && filepath.IsAbs(b) {
			bases = append(bases, b)
		}
	}
	orDefault := func(v, def string) string {
		if v == "" {
			return def
		}
		return v
	}
	if v := h.env("XDG_CONFIG_HOME"); v != "" {
		addBase(v)
	} else if home != "" {
		addBase(filepath.Join(home, ".config"))
	}
	for _, d := range splitList(orDefault(h.env("XDG_CONFIG_DIRS"), "/etc/xdg")) {
		addBase(d)
	}
	addBase("/etc")
	if v := h.env("XDG_DATA_HOME"); v != "" {
		addBase(v)
	} else if home != "" {
		addBase(filepath.Join(home, ".local/share"))
	}
	for _, d := range splitList(orDefault(h.env("XDG_DATA_DIRS"), "/usr/local/share:/usr/share")) {
		addBase(d)
	}
	// NixOS keeps drivers out of every standard location and patches the
	// loader to look here; the helper may run without that in XDG_DATA_DIRS.
	addBase("/run/opengl-driver/share")
	addBase("/usr/local/share")
	addBase("/usr/share")
	seen := map[string]bool{}
	for _, b := range bases {
		d := filepath.Join(b, "vulkan/icd.d")
		if !seen[d] {
			seen[d] = true
			dirs = append(dirs, d)
		}
	}
	return files, dirs
}

func eglVendorSources(h hostFS) (files, dirs []string) {
	// libglvnd's overrides, each replacing the default search.
	if v := h.env("__EGL_VENDOR_LIBRARY_FILENAMES"); v != "" {
		return splitList(v), nil
	}
	if v := h.env("__EGL_VENDOR_LIBRARY_DIRS"); v != "" {
		return nil, splitList(v)
	}
	return nil, []string{
		"/etc/glvnd/egl_vendor.d",
		"/usr/share/glvnd/egl_vendor.d",
		"/usr/local/share/glvnd/egl_vendor.d",
		"/run/opengl-driver/share/glvnd/egl_vendor.d",
	}
}

func openCLVendorDirs(h hostFS) []string {
	// ocl-icd reads $OCL_ICD_VENDORS instead of its default directory.
	if v := h.env("OCL_ICD_VENDORS"); v != "" {
		return []string{v}
	}
	return []string{"/etc/OpenCL/vendors", "/run/opengl-driver/etc/OpenCL/vendors"}
}

var cdiDirs = []string{"/etc/cdi", "/var/run/cdi", "/run/cdi"}

// manifestFiles expands the sources to real file paths, in a fixed order.
func manifestFiles(h hostFS, files, dirs []string, pattern string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, f := range files {
		add(h.p(f))
	}
	for _, d := range dirs {
		m, _ := filepath.Glob(filepath.Join(h.p(d), pattern))
		sort.Strings(m)
		for _, f := range m {
			add(f)
		}
	}
	return out
}

// libraryInstalled checks the library a manifest points to. A bare name is
// resolved by the dynamic linker, whose search the probe cannot repeat, so
// it is taken on trust; a path is checked, which catches manifests left
// behind by a removed driver.
func libraryInstalled(h hostFS, manifest, library string) bool {
	switch {
	case filepath.IsAbs(library):
		return h.exists(library)
	case strings.Contains(library, "/"):
		_, err := os.Stat(filepath.Join(filepath.Dir(manifest), library))
		return err == nil
	}
	return true
}

type vkICD struct {
	kind, api, manifest string
}

// vulkanICDs lists the installed Vulkan drivers that can serve a local GPU.
func vulkanICDs(h hostFS) []vkICD {
	files, dirs := vulkanManifestSources(h)
	var out []vkICD
	for _, f := range manifestFiles(h, files, dirs, "*.json") {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		m, ok := parseICDManifest(data)
		if !ok {
			continue
		}
		// Multilib systems install 32-bit drivers next to the native ones.
		if a := m.ICD.LibraryArch; a != "" && a != strconv.Itoa(strconv.IntSize) {
			continue
		}
		kind, api := vulkanICDKind(m.ICD.LibraryPath, f), firstVersion(m.ICD.APIVersion)
		if kind == "" || api == "" || !libraryInstalled(h, f, m.ICD.LibraryPath) {
			continue
		}
		out = append(out, vkICD{kind: kind, api: api, manifest: f})
	}
	return out
}

// glVendors maps the installed OpenGL implementations ("mesa", "nvidia") to
// their EGL vendor library.
func glVendors(h hostFS) map[string]string {
	files, dirs := eglVendorSources(h)
	out := map[string]string{}
	for _, f := range manifestFiles(h, files, dirs, "*.json") {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		m, ok := parseICDManifest(data)
		if !ok || !libraryInstalled(h, f, m.ICD.LibraryPath) {
			continue
		}
		if v := glVendor(m.ICD.LibraryPath); v != "" {
			if _, dup := out[v]; !dup {
				out[v] = m.ICD.LibraryPath
			}
		}
	}
	return out
}

// openCLImpls lists the installed OpenCL implementations that drive GPUs.
func openCLImpls(h hostFS) []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range manifestFiles(h, nil, openCLVendorDirs(h), "*.icd") {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		lib := strings.TrimSpace(strings.SplitN(strings.TrimSpace(string(data)), "\n", 2)[0])
		impl := openCLImpl(lib)
		if impl == "" || seen[impl] || !libraryInstalled(h, f, lib) {
			continue
		}
		seen[impl] = true
		out = append(out, impl)
	}
	sort.Strings(out)
	return out
}

// nvidiaDriverVersion is the version of the loaded proprietary NVIDIA
// kernel driver, "" when it is not loaded.
func nvidiaDriverVersion(h hostFS) string {
	if m := nvidiaVerRe.FindStringSubmatch(readFileString(h.p("/proc/driver/nvidia/version"))); m != nil {
		return m[1]
	}
	return ""
}

// cudaLibrary finds the driver's CUDA library. It ships with the driver's
// userspace, not with the CUDA toolkit, so its presence next to a loaded
// kernel driver means CUDA programs can start.
func cudaLibrary(h hostFS) string {
	dirs := []string{
		"/run/opengl-driver/lib",
		"/usr/lib/x86_64-linux-gnu",
		"/usr/lib/aarch64-linux-gnu",
		"/usr/lib64",
		"/usr/lib",
		"/usr/lib/wsl/lib",
	}
	dirs = append(dirs, splitList(h.env("LD_LIBRARY_PATH"))...)
	for _, d := range dirs {
		if !filepath.IsAbs(d) {
			continue
		}
		p := filepath.Join(d, "libcuda.so.1")
		if h.exists(p) {
			return p
		}
	}
	return ""
}

// nvidiaCDISpec returns the path of a Container Device Interface
// specification that declares NVIDIA GPUs, "" if there is none.
func nvidiaCDISpec(h hostFS) string {
	for _, d := range cdiDirs {
		entries, _ := os.ReadDir(h.p(d))
		for _, e := range entries { // ReadDir sorts by name
			switch filepath.Ext(e.Name()) {
			case ".yaml", ".yml", ".json":
			default:
				continue
			}
			p := filepath.Join(d, e.Name())
			if data, err := os.ReadFile(h.p(p)); err == nil && mentionsNvidiaCDI(data) {
				return p
			}
		}
	}
	return ""
}

// NvidiaCDISpec returns the path of the CDI specification through which a
// container runtime can inject the NVIDIA GPUs together with the driver
// libraries (`--device nvidia.com/gpu=all`). It is empty when there is no
// such file; containers then see at most the bare device nodes.
func NvidiaCDISpec() string { return nvidiaCDISpec(host) }

// fdinfoDriver reports whether a kernel driver publishes engine times in
// DRM fdinfo.
func fdinfoDriver(driver string) bool {
	switch driver {
	case "i915", "xe", "amdgpu", "panfrost", "panthor", "v3d", "etnaviv", "asahi":
		return true
	}
	return isMSM(driver)
}

// gpuLoadSource names how the load of a GPU is sampled: "nvidia-smi",
// "sysfs" (amdgpu's gpu_busy_percent), "fdinfo" or "" for none.
func gpuLoadSource(m gpuMeta) string {
	switch {
	case m.vendorID == pciNvidia && m.driver != "nouveau":
		return "nvidia-smi"
	case m.driver == "amdgpu" && fileReadable(filepath.Join(m.sysfs, "gpu_busy_percent")):
		return "sysfs"
	case fdinfoDriver(m.driver) && len(m.nodes) > 0:
		return "fdinfo"
	}
	return ""
}

func fileReadable(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// notInstalledOrFailed words why the answer of a query tool is missing.
func notInstalledOrFailed(h hostFS, tools ...string) string {
	var have []string
	for _, t := range tools {
		if h.hasTool(t) {
			have = append(have, t)
		}
	}
	if len(have) == 0 {
		return strings.Join(tools, " and ") + " not installed"
	}
	return strings.Join(have, " and ") + " failed"
}

// platformGPUFiles fills in the graphics APIs that the query tools did not
// report, from the files the drivers install, and returns remarks for
// Capabilities.Notes.
func platformGPUFiles(c *proto.Capabilities, ran toolRuns) []string {
	return applyGPUFiles(host, c, getGPUMeta(), ran)
}

func applyGPUFiles(h hostFS, c *proto.Capabilities, meta []gpuMeta, ran toolRuns) []string {
	if len(c.GPUs) == 0 || len(meta) != len(c.GPUs) {
		return nil
	}
	var notes []string
	nvidiaVer := nvidiaDriverVersion(h)

	for i, m := range meta {
		// Only a PCI device that sysfs listed can be unbound or handed to a
		// virtual machine: platform devices have no address, and a card
		// that only nvidia-smi reported has a driver by definition.
		if m.busID == "" || m.sysfs == "" {
			continue
		}
		switch m.driver {
		case "":
			notes = append(notes, fmt.Sprintf("GPU %s (%s) has no kernel driver bound and cannot be used", c.GPUs[i].Model, m.busID))
		case "vfio-pci":
			notes = append(notes, fmt.Sprintf("GPU %s (%s) is bound to vfio-pci, reserved for a virtual machine", c.GPUs[i].Model, m.busID))
		}
	}

	// A tool that ran is authoritative even where it reported nothing: it
	// asked the driver, the files only show what is installed.
	if !ran.vk {
		set := false
		icds := vulkanICDs(h)
		for i, m := range meta {
			best := ""
			for _, icd := range icds {
				// Mesa's drivers open the render node; NVIDIA's uses its
				// own device files.
				if icd.kind != vkNvidia && c.GPUs[i].RenderNode == "" {
					continue
				}
				if vulkanICDServes(icd.kind, m) && (best == "" || versionLess(best, icd.api)) {
					best = icd.api
				}
			}
			if best != "" && c.GPUs[i].APIs["vulkan"] == "" {
				setAPI(&c.GPUs[i], "vulkan", best)
				set = true
			}
		}
		if set {
			notes = append(notes, "Vulkan version is the api_version of the driver's ICD manifest, not a device query ("+notInstalledOrFailed(h, "vulkaninfo")+")")
		}
	}

	if !ran.gl {
		set := false
		vendors := glVendors(h)
		for i, m := range meta {
			value := ""
			switch {
			case m.driver == "nvidia":
				if _, ok := vendors["nvidia"]; ok {
					value = unknownVersion("nvidia")
					if nvidiaVer != "" {
						value = unknownVersion("nvidia " + nvidiaVer)
					}
				}
			case mesaGLDriver(m.driver) && c.GPUs[i].RenderNode != "":
				if lib, ok := vendors["mesa"]; ok {
					value = unknownVersion("mesa")
					real, _ := filepath.EvalSymlinks(h.p(lib))
					for _, p := range []string{lib, strings.TrimPrefix(real, h.root)} {
						if v := mesaVersionFromPath(p); v != "" {
							value = unknownVersion("mesa " + v)
							break
						}
					}
				}
			}
			if value != "" && c.GPUs[i].APIs["opengl"] == "" {
				setAPI(&c.GPUs[i], "opengl", value)
				set = true
			}
		}
		if set {
			notes = append(notes, "OpenGL driver found through its GLVND vendor file; the OpenGL version is unknown ("+notInstalledOrFailed(h, "glxinfo", "eglinfo")+")")
		}
	}

	if !ran.cl {
		set := false
		impls := openCLImpls(h)
		rusticl := h.env("RUSTICL_ENABLE")
		for i, m := range meta {
			for _, impl := range impls {
				if !openCLServes(impl, m, rusticl) || c.GPUs[i].APIs["opencl"] != "" {
					continue
				}
				setAPI(&c.GPUs[i], "opencl", unknownVersion(impl))
				set = true
			}
		}
		if set {
			notes = append(notes, "OpenCL driver found through its ICD file; the OpenCL version is unknown ("+notInstalledOrFailed(h, "clinfo")+")")
		}
	}

	if nvidiaVer != "" {
		hasNvidia, set := false, false
		usable := cudaLibrary(h) != "" || h.hasTool("nvidia-smi")
		for i, m := range meta {
			if m.driver != "nvidia" {
				continue
			}
			hasNvidia = true
			if usable && c.GPUs[i].APIs["cuda"] == "" {
				setAPI(&c.GPUs[i], "cuda", unknownVersion("nvidia "+nvidiaVer))
				set = true
			}
		}
		if set {
			notes = append(notes, "CUDA is assumed from the loaded NVIDIA driver and its userspace libraries; the CUDA version is unknown ("+notInstalledOrFailed(h, "nvidia-smi")+")")
		}
		_, podman := c.Tools["podman"]
		_, docker := c.Tools["docker"]
		if hasNvidia && (podman || docker) && nvidiaCDISpec(h) == "" {
			notes = append(notes, "NVIDIA driver "+nvidiaVer+" is loaded but no CDI spec exists: containers get the GPU devices without matching libraries; generate one with `nvidia-ctk cdi generate --output=/etc/cdi/nvidia.yaml`")
		}
	}

	// Root reads the fdinfo of every process; then the figure is complete.
	if os.Geteuid() != 0 {
		seen := map[string]bool{}
		for i, m := range meta {
			if gpuLoadSource(m) != "fdinfo" {
				continue
			}
			who := c.GPUs[i].Vendor + " (" + m.driver + ")"
			if !seen[who] {
				seen[who] = true
				notes = append(notes, "GPU utilisation for "+who+" is measured from DRM fdinfo of this user's processes only")
			}
		}
	}
	return notes
}

// Bounds of one fdinfo scan. Readdirnames of /proc/<pid>/fd is in ascending
// order and devices are opened early in a process's life, so a process with
// a runaway number of descriptors loses nothing that matters.
const (
	maxFDsPerProcess = 4096
	maxFdinfoReads   = 1024
)

func dirNames(dir string, limit int) []string {
	f, err := os.Open(dir)
	if err != nil {
		return nil
	}
	defer f.Close()
	names, _ := f.Readdirnames(limit)
	return names
}

// fdinfoRecheck is the number of scans after which the open files of a
// process are listed again.
const fdinfoRecheck = 10

// scanFdinfo collects the DRM clients of all processes it may look into:
// those of the same user, or everything as root. gpuOf maps a device node
// and PCI address to a GPU index, or -1.
//
// Finding the DRM descriptors costs one readlink per open file, about 15 ms
// for a desktop session's 3500 files, too much for every load sample. So
// the descriptors of a process are listed when it is first seen and then
// only on every fdinfoRecheck-th scan, staggered by process id to keep the
// cost even; in between only the fdinfo of the descriptors found then is
// read. A GPU opened by a process after it was first seen is therefore
// noticed up to fdinfoRecheck samples late. A descriptor closed since reads
// as nothing, or as some other file that is not a DRM client.
// Callers skip the scan altogether when no GPU needs it.
func scanFdinfo(h hostFS, s *fdinfoSampler, gpuOf func(node, pdev string) int) map[fdinfoKey]drmClient {
	out := map[fdinfoKey]drmClient{}
	known := make(map[string][]drmFD, len(s.drmFDs))
	reads := 0
	proc := h.p("/proc")
	s.scans++
	for _, pid := range dirNames(proc, -1) {
		if pid[0] < '0' || pid[0] > '9' {
			continue
		}
		fds, seen := s.drmFDs[pid]
		if !seen || int(pid[len(pid)-1]-'0') == s.scans%fdinfoRecheck {
			fds = []drmFD{}
			fdDir := proc + "/" + pid + "/fd/"
			for _, fd := range dirNames(fdDir, maxFDsPerProcess) {
				if target, err := os.Readlink(fdDir + fd); err == nil && strings.HasPrefix(target, "/dev/dri/") {
					fds = append(fds, drmFD{fd: fd, node: target})
				}
			}
		}
		// Rebuilt on every scan, so exited processes are forgotten.
		known[pid] = fds
		for _, d := range fds {
			if reads++; reads > maxFdinfoReads {
				break
			}
			data, err := os.ReadFile(proc + "/" + pid + "/fdinfo/" + d.fd)
			if err != nil {
				continue
			}
			c, ok := parseFdinfo(string(data))
			if !ok {
				continue
			}
			gpu := gpuOf(d.node, c.pdev)
			if gpu < 0 {
				continue
			}
			key := fdinfoKey{gpu: gpu, id: c.id}
			if have, dup := out[key]; dup {
				have.merge(c)
				c = have
			}
			out[key] = c
		}
	}
	s.drmFDs = known
	return out
}

// fdinfoGPU builds the device lookup for scanFdinfo over the given GPUs.
func fdinfoGPU(meta []gpuMeta, want []int) func(node, pdev string) int {
	return func(node, pdev string) int {
		for _, i := range want {
			// The address is the better key: device node numbers differ
			// inside containers. Platform devices have none.
			if pdev != "" && meta[i].busID != "" {
				if meta[i].busID == pdev {
					return i
				}
				continue
			}
			for _, n := range meta[i].nodes {
				if n == node {
					return i
				}
			}
		}
		return -1
	}
}

// linuxGPULoad samples every GPU, in the order of meta, which is the order
// of Capabilities.GPUs.
func linuxGPULoad(ctx context.Context, h hostFS, fs *fdinfoSampler, meta []gpuMeta) []proto.GPULoad {
	loads := make([]proto.GPULoad, len(meta))
	var smi []smiGPU
	smiTried := false
	var viaFdinfo []int
	for i, m := range meta {
		switch gpuLoadSource(m) {
		case "nvidia-smi":
			if !smiTried {
				smi, smiTried = nvidiaLoad(ctx), true
			}
			for _, g := range smi {
				if sameBus(g.busID, m.busID) {
					loads[i] = proto.GPULoad{UtilPercent: g.util, VRAMUsedBytes: g.memUsed}
				}
			}
		case "sysfs":
			if v, ok := readUint(filepath.Join(m.sysfs, "gpu_busy_percent")); ok {
				loads[i].UtilPercent = float64(v)
			}
			loads[i].VRAMUsedBytes, _ = readUint(filepath.Join(m.sysfs, "mem_info_vram_used"))
		case "fdinfo":
			viaFdinfo = append(viaFdinfo, i)
		}
	}
	if len(viaFdinfo) == 0 {
		*fs = fdinfoSampler{}
		return loads
	}
	cur := fdinfoSample{clients: scanFdinfo(h, fs, fdinfoGPU(meta, viaFdinfo))}
	cur.at = time.Now()
	sampled := fs.update(cur)
	for _, i := range viaFdinfo {
		loads[i] = sampled[i]
		// The driver's own total is exact where it exists; fdinfo counts
		// shared buffers twice and sees one user only.
		if v, ok := readUint(filepath.Join(meta[i].sysfs, "mem_info_vram_used")); ok {
			loads[i].VRAMUsedBytes = v
		}
	}
	return loads
}
