package probe

// Written from Apple's documentation of sysctl, system_profiler, pmset,
// vm_stat and ioreg. It cross-compiles but has not run on a real Mac.

import (
	"context"
	"encoding/binary"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/megakuul/galactus/internal/proto"
)

func sysctlU64(name string) uint64 {
	if v, err := unix.SysctlUint64(name); err == nil {
		return v
	}
	if v, err := unix.SysctlUint32(name); err == nil {
		return uint64(v)
	}
	return 0
}

func sysctlStr(name string) string {
	s, _ := unix.Sysctl(name)
	return strings.TrimSpace(s)
}

func collectPlatform(ctx context.Context, o Options, c *proto.Capabilities) {
	if v := sysctlStr("kern.osproductversion"); v != "" {
		c.OSVersion = "macOS " + v
	}
	c.Kernel = sysctlStr("kern.osrelease")

	c.CPU.Model = sysctlStr("machdep.cpu.brand_string")
	c.CPU.Vendor = sysctlStr("machdep.cpu.vendor")
	if c.CPU.Vendor == "" && c.Arch == "arm64" {
		c.CPU.Vendor = "Apple"
	}
	c.CPU.Sockets = int(sysctlU64("hw.packages"))
	c.CPU.Cores = int(sysctlU64("hw.physicalcpu"))
	if n := int(sysctlU64("hw.logicalcpu")); n > 0 {
		c.CPU.Threads = n
	}
	// Only Intel Macs publish a frequency.
	if hz := sysctlU64("hw.cpufrequency_max"); hz > 0 {
		c.CPU.MaxMHz = float64(hz) / 1e6
	}
	c.CPU.Flags = darwinFlags(ctx, c.Arch)

	c.MemoryBytes = sysctlU64("hw.memsize")
	// struct xsw_usage { uint64 total, avail, used; ... }
	if raw, err := unix.SysctlRaw("vm.swapusage"); err == nil && len(raw) >= 8 {
		c.SwapBytes = binary.LittleEndian.Uint64(raw[:8])
	}
	c.Disks = darwinDisks(ctx, o.WorkDir)
	c.GPUs, c.Displays = darwinGPUs(ctx, c.Arch)
	if c.Displays == nil {
		c.Displays = []string{}
	}
	setGPUMeta(make([]gpuMeta, len(c.GPUs)))

	has, _ := darwinBattery(ctx)
	c.HasBattery = has
	c.IsVM = sysctlU64("kern.hv_vmm_present") == 1
	setComputer(c, "Apple", sysctlStr("hw.model"), "", "", "")
}

func darwinFlags(ctx context.Context, arch string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(f string) {
		if f != "" && !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	if arch == "amd64" {
		// Apple's names are upper case with dots: AVX1.0, SSE4.2, AVX2.
		rename := map[string]string{"avx1.0": "avx", "sse4.1": "sse4_1", "sse4.2": "sse4_2", "sse3": "pni"}
		for _, key := range []string{"machdep.cpu.features", "machdep.cpu.leaf7_features", "machdep.cpu.extfeatures"} {
			for _, f := range strings.Fields(strings.ToLower(sysctlStr(key))) {
				if r, ok := rename[f]; ok {
					f = r
				}
				add(f)
			}
		}
	} else if out, ok := run(ctx, "sysctl", "hw.optional"); ok {
		for _, line := range strings.Split(out, "\n") {
			k, v, ok := field(line, ":")
			if !ok || v != "1" {
				continue
			}
			name := k[strings.LastIndex(k, ".")+1:]
			name = strings.ToLower(strings.TrimPrefix(name, "FEAT_"))
			if name == "advsimd" {
				add("asimd")
				name = "neon"
			}
			add(name)
		}
	}
	for _, f := range goCPUFlags() {
		add(f)
	}
	return out
}

func cstr(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

func darwinDisks(ctx context.Context, workDir string) []proto.Disk {
	disks := []proto.Disk{}
	seen := map[string]bool{}
	for _, p := range []string{workDir, "/"} {
		if p == "" {
			continue
		}
		p = existingPath(p)
		var st unix.Statfs_t
		if err := unix.Statfs(p, &st); err != nil {
			continue
		}
		d := proto.Disk{
			Mount:      cstr(st.Mntonname[:]),
			FS:         cstr(st.Fstypename[:]),
			TotalBytes: st.Blocks * uint64(st.Bsize),
			FreeBytes:  st.Bavail * uint64(st.Bsize),
		}
		if seen[d.Mount] {
			continue
		}
		seen[d.Mount] = true
		// diskutil prints <key>SolidState</key><true/> for SSDs.
		if out, ok := run(ctx, "diskutil", "info", "-plist", d.Mount); ok {
			if i := strings.Index(out, "<key>SolidState</key>"); i >= 0 {
				rest := strings.TrimSpace(out[i+len("<key>SolidState</key>"):])
				d.Rotational = strings.HasPrefix(rest, "<false")
			}
		}
		disks = append(disks, d)
	}
	return disks
}

func darwinGPUs(ctx context.Context, arch string) ([]proto.GPU, []string) {
	out, _, ok := runTimeout(ctx, 15*time.Second, nil, "system_profiler", "SPDisplaysDataType", "-json")
	if !ok {
		return []proto.GPU{}, nil
	}
	gpus, hasDisplay := parseSPDisplays(out, arch)
	var displays []string
	// A helper started over ssh or as a daemon is outside the Aqua session
	// and cannot open windows even when a monitor is attached.
	if mgr, ok := run(ctx, "launchctl", "managername"); ok && strings.TrimSpace(mgr) == "Aqua" && hasDisplay {
		displays = append(displays, "quartz")
	}
	return gpus, displays
}

func darwinBattery(ctx context.Context) (has, onBattery bool) {
	out, ok := run(ctx, "pmset", "-g", "batt")
	if !ok {
		return false, false
	}
	return strings.Contains(out, "InternalBattery"), strings.Contains(out, "'Battery Power'")
}

func platformLoad(ctx context.Context, s *Sampler, l *proto.Load) {
	// Without Mach host_statistics (which needs cgo) the per-process CPU
	// shares from ps are the closest cheap figure for whole-machine usage.
	if out, ok := run(ctx, "ps", "-A", "-o", "%cpu="); ok {
		var sum float64
		for _, f := range strings.Fields(out) {
			v, _ := strconv.ParseFloat(strings.Replace(f, ",", ".", 1), 64)
			sum += v
		}
		if n := runtimeThreads(); n > 0 {
			l.CPUPercent = sum / float64(n)
		}
	}
	if out, ok := run(ctx, "vm_stat"); ok {
		l.MemoryUsedBytes = parseVMStat(out)
	}
	_, l.OnBattery = darwinBattery(ctx)
	n := len(getGPUMeta())
	if n == 0 {
		return
	}
	l.GPUs = make([]proto.GPULoad, n)
	if out, ok := run(ctx, "ioreg", "-r", "-d", "1", "-w", "0", "-c", "IOAccelerator"); ok {
		utils := gpuUtilRe.FindAllStringSubmatch(out, -1)
		mems := gpuMemRe.FindAllStringSubmatch(out, -1)
		for i := 0; i < n; i++ {
			if i < len(utils) {
				l.GPUs[i].UtilPercent, _ = strconv.ParseFloat(utils[i][1], 64)
			}
			if i < len(mems) {
				l.GPUs[i].VRAMUsedBytes, _ = strconv.ParseUint(mems[i][1], 10, 64)
			}
		}
	}
}
