package probe

import (
	"testing"
	"time"
)

func TestVulkanICDKind(t *testing.T) {
	// Library and manifest names as Mesa 26, the NVIDIA driver and AMDVLK
	// install them.
	for _, c := range []struct{ library, manifest, want string }{
		{"/nix/store/x-mesa-26.2.6/lib/libvulkan_radeon.so", "radeon_icd.x86_64.json", vkRADV},
		{"/usr/lib/x86_64-linux-gnu/amdvlk64.so", "amd_icd64.json", vkAMDVLK},
		{"libvulkan_intel.so", "intel_icd.x86_64.json", vkANV},
		{"libvulkan_intel_hasvk.so", "intel_hasvk_icd.x86_64.json", vkHasvk},
		{"libGLX_nvidia.so.0", "nvidia_icd.json", vkNvidia},
		{"libvulkan_nouveau.so", "nouveau_icd.x86_64.json", vkNVK},
		{"libvulkan_freedreno.so", "freedreno_icd.aarch64.json", vkTurnip},
		{"libvulkan_broadcom.so", "broadcom_icd.aarch64.json", vkV3DV},
		{"libvulkan_asahi.so", "asahi_icd.aarch64.json", vkAsahi},
		{"libvulkan_panfrost.so", "panfrost_icd.aarch64.json", vkPanVK},
		{"libvulkan_powervr_mesa.so", "powervr_mesa_icd.aarch64.json", vkPowerVR},
		// Not a capability of a local GPU.
		{"libvulkan_lvp.so", "lvp_icd.x86_64.json", ""},
		{"libvulkan_virtio.so", "virtio_icd.x86_64.json", ""},
		{"libvulkan_gfxstream.so", "gfxstream_vk_icd.x86_64.json", ""},
		{"libvulkan_dzn.so", "dzn_icd.x86_64.json", ""},
		{"libsomething.so", "unknown.json", ""},
	} {
		if got := vulkanICDKind(c.library, c.manifest); got != c.want {
			t.Errorf("%s: %q, want %q", c.library, got, c.want)
		}
	}
}

func TestVulkanICDServes(t *testing.T) {
	for _, c := range []struct {
		kind string
		m    gpuMeta
		want bool
	}{
		{vkRADV, gpuMeta{vendorID: pciAMD, driver: "amdgpu"}, true},
		{vkRADV, gpuMeta{vendorID: pciAMD, driver: "radeon"}, false},
		{vkRADV, gpuMeta{vendorID: pciAMD}, false},
		{vkRADV, gpuMeta{vendorID: pciIntel, driver: "i915"}, false},
		{vkNvidia, gpuMeta{vendorID: pciNvidia, driver: "nvidia"}, true},
		{vkNvidia, gpuMeta{vendorID: pciNvidia, driver: "nouveau"}, false},
		{vkNVK, gpuMeta{vendorID: pciNvidia, driver: "nouveau"}, true},
		{vkANV, gpuMeta{vendorID: pciIntel, deviceID: 0xa7a0, driver: "i915"}, true},  // Raptor Lake
		{vkANV, gpuMeta{vendorID: pciIntel, deviceID: 0x56a0, driver: "xe"}, true},    // Arc A770
		{vkANV, gpuMeta{vendorID: pciIntel, deviceID: 0x0412, driver: "i915"}, false}, // Haswell
		{vkHasvk, gpuMeta{vendorID: pciIntel, deviceID: 0x0412, driver: "i915"}, true},
		{vkHasvk, gpuMeta{vendorID: pciIntel, deviceID: 0x1616, driver: "i915"}, true}, // Broadwell
		{vkHasvk, gpuMeta{vendorID: pciIntel, deviceID: 0x0166, driver: "i915"}, true}, // Ivy Bridge
		{vkHasvk, gpuMeta{vendorID: pciIntel, deviceID: 0x0116, driver: "i915"}, false},
		{vkANV, gpuMeta{vendorID: pciIntel, deviceID: 0x0116, driver: "i915"}, false}, // Sandy Bridge: no Vulkan
		{vkANV, gpuMeta{vendorID: pciIntel, deviceID: 0x2a42, driver: "i915"}, false}, // GM45
		{vkV3DV, gpuMeta{driver: "v3d"}, true},
		{vkTurnip, gpuMeta{driver: "msm_dpu"}, true},
		{vkPanVK, gpuMeta{driver: "panthor"}, true},
		{"", gpuMeta{driver: "amdgpu"}, false},
	} {
		if got := vulkanICDServes(c.kind, c.m); got != c.want {
			t.Errorf("%s on %+v: %v", c.kind, c.m, got)
		}
	}
}

func TestManifestAndVersions(t *testing.T) {
	m, ok := parseICDManifest([]byte(`{"ICD": {"api_version": "1.4.354", "library_arch": "64", "library_path": "/lib/libvulkan_radeon.so"}, "file_format_version": "1.0.1"}`))
	if !ok || m.ICD.APIVersion != "1.4.354" || m.ICD.LibraryArch != "64" || m.ICD.LibraryPath != "/lib/libvulkan_radeon.so" {
		t.Fatalf("%+v %v", m, ok)
	}
	// An EGL vendor file has the same shape without a version.
	if m, ok := parseICDManifest([]byte(`{"file_format_version" : "1.0.0", "ICD" : {"library_path" : "libEGL_mesa.so.0"}}`)); !ok || glVendor(m.ICD.LibraryPath) != "mesa" {
		t.Fatalf("%+v %v", m, ok)
	}
	for _, bad := range []string{"", "not json", `{"ICD": {}}`, `[]`} {
		if _, ok := parseICDManifest([]byte(bad)); ok {
			t.Errorf("%q accepted", bad)
		}
	}
	if glVendor("libEGL_nvidia.so.0") != "nvidia" || glVendor("libEGL_other.so") != "" {
		t.Error("glVendor")
	}
	if !versionLess("1.3.289", "1.4.2") || !versionLess("1.4.9", "1.4.10") || versionLess("1.4", "1.4.0") || versionLess("1.4.354", "1.3.354") {
		t.Error("versionLess")
	}
	if v := mesaVersionFromPath("/nix/store/j6846pd6a2i4bx16wcdn571sq7jznr71-mesa-26.2.6/lib/libEGL_mesa.so.0"); v != "26.2.6" {
		t.Errorf("mesa version %q", v)
	}
	if v := mesaVersionFromPath("/usr/lib/x86_64-linux-gnu/libEGL_mesa.so.0.0.0"); v != "" {
		t.Errorf("mesa version %q invented", v)
	}
	if !mentionsNvidiaCDI([]byte("cdiVersion: 0.5.0\nkind: nvidia.com/gpu\ndevices:\n")) || !mentionsNvidiaCDI([]byte(`{"kind":"nvidia.com/gpu"}`)) || mentionsNvidiaCDI([]byte("kind: vendor.com/device\n")) {
		t.Error("mentionsNvidiaCDI")
	}
}

func TestOpenCL(t *testing.T) {
	for lib, want := range map[string]string{
		"libnvidia-opencl.so.1":                               clNvidia,
		"/usr/lib/x86_64-linux-gnu/intel-opencl/libigdrcl.so": clIntel,
		"libamdocl64.so":                                      clAMD,
		"libRusticlOpenCL.so.1":                               clRusticl,
		"libpocl.so.2.13.0":                                   "",
		"/opt/intel/oclcpuexp/x64/libintelocl.so":             "",
		"libMesaOpenCL.so.1":                                  "",
	} {
		if got := openCLImpl(lib); got != want {
			t.Errorf("%s: %q, want %q", lib, got, want)
		}
	}
	amd := gpuMeta{vendorID: pciAMD, driver: "amdgpu"}
	intel := gpuMeta{vendorID: pciIntel, deviceID: 0xa7a0, driver: "i915"}
	nvidia := gpuMeta{vendorID: pciNvidia, driver: "nvidia"}
	if !openCLServes(clNvidia, nvidia, "") || openCLServes(clNvidia, amd, "") || openCLServes(clNvidia, gpuMeta{vendorID: pciNvidia, driver: "nouveau"}, "") {
		t.Error("nvidia")
	}
	if !openCLServes(clIntel, intel, "") || openCLServes(clIntel, amd, "") || !openCLServes(clAMD, amd, "") || openCLServes(clAMD, intel, "") {
		t.Error("intel/amd")
	}
	// rusticl ships with Mesa but drives a GPU only when told to.
	if openCLServes(clRusticl, amd, "") || openCLServes(clRusticl, amd, "iris") || openCLServes(clRusticl, nvidia, "radeonsi") {
		t.Error("rusticl claimed without being enabled")
	}
	if !openCLServes(clRusticl, amd, "llvmpipe, radeonsi:0") || !openCLServes(clRusticl, intel, "iris") {
		t.Error("rusticl enabled but not reported")
	}
}

func TestIntegratedGPU(t *testing.T) {
	chipset := []pciFunc{{0x1002, 0x040300}, {pciAMDChipset, 0x108000}, {pciAMDChipset, 0x0c0330}, {pciAMDChipset, 0x048000}}
	card := []pciFunc{{0x1002, 0x040300}}
	for _, c := range []struct {
		name string
		f    gpuFacts
		want bool
	}{
		{"Intel processor graphics", gpuFacts{vendorID: pciIntel, deviceID: 0xa7a0, busID: "0000:00:02.0"}, true},
		{"Intel Core Ultra, named Arc Graphics", gpuFacts{vendorID: pciIntel, deviceID: 0x7d55, busID: "0000:00:02.0", model: "Meteor Lake-P [Intel Arc Graphics]"}, true},
		{"Intel Arc A770", gpuFacts{vendorID: pciIntel, deviceID: 0x56a0, busID: "0000:03:00.0", model: "DG2 [Arc A770]"}, false},
		{"Intel Arc B580", gpuFacts{vendorID: pciIntel, deviceID: 0xe20b, busID: "0000:03:00.0"}, false},
		{"Intel DG1", gpuFacts{vendorID: pciIntel, deviceID: 0x4905, busID: "0000:03:00.0"}, false},
		{"Intel Arc passed to a VM at 00:02.0", gpuFacts{vendorID: pciIntel, deviceID: 0x56a1, busID: "0000:00:02.0"}, false},
		{"unknown Intel card behind a port", gpuFacts{vendorID: pciIntel, deviceID: 0xffff, busID: "0000:04:00.0"}, false},
		{"AMD APU by its chipset siblings", gpuFacts{vendorID: pciAMD, deviceID: 0x1638, busID: "0000:04:00.0", siblings: chipset}, true},
		{"AMD APU by code name", gpuFacts{vendorID: pciAMD, deviceID: 0x15bf, busID: "0000:00:05.0", model: "Phoenix1"}, true},
		{"AMD APU, old", gpuFacts{vendorID: pciAMD, deviceID: 0x130f, busID: "0000:00:01.0", model: "Kaveri [Radeon R7 Graphics]"}, true},
		{"AMD APU, Rembrandt", gpuFacts{vendorID: pciAMD, deviceID: 0x1681, busID: "0000:e3:00.0", model: "Rembrandt [Radeon 680M]"}, true},
		{"AMD card", gpuFacts{vendorID: pciAMD, deviceID: 0x747e, busID: "0000:0b:00.0", model: "Navi 32 [Radeon RX 7700 XT / 7800 XT]", siblings: card}, false},
		{"AMD Vega card is not Vega processor graphics", gpuFacts{vendorID: pciAMD, deviceID: 0x687f, busID: "0000:0b:00.0", model: "Vega 10 XL/XT [Radeon RX Vega 56/64]", siblings: card}, false},
		{"AMD card without pci.ids", gpuFacts{vendorID: pciAMD, deviceID: 0x747e, busID: "0000:0b:00.0"}, false},
		{"NVIDIA", gpuFacts{vendorID: pciNvidia, deviceID: 0x2206, busID: "0000:01:00.0"}, false},
		{"BMC", gpuFacts{vendorID: 0x1a03, deviceID: 0x2000, busID: "0000:03:00.0"}, false},
	} {
		if got := integratedGPU(c.f); got != c.want {
			t.Errorf("%s: integrated=%v", c.name, got)
		}
	}
}

// Captured on Linux 7.2 with an RX 7800 XT, shortened.
const fdinfoAmdgpu = `pos:	0
flags:	02104002
mnt_id:	456
ino:	890
drm-driver:	amdgpu
drm-client-id:	4
drm-pdev:	0000:0b:00.0
pasid:	3
drm-total-cpu:	0
drm-resident-cpu:	0
drm-total-gtt:	12304 KiB
drm-shared-gtt:	0
drm-resident-gtt:	12304 KiB
drm-total-vram:	510224 KiB
drm-shared-vram:	59904 KiB
drm-resident-vram:	514448 KiB
drm-purgeable-vram:	8448 KiB
drm-memory-vram:	514448 KiB
drm-memory-gtt: 	12304 KiB
drm-memory-cpu: 	0 KiB
amd-evicted-vram:	0 KiB
amd-requested-vram:	510224 KiB
drm-engine-gfx:	93865953967 ns
drm-engine-compute:	16334040 ns
`

// Written after the format in the kernel's Documentation/gpu/i915.rst; not
// captured from a machine.
const fdinfoI915 = `pos:	0
flags:	0100002
mnt_id:	21
drm-driver:	i915
drm-pdev:	0000:00:02.0
drm-client-id:	7
drm-total-system0:	8192 KiB
drm-resident-system0:	4096 KiB
drm-total-stolen-system0:	0
drm-engine-render:	9288864723 ns
drm-engine-copy:	2035071108 ns
drm-engine-video:	0 ns
drm-engine-capacity-video:	2
drm-engine-video-enhance:	0 ns
`

// Written after the format in the kernel's Documentation/gpu/xe; not captured
// from a machine.
const fdinfoXe = `pos:    0
flags:  0100002
mnt_id: 26
ino:    685
drm-driver:     xe
drm-client-id:  3
drm-pdev:       0000:03:00.0
drm-total-system:       0
drm-shared-system:      0
drm-active-system:      0
drm-resident-system:    0
drm-purgeable-system:   0
drm-total-gtt:  192 KiB
drm-resident-gtt:       192 KiB
drm-total-vram0:        23992 KiB
drm-shared-vram0:       16 MiB
drm-active-vram0:       0
drm-resident-vram0:     23992 KiB
drm-total-stolen:       0
drm-cycles-rcs: 28257900
drm-total-cycles-rcs:   7655183225
drm-cycles-bcs: 0
drm-total-cycles-bcs:   7655183225
drm-engine-capacity-rcs:        1
drm-engine-capacity-bcs:        1
drm-engine-capacity-vcs:        2
`

func TestParseFdinfo(t *testing.T) {
	c, ok := parseFdinfo(fdinfoAmdgpu)
	if !ok || c.driver != "amdgpu" || c.pdev != "0000:0b:00.0" || c.id != 4 || c.engineNS["gfx"] != 93865953967 || c.engineNS["compute"] != 16334040 {
		t.Fatalf("%+v %v", c, ok)
	}
	// Resident beats total and the legacy key; only device memory counts.
	if c.mem["vram"] != 514448<<10 || c.mem["gtt"] != 12304<<10 || c.memBytes() != 514448<<10 {
		t.Fatalf("memory %v -> %d", c.mem, c.memBytes())
	}
	c, ok = parseFdinfo(fdinfoI915)
	if !ok || c.driver != "i915" || c.id != 7 || c.engineNS["render"] != 9288864723 || c.capacity["video"] != 2 || len(c.engineNS) != 4 {
		t.Fatalf("%+v %v", c, ok)
	}
	if _, isEngine := c.engineNS["capacity-video"]; isEngine {
		t.Fatal("capacity parsed as an engine")
	}
	// Processor graphics has no memory of its own: all regions count.
	if c.memBytes() != 4096<<10 {
		t.Fatalf("memory %v -> %d", c.mem, c.memBytes())
	}
	c, ok = parseFdinfo(fdinfoXe)
	if !ok || c.driver != "xe" || c.cycles["rcs"] != 28257900 || c.totalCycles["rcs"] != 7655183225 || c.capacity["vcs"] != 2 {
		t.Fatalf("%+v %v", c, ok)
	}
	if _, isMem := c.mem["cycles-rcs"]; isMem || c.memBytes() != 23992<<10 {
		t.Fatalf("memory %v -> %d", c.mem, c.memBytes())
	}
	for _, notDRM := range []string{"", "pos:\t0\nflags:\t02\nmnt_id:\t5\n", "drm-driver:\ti915\n", "drm-client-id:\t3\n"} {
		if _, ok := parseFdinfo(notDRM); ok {
			t.Errorf("%q accepted", notDRM)
		}
	}
}

func TestFdinfoSampler(t *testing.T) {
	t0 := time.Unix(1000, 0)
	client := func(render, video uint64, mem uint64) drmClient {
		return drmClient{
			driver:   "i915",
			engineNS: map[string]uint64{"render": render, "video": video},
			capacity: map[string]uint64{"video": 2},
			mem:      map[string]uint64{"system0": mem},
		}
	}
	var s fdinfoSampler
	first := s.update(fdinfoSample{at: t0, clients: map[fdinfoKey]drmClient{
		{0, 1}: client(50e9, 0, 100<<20),
		{0, 2}: client(10e9, 0, 50<<20),
		{1, 1}: client(0, 0, 1<<20),
	}})
	// Nothing to compare against yet; memory is known at once.
	if first[0].UtilPercent != 0 || first[0].VRAMUsedBytes != 150<<20 || first[1].VRAMUsedBytes != 1<<20 {
		t.Fatalf("first %+v", first)
	}
	// Two seconds later: client 1 rendered 0.5 s, client 2 0.3 s, and
	// client 2 used one of the two video engines for the whole time.
	second := s.update(fdinfoSample{at: t0.Add(2 * time.Second), clients: map[fdinfoKey]drmClient{
		{0, 1}: client(50.5e9, 0, 100<<20),
		{0, 2}: client(10.3e9, 2e9, 60<<20),
		{1, 1}: client(0, 0, 1<<20),
		// A client that appeared in between is not counted yet.
		{1, 9}: client(900e9, 0, 4<<20),
	}})
	if u := second[0].UtilPercent; u < 49.9 || u > 50.1 {
		t.Errorf("gpu 0 at %v%%, want 50 (the video class at half its capacity, render at 40)", u)
	}
	if second[0].VRAMUsedBytes != 160<<20 {
		t.Errorf("memory %d", second[0].VRAMUsedBytes)
	}
	if second[1].UtilPercent != 0 || second[1].VRAMUsedBytes != 5<<20 {
		t.Errorf("gpu 1 %+v", second[1])
	}
	// Overlapping clients cannot push a single engine above 100%, and a
	// counter that went backwards (client id reused) is ignored.
	third := s.update(fdinfoSample{at: t0.Add(3 * time.Second), clients: map[fdinfoKey]drmClient{
		{0, 1}: client(51.4e9, 0, 0),
		{0, 2}: client(11.2e9, 0, 0),
		{1, 9}: client(5, 0, 0),
	}})
	if third[0].UtilPercent != 100 || third[1].UtilPercent != 0 {
		t.Errorf("third %+v", third)
	}

	// xe: busy ticks over elapsed ticks, no wall clock involved.
	xe := func(cy, total uint64) drmClient {
		return drmClient{driver: "xe", cycles: map[string]uint64{"rcs": cy}, totalCycles: map[string]uint64{"rcs": total}}
	}
	var x fdinfoSampler
	x.update(fdinfoSample{at: t0, clients: map[fdinfoKey]drmClient{{0, 3}: xe(1000, 100000)}})
	got := x.update(fdinfoSample{at: t0, clients: map[fdinfoKey]drmClient{{0, 3}: xe(26000, 200000)}})
	if u := got[0].UtilPercent; u < 24.9 || u > 25.1 {
		t.Errorf("xe at %v%%, want 25", u)
	}

	// Two descriptors of one client read a moment apart are one client.
	a, _ := parseFdinfo(fdinfoAmdgpu)
	b := a
	b.engineNS = map[string]uint64{"gfx": a.engineNS["gfx"] + 5}
	a.merge(b)
	if a.engineNS["gfx"] != 93865953972 || a.engineNS["compute"] != 16334040 || a.memBytes() != 514448<<10 {
		t.Errorf("merge %+v", a)
	}
}
