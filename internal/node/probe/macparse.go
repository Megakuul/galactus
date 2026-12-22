package probe

// Parsers for macOS tool output, kept free of build tags so they are tested
// on every platform.

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"github.com/megakuul/galactus/internal/proto"
)

var sizeRe = regexp.MustCompile(`(?i)([\d.]+)\s*(GB|MB|KB)`)

func parseSize(s string) uint64 {
	m := sizeRe.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	f, _ := strconv.ParseFloat(m[1], 64)
	switch strings.ToUpper(m[2]) {
	case "GB":
		return uint64(f * (1 << 30))
	case "MB":
		return uint64(f * (1 << 20))
	}
	return uint64(f * (1 << 10))
}

// parseSPDisplays reads `system_profiler SPDisplaysDataType -json`.
func parseSPDisplays(out string, arch string) (gpus []proto.GPU, hasDisplay bool) {
	gpus = []proto.GPU{}
	var doc struct {
		Items []map[string]any `json:"SPDisplaysDataType"`
	}
	if json.Unmarshal([]byte(out), &doc) != nil {
		return gpus, false
	}
	str := func(m map[string]any, k string) string {
		s, _ := m[k].(string)
		return s
	}
	for _, it := range doc.Items {
		g := proto.GPU{Model: str(it, "sppci_model")}
		if g.Model == "" {
			g.Model = str(it, "_name")
		}
		g.Vendor, _ = vendorFromString(str(it, "spdisplays_vendor") + " " + g.Model)
		if v := str(it, "spdisplays_vram"); v != "" {
			g.VRAMBytes = parseSize(v)
		}
		if v := str(it, "spdisplays_vram_shared"); v != "" {
			g.VRAMBytes = parseSize(v)
			g.Integrated = true
		}
		if g.Vendor == "apple" || (g.Vendor == "intel" && str(it, "sppci_bus") == "spdisplays_builtin") {
			// Apple silicon GPUs use unified memory: no dedicated VRAM figure.
			g.Integrated = true
		}
		metal := str(it, "spdisplays_mtlgpufamilysupport")
		if metal == "" {
			metal = str(it, "spdisplays_metal")
		}
		switch {
		case strings.Contains(metal, "metal4"):
			setAPI(&g, "metal", "4")
		case strings.Contains(metal, "metal3"):
			setAPI(&g, "metal", "3")
		case strings.Contains(metal, "metal2"):
			setAPI(&g, "metal", "2")
		case metal != "" && !strings.Contains(metal, "notsupported"):
			setAPI(&g, "metal", "1")
		}
		// Every Mac that runs a supported macOS has the frozen system
		// OpenGL 4.1 and OpenCL 1.2 implementations.
		setAPI(&g, "opengl", "4.1")
		setAPI(&g, "opencl", "1.2")
		if d, ok := it["spdisplays_ndrvs"].([]any); ok && len(d) > 0 {
			hasDisplay = true
		}
		gpus = append(gpus, g)
	}
	return gpus, hasDisplay
}

var (
	vmPageSizeRe = regexp.MustCompile(`page size of (\d+) bytes`)
	gpuUtilRe    = regexp.MustCompile(`"Device Utilization %"\s*=\s*(\d+)`)
	gpuMemRe     = regexp.MustCompile(`"In use system memory"\s*=\s*(\d+)`)
)

// parseVMStat returns the bytes in use (active, wired and compressed pages).
func parseVMStat(out string) uint64 {
	page := uint64(4096)
	if m := vmPageSizeRe.FindStringSubmatch(out); m != nil {
		page, _ = strconv.ParseUint(m[1], 10, 64)
	}
	var pages uint64
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := field(line, ":")
		if !ok {
			continue
		}
		switch k {
		case "Pages active", "Pages wired down", "Pages occupied by compressor":
			n, _ := strconv.ParseUint(strings.TrimSuffix(v, "."), 10, 64)
			pages += n
		}
	}
	return pages * page
}
