package probe

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
)

// This file holds what can be learned about graphics APIs from the files a
// driver installs, for machines without vulkaninfo, glxinfo or clinfo. It
// is free of file access so it can be tested with captured data on any
// platform; gpufiles_linux.go does the reading.
//
// Value format of proto.GPU.APIs, for whoever consumes the map:
//
//	"1.4.354"            a version. From the query tool when it is installed
//	                     (the device's own answer), otherwise from the
//	                     driver's manifest (vulkan only). Capabilities.Notes
//	                     says when the manifest was the source.
//	"unknown (<impl>)"   the API's userspace driver for this GPU is
//	                     installed but nothing cheap reveals its version.
//	                     <impl> names the implementation, with its own
//	                     version where a file path gives one: "mesa",
//	                     "mesa 26.2.6", "nvidia", "nvidia 565.77",
//	                     "intel-compute-runtime", "amdocl", "rusticl".
//
// A missing key means no evidence that the API works on that GPU. A consumer
// that needs a minimum version should treat a value not starting with a
// digit as "present, version unverified".

func unknownVersion(impl string) string { return "unknown (" + impl + ")" }

// icdManifest is the common shape of Vulkan ICD manifests and GLVND EGL
// vendor files.
type icdManifest struct {
	ICD struct {
		LibraryPath string `json:"library_path"`
		APIVersion  string `json:"api_version"`
		LibraryArch string `json:"library_arch"`
	} `json:"ICD"`
}

func parseICDManifest(data []byte) (icdManifest, bool) {
	var m icdManifest
	if json.Unmarshal(data, &m) != nil || m.ICD.LibraryPath == "" {
		return m, false
	}
	return m, true
}

// Vulkan drivers the probe can attribute to a GPU.
const (
	vkNvidia  = "nvidia"
	vkRADV    = "radv"
	vkAMDVLK  = "amdvlk"
	vkANV     = "anv"
	vkHasvk   = "hasvk"
	vkNVK     = "nvk"
	vkTurnip  = "turnip"
	vkV3DV    = "v3dv"
	vkAsahi   = "asahi"
	vkPanVK   = "panvk"
	vkPowerVR = "powervr"
)

// vulkanICDKind names the driver behind an ICD library. It returns "" for
// drivers that are not a capability of a local GPU: lavapipe renders on the
// CPU, and venus (virtio), gfxstream and dzn work only if the host behind
// them cooperates, which no file on the guest tells.
func vulkanICDKind(library, manifest string) string {
	for _, s := range []string{filepath.Base(library), filepath.Base(manifest)} {
		l := strings.ToLower(s)
		switch {
		case strings.Contains(l, "lvp"), strings.Contains(l, "virtio"), strings.Contains(l, "gfxstream"), strings.Contains(l, "dzn"):
			return ""
		case strings.Contains(l, "nvidia"):
			return vkNvidia
		case strings.Contains(l, "amdvlk"), strings.HasPrefix(l, "amd_icd"), strings.HasPrefix(l, "amd_pro_icd"):
			return vkAMDVLK
		case strings.Contains(l, "radeon"):
			return vkRADV
		case strings.Contains(l, "intel_hasvk"):
			return vkHasvk
		case strings.Contains(l, "vulkan_intel"), strings.HasPrefix(l, "intel_icd"):
			return vkANV
		case strings.Contains(l, "nouveau"):
			return vkNVK
		case strings.Contains(l, "freedreno"):
			return vkTurnip
		case strings.Contains(l, "broadcom"):
			return vkV3DV
		case strings.Contains(l, "asahi"):
			return vkAsahi
		case strings.Contains(l, "panfrost"):
			return vkPanVK
		case strings.Contains(l, "powervr"):
			return vkPowerVR
		}
	}
	return ""
}

// intelVulkanDriver tells which Mesa Vulkan driver, if any, covers an Intel
// graphics device: hasvk for Ivy Bridge to Broadwell, anv for Skylake and
// later, none before. The split follows the device id blocks of Mesa's
// intel device tables; an id unknown here is assumed to be newer than them.
func intelVulkanDriver(deviceID uint32) string {
	hi, lo := deviceID>>8, deviceID&0xff
	switch {
	case deviceID == 0xa001 || deviceID == 0xa011: // Pineview
		return ""
	case hi == 0x01: // Sandy Bridge 0x0102-0x0126, Ivy Bridge and Bay Trail from 0x0152
		if lo >= 0x50 {
			return vkHasvk
		}
		return ""
	case hi == 0x04, hi == 0x0a, hi == 0x0c, hi == 0x0d, // Haswell
		hi == 0x0f, // Bay Trail
		hi == 0x16, // Broadwell
		hi == 0x22: // Cherryview
		return vkHasvk
	case hi == 0x00, hi == 0x25, hi == 0x27, hi == 0x29, hi == 0x2a, hi == 0x2e, hi == 0x35: // up to Ironlake
		return ""
	}
	return vkANV
}

func isMSM(driver string) bool {
	return strings.HasPrefix(driver, "msm") || driver == "adreno"
}

// vulkanICDServes reports whether a Vulkan driver works with a GPU. A
// userspace driver only talks to its own kernel driver, so the bound kernel
// driver decides: a Mesa installation ships ICDs for every vendor whether
// or not such hardware exists.
func vulkanICDServes(kind string, m gpuMeta) bool {
	switch kind {
	case vkNvidia:
		return m.driver == "nvidia"
	case vkRADV, vkAMDVLK:
		return m.driver == "amdgpu"
	case vkANV:
		return (m.driver == "i915" || m.driver == "xe") && intelVulkanDriver(m.deviceID) == vkANV
	case vkHasvk:
		return m.driver == "i915" && intelVulkanDriver(m.deviceID) == vkHasvk
	case vkNVK:
		return m.driver == "nouveau"
	case vkTurnip:
		return isMSM(m.driver)
	case vkV3DV:
		return m.driver == "v3d"
	case vkAsahi:
		return m.driver == "asahi"
	case vkPanVK:
		return m.driver == "panfrost" || m.driver == "panthor"
	case vkPowerVR:
		return m.driver == "powervr"
	}
	return false
}

// versionLess compares dotted versions numerically.
func versionLess(a, b string) bool {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		var x, y int
		if i < len(as) {
			x = leadingInt(as[i])
		}
		if i < len(bs) {
			y = leadingInt(bs[i])
		}
		if x != y {
			return x < y
		}
	}
	return false
}

func leadingInt(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// glVendor names the OpenGL implementation behind a GLVND vendor library
// (libEGL_mesa.so.0, libEGL_nvidia.so.0).
func glVendor(library string) string {
	l := strings.ToLower(filepath.Base(library))
	switch {
	case strings.Contains(l, "nvidia"):
		return "nvidia"
	case strings.Contains(l, "mesa"):
		return "mesa"
	}
	return ""
}

// mesaGLDriver reports whether Mesa has a hardware OpenGL driver for a
// kernel driver. Virtual GPUs (virtio, vmwgfx) are left out: whether they
// accelerate anything depends on the host.
func mesaGLDriver(driver string) bool {
	switch driver {
	case "amdgpu", "radeon", "i915", "xe", "nouveau", "v3d", "vc4", "panfrost", "panthor", "asahi", "lima", "etnaviv":
		return true
	}
	return isMSM(driver)
}

var mesaPathRe = regexp.MustCompile(`mesa-(\d+(?:\.\d+)+)`)

// mesaVersionFromPath finds the Mesa version in a library path. Only
// store-based distributions (Nix, Guix) carry it there.
func mesaVersionFromPath(path string) string {
	if m := mesaPathRe.FindStringSubmatch(path); m != nil {
		return m[1]
	}
	return ""
}

// OpenCL implementations that drive a GPU.
const (
	clNvidia  = "nvidia"
	clIntel   = "intel-compute-runtime"
	clAMD     = "amdocl"
	clRusticl = "rusticl"
)

// openCLImpl names the implementation behind the library of an OpenCL ICD
// file. It returns "" for CPU runtimes (pocl, Intel's CPU runtime) and for
// Mesa's removed clover.
func openCLImpl(library string) string {
	l := strings.ToLower(filepath.Base(library))
	switch {
	case strings.Contains(l, "pocl"), strings.Contains(l, "intelocl"):
		return ""
	case strings.Contains(l, "nvidia"):
		return clNvidia
	case strings.Contains(l, "igdrcl"):
		return clIntel
	case strings.Contains(l, "amdocl"):
		return clAMD
	case strings.Contains(l, "rusticl"):
		return clRusticl
	}
	return ""
}

// rusticlDriver is the name rusticl uses for the Gallium driver on top of a
// kernel driver.
func rusticlDriver(driver string) string {
	switch driver {
	case "amdgpu":
		return "radeonsi"
	case "i915", "xe":
		return "iris"
	case "nouveau":
		return "nouveau"
	case "panfrost", "panthor":
		return "panfrost"
	case "asahi":
		return "asahi"
	}
	if isMSM(driver) {
		return "freedreno"
	}
	return ""
}

// openCLServes reports whether an OpenCL implementation exposes a GPU.
// rusticlEnable is $RUSTICL_ENABLE: rusticl is installed with every Mesa
// but exposes a hardware driver only when that variable lists it, so its
// ICD file alone proves nothing.
func openCLServes(impl string, m gpuMeta, rusticlEnable string) bool {
	switch impl {
	case clNvidia:
		return m.driver == "nvidia"
	case clIntel:
		// The current runtime starts at Skylake, like anv.
		return (m.driver == "i915" || m.driver == "xe") && intelVulkanDriver(m.deviceID) == vkANV
	case clAMD:
		return m.driver == "amdgpu"
	case clRusticl:
		want := rusticlDriver(m.driver)
		if want == "" || (want == "iris" && intelVulkanDriver(m.deviceID) == "") {
			return false
		}
		for _, e := range strings.Split(rusticlEnable, ",") {
			// Entries may carry a device list: "radeonsi:0,1".
			name, _, _ := strings.Cut(strings.TrimSpace(e), ":")
			if name == want {
				return true
			}
		}
	}
	return false
}

// mentionsNvidiaCDI reports whether a CDI specification declares NVIDIA GPU
// devices. Matching the device kind as text covers both the YAML and the
// JSON form without a YAML parser.
func mentionsNvidiaCDI(spec []byte) bool {
	return bytes.Contains(spec, []byte("nvidia.com/gpu"))
}

// pciFunc is one function of a PCI device.
type pciFunc struct {
	vendorID uint32
	class    uint32 // 24 bits: class, subclass, programming interface
}

// gpuFacts are the inputs of the integrated-or-discrete decision.
type gpuFacts struct {
	vendorID, deviceID uint32
	busID              string    // PCI address, 0000:0b:00.0
	model              string    // pci.ids name, may be empty
	siblings           []pciFunc // the other functions of the same PCI device
}

const pciAMDChipset = 0x1022

// AMD APU graphics as pci.ids names them. Marketing names are useless here:
// "Vega" is both a discrete card and a family of integrated GPUs.
var amdAPURe = regexp.MustCompile(`(?i)\b(wrestler|sumo|trinity|richland|kabini|temash|mullins|beema|kaveri|godavari|carrizo|wani|bristol|stoney|raven|picasso|dali|pollock|renoir|lucienne|cezanne|barcelo|van ?gogh|mendocino|rembrandt|raphael|granite ridge|phoenix\d?|hawk ?point\d?|strix|krackan)\b`)

// integratedGPU decides whether a PCI GPU is part of the processor (sharing
// system memory) or a card of its own.
//
// The PCI class and boot_vga are deliberately not inputs: 0x0300 against
// 0x0302/0x0380 and boot_vga only say which adapter the firmware used for
// its console. A desktop's single discrete card and a laptop's integrated
// GPU are both "VGA, boot_vga=1", and either kind can be the secondary one.
// amdgpu's mem_info_vram_total is no better: firmware can give an APU a
// carve-out of 8 GiB or more, while old discrete cards have 1 GiB.
func integratedGPU(f gpuFacts) bool {
	switch f.vendorID {
	case pciIntel:
		// DG1, Alchemist (including the 0x4f early ids) and Battlemage.
		switch f.deviceID >> 8 {
		case 0x49, 0x4f, 0x56, 0xe2:
			return false
		}
		// Processor graphics is always device 2 on the root bus; a card,
		// including discrete families newer than this list, sits behind a
		// PCIe port on another bus. The model name cannot be used: Core
		// Ultra processor graphics is called "Arc Graphics" too.
		return strings.HasSuffix(f.busID, ":00:02.0")
	case pciAMD:
		// An APU exposes its GPU as function 0 of a device whose other
		// functions are chipset parts with AMD's processor vendor id
		// (security processor, USB, audio coprocessor). A graphics card's
		// companions (HDMI audio, USB-C) carry the ATI id like the GPU.
		for _, s := range f.siblings {
			if s.vendorID == pciAMDChipset {
				return true
			}
		}
		// Older APUs and virtual machines that pass only the GPU function
		// through have no such siblings; the code name still tells.
		return amdAPURe.MatchString(f.model)
	}
	// NVIDIA sells no integrated PCI graphics, and for anything else
	// (BMC chips, virtual adapters) the distinction has no meaning.
	return false
}
