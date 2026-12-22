package probe

import (
	"context"
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/proto"
)

// TestCollectThisMachine checks that the probe of the machine running the
// tests is complete and plausible. Set GALACTUS_PROBE_PRINT=1 to see it.
func TestCollectThisMachine(t *testing.T) {
	start := time.Now()
	c := Collect(context.Background(), Options{WorkDir: t.TempDir(), Isolation: "none"})
	took := time.Since(start)
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("GALACTUS_PROBE_PRINT") != "" {
		t.Logf("probe took %v\n%s", took, b)
	}
	if took > 30*time.Second {
		t.Errorf("probe took %v", took)
	}
	if c.OS != runtime.GOOS || c.Arch != runtime.GOARCH {
		t.Errorf("os/arch %s/%s", c.OS, c.Arch)
	}
	if c.Hostname == "" {
		t.Error("no hostname")
	}
	if c.CPU.Threads != runtime.NumCPU() && c.CPU.Threads < 1 {
		t.Errorf("threads %d", c.CPU.Threads)
	}
	if c.CPU.Cores < 1 || c.CPU.Cores > c.CPU.Threads || c.CPU.Sockets < 1 || c.CPU.Sockets > c.CPU.Cores {
		t.Errorf("topology %d sockets %d cores %d threads", c.CPU.Sockets, c.CPU.Cores, c.CPU.Threads)
	}
	if c.MemoryBytes < 64<<20 {
		t.Errorf("memory %d", c.MemoryBytes)
	}
	if len(c.Disks) == 0 {
		t.Fatal("no disk for the work dir")
	}
	for _, d := range c.Disks {
		if d.TotalBytes == 0 || d.FreeBytes > d.TotalBytes || d.Mount == "" {
			t.Errorf("disk %+v", d)
		}
	}
	if runtime.GOOS == "linux" {
		if c.CPU.Model == "" || len(c.CPU.Flags) == 0 || c.Kernel == "" || c.OSVersion == "" {
			t.Errorf("incomplete: model %q, %d flags, kernel %q, os %q", c.CPU.Model, len(c.CPU.Flags), c.Kernel, c.OSVersion)
		}
		if c.Disks[0].FS == "" {
			t.Error("no filesystem type")
		}
	}
	for _, g := range c.GPUs {
		if g.Vendor == "" || g.Model == "" {
			t.Errorf("gpu %+v", g)
		}
	}
	// Nil slices would encode as null, which the UI would have to special-case.
	if strings.Contains(string(b), `"disks": null`) || strings.Contains(string(b), `"gpus": null`) || strings.Contains(string(b), `"displays": null`) || strings.Contains(string(b), `"flags": null`) {
		t.Error("null list in report")
	}

	s := NewSampler()
	s.Sample(context.Background())
	time.Sleep(150 * time.Millisecond)
	l := s.Sample(context.Background())
	if l.CPUPercent < 0 || l.CPUPercent > 100 || l.Time.IsZero() {
		t.Errorf("load %+v", l)
	}
	if runtime.GOOS == "linux" && (l.MemoryUsedBytes == 0 || l.MemoryUsedBytes > c.MemoryBytes) {
		t.Errorf("memory used %d of %d", l.MemoryUsedBytes, c.MemoryBytes)
	}
	if len(l.GPUs) != len(c.GPUs) && len(c.GPUs) > 0 {
		t.Errorf("%d GPU loads for %d GPUs", len(l.GPUs), len(c.GPUs))
	}
}

func TestCollectSurvivesCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := Collect(ctx, Options{})
	if c.OS == "" || c.CPU.Threads == 0 {
		t.Fatalf("%+v", c)
	}
}

func TestRunIsBounded(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sleep")
	}
	start := time.Now()
	_, _, ok := runTimeout(context.Background(), 200*time.Millisecond, nil, "sh", "-c", "sleep 30 & sleep 30")
	if ok {
		t.Fatal("timed out command reported success")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("hung for %v", d)
	}
	if _, ok := run(context.Background(), "galactus-no-such-tool"); ok {
		t.Fatal("missing tool reported success")
	}
}

func TestParseVulkanSummary(t *testing.T) {
	out := `
Instance Extensions: count = 24
Devices:
========
GPU0:
	apiVersion         = 1.4.305
	driverVersion      = 25.0.1
	vendorID           = 0x1002
	deviceID           = 0x747e
	deviceType         = PHYSICAL_DEVICE_TYPE_DISCRETE_GPU
	deviceName         = AMD Radeon RX 7800 XT (RADV NAVI32)
	driverName         = radv
	driverInfo         = Mesa 25.0.1
GPU1:
	apiVersion         = 1.4.305
	vendorID           = 0x10005
	deviceID           = 0x0000
	deviceType         = PHYSICAL_DEVICE_TYPE_CPU
	deviceName         = llvmpipe (LLVM 19.1.7, 256 bits)
`
	d := parseVulkanSummary(out)
	if len(d) != 2 || d[0].api != "1.4.305" || d[0].vendorID != 0x1002 || d[0].deviceID != 0x747e || !strings.Contains(d[0].kind, "DISCRETE") || !strings.HasPrefix(d[0].name, "AMD Radeon RX 7800 XT") {
		t.Fatalf("%+v", d)
	}
}

func TestParseNvidiaSMI(t *testing.T) {
	g := parseNvidiaSMI("NVIDIA GeForce RTX 3080, 00000000:01:00.0, 10240, 1234, 37, 565.77\nTesla T4, 00000000:AF:00.0, 15360, [N/A], [N/A], 550.54.15\n")
	if len(g) != 2 || g[0].memTotal != 10240<<20 || g[0].memUsed != 1234<<20 || g[0].util != 37 || g[0].driver != "565.77" || g[1].util != 0 {
		t.Fatalf("%+v", g)
	}
	if !sameBus("0000:01:00.0", g[0].busID) || !sameBus("0000:af:00.0", g[1].busID) || sameBus("0000:02:00.0", g[0].busID) || sameBus("", "") {
		t.Fatal("bus matching")
	}
	if m := cudaRe.FindStringSubmatch("| NVIDIA-SMI 565.77   Driver Version: 565.77   CUDA Version: 12.7  |"); m == nil || m[1] != "12.7" {
		t.Fatalf("%v", m)
	}
}

func TestParseGLAndCL(t *testing.T) {
	gl := `name of display: :0
Extended renderer info (GLX_MESA_query_renderer):
    Vendor: AMD (0x1002)
    Device: AMD Radeon RX 7800 XT (radeonsi, navi32, LLVM 19.1.7, DRM 3.61) (0x747e)
    Video memory: 16384MB
OpenGL vendor string: AMD
OpenGL renderer string: AMD Radeon RX 7800 XT (radeonsi, navi32, LLVM 19.1.7, DRM 3.61)
OpenGL core profile version string: 4.6 (Core Profile) Mesa 25.0.1
OpenGL version string: 4.5 (Compatibility Profile) Mesa 25.0.1
`
	g, ok := parseGLInfo(gl)
	if !ok || g.version != "4.6" || g.vendorID != 0x1002 || g.deviceID != 0x747e {
		t.Fatalf("%+v %v", g, ok)
	}
	if _, ok := parseGLInfo("OpenGL renderer string: llvmpipe (LLVM 19.1, 256 bits)\nOpenGL version string: 4.5 Mesa\n"); ok {
		t.Fatal("software renderer counted as GPU")
	}
	cl := `#PLATFORMS                                        1
  CL_PLATFORM_NAME                                rusticl
[RCL/0] CL_DEVICE_NAME                            AMD Radeon RX 7800 XT
[RCL/0] CL_DEVICE_VENDOR_ID                       0x1002
[RCL/0] CL_DEVICE_VERSION                         OpenCL 3.0
[RCL/0] CL_DEVICE_TYPE                            CL_DEVICE_TYPE_GPU
[P1/0]  CL_DEVICE_VERSION                         OpenCL 3.0 pocl
[P1/0]  CL_DEVICE_TYPE                            CL_DEVICE_TYPE_CPU
`
	d := parseCLInfoRaw(cl)
	if len(d) != 2 || !d[0].isGPU || d[0].version != "3.0" || d[0].vendorID != 0x1002 || d[1].isGPU {
		t.Fatalf("%+v", d)
	}
}

func TestParseSPDisplays(t *testing.T) {
	apple := `{"SPDisplaysDataType":[{"_name":"Apple M2 Pro","spdisplays_mtlgpufamilysupport":"spdisplays_metal3","spdisplays_vendor":"sppci_vendor_Apple","sppci_bus":"spdisplays_builtin","sppci_cores":"19","sppci_device_type":"spdisplays_gpu","sppci_model":"Apple M2 Pro","spdisplays_ndrvs":[{"_name":"Color LCD"}]}]}`
	g, disp := parseSPDisplays(apple, "arm64")
	if len(g) != 1 || g[0].Vendor != "apple" || g[0].Model != "Apple M2 Pro" || !g[0].Integrated || g[0].APIs["metal"] != "3" || !disp {
		t.Fatalf("%+v %v", g, disp)
	}
	intel := `{"SPDisplaysDataType":[{"_name":"Intel Iris Plus Graphics 655","spdisplays_vendor":"Intel","spdisplays_vram_shared":"1536 MB","sppci_bus":"spdisplays_builtin","sppci_model":"Intel Iris Plus Graphics 655","spdisplays_metal":"spdisplays_supported"},{"sppci_model":"Radeon Pro 560X","spdisplays_vendor":"sppci_vendor_amd","spdisplays_vram":"4 GB","spdisplays_mtlgpufamilysupport":"spdisplays_metal2"}]}`
	g, disp = parseSPDisplays(intel, "amd64")
	if len(g) != 2 || g[0].Vendor != "intel" || g[0].VRAMBytes != 1536<<20 || !g[0].Integrated || g[0].APIs["metal"] != "1" ||
		g[1].Vendor != "amd" || g[1].VRAMBytes != 4<<30 || g[1].Integrated || g[1].APIs["metal"] != "2" || disp {
		t.Fatalf("%+v", g)
	}
	if g, _ := parseSPDisplays("not json", "arm64"); len(g) != 0 {
		t.Fatal("garbage accepted")
	}
	vm := "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                               10.\nPages active:                            100.\nPages wired down:                         50.\nPages occupied by compressor:              5.\n"
	if n := parseVMStat(vm); n != 155*16384 {
		t.Fatalf("%d", n)
	}
}

func TestApplyWinReport(t *testing.T) {
	out := `{"os":{"Caption":"Microsoft Windows 11 Pro","Version":"10.0.26100","BuildNumber":"26100"},"display":"24H2","cs":{"Manufacturer":"QEMU","Model":"Standard PC (Q35 + ICH9, 2009)","TotalPhysicalMemory":17179869184},"cpu":[{"Name":"AMD Ryzen 7 3800X 8-Core Processor ","Manufacturer":"AuthenticAMD","NumberOfCores":8,"NumberOfLogicalProcessors":16,"MaxClockSpeed":3900}],"page":[{"AllocatedBaseSize":2048}],"gpu":[{"Name":"NVIDIA GeForce RTX 3080","AdapterCompatibility":"NVIDIA","AdapterRAM":4293918720,"DriverVersion":"32.0.15.6590","PNPDeviceID":"PCI\\VEN_10DE&DEV_2206&SUBSYS_38971462&REV_01\\4&2D78AB8F&0&0008"},{"Name":"Microsoft Basic Display Adapter","AdapterCompatibility":"(Standard display types)","AdapterRAM":null,"DriverVersion":"10.0","PNPDeviceID":"ROOT\\BASICDISPLAY\\0000"}],"bat":[],"reg":[{"DriverDesc":"NVIDIA GeForce RTX 3080","MatchingDeviceId":"PCI\\VEN_10DE&DEV_2206","Mem":10737418240}],"dx":[{"Description":"NVIDIA GeForce RTX 3080","VendorId":4318,"DeviceId":8710,"DedicatedVideoMemory":10586423296,"MaxD3D12FeatureLevel":49664,"MaxD3D11FeatureLevel":null}],"d3d12":true,"d3d11":true,"media":"SSD"}`
	var c proto.Capabilities
	meta, err := applyWinReport(out, &c)
	if err != nil {
		t.Fatal(err)
	}
	if c.OSVersion != "Windows 11 Pro 24H2" || c.Kernel != "10.0.26100" || c.MemoryBytes != 16<<30 || c.SwapBytes != 2<<30 || !c.IsVM || c.HasBattery {
		t.Fatalf("%+v", c)
	}
	if c.CPU.Model != "AMD Ryzen 7 3800X 8-Core Processor" || c.CPU.Cores != 8 || c.CPU.Threads != 16 || c.CPU.Sockets != 1 || c.CPU.MaxMHz != 3900 {
		t.Fatalf("%+v", c.CPU)
	}
	if len(c.GPUs) != 1 || len(meta) != 1 || c.GPUs[0].Vendor != "nvidia" || c.GPUs[0].VRAMBytes != 10737418240 || c.GPUs[0].APIs["directx"] != "12_2" || c.GPUs[0].Driver != "nvidia 32.0.15.6590" {
		t.Fatalf("%+v", c.GPUs)
	}
	if _, err := applyWinReport("garbage", &c); err == nil {
		t.Fatal("garbage accepted")
	}
}
