package probe

import (
	"bufio"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/megakuul/galactus/internal/proto"
)

func readTrim(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func readUint(path string) (uint64, bool) {
	s := readTrim(path)
	if s == "" {
		return 0, false
	}
	n, err := strconv.ParseUint(s, 0, 64)
	return n, err == nil
}

func collectPlatform(ctx context.Context, o Options, c *proto.Capabilities) {
	c.Kernel = readTrim("/proc/sys/kernel/osrelease")
	c.OSVersion = linuxOSVersion()
	linuxCPU(c)
	mi := meminfo()
	c.MemoryBytes = mi["MemTotal"]
	c.SwapBytes = mi["SwapTotal"]
	c.Disks = linuxDisks(o.WorkDir)
	gpus, meta := linuxGPUs(host)
	c.GPUs = gpus
	setGPUMeta(meta)
	c.KVM = kvmUsable()
	_, err := os.Stat("/sys/fs/cgroup/cgroup.controllers")
	c.CgroupV2 = err == nil
	c.HasBattery, _ = linuxBattery(host)
	for _, d := range linuxDisplays(host) {
		addDisplay(c, d)
	}
	c.IsVM = linuxIsVM(ctx, c.CPU.Flags)
	dmi := func(name string) string { return readTrim("/sys/class/dmi/id/" + name) }
	setComputer(c, dmi("sys_vendor"), dmi("product_name"), dmi("product_family"), dmi("board_vendor"), dmi("board_name"))
	// Boards without such firmware have a device tree with their name.
	if m := strings.Trim(readTrim("/proc/device-tree/model"), "\x00"); c.Maker == "" && strings.HasPrefix(m, "Raspberry Pi ") {
		setComputer(c, "Raspberry Pi", m, "", "", "")
	}
}

func linuxOSVersion() string {
	kv := map[string]string{}
	for _, p := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				kv[k] = strings.Trim(strings.TrimSpace(v), `"'`)
			}
		}
		break
	}
	if kv["NAME"] != "" && kv["VERSION_ID"] != "" {
		return kv["NAME"] + " " + kv["VERSION_ID"]
	}
	if kv["PRETTY_NAME"] != "" {
		return kv["PRETTY_NAME"]
	}
	return kv["NAME"]
}

// armImplementers maps the "CPU implementer" code of /proc/cpuinfo on ARM.
var armImplementers = map[string]string{
	"0x41": "ARM", "0x42": "Broadcom", "0x43": "Cavium", "0x46": "Fujitsu", "0x48": "HiSilicon",
	"0x4e": "NVIDIA", "0x50": "Ampere", "0x51": "Qualcomm", "0x53": "Samsung", "0x61": "Apple", "0xc0": "Ampere",
}

func linuxCPU(c *proto.Capabilities) {
	parseCPUInfo(readFileString("/proc/cpuinfo"), &c.CPU)
	if c.CPU.Threads == 0 {
		c.CPU.Threads = runtimeThreads()
	}
	// Topology from sysfs is authoritative: /proc/cpuinfo lacks package and
	// core ids on ARM and inside some containers.
	type core struct{ pkg, id string }
	pkgs := map[string]struct{}{}
	cores := map[core]struct{}{}
	var maxKHz uint64
	dirs, _ := filepath.Glob("/sys/devices/system/cpu/cpu[0-9]*")
	for _, d := range dirs {
		pkg := readTrim(filepath.Join(d, "topology/physical_package_id"))
		id := readTrim(filepath.Join(d, "topology/core_id"))
		if pkg != "" && id != "" {
			pkgs[pkg] = struct{}{}
			cores[core{pkg, id}] = struct{}{}
		}
		if khz, ok := readUint(filepath.Join(d, "cpufreq/cpuinfo_max_freq")); ok && khz > maxKHz {
			maxKHz = khz
		}
	}
	if len(pkgs) > 0 {
		c.CPU.Sockets = len(pkgs)
		c.CPU.Cores = len(cores)
	}
	if maxKHz > 0 {
		c.CPU.MaxMHz = float64(maxKHz) / 1000
	}
	if c.CPU.Model == "" {
		// ARM boards name the SoC in the device tree, not in cpuinfo.
		c.CPU.Model = strings.TrimRight(readTrim("/sys/firmware/devicetree/base/model"), "\x00")
	}
}

func readFileString(p string) string {
	b, _ := os.ReadFile(p)
	return string(b)
}

// parseCPUInfo fills what /proc/cpuinfo knows. It is separate from the
// sysfs pass so it can be tested with captured files from other machines.
func parseCPUInfo(s string, cpu *proto.CPU) {
	type core struct{ pkg, id string }
	pkgs := map[string]struct{}{}
	cores := map[core]struct{}{}
	threads := 0
	var pkg string
	var mhz float64
	for _, line := range strings.Split(s, "\n") {
		k, v, ok := field(line, ":")
		if !ok {
			continue
		}
		switch k {
		case "processor":
			threads++
		case "model name", "Processor", "cpu model":
			if cpu.Model == "" {
				cpu.Model = v
			}
		case "Hardware", "uarch":
			if cpu.Model == "" {
				cpu.Model = v
			}
		case "vendor_id":
			if cpu.Vendor == "" {
				cpu.Vendor = v
			}
		case "CPU implementer":
			if cpu.Vendor == "" {
				if n, ok := armImplementers[strings.ToLower(v)]; ok {
					cpu.Vendor = n
				} else {
					cpu.Vendor = v
				}
			}
		case "flags", "Features":
			if len(cpu.Flags) == 0 {
				cpu.Flags = strings.Fields(v)
			}
		case "physical id":
			pkg = v
			pkgs[v] = struct{}{}
		case "core id":
			cores[core{pkg, v}] = struct{}{}
		case "cpu MHz":
			if f, err := strconv.ParseFloat(v, 64); err == nil && f > mhz {
				mhz = f
			}
		}
	}
	cpu.Threads = threads
	if len(pkgs) > 0 {
		cpu.Sockets = len(pkgs)
	}
	if len(cores) > 0 {
		cpu.Cores = len(cores)
	}
	if cpu.MaxMHz == 0 {
		// The current frequency is a lower bound when cpufreq is absent (VMs).
		cpu.MaxMHz = mhz
	}
}

func meminfo() map[string]uint64 {
	out := map[string]uint64{}
	for _, line := range strings.Split(readFileString("/proc/meminfo"), "\n") {
		k, v, ok := field(line, ":")
		if !ok {
			continue
		}
		f := strings.Fields(v)
		if len(f) == 0 {
			continue
		}
		n, err := strconv.ParseUint(f[0], 10, 64)
		if err != nil {
			continue
		}
		if len(f) > 1 && f[1] == "kB" {
			n <<= 10
		}
		out[k] = n
	}
	return out
}

type mount struct {
	point, fs, source string
	major, minor      uint64
}

func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func parseMountinfo(s string) []mount {
	var out []mount
	for _, line := range strings.Split(s, "\n") {
		pre, post, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		a, b := strings.Fields(pre), strings.Fields(post)
		if len(a) < 5 || len(b) < 2 {
			continue
		}
		m := mount{point: unescapeMount(a[4]), fs: b[0], source: unescapeMount(b[1])}
		if maj, min, ok := strings.Cut(a[2], ":"); ok {
			m.major, _ = strconv.ParseUint(maj, 10, 64)
			m.minor, _ = strconv.ParseUint(min, 10, 64)
		}
		out = append(out, m)
	}
	return out
}

func mountFor(mounts []mount, path string) (mount, bool) {
	best, found := mount{}, false
	for _, m := range mounts {
		if path == m.point || m.point == "/" || strings.HasPrefix(path, m.point+"/") {
			// Later entries shadow earlier ones at the same mount point.
			if !found || len(m.point) >= len(best.point) {
				best, found = m, true
			}
		}
	}
	return best, found
}

func linuxDisks(workDir string) []proto.Disk {
	mounts := parseMountinfo(readFileString("/proc/self/mountinfo"))
	disks := []proto.Disk{}
	seen := map[string]bool{}
	for _, p := range []string{workDir, "/"} {
		if p == "" {
			continue
		}
		p = existingPath(p)
		var st syscall.Statfs_t
		if err := syscall.Statfs(p, &st); err != nil {
			continue
		}
		d := proto.Disk{Mount: p, TotalBytes: st.Blocks * uint64(st.Bsize), FreeBytes: st.Bavail * uint64(st.Bsize)}
		if m, ok := mountFor(mounts, p); ok {
			d.Mount, d.FS = m.point, m.fs
			d.Rotational = rotational(m)
		}
		if seen[d.Mount] {
			continue
		}
		seen[d.Mount] = true
		disks = append(disks, d)
	}
	return disks
}

func rotational(m mount) bool {
	major, minor := m.major, m.minor
	if major == 0 {
		// btrfs, zfs and friends use anonymous device numbers; the mount
		// source usually names one of the real devices.
		var st syscall.Stat_t
		if !strings.HasPrefix(m.source, "/dev/") || syscall.Stat(m.source, &st) != nil {
			return false
		}
		major, minor = uint64(unix.Major(uint64(st.Rdev))), uint64(unix.Minor(uint64(st.Rdev)))
	}
	dev, err := filepath.EvalSymlinks(fmt.Sprintf("/sys/dev/block/%d:%d", major, minor))
	if err != nil {
		return false
	}
	return blockRotational(dev, 0)
}

func blockRotational(dev string, depth int) bool {
	if depth > 4 {
		return false
	}
	if _, err := os.Stat(filepath.Join(dev, "partition")); err == nil {
		dev = filepath.Dir(dev)
	}
	// Device-mapper and md devices report their own flag unreliably; a
	// volume is as slow as its slowest member.
	slaves, _ := os.ReadDir(filepath.Join(dev, "slaves"))
	if len(slaves) > 0 {
		for _, s := range slaves {
			p, err := filepath.EvalSymlinks(filepath.Join(dev, "slaves", s.Name()))
			if err == nil && blockRotational(p, depth+1) {
				return true
			}
		}
		return false
	}
	return readTrim(filepath.Join(dev, "queue/rotational")) == "1"
}

var pciIDPaths = []string{
	"/usr/share/hwdata/pci.ids",
	"/usr/share/misc/pci.ids",
	"/usr/share/pci.ids",
	"/var/lib/pciutils/pci.ids",
	"/usr/share/misc/pci.ids.gz",
	"/run/current-system/sw/share/pci.ids.gz",
	"/run/current-system/sw/share/hwdata/pci.ids",
}

func openPCIIDs(h hostFS) io.ReadCloser {
	var paths []string
	for _, p := range pciIDPaths {
		paths = append(paths, h.p(p))
	}
	// NixOS has no global hwdata; any copy in the store will do.
	if m, _ := filepath.Glob(h.p("/nix/store/*-hwdata-*/share/hwdata/pci.ids")); len(m) > 0 {
		sort.Strings(m)
		paths = append(paths, m[len(m)-1])
	}
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		if strings.HasSuffix(p, ".gz") {
			gz, err := gzip.NewReader(f)
			if err != nil {
				f.Close()
				continue
			}
			return struct {
				io.Reader
				io.Closer
			}{gz, f}
		}
		return f
	}
	return nil
}

// lookupPCI finds the device names of the given vendor:device pairs in a
// pci.ids database.
func lookupPCI(r io.Reader, want map[[2]uint32]string) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	var vendor uint32
	inVendor := false
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		if line[0] != '\t' {
			if line[0] == 'C' && strings.HasPrefix(line, "C ") {
				// Device classes follow the vendor list.
				return
			}
			id, _, ok := strings.Cut(line, "  ")
			n, err := strconv.ParseUint(id, 16, 32)
			inVendor = ok && err == nil
			vendor = uint32(n)
			continue
		}
		if !inVendor || strings.HasPrefix(line, "\t\t") {
			continue
		}
		id, name, ok := strings.Cut(line[1:], "  ")
		if !ok {
			continue
		}
		n, err := strconv.ParseUint(id, 16, 32)
		if err != nil {
			continue
		}
		key := [2]uint32{vendor, uint32(n)}
		if _, wanted := want[key]; wanted {
			want[key] = strings.TrimSpace(name)
		}
	}
}

var nvidiaVerRe = regexp.MustCompile(`Module(?:\s+for\s+\S+)?\s+(\d[\d.]+)`)

// driNodes lists the device nodes of a DRM device directory in sysfs.
func driNodes(dev string) (render string, all []string) {
	for _, pattern := range []string{"drm/renderD[0-9]*", "drm/card[0-9]*"} {
		m, _ := filepath.Glob(filepath.Join(dev, pattern))
		sort.Strings(m)
		for _, n := range m {
			all = append(all, "/dev/dri/"+filepath.Base(n))
		}
	}
	if len(all) > 0 && strings.HasPrefix(all[0], "/dev/dri/renderD") {
		render = all[0]
	}
	return render, all
}

// pciSiblings reads the other functions of the PCI device that dev, a
// sysfs device directory, is one function of.
func pciSiblings(dev string) []pciFunc {
	i := strings.LastIndex(dev, ".")
	if i < 0 {
		return nil
	}
	m, _ := filepath.Glob(dev[:i] + ".*")
	sort.Strings(m)
	var out []pciFunc
	for _, d := range m {
		if d == dev {
			continue
		}
		v, _ := readUint(filepath.Join(d, "vendor"))
		c, _ := readUint(filepath.Join(d, "class"))
		out = append(out, pciFunc{vendorID: uint32(v), class: uint32(c)})
	}
	return out
}

func linuxGPUs(h hostFS) ([]proto.GPU, []gpuMeta) {
	gpus := []proto.GPU{}
	var meta []gpuMeta
	var facts []gpuFacts
	devs, _ := filepath.Glob(h.p("/sys/bus/pci/devices/*"))
	sort.Strings(devs)
	names := map[[2]uint32]string{}
	for _, d := range devs {
		class, ok := readUint(filepath.Join(d, "class"))
		if !ok || class>>16 != 0x03 {
			continue
		}
		v, _ := readUint(filepath.Join(d, "vendor"))
		id, _ := readUint(filepath.Join(d, "device"))
		m := gpuMeta{vendorID: uint32(v), deviceID: uint32(id), busID: filepath.Base(d), sysfs: d}
		g := proto.GPU{Vendor: vendorName(m.vendorID), Model: fmt.Sprintf("[%04x:%04x]", v, id)}
		if l, err := os.Readlink(filepath.Join(d, "driver")); err == nil {
			m.driver = filepath.Base(l)
			g.Driver = m.driver
			if ver := readTrim(h.p("/sys/module/" + g.Driver + "/version")); ver != "" {
				g.Driver += " " + ver
			}
		}
		g.RenderNode, m.nodes = driNodes(d)
		switch g.Vendor {
		case "amd":
			g.VRAMBytes, _ = readUint(filepath.Join(d, "mem_info_vram_total"))
		case "nvidia":
			info := readFileString(h.p("/proc/driver/nvidia/gpus/" + m.busID + "/information"))
			for _, line := range strings.Split(info, "\n") {
				if k, v, ok := field(line, ":"); ok && k == "Model" && v != "" {
					g.Model = v
				}
			}
			// The module's sysfs version is absent on some builds; the
			// proc file is the driver's own statement.
			if m.driver == "nvidia" && !strings.Contains(g.Driver, " ") {
				if ver := nvidiaDriverVersion(h); ver != "" {
					g.Driver = "nvidia " + ver
				}
			}
		}
		names[[2]uint32{m.vendorID, m.deviceID}] = ""
		gpus = append(gpus, g)
		meta = append(meta, m)
		facts = append(facts, gpuFacts{vendorID: m.vendorID, deviceID: m.deviceID, busID: m.busID, siblings: pciSiblings(d)})
	}
	if len(gpus) > 0 {
		if r := openPCIIDs(h); r != nil {
			lookupPCI(r, names)
			r.Close()
		}
		for i := range gpus {
			n := names[[2]uint32{meta[i].vendorID, meta[i].deviceID}]
			if n != "" && strings.HasPrefix(gpus[i].Model, "[") {
				gpus[i].Model = n
			}
			// The decision uses the pci.ids name, which carries the code
			// name, not the marketing name NVIDIA's driver reports.
			facts[i].model = n
			gpus[i].Integrated = integratedGPU(facts[i])
		}
	}
	// SoC GPUs are platform devices, not PCI.
	cards, _ := filepath.Glob(h.p("/sys/class/drm/card[0-9]*"))
	sort.Strings(cards)
	for _, card := range cards {
		if strings.Contains(filepath.Base(card), "-") {
			continue
		}
		dev, err := filepath.EvalSymlinks(filepath.Join(card, "device"))
		if err != nil {
			continue
		}
		if sub, _ := os.Readlink(filepath.Join(dev, "subsystem")); filepath.Base(sub) == "pci" {
			continue
		}
		drv := ""
		if l, err := os.Readlink(filepath.Join(dev, "driver")); err == nil {
			drv = filepath.Base(l)
		}
		switch drv {
		case "", "simple-framebuffer", "vkms", "vgem", "efi-framebuffer":
			continue
		}
		render, nodes := driNodes(dev)
		if render == "" {
			// A display controller without a render node cannot run jobs.
			continue
		}
		gpus = append(gpus, proto.GPU{Vendor: "other", Model: drv, Driver: drv, Integrated: true, RenderNode: render})
		meta = append(meta, gpuMeta{sysfs: dev, driver: drv, nodes: nodes})
	}
	return gpus, meta
}

func kvmUsable() bool {
	fd, err := unix.Open("/dev/kvm", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	defer unix.Close(fd)
	const kvmGetAPIVersion = 0xAE00
	v, err := unix.IoctlRetInt(fd, kvmGetAPIVersion)
	return err == nil && v == 12
}

// linuxBattery reports whether the machine has a battery of its own and
// whether it currently runs from it.
func linuxBattery(h hostFS) (has, discharging bool) {
	supplies, _ := filepath.Glob(h.p("/sys/class/power_supply/*"))
	mainsOnline := false
	for _, s := range supplies {
		switch readTrim(filepath.Join(s, "type")) {
		case "Battery":
			// Mice, keyboards and headsets report batteries with scope Device.
			if readTrim(filepath.Join(s, "scope")) == "Device" {
				continue
			}
			has = true
			if readTrim(filepath.Join(s, "status")) == "Discharging" {
				discharging = true
			}
		case "Mains", "USB", "USB_C", "USB_PD", "Wireless":
			if readTrim(filepath.Join(s, "online")) == "1" {
				mainsOnline = true
			}
		}
	}
	return has, has && discharging && !mainsOnline
}

// linuxDisplays lists the reachable display servers, wayland before x11.
// Signature calls it too, so it must stay a handful of stats.
func linuxDisplays(h hostFS) []string {
	var out []string
	rt := h.env("XDG_RUNTIME_DIR")
	if rt == "" {
		rt = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	isSocket := func(p string) bool {
		fi, err := os.Stat(p)
		return err == nil && fi.Mode()&os.ModeSocket != 0
	}
	if wd := h.env("WAYLAND_DISPLAY"); wd != "" {
		if !filepath.IsAbs(wd) {
			wd = filepath.Join(rt, wd)
		}
		if isSocket(h.p(wd)) {
			out = append(out, "wayland")
		}
	} else if m, _ := filepath.Glob(filepath.Join(h.p(rt), "wayland-[0-9]*")); len(m) > 0 {
		// A helper started as a service has no WAYLAND_DISPLAY but can
		// still reach the user's compositor.
		for _, p := range m {
			if isSocket(p) {
				out = append(out, "wayland")
				break
			}
		}
	}
	if h.env("DISPLAY") != "" {
		out = append(out, "x11")
	} else if m, _ := filepath.Glob(h.p("/tmp/.X11-unix/X[0-9]*")); len(m) > 0 {
		for _, p := range m {
			if isSocket(p) {
				out = append(out, "x11")
				break
			}
		}
	}
	return out
}

func linuxIsVM(ctx context.Context, flags []string) bool {
	for _, f := range flags {
		if f == "hypervisor" {
			return true
		}
	}
	dmi := strings.ToLower(readTrim("/sys/class/dmi/id/sys_vendor") + " " + readTrim("/sys/class/dmi/id/product_name") + " " + readTrim("/sys/class/dmi/id/board_vendor"))
	for _, s := range []string{"qemu", "kvm", "vmware", "virtualbox", "innotek", "xen", "parallels", "bochs", "virtual machine", "bhyve", "amazon ec2", "google compute engine", "openstack", "apple virtualization"} {
		if strings.Contains(dmi, s) {
			return true
		}
	}
	if t := readTrim("/sys/hypervisor/type"); t != "" {
		return true
	}
	// ARM guests carry no cpuinfo flag and often no DMI.
	if out, ok := run(ctx, "systemd-detect-virt", "--vm"); ok && strings.TrimSpace(out) != "none" {
		return true
	}
	return false
}

func platformLoad(ctx context.Context, s *Sampler, l *proto.Load) {
	f := strings.Fields(strings.SplitN(readFileString("/proc/stat"), "\n", 2)[0])
	if len(f) >= 5 && f[0] == "cpu" {
		var total, idle uint64
		for i, v := range f[1:] {
			n, _ := strconv.ParseUint(v, 10, 64)
			// guest time is already included in user time.
			if i < 8 {
				total += n
			}
			if i == 3 || i == 4 {
				idle += n
			}
		}
		l.CPUPercent = s.cpuDelta(total-idle, total)
	}
	mi := meminfo()
	if mi["MemTotal"] > mi["MemAvailable"] {
		l.MemoryUsedBytes = mi["MemTotal"] - mi["MemAvailable"]
	}
	_, l.OnBattery = linuxBattery(host)

	// The metadata is in the order of Capabilities.GPUs, including cards
	// that only nvidia-smi found.
	if meta := getGPUMeta(); len(meta) > 0 {
		l.GPUs = linuxGPULoad(ctx, host, &s.fdinfo, meta)
	}
}
