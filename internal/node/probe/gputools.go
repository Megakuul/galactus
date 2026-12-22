package probe

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/megakuul/galactus/internal/proto"
)

// gpuMeta is what the platform code knows about a GPU beyond the wire
// report; it is used to match tool output to the right entry and to sample
// load later.
type gpuMeta struct {
	vendorID, deviceID uint32
	busID              string // PCI address, e.g. 0000:0b:00.0
	sysfs              string // Linux: /sys/bus/pci/devices/<busID>
	// driver is the kernel driver bound on Linux, without a version. It
	// decides which userspace drivers can serve the GPU.
	driver string
	nodes  []string // Linux: its /dev/dri device nodes
}

var gpuState struct {
	sync.Mutex
	meta []gpuMeta
}

func setGPUMeta(m []gpuMeta) {
	gpuState.Lock()
	gpuState.meta = m
	gpuState.Unlock()
}

func getGPUMeta() []gpuMeta {
	gpuState.Lock()
	defer gpuState.Unlock()
	return append([]gpuMeta(nil), gpuState.meta...)
}

const (
	pciAMD    = 0x1002
	pciNvidia = 0x10de
	pciIntel  = 0x8086
	pciApple  = 0x106b
)

func vendorName(id uint32) string {
	switch id {
	case pciAMD, 0x1022:
		return "amd"
	case pciNvidia:
		return "nvidia"
	case pciIntel:
		return "intel"
	case pciApple:
		return "apple"
	}
	return "other"
}

func vendorFromString(s string) (string, uint32) {
	l := strings.ToLower(s)
	switch {
	case strings.Contains(l, "nvidia"):
		return "nvidia", pciNvidia
	case strings.Contains(l, "amd"), strings.Contains(l, "advanced micro"), strings.Contains(l, "radeon"), strings.Contains(l, "ati "):
		return "amd", pciAMD
	case strings.Contains(l, "intel"):
		return "intel", pciIntel
	case strings.Contains(l, "apple"):
		return "apple", pciApple
	}
	return "other", 0
}

type vkDevice struct {
	api, name, kind, driverInfo string
	vendorID, deviceID          uint32
}

// parseVulkanSummary reads `vulkaninfo --summary`.
func parseVulkanSummary(out string) []vkDevice {
	var devs []vkDevice
	var cur *vkDevice
	inDevices := false
	for _, line := range strings.Split(out, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "Devices:") {
			inDevices = true
			continue
		}
		if !inDevices {
			continue
		}
		if strings.HasPrefix(t, "GPU") && strings.HasSuffix(t, ":") {
			devs = append(devs, vkDevice{})
			cur = &devs[len(devs)-1]
			continue
		}
		if cur == nil {
			continue
		}
		k, v, ok := field(t, "=")
		if !ok {
			continue
		}
		switch k {
		case "apiVersion":
			cur.api = firstVersion(v)
		case "vendorID":
			cur.vendorID = parseHex(v)
		case "deviceID":
			cur.deviceID = parseHex(v)
		case "deviceType":
			cur.kind = v
		case "deviceName":
			cur.name = v
		case "driverInfo":
			cur.driverInfo = v
		}
	}
	return devs
}

func parseHex(s string) uint32 {
	s = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(s)), "0x")
	n, _ := strconv.ParseUint(s, 16, 32)
	return uint32(n)
}

type smiGPU struct {
	name, busID, driver string
	memTotal, memUsed   uint64 // bytes
	util                float64
}

const smiQuery = "--query-gpu=name,pci.bus_id,memory.total,memory.used,utilization.gpu,driver_version"

// parseNvidiaSMI reads the csv,noheader,nounits form of smiQuery.
func parseNvidiaSMI(out string) []smiGPU {
	var gpus []smiGPU
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(line, ",")
		if len(f) < 6 {
			continue
		}
		for i := range f {
			f[i] = strings.TrimSpace(f[i])
		}
		g := smiGPU{name: f[0], busID: strings.ToLower(f[1]), driver: f[5]}
		// Values are MiB and percent; "[N/A]" parses as zero.
		tot, _ := strconv.ParseFloat(f[2], 64)
		used, _ := strconv.ParseFloat(f[3], 64)
		g.memTotal, g.memUsed = uint64(tot)<<20, uint64(used)<<20
		g.util, _ = strconv.ParseFloat(f[4], 64)
		gpus = append(gpus, g)
	}
	return gpus
}

// sameBus compares PCI addresses that may differ in domain width
// (nvidia-smi prints 8 hex digits, sysfs 4).
func sameBus(a, b string) bool {
	norm := func(s string) string {
		s = strings.ToLower(s)
		if i := strings.Index(s, ":"); i > 4 {
			s = s[i-4:]
		}
		return s
	}
	return a != "" && b != "" && norm(a) == norm(b)
}

var cudaRe = regexp.MustCompile(`CUDA Version:\s*([0-9.]+)`)

type glInfo struct {
	version, renderer  string
	vendorID, deviceID uint32
}

var (
	glVersionRe  = regexp.MustCompile(`(?m)^\s*OpenGL (?:core profile )?version(?: string)?:\s*(\S+)`)
	glRendererRe = regexp.MustCompile(`(?m)^\s*OpenGL (?:core profile )?renderer(?: string)?:\s*(.+)$`)
	glVendorIDRe = regexp.MustCompile(`(?m)^\s*Vendor:.*\(0x([0-9a-fA-F]+)\)`)
	glDeviceIDRe = regexp.MustCompile(`(?m)^\s*Device:.*\(0x([0-9a-fA-F]+)\)`)
)

// parseGLInfo reads `glxinfo -B` or `eglinfo -B`.
func parseGLInfo(out string) (glInfo, bool) {
	var g glInfo
	// Prefer the core profile line, which carries the highest version.
	for _, m := range glVersionRe.FindAllStringSubmatch(out, -1) {
		if g.version == "" || strings.Contains(m[0], "core profile") {
			g.version = firstVersion(m[1])
		}
	}
	if m := glRendererRe.FindStringSubmatch(out); m != nil {
		g.renderer = strings.TrimSpace(m[1])
	}
	if m := glVendorIDRe.FindStringSubmatch(out); m != nil {
		g.vendorID = parseHex(m[1])
	}
	if m := glDeviceIDRe.FindStringSubmatch(out); m != nil {
		g.deviceID = parseHex(m[1])
	}
	l := strings.ToLower(g.renderer)
	if g.version == "" || strings.Contains(l, "llvmpipe") || strings.Contains(l, "softpipe") || strings.Contains(l, "swrast") {
		// Software rendering is not a capability of any GPU.
		return g, false
	}
	return g, true
}

type clDevice struct {
	version  string
	vendorID uint32
	isGPU    bool
}

var clRawRe = regexp.MustCompile(`^\s*\[([^\]]+)\]\s+(CL_DEVICE_\w+)\s+(.*)$`)

// parseCLInfoRaw reads `clinfo --raw`.
func parseCLInfoRaw(out string) []clDevice {
	byTag := map[string]*clDevice{}
	var order []string
	for _, line := range strings.Split(out, "\n") {
		m := clRawRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		d := byTag[m[1]]
		if d == nil {
			d = &clDevice{}
			byTag[m[1]] = d
			order = append(order, m[1])
		}
		v := strings.TrimSpace(m[3])
		switch m[2] {
		case "CL_DEVICE_VERSION":
			d.version = firstVersion(v)
		case "CL_DEVICE_VENDOR_ID":
			d.vendorID = parseHex(v)
		case "CL_DEVICE_TYPE":
			d.isGPU = strings.Contains(v, "GPU")
		}
	}
	var devs []clDevice
	for _, t := range order {
		devs = append(devs, *byTag[t])
	}
	return devs
}

func setAPI(g *proto.GPU, api, version string) {
	if version == "" {
		return
	}
	if g.APIs == nil {
		g.APIs = map[string]string{}
	}
	if _, ok := g.APIs[api]; !ok {
		g.APIs[api] = version
	}
}

// toolRuns records which query tools ran successfully. Where one did, its
// answer stands, including "this GPU does not support the API".
type toolRuns struct {
	vk, gl, cl, smi bool
}

// applyGPUTools asks the graphics tools that happen to be installed what the
// drivers support, and fills in what the platform code could not.
func applyGPUTools(ctx context.Context, c *proto.Capabilities) toolRuns {
	meta := getGPUMeta()
	if len(meta) != len(c.GPUs) {
		meta = make([]gpuMeta, len(c.GPUs))
	}
	var vk, smi, smiPlain, glx, cl string
	var okVK, okSMI, okSMIPlain, okGL, okCL bool
	var wg sync.WaitGroup
	wg.Add(4)
	go func() { defer wg.Done(); vk, okVK = run(ctx, "vulkaninfo", "--summary") }()
	go func() {
		defer wg.Done()
		smi, okSMI = run(ctx, "nvidia-smi", smiQuery, "--format=csv,noheader,nounits")
		if okSMI {
			smiPlain, okSMIPlain = run(ctx, "nvidia-smi")
		}
	}()
	go func() {
		defer wg.Done()
		if glx, okGL = run(ctx, "glxinfo", "-B"); !okGL {
			glx, okGL = run(ctx, "eglinfo", "-B")
		}
	}()
	go func() { defer wg.Done(); cl, okCL = run(ctx, "clinfo", "--raw") }()
	wg.Wait()

	if okSMI {
		cuda := ""
		if okSMIPlain {
			if m := cudaRe.FindStringSubmatch(smiPlain); m != nil {
				cuda = m[1]
			}
		}
		for _, s := range parseNvidiaSMI(smi) {
			idx := -1
			for i := range c.GPUs {
				if sameBus(meta[i].busID, s.busID) {
					idx = i
				}
			}
			if idx < 0 {
				for i := range c.GPUs {
					if c.GPUs[i].Vendor == "nvidia" && c.GPUs[i].VRAMBytes == 0 {
						idx = i
						break
					}
				}
			}
			if idx < 0 {
				// A compute-only card that the platform enumeration missed.
				c.GPUs = append(c.GPUs, proto.GPU{Vendor: "nvidia"})
				meta = append(meta, gpuMeta{vendorID: pciNvidia, busID: s.busID})
				idx = len(c.GPUs) - 1
			}
			g := &c.GPUs[idx]
			if s.name != "" {
				g.Model = s.name
			}
			if s.memTotal > 0 {
				g.VRAMBytes = s.memTotal
			}
			if s.driver != "" {
				g.Driver = "nvidia " + s.driver
			}
			setAPI(g, "cuda", cuda)
		}
	}
	if okVK {
		for _, d := range parseVulkanSummary(vk) {
			if strings.Contains(d.kind, "CPU") {
				continue
			}
			for i := range c.GPUs {
				g := &c.GPUs[i]
				match := meta[i].vendorID == d.vendorID && (meta[i].deviceID == d.deviceID || meta[i].deviceID == 0)
				if meta[i].vendorID == 0 {
					match = len(c.GPUs) == 1 || g.Vendor == vendorName(d.vendorID)
				}
				if !match {
					continue
				}
				setAPI(g, "vulkan", d.api)
				if g.Model == "" || strings.HasPrefix(g.Model, "[") {
					g.Model = strings.TrimSpace(strings.Split(d.name, " (")[0])
				}
				switch {
				case strings.Contains(d.kind, "INTEGRATED"):
					g.Integrated = true
				case strings.Contains(d.kind, "DISCRETE"):
					g.Integrated = false
				}
			}
		}
	}
	if okGL {
		if g, ok := parseGLInfo(glx); ok {
			for i := range c.GPUs {
				match := false
				switch {
				case g.vendorID != 0 && meta[i].vendorID != 0:
					match = g.vendorID == meta[i].vendorID && (g.deviceID == 0 || meta[i].deviceID == 0 || g.deviceID == meta[i].deviceID)
				case len(c.GPUs) == 1:
					match = true
				default:
					v, _ := vendorFromString(g.renderer)
					match = v == c.GPUs[i].Vendor
				}
				if match {
					setAPI(&c.GPUs[i], "opengl", g.version)
					if c.GPUs[i].Model == "" || strings.HasPrefix(c.GPUs[i].Model, "[") {
						c.GPUs[i].Model = strings.TrimSpace(strings.Split(g.renderer, " (")[0])
					}
				}
			}
		}
	}
	if okCL {
		for _, d := range parseCLInfoRaw(cl) {
			if !d.isGPU {
				continue
			}
			for i := range c.GPUs {
				if (meta[i].vendorID != 0 && meta[i].vendorID == d.vendorID) || (meta[i].vendorID == 0 && len(c.GPUs) == 1) {
					setAPI(&c.GPUs[i], "opencl", d.version)
				}
			}
		}
	}
	setGPUMeta(meta)
	return toolRuns{vk: okVK, gl: okGL, cl: okCL, smi: okSMI}
}

// nvidiaLoad samples utilisation of NVIDIA GPUs, keyed by PCI address.
func nvidiaLoad(ctx context.Context) []smiGPU {
	out, ok := run(ctx, "nvidia-smi", smiQuery, "--format=csv,noheader,nounits")
	if !ok {
		return nil
	}
	return parseNvidiaSMI(out)
}
