package probe

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/megakuul/galactus/internal/proto"
)

// winScript gathers everything the Windows probe needs in one PowerShell
// start, because each start costs most of a second. CIM classes are
// documented under "Win32 Provider" on learn.microsoft.com.
const winScript = `
$ErrorActionPreference = 'SilentlyContinue'
$ProgressPreference = 'SilentlyContinue'
$cv = Get-ItemProperty 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion'
$drive = $args[0]
$media = ''
if ($drive) { $media = (Get-Partition -DriveLetter $drive | Get-Disk | Get-PhysicalDisk | Select-Object -First 1).MediaType }
[pscustomobject]@{
  os      = Get-CimInstance Win32_OperatingSystem | Select-Object Caption, Version, BuildNumber
  display = $cv.DisplayVersion
  cs      = Get-CimInstance Win32_ComputerSystem | Select-Object Manufacturer, Model, TotalPhysicalMemory
  family  = (Get-CimInstance Win32_ComputerSystem).SystemFamily
  board   = Get-CimInstance Win32_BaseBoard | Select-Object Manufacturer, Product
  cpu     = @(Get-CimInstance Win32_Processor | Select-Object Name, Manufacturer, NumberOfCores, NumberOfLogicalProcessors, MaxClockSpeed)
  page    = @(Get-CimInstance Win32_PageFileUsage | Select-Object AllocatedBaseSize)
  gpu     = @(Get-CimInstance Win32_VideoController | Select-Object Name, AdapterCompatibility, AdapterRAM, DriverVersion, PNPDeviceID)
  bat     = @(Get-CimInstance Win32_Battery | Select-Object BatteryStatus)
  reg     = @(Get-ChildItem 'HKLM:\SYSTEM\CurrentControlSet\Control\Class\{4d36e968-e325-11ce-bfc1-08002be10318}' | Get-ItemProperty | Select-Object DriverDesc, MatchingDeviceId, @{n='Mem';e={$_.'HardwareInformation.qwMemorySize'}})
  dx      = @(Get-ChildItem 'HKLM:\SOFTWARE\Microsoft\DirectX' | Get-ItemProperty | Select-Object Description, VendorId, DeviceId, DedicatedVideoMemory, MaxD3D12FeatureLevel, MaxD3D11FeatureLevel)
  d3d12   = Test-Path "$env:windir\System32\D3D12.dll"
  d3d11   = Test-Path "$env:windir\System32\d3d11.dll"
  media   = "$media"
} | ConvertTo-Json -Depth 4 -Compress
`

// flex accepts the number-or-string-or-null values PowerShell emits.
type flex float64

func (f *flex) UnmarshalJSON(b []byte) error {
	var n float64
	if json.Unmarshal(b, &n) == nil {
		*f = flex(n)
		return nil
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		fmt.Sscan(s, &n)
		*f = flex(n)
	}
	return nil
}

type winReport struct {
	OS struct {
		Caption, Version, BuildNumber string
	} `json:"os"`
	Display string `json:"display"`
	CS      struct {
		Manufacturer, Model string
		TotalPhysicalMemory flex
	} `json:"cs"`
	Family string                                 `json:"family"`
	Board  struct{ Manufacturer, Product string } `json:"board"`
	CPU    []struct {
		Name, Manufacturer        string
		NumberOfCores             flex
		NumberOfLogicalProcessors flex
		MaxClockSpeed             flex
	} `json:"cpu"`
	Page []struct{ AllocatedBaseSize flex } `json:"page"`
	GPU  []struct {
		Name, AdapterCompatibility, DriverVersion, PNPDeviceID string
		AdapterRAM                                             flex
	} `json:"gpu"`
	Bat []struct{ BatteryStatus flex } `json:"bat"`
	Reg []struct {
		DriverDesc, MatchingDeviceId string
		Mem                          flex
	} `json:"reg"`
	DX []struct {
		Description                                string
		VendorId, DeviceId                         flex
		DedicatedVideoMemory                       flex
		MaxD3D12FeatureLevel, MaxD3D11FeatureLevel flex
	} `json:"dx"`
	D3D12 bool   `json:"d3d12"`
	D3D11 bool   `json:"d3d11"`
	Media string `json:"media"`
}

var pnpRe = regexp.MustCompile(`(?i)VEN_([0-9A-F]{4})&DEV_([0-9A-F]{4})`)

// featureLevel turns D3D_FEATURE_LEVEL values (0xc100 = 12_1) into text.
func featureLevel(v flex) string {
	n := uint32(v)
	if n < 0x9000 {
		return ""
	}
	return fmt.Sprintf("%d_%d", n>>12, (n>>8)&0xf)
}

// applyWinReport fills the report from the PowerShell JSON. Separate from
// the execution so it can be tested on any platform.
func applyWinReport(out string, c *proto.Capabilities) ([]gpuMeta, error) {
	var r winReport
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(strings.TrimPrefix(r.OS.Caption, "Microsoft "))
	if r.Display != "" {
		name += " " + r.Display
	}
	c.OSVersion = name
	c.Kernel = r.OS.Version
	if r.CS.TotalPhysicalMemory > 0 {
		c.MemoryBytes = uint64(r.CS.TotalPhysicalMemory)
	}
	if len(r.CPU) > 0 {
		c.CPU.Model = strings.TrimSpace(r.CPU[0].Name)
		c.CPU.Vendor = r.CPU[0].Manufacturer
		c.CPU.Sockets = len(r.CPU)
		c.CPU.Cores, c.CPU.Threads = 0, 0
		for _, p := range r.CPU {
			c.CPU.Cores += int(p.NumberOfCores)
			c.CPU.Threads += int(p.NumberOfLogicalProcessors)
			if float64(p.MaxClockSpeed) > c.CPU.MaxMHz {
				c.CPU.MaxMHz = float64(p.MaxClockSpeed)
			}
		}
	}
	for _, p := range r.Page {
		c.SwapBytes += uint64(p.AllocatedBaseSize) << 20
	}
	c.HasBattery = len(r.Bat) > 0
	setComputer(c, r.CS.Manufacturer, r.CS.Model, r.Family, r.Board.Manufacturer, r.Board.Product)
	vm := strings.ToLower(r.CS.Manufacturer + " " + r.CS.Model)
	for _, s := range []string{"qemu", "kvm", "vmware", "virtualbox", "innotek", "xen", "parallels", "bochs", "virtual machine", "standard pc"} {
		if strings.Contains(vm, s) {
			c.IsVM = true
		}
	}

	var meta []gpuMeta
	for _, a := range r.GPU {
		m := pnpRe.FindStringSubmatch(a.PNPDeviceID)
		if m == nil {
			// Basic Display, remote desktop and indirect display adapters
			// are not PCI devices and render nothing.
			continue
		}
		gm := gpuMeta{vendorID: parseHex(m[1]), deviceID: parseHex(m[2])}
		g := proto.GPU{Vendor: vendorName(gm.vendorID), Model: a.Name, VRAMBytes: uint64(a.AdapterRAM)}
		if g.Vendor == "other" {
			if v, _ := vendorFromString(a.AdapterCompatibility + " " + a.Name); v != "other" {
				g.Vendor = v
			}
		}
		if a.DriverVersion != "" {
			g.Driver = strings.TrimSpace(g.Vendor + " " + a.DriverVersion)
		}
		// AdapterRAM is a 32-bit field and wraps at 4 GiB; the driver's
		// registry key has the full size.
		for _, k := range r.Reg {
			if uint64(k.Mem) > g.VRAMBytes && (k.DriverDesc == a.Name || strings.Contains(strings.ToUpper(k.MatchingDeviceId), "VEN_"+strings.ToUpper(m[1])+"&DEV_"+strings.ToUpper(m[2]))) {
				g.VRAMBytes = uint64(k.Mem)
			}
		}
		dx := ""
		for _, k := range r.DX {
			if uint32(k.VendorId) != gm.vendorID || uint32(k.DeviceId) != gm.deviceID {
				continue
			}
			if uint64(k.DedicatedVideoMemory) > g.VRAMBytes {
				g.VRAMBytes = uint64(k.DedicatedVideoMemory)
			}
			if fl := featureLevel(k.MaxD3D12FeatureLevel); fl != "" {
				dx = fl
			} else if fl := featureLevel(k.MaxD3D11FeatureLevel); fl != "" && dx == "" {
				dx = fl
			}
		}
		if dx == "" {
			// No per-adapter record: report the newest runtime installed,
			// which is what a WDDM 2 driver supports at minimum.
			switch {
			case r.D3D12:
				dx = "12"
			case r.D3D11:
				dx = "11"
			}
		}
		setAPI(&g, "directx", dx)
		l := strings.ToLower(a.Name)
		switch g.Vendor {
		case "intel":
			g.Integrated = !strings.Contains(l, "arc")
		case "amd":
			g.Integrated = strings.Contains(l, "radeon") && strings.Contains(l, "graphics") && !strings.Contains(l, " rx ")
		}
		c.GPUs = append(c.GPUs, g)
		meta = append(meta, gm)
	}
	return meta, nil
}
