package probe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

// fixture is a fake machine: a file tree under a temporary directory, an
// environment and a set of installed tools.
type fixture struct {
	t     *testing.T
	root  string
	env   map[string]string
	tools map[string]bool
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	return &fixture{t: t, root: t.TempDir(), env: map[string]string{}, tools: map[string]bool{}}
}

func (f *fixture) host() hostFS {
	return hostFS{
		root:   f.root,
		getenv: func(k string) string { return f.env[k] },
		lookPath: func(name string) (string, error) {
			if f.tools[name] {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("not found")
		},
	}
}

func (f *fixture) file(path, content string) {
	f.t.Helper()
	p := filepath.Join(f.root, path)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) link(path, target string) {
	f.t.Helper()
	p := filepath.Join(f.root, path)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	os.Remove(p)
	if err := os.Symlink(target, p); err != nil {
		f.t.Fatal(err)
	}
}

// pci adds a PCI function as sysfs shows it. drm is the minor pair of its
// card and render node, or nil for a device without DRM nodes.
func (f *fixture) pci(bus string, class, vendor, device uint32, driver string, drm []int) {
	d := "/sys/bus/pci/devices/" + bus
	f.file(d+"/class", fmt.Sprintf("0x%06x\n", class))
	f.file(d+"/vendor", fmt.Sprintf("0x%04x\n", vendor))
	f.file(d+"/device", fmt.Sprintf("0x%04x\n", device))
	if driver != "" {
		f.link(d+"/driver", "../../../../bus/pci/drivers/"+driver)
	}
	if drm != nil {
		f.file(fmt.Sprintf("%s/drm/card%d/dev", d, drm[0]), fmt.Sprintf("226:%d\n", drm[0]))
		f.file(fmt.Sprintf("%s/drm/renderD%d/dev", d, drm[1]), fmt.Sprintf("226:%d\n", drm[1]))
	}
}

func (f *fixture) vulkanICD(dir, name, library, api string) {
	f.file(dir+"/"+name, fmt.Sprintf(`{"ICD": {"api_version": %q, "library_arch": "64", "library_path": %q}, "file_format_version": "1.0.1"}`, api, library))
	if filepath.IsAbs(library) {
		f.file(library, "")
	}
}

func (f *fixture) eglVendor(dir, name, library string) {
	f.file(dir+"/"+name, fmt.Sprintf(`{"file_format_version" : "1.0.0", "ICD" : {"library_path" : %q}}`, library))
	if filepath.IsAbs(library) {
		f.file(library, "")
	}
}

// mesa installs a complete Mesa: one Vulkan ICD per driver, whatever
// hardware exists, as distributions do.
func (f *fixture) mesa(share, lib string) {
	for _, name := range []string{"asahi", "broadcom", "dzn", "freedreno", "gfxstream", "intel_hasvk", "intel", "lvp", "nouveau", "panfrost", "powervr_mesa", "radeon", "virtio"} {
		api := "1.4.354"
		if name == "intel_hasvk" || name == "broadcom" {
			api = "1.3.354"
		}
		manifest := name + "_icd.x86_64.json"
		if name == "gfxstream" {
			manifest = "gfxstream_vk_icd.x86_64.json"
		}
		f.vulkanICD(share+"/vulkan/icd.d", manifest, lib+"/libvulkan_"+name+".so", api)
	}
	f.eglVendor(share+"/glvnd/egl_vendor.d", "50_mesa.json", lib+"/libEGL_mesa.so.0")
}

func (f *fixture) probe(ran toolRuns, tools map[string]string) (proto.Capabilities, []gpuMeta) {
	h := f.host()
	c := proto.Capabilities{Tools: tools}
	var meta []gpuMeta
	c.GPUs, meta = linuxGPUs(h)
	c.Notes = applyGPUFiles(h, &c, meta, ran)
	return c, meta
}

const nvidiaProcVersion = `NVRM version: NVIDIA UNIX x86_64 Kernel Module  565.77  Wed Nov 27 23:33:08 UTC 2024
GCC version:  gcc version 13.3.0
`

// A laptop with Intel processor graphics and an NVIDIA card, on a
// conventional distribution, without any of the query tools.
func hybridLaptop(t *testing.T) *fixture {
	f := newFixture(t)
	f.pci("0000:00:02.0", 0x030000, pciIntel, 0xa7a0, "i915", []int{0, 128})
	f.file("/sys/bus/pci/devices/0000:00:02.0/boot_vga", "1\n")
	f.pci("0000:01:00.0", 0x030200, pciNvidia, 0x25a2, "nvidia", []int{1, 129})
	f.pci("0000:01:00.1", 0x040300, pciNvidia, 0x2291, "snd_hda_intel", nil)
	f.file("/proc/driver/nvidia/version", nvidiaProcVersion)
	f.file("/proc/driver/nvidia/gpus/0000:01:00.0/information", "Model: \t\t NVIDIA GeForce RTX 3050 Laptop GPU\nIRQ:   \t\t 182\nBus Location: \t 0000:01:00.0\n")
	f.file("/usr/share/hwdata/pci.ids", "8086  Intel Corporation\n\ta7a0  Raptor Lake-P [Iris Xe Graphics]\n10de  NVIDIA Corporation\n\t25a2  GA107M [GeForce RTX 3050 Mobile]\n")
	f.mesa("/usr/share", "/usr/lib/x86_64-linux-gnu")
	f.vulkanICD("/usr/share/vulkan/icd.d", "nvidia_icd.json", "libGLX_nvidia.so.0", "1.3.289")
	f.eglVendor("/usr/share/glvnd/egl_vendor.d", "10_nvidia.json", "libEGL_nvidia.so.0")
	// Left behind by a removed driver: the library is gone.
	f.file("/etc/vulkan/icd.d/intel_icd.x86_64.json", `{"ICD": {"api_version": "1.9.0", "library_path": "/opt/old/libvulkan_intel.so"}}`)
	// A 32-bit driver must not speak for the native one.
	f.file("/usr/share/vulkan/icd.d/nvidia_icd.i686.json", `{"ICD": {"api_version": "1.9.0", "library_arch": "32", "library_path": "libGLX_nvidia.so.0"}}`)
	f.file("/etc/OpenCL/vendors/nvidia.icd", "libnvidia-opencl.so.1\n")
	f.file("/etc/OpenCL/vendors/intel.icd", "/usr/lib/x86_64-linux-gnu/intel-opencl/libigdrcl.so\n")
	f.file("/usr/lib/x86_64-linux-gnu/intel-opencl/libigdrcl.so", "")
	f.file("/etc/OpenCL/vendors/pocl.icd", "libpocl.so.2.13.0\n")
	f.file("/etc/OpenCL/vendors/rusticl.icd", "libRusticlOpenCL.so.1\n")
	f.file("/usr/lib/x86_64-linux-gnu/libcuda.so.1", "")
	return f
}

func TestGPUFilesHybridLaptop(t *testing.T) {
	f := hybridLaptop(t)
	c, meta := f.probe(toolRuns{}, map[string]string{"podman": "5.4.0"})
	want := []proto.GPU{
		{
			Vendor: "intel", Model: "Raptor Lake-P [Iris Xe Graphics]", Driver: "i915", Integrated: true, RenderNode: "/dev/dri/renderD128",
			APIs: map[string]string{"vulkan": "1.4.354", "opengl": "unknown (mesa)", "opencl": "unknown (intel-compute-runtime)"},
		},
		{
			Vendor: "nvidia", Model: "NVIDIA GeForce RTX 3050 Laptop GPU", Driver: "nvidia 565.77", RenderNode: "/dev/dri/renderD129",
			APIs: map[string]string{"vulkan": "1.3.289", "opengl": "unknown (nvidia 565.77)", "opencl": "unknown (nvidia)", "cuda": "unknown (nvidia 565.77)"},
		},
	}
	if !reflect.DeepEqual(c.GPUs, want) {
		t.Errorf("GPUs\n got %+v\nwant %+v", c.GPUs, want)
	}
	if len(meta) != 2 || meta[0].driver != "i915" || !reflect.DeepEqual(meta[1].nodes, []string{"/dev/dri/renderD129", "/dev/dri/card1"}) {
		t.Errorf("meta %+v", meta)
	}
	wantNotes := []string{
		"Vulkan version is the api_version of the driver's ICD manifest, not a device query (vulkaninfo not installed)",
		"OpenGL driver found through its GLVND vendor file; the OpenGL version is unknown (glxinfo and eglinfo not installed)",
		"OpenCL driver found through its ICD file; the OpenCL version is unknown (clinfo not installed)",
		"CUDA is assumed from the loaded NVIDIA driver and its userspace libraries; the CUDA version is unknown (nvidia-smi not installed)",
		"NVIDIA driver 565.77 is loaded but no CDI spec exists: containers get the GPU devices without matching libraries; generate one with `nvidia-ctk cdi generate --output=/etc/cdi/nvidia.yaml`",
	}
	if os.Geteuid() != 0 {
		wantNotes = append(wantNotes, "GPU utilisation for intel (i915) is measured from DRM fdinfo of this user's processes only")
	}
	if !reflect.DeepEqual(c.Notes, wantNotes) {
		t.Errorf("notes\n got %q\nwant %q", c.Notes, wantNotes)
	}
	if again, _ := f.probe(toolRuns{}, map[string]string{"podman": "5.4.0"}); !reflect.DeepEqual(again, c) {
		t.Error("two probes of the same tree differ")
	}

	// With a CDI spec the container remark goes away, and the caller can
	// find the spec. Without a container runtime it is not made at all.
	if nvidiaCDISpec(f.host()) != "" {
		t.Fatal("CDI spec invented")
	}
	if c, _ := f.probe(toolRuns{}, nil); strings.Contains(strings.Join(c.Notes, "\n"), "CDI") {
		t.Errorf("CDI remark without a container runtime: %q", c.Notes)
	}
	f.file("/etc/cdi/other.yaml", "cdiVersion: 0.6.0\nkind: vendor.com/device\n")
	f.file("/var/run/cdi/nvidia-container-toolkit.json", `{"cdiVersion":"0.5.0","kind":"nvidia.com/gpu","devices":[{"name":"all"}]}`)
	if p := nvidiaCDISpec(f.host()); p != "/var/run/cdi/nvidia-container-toolkit.json" {
		t.Errorf("CDI spec %q", p)
	}
	if c, _ := f.probe(toolRuns{}, map[string]string{"podman": "5.4.0"}); strings.Contains(strings.Join(c.Notes, "\n"), "CDI") {
		t.Errorf("CDI remark although a spec exists: %q", c.Notes)
	}

	// Without the driver's CUDA library there is no evidence for CUDA.
	os.Remove(filepath.Join(f.root, "/usr/lib/x86_64-linux-gnu/libcuda.so.1"))
	if c, _ := f.probe(toolRuns{}, nil); c.GPUs[1].APIs["cuda"] != "" {
		t.Errorf("cuda %q without libcuda", c.GPUs[1].APIs["cuda"])
	}
	// Nor without the kernel driver, whatever is installed.
	f.file("/usr/lib/x86_64-linux-gnu/libcuda.so.1", "")
	os.Remove(filepath.Join(f.root, "/proc/driver/nvidia/version"))
	f.link("/sys/bus/pci/devices/0000:01:00.0/driver", "../../../../bus/pci/drivers/nouveau")
	c, _ = f.probe(toolRuns{}, nil)
	if g := c.GPUs[1]; g.Driver != "nouveau" || g.APIs["cuda"] != "" || g.APIs["opencl"] != "" || g.APIs["vulkan"] != "1.4.354" || g.APIs["opengl"] != "unknown (mesa)" {
		t.Errorf("nouveau: %+v", g)
	}
}

// What a query tool said stands; files fill only the gaps.
func TestGPUFilesYieldToTools(t *testing.T) {
	f := hybridLaptop(t)
	f.tools["vulkaninfo"], f.tools["glxinfo"] = true, true
	h := f.host()
	c := proto.Capabilities{}
	var meta []gpuMeta
	c.GPUs, meta = linuxGPUs(h)
	setAPI(&c.GPUs[1], "vulkan", "1.3.280") // the device's answer
	notes := applyGPUFiles(h, &c, meta, toolRuns{vk: true, cl: true})
	if c.GPUs[1].APIs["vulkan"] != "1.3.280" || c.GPUs[0].APIs["vulkan"] != "" {
		t.Errorf("vulkan overridden or invented: %+v", c.GPUs)
	}
	if c.GPUs[0].APIs["opencl"] != "" || c.GPUs[0].APIs["opengl"] != "unknown (mesa)" {
		t.Errorf("%+v", c.GPUs[0])
	}
	joined := strings.Join(notes, "\n")
	if strings.Contains(joined, "Vulkan") || strings.Contains(joined, "OpenCL") || !strings.Contains(joined, "(glxinfo failed)") {
		t.Errorf("notes %q", notes)
	}
}

// NixOS with one AMD card: drivers live in the store, reached through
// /run/opengl-driver, and every modification time is the epoch.
func TestGPUFilesNixOSAndOverrides(t *testing.T) {
	f := newFixture(t)
	f.pci("0000:0b:00.0", 0x030000, pciAMD, 0x747e, "amdgpu", []int{1, 128})
	f.pci("0000:0b:00.1", 0x040300, pciAMD, 0xab30, "snd_hda_intel", nil)
	f.file("/sys/bus/pci/devices/0000:0b:00.0/mem_info_vram_total", "17163091968\n")
	f.file("/sys/bus/pci/devices/0000:0b:00.0/gpu_busy_percent", "3\n")
	store := "/nix/store/j6846pd6a2i4bx16wcdn571sq7jznr71-mesa-26.2.6"
	f.mesa(store+"/share", store+"/lib")
	f.link("/run/opengl-driver", filepath.Join(f.root, store))
	f.file("/nix/store/abc-hwdata-0.399/share/hwdata/pci.ids", "1002  Advanced Micro Devices, Inc. [AMD/ATI]\n\t747e  Navi 32 [Radeon RX 7700 XT / 7800 XT]\n")
	f.env["XDG_DATA_DIRS"] = "/home/u/.nix-profile/share:/run/current-system/sw/share"
	f.env["HOME"] = "/home/u"

	c, _ := f.probe(toolRuns{}, nil)
	want := []proto.GPU{{
		Vendor: "amd", Model: "Navi 32 [Radeon RX 7700 XT / 7800 XT]", VRAMBytes: 17163091968, Driver: "amdgpu", RenderNode: "/dev/dri/renderD128",
		APIs: map[string]string{"vulkan": "1.4.354", "opengl": "unknown (mesa 26.2.6)"},
	}}
	if !reflect.DeepEqual(c.GPUs, want) {
		t.Errorf("GPUs\n got %+v\nwant %+v", c.GPUs, want)
	}
	if len(c.Notes) != 2 {
		t.Errorf("notes %q", c.Notes)
	}

	// rusticl counts once it is enabled for the driver.
	f.file("/run/opengl-driver/etc/OpenCL/vendors/rusticl.icd", store+"/lib/libRusticlOpenCL.so.1\n")
	f.file(store+"/lib/libRusticlOpenCL.so.1", "")
	if c, _ := f.probe(toolRuns{}, nil); c.GPUs[0].APIs["opencl"] != "" {
		t.Errorf("rusticl claimed without RUSTICL_ENABLE: %q", c.GPUs[0].APIs["opencl"])
	}
	f.env["RUSTICL_ENABLE"] = "radeonsi"
	if c, _ := f.probe(toolRuns{}, nil); c.GPUs[0].APIs["opencl"] != "unknown (rusticl)" {
		t.Errorf("opencl %q", c.GPUs[0].APIs["opencl"])
	}

	// A user's own ICD is found through XDG_DATA_HOME's default, and the
	// newest driver for the GPU is the one reported.
	f.vulkanICD("/home/u/.local/share/vulkan/icd.d", "amd_icd64.json", "/opt/amdvlk/amdvlk64.so", "1.4.360")
	if c, _ := f.probe(toolRuns{}, nil); c.GPUs[0].APIs["vulkan"] != "1.4.360" {
		t.Errorf("vulkan %q", c.GPUs[0].APIs["vulkan"])
	}
	// VK_DRIVER_FILES replaces the search, as in the loader: pointing it
	// at lavapipe leaves the GPU without Vulkan.
	f.env["VK_DRIVER_FILES"] = "/run/opengl-driver/share/vulkan/icd.d/lvp_icd.x86_64.json"
	if c, _ := f.probe(toolRuns{}, nil); c.GPUs[0].APIs["vulkan"] != "" {
		t.Errorf("vulkan %q from lavapipe", c.GPUs[0].APIs["vulkan"])
	}
	f.env["VK_DRIVER_FILES"] = ""
	f.env["VK_ICD_FILENAMES"] = "/run/opengl-driver/share/vulkan/icd.d/radeon_icd.x86_64.json"
	if c, _ := f.probe(toolRuns{}, nil); c.GPUs[0].APIs["vulkan"] != "1.4.354" {
		t.Errorf("vulkan %q", c.GPUs[0].APIs["vulkan"])
	}
}

func TestLinuxGPUsIntegratedAndUnbound(t *testing.T) {
	f := newFixture(t)
	// A Ryzen APU: the GPU shares its PCI device with chipset functions.
	f.pci("0000:04:00.0", 0x030000, pciAMD, 0x1638, "amdgpu", []int{0, 128})
	f.file("/sys/bus/pci/devices/0000:04:00.0/gpu_busy_percent", "0\n")
	f.pci("0000:04:00.1", 0x040300, pciAMD, 0x1637, "snd_hda_intel", nil)
	f.pci("0000:04:00.2", 0x108000, pciAMDChipset, 0x15df, "ccp", nil)
	f.pci("0000:04:00.3", 0x0c0330, pciAMDChipset, 0x1639, "xhci_hcd", nil)
	// A card handed to a virtual machine, and one nothing drives.
	f.pci("0000:01:00.0", 0x030000, pciAMD, 0x747e, "vfio-pci", nil)
	f.pci("0000:01:00.1", 0x040300, pciAMD, 0xab30, "vfio-pci", nil)
	f.pci("0000:02:00.0", 0x030000, pciNvidia, 0x2206, "", nil)
	// Not a display device.
	f.pci("0000:00:1f.3", 0x040300, pciIntel, 0x7a50, "snd_hda_intel", nil)
	f.mesa("/usr/share", "/usr/lib64")

	c, meta := f.probe(toolRuns{}, nil)
	if len(c.GPUs) != 3 || len(meta) != 3 {
		t.Fatalf("%+v", c.GPUs)
	}
	// Sorted by PCI address, which keeps the report stable.
	card, unbound, apu := c.GPUs[0], c.GPUs[1], c.GPUs[2]
	if !apu.Integrated || apu.Driver != "amdgpu" || apu.APIs["vulkan"] != "1.4.354" || apu.Model != "[1002:1638]" {
		t.Errorf("apu %+v", apu)
	}
	if card.Integrated || card.Driver != "vfio-pci" || card.APIs != nil || card.RenderNode != "" {
		t.Errorf("card %+v", card)
	}
	if unbound.Integrated || unbound.Driver != "" || unbound.APIs != nil {
		t.Errorf("unbound %+v", unbound)
	}
	want := []string{
		"GPU [1002:747e] (0000:01:00.0) is bound to vfio-pci, reserved for a virtual machine",
		"GPU [10de:2206] (0000:02:00.0) has no kernel driver bound and cannot be used",
		"Vulkan version is the api_version of the driver's ICD manifest, not a device query (vulkaninfo not installed)",
		"OpenGL driver found through its GLVND vendor file; the OpenGL version is unknown (glxinfo and eglinfo not installed)",
	}
	if !reflect.DeepEqual(c.Notes, want) {
		t.Errorf("notes\n got %q\nwant %q", c.Notes, want)
	}
}

// socBoard is a Raspberry Pi like machine: the GPU is a platform device.
func socBoard(t *testing.T) *fixture {
	f := newFixture(t)
	dev := "/sys/devices/platform/v3dbus/fec00000.v3d"
	f.link(dev+"/driver", "../../../../bus/platform/drivers/v3d")
	f.link(dev+"/subsystem", "../../../../bus/platform")
	f.file(dev+"/drm/renderD128/dev", "226:128\n")
	f.file(dev+"/drm/card0/dev", "226:0\n")
	f.link(dev+"/drm/card0/device", "../..")
	f.link("/sys/class/drm/card0", "../../devices/platform/v3dbus/fec00000.v3d/drm/card0")
	f.vulkanICD("/usr/share/vulkan/icd.d", "broadcom_icd.aarch64.json", "/usr/lib/aarch64-linux-gnu/libvulkan_broadcom.so", "1.3.305")
	f.vulkanICD("/usr/share/vulkan/icd.d", "lvp_icd.aarch64.json", "/usr/lib/aarch64-linux-gnu/libvulkan_lvp.so", "1.4.305")
	f.eglVendor("/usr/share/glvnd/egl_vendor.d", "50_mesa.json", "libEGL_mesa.so.0")
	return f
}

func TestGPUFilesSoC(t *testing.T) {
	c, meta := socBoard(t).probe(toolRuns{}, nil)
	want := []proto.GPU{{
		Vendor: "other", Model: "v3d", Driver: "v3d", Integrated: true, RenderNode: "/dev/dri/renderD128",
		APIs: map[string]string{"vulkan": "1.3.305", "opengl": "unknown (mesa)"},
	}}
	if !reflect.DeepEqual(c.GPUs, want) || len(meta) != 1 || meta[0].driver != "v3d" {
		t.Errorf("GPUs %+v, meta %+v", c.GPUs, meta)
	}
}

// process adds a process holding DRM file descriptors.
func (f *fixture) process(pid int, fds map[int][2]string) {
	for fd, v := range fds {
		f.link(fmt.Sprintf("/proc/%d/fd/%d", pid, fd), v[0])
		f.file(fmt.Sprintf("/proc/%d/fdinfo/%d", pid, fd), v[1])
	}
}

func i915Fdinfo(client int, renderNS, videoNS uint64, residentKiB int) string {
	return fmt.Sprintf("pos:\t0\nflags:\t0100002\ndrm-driver:\ti915\ndrm-pdev:\t0000:00:02.0\ndrm-client-id:\t%d\ndrm-total-system0:\t%d KiB\ndrm-resident-system0:\t%d KiB\ndrm-engine-render:\t%d ns\ndrm-engine-video:\t%d ns\ndrm-engine-capacity-video:\t2\n", client, residentKiB*2, residentKiB, renderNS, videoNS)
}

func TestLinuxGPULoad(t *testing.T) {
	f := newFixture(t)
	f.pci("0000:00:02.0", 0x030000, pciIntel, 0xa7a0, "i915", []int{0, 128})
	f.pci("0000:03:00.0", 0x030000, pciAMD, 0x747e, "amdgpu", []int{1, 129})
	amd := "/sys/bus/pci/devices/0000:03:00.0"
	f.file(amd+"/gpu_busy_percent", "37\n")
	f.file(amd+"/mem_info_vram_used", "2039275520\n")
	f.file(amd+"/mem_info_vram_total", "17163091968\n")
	h := f.host()
	gpus, meta := linuxGPUs(h)
	if len(gpus) != 2 || gpus[0].Vendor != "intel" || gpus[1].Vendor != "amd" {
		t.Fatalf("%+v", gpus)
	}
	if gpuLoadSource(meta[0]) != "fdinfo" || gpuLoadSource(meta[1]) != "sysfs" {
		t.Fatalf("sources %q %q", gpuLoadSource(meta[0]), gpuLoadSource(meta[1]))
	}

	const gfx = "pos:\t0\ndrm-driver:\tamdgpu\ndrm-pdev:\t0000:03:00.0\ndrm-client-id:\t9\ndrm-engine-gfx:\t5 ns\n"
	// The compositor holds the device through two descriptors of one
	// client; a second process has its own client.
	f.process(100, map[int][2]string{
		3:  {"/dev/dri/card0", i915Fdinfo(4, 10e9, 0, 1000)},
		7:  {"/dev/dri/card0", i915Fdinfo(4, 10e9, 0, 1000)},
		9:  {"/dev/dri/renderD129", gfx}, // the AMD card is sampled from sysfs
		10: {"/dev/null", "pos:\t0\n"},
	})
	f.process(200, map[int][2]string{5: {"/dev/dri/renderD128", i915Fdinfo(8, 1e9, 0, 500)}})
	f.file("/proc/meminfo", "MemTotal: 1 kB\n") // /proc has more than processes
	f.link("/proc/self", "100")

	ctx := context.Background()
	var s fdinfoSampler
	first := linuxGPULoad(ctx, h, &s, meta)
	if len(first) != 2 || first[0].UtilPercent != 0 || first[0].VRAMUsedBytes != 1500<<10 {
		t.Fatalf("first %+v", first)
	}
	if first[1] != (proto.GPULoad{UtilPercent: 37, VRAMUsedBytes: 2039275520}) {
		t.Fatalf("amd %+v", first[1])
	}

	// Make the interval exactly one second, then let the first client
	// render for 300 ms and the second for 150 ms. The scan happens a
	// little later than that second, so the figure may come out lower.
	s.prev.at = time.Now().Add(-time.Second)
	f.process(100, map[int][2]string{
		3: {"/dev/dri/card0", i915Fdinfo(4, 10.3e9, 0, 1000)},
		7: {"/dev/dri/card0", i915Fdinfo(4, 10.3e9, 0, 1000)},
	})
	f.process(200, map[int][2]string{5: {"/dev/dri/renderD128", i915Fdinfo(8, 1.15e9, 0, 700)}})
	second := linuxGPULoad(ctx, h, &s, meta)
	if u := second[0].UtilPercent; u < 30 || u > 45.1 {
		t.Errorf("intel at %v%%, want 45", u)
	}
	if second[0].VRAMUsedBytes != 1700<<10 || second[1].UtilPercent != 37 {
		t.Errorf("second %+v", second)
	}

	// All clients gone: idle, not stale.
	os.RemoveAll(filepath.Join(f.root, "proc/100"))
	os.RemoveAll(filepath.Join(f.root, "proc/200"))
	if third := linuxGPULoad(ctx, h, &s, meta); third[0] != (proto.GPULoad{}) {
		t.Errorf("third %+v", third[0])
	}

	// Clients of a GPU that is sampled another way are not collected, and
	// such a machine keeps no scanner state.
	scanned := scanFdinfo(h, &fdinfoSampler{}, fdinfoGPU(meta, nil))
	if len(scanned) != 0 {
		t.Errorf("clients for no GPU: %v", scanned)
	}
	onlyAMD := meta[1:]
	s = fdinfoSampler{prev: &fdinfoSample{}, scans: 3}
	if l := linuxGPULoad(ctx, h, &s, onlyAMD); len(l) != 1 || l[0].UtilPercent != 37 || s.prev != nil || s.scans != 0 {
		t.Errorf("amd only %+v, sampler %+v", l, s.prev)
	}
}

// Platform GPUs have no PCI address in fdinfo; the device node tells.
func TestLinuxGPULoadSoC(t *testing.T) {
	f := socBoard(t)
	h := f.host()
	_, meta := linuxGPUs(h)
	info := func(ns uint64) string {
		return fmt.Sprintf("pos:\t0\ndrm-driver:\tv3d\ndrm-client-id:\t2\ndrm-engine-bin:\t%d ns\ndrm-engine-render:\t%d ns\n", ns/10, ns)
	}
	f.process(41, map[int][2]string{4: {"/dev/dri/renderD128", info(4e9)}})
	var s fdinfoSampler
	linuxGPULoad(context.Background(), h, &s, meta)
	s.prev.at = time.Now().Add(-time.Second)
	f.process(41, map[int][2]string{4: {"/dev/dri/renderD128", info(4.8e9)}})
	l := linuxGPULoad(context.Background(), h, &s, meta)
	if len(l) != 1 || l[0].UtilPercent < 55 || l[0].UtilPercent > 80.1 {
		t.Errorf("%+v, want 80%%", l)
	}
}

func TestSignatureFixture(t *testing.T) {
	f := hybridLaptop(t)
	f.tools["podman"] = true
	f.env["XDG_RUNTIME_DIR"] = "/run/user/1000"
	o := Options{}
	base := signatureLines(f.host(), o)
	if again := signatureLines(f.host(), o); !reflect.DeepEqual(base, again) {
		t.Fatalf("not stable:\n%q\n%q", base, again)
	}
	joined := strings.Join(base, "\n")
	for _, want := range []string{"pci:0000:00:02.0=0x8086,0xa7a0,i915", "pci:0000:01:00.0=0x10de,0x25a2,nvidia", "nvidia=1", "tool:podman=/usr/bin/podman", "tool:docker=\n", "kvm=0", "battery=0", "libcuda=/usr/lib/x86_64-linux-gnu/libcuda.so.1", "cdi:/etc/cdi=-"} {
		if !strings.Contains(joined+"\n", want) {
			t.Errorf("signature lacks %q:\n%s", want, joined)
		}
	}

	// Every one of these makes the capability report stale.
	changes := []struct {
		name  string
		apply func()
	}{
		{"CDI spec generated", func() { f.file("/etc/cdi/nvidia.yaml", "kind: nvidia.com/gpu\n") }},
		{"Vulkan driver installed", func() {
			f.vulkanICD("/usr/share/vulkan/icd.d", "amd_icd64.json", "/opt/amdvlk64.so", "1.4.360")
		}},
		{"OpenCL driver removed", func() { os.Remove(filepath.Join(f.root, "etc/OpenCL/vendors/intel.icd")) }},
		{"EGL vendor file rewritten", func() {
			f.file("/usr/share/glvnd/egl_vendor.d/10_nvidia.json", `{"ICD":{"library_path":"libEGL_nvidia.so.1"}}`)
		}},
		{"container runtime installed", func() { f.tools["docker"] = true }},
		{"query tool installed", func() { f.tools["vulkaninfo"] = true }},
		{"driver rebound", func() { f.link("/sys/bus/pci/devices/0000:01:00.0/driver", "../../../../bus/pci/drivers/vfio-pci") }},
		{"NVIDIA driver unloaded", func() { os.Remove(filepath.Join(f.root, "proc/driver/nvidia/version")) }},
		{"render node appeared", func() { f.file("/dev/dri/renderD128", "") }},
		{"DRM device appeared", func() { f.file("/sys/class/drm/card2/dev", "226:2\n") }},
		{"kvm became accessible", func() { f.file("/dev/kvm", "") }},
		{"battery attached", func() { f.file("/sys/class/power_supply/BAT0/type", "Battery\n") }},
		{"X server started", func() { f.env["DISPLAY"] = ":0" }},
		{"CUDA library removed", func() { os.Remove(filepath.Join(f.root, "usr/lib/x86_64-linux-gnu/libcuda.so.1")) }},
	}
	prev := base
	for _, c := range changes {
		c.apply()
		cur := signatureLines(f.host(), o)
		if reflect.DeepEqual(prev, cur) {
			t.Errorf("%s: signature unchanged", c.name)
		}
		prev = cur
	}
	// A connector is not a capability.
	f.file("/sys/class/drm/card1-DP-1/status", "connected\n")
	if cur := signatureLines(f.host(), o); !reflect.DeepEqual(prev, cur) {
		t.Error("monitor plugged in: signature changed")
	}
}

// The remaining tests look at the machine running them. They fail only on
// contradictions, never on missing hardware.

func TestGPUFilesThisMachine(t *testing.T) {
	gpus, meta := linuxGPUs(host)
	for i, g := range gpus {
		t.Logf("GPU %d: %+v\n  meta %+v\n  load source %q", i, g, meta[i], gpuLoadSource(meta[i]))
	}
	for _, icd := range vulkanICDs(host) {
		t.Logf("Vulkan ICD %-8s api %-9s %s", icd.kind, icd.api, icd.manifest)
	}
	t.Logf("GL vendors: %v", glVendors(host))
	t.Logf("OpenCL GPU implementations: %v", openCLImpls(host))
	t.Logf("NVIDIA driver %q, libcuda %q, CDI spec %q", nvidiaDriverVersion(host), cudaLibrary(host), NvidiaCDISpec())

	c := proto.Capabilities{GPUs: gpus}
	notes := applyGPUFiles(host, &c, meta, toolRuns{})
	b, _ := json.MarshalIndent(c.GPUs, "", "  ")
	t.Logf("from files alone:\n%s\nnotes: %q", b, notes)
	for i, g := range c.GPUs {
		for api, v := range g.APIs {
			if v == "" {
				t.Errorf("GPU %d: empty %s", i, api)
			}
		}
		if g.APIs["cuda"] != "" && meta[i].driver != "nvidia" {
			t.Errorf("GPU %d: cuda on driver %q", i, meta[i].driver)
		}
		if meta[i].driver == "" && len(g.APIs) > 0 {
			t.Errorf("GPU %d: APIs %v without a kernel driver", i, g.APIs)
		}
	}
}

func TestFdinfoThisMachine(t *testing.T) {
	_, meta := linuxGPUs(host)
	if len(meta) == 0 {
		t.Skip("no GPU")
	}
	// Scan for every GPU, including those normally sampled another way,
	// so the scanner meets a real kernel whatever the hardware is.
	all := make([]int, len(meta))
	for i := range all {
		all[i] = i
	}
	var s fdinfoSampler
	start := time.Now()
	clients := scanFdinfo(host, &s, fdinfoGPU(meta, all))
	took := time.Since(start)
	s.update(fdinfoSample{at: start, clients: clients})
	t.Logf("scan of /proc took %v and found %d DRM clients", took, len(clients))
	if took > 500*time.Millisecond {
		t.Errorf("scan took %v", took)
	}
	time.Sleep(300 * time.Millisecond)
	now := time.Now()
	loads := s.update(fdinfoSample{at: now, clients: scanFdinfo(host, &s, fdinfoGPU(meta, all))})
	var later time.Duration
	for i := 0; i < fdinfoRecheck; i++ {
		start := time.Now()
		scanFdinfo(host, &s, fdinfoGPU(meta, all))
		later += time.Since(start)
	}
	t.Logf("later scans take %v on average, %d processes remembered", later/fdinfoRecheck, len(s.drmFDs))
	for i, m := range meta {
		l := loads[i]
		busy, haveBusy := readUint(filepath.Join(m.sysfs, "gpu_busy_percent"))
		used, _ := readUint(filepath.Join(m.sysfs, "mem_info_vram_used"))
		t.Logf("GPU %d (%s): fdinfo %.1f%% and %d MiB; sysfs busy %d%% (present %v), vram used %d MiB", i, m.driver, l.UtilPercent, l.VRAMUsedBytes>>20, busy, haveBusy, used>>20)
		if l.UtilPercent < 0 || l.UtilPercent > 100 {
			t.Errorf("GPU %d: %v%%", i, l.UtilPercent)
		}
	}
}

func TestSignatureThisMachine(t *testing.T) {
	o := Options{WorkDir: t.TempDir()}
	a := Signature(o)
	const n = 20
	start := time.Now()
	for i := 0; i < n; i++ {
		if b := Signature(o); b != a {
			t.Fatalf("signature changed between calls:\n%s", strings.Join(signatureLines(host, o), "\n"))
		}
	}
	per := time.Since(start) / n
	t.Logf("Signature takes %v\n%s", per, strings.Join(signatureLines(host, o), "\n"))
	if len(a) != 64 {
		t.Errorf("signature %q", a)
	}
	// Generous: the race detector and a busy machine slow it several times.
	if per > 100*time.Millisecond {
		t.Errorf("Signature takes %v", per)
	}
}

// The caller compares reports to detect change, so two probes of an
// unchanged machine must be equal except for the free disk space.
func TestCollectDeterministic(t *testing.T) {
	o := Options{WorkDir: t.TempDir(), Isolation: "none"}
	stable := func() string {
		c := Collect(context.Background(), o)
		for i := range c.Disks {
			c.Disks[i].FreeBytes = 0
		}
		b, err := json.MarshalIndent(c, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	a, b := stable(), stable()
	if a != b {
		t.Errorf("two probes differ:\n%s\n---\n%s", a, b)
	}
	var c proto.Capabilities
	json.Unmarshal([]byte(a), &c)
	gpus, _ := json.MarshalIndent(map[string]any{"gpus": c.GPUs, "notes": c.Notes, "displays": c.Displays}, "", "  ")
	t.Logf("GPU part of the report:\n%s", gpus)
}

// Processes without a DRM device are skipped most of the time, but one
// that opens a GPU later must still be found, and a new one at once.
func TestScanFdinfoRechecks(t *testing.T) {
	f := newFixture(t)
	f.pci("0000:00:02.0", 0x030000, pciIntel, 0xa7a0, "i915", []int{0, 128})
	h := f.host()
	_, meta := linuxGPUs(h)
	gpuOf := fdinfoGPU(meta, []int{0})
	for pid := 300; pid < 320; pid++ {
		f.process(pid, map[int][2]string{0: {"/dev/null", "pos:\t0\n"}})
	}
	var s fdinfoSampler
	if c := scanFdinfo(h, &s, gpuOf); len(c) != 0 || len(s.drmFDs) != 20 {
		t.Fatalf("clients %v, remembered %d", c, len(s.drmFDs))
	}
	// Every one of the idle processes gets a GPU; a full round finds all.
	for pid := 300; pid < 320; pid++ {
		f.process(pid, map[int][2]string{5: {"/dev/dri/renderD128", i915Fdinfo(pid, 1e9, 0, 10)}})
	}
	found := map[int]int{}
	for scan := 1; scan <= fdinfoRecheck; scan++ {
		found[scan] = len(scanFdinfo(h, &s, gpuOf))
	}
	if found[1] >= 20 || found[fdinfoRecheck] != 20 {
		t.Errorf("clients found per scan: %v", found)
	}
	// Once known to hold a GPU a process is read every time.
	if c := scanFdinfo(h, &s, gpuOf); len(c) != 20 {
		t.Errorf("%d clients after the round", len(c))
	}
	f.process(999, map[int][2]string{5: {"/dev/dri/renderD128", i915Fdinfo(999, 1e9, 0, 10)}})
	os.RemoveAll(filepath.Join(f.root, "proc/300"))
	if c := scanFdinfo(h, &s, gpuOf); len(c) != 20 || s.drmFDs["300"] != nil || len(s.drmFDs["999"]) != 1 {
		t.Errorf("%d clients, remembered %v", len(c), s.drmFDs)
	}
}
