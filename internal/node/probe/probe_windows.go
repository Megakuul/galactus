package probe

// Written from Microsoft's documentation of the Win32 CIM classes and the
// kernel32 calls used below. It cross-compiles but has not run on Windows.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/megakuul/galactus/internal/proto"
)

var (
	kernel32                 = windows.NewLazySystemDLL("kernel32.dll")
	procGetSystemTimes       = kernel32.NewProc("GetSystemTimes")
	procGlobalMemoryStatusEx = kernel32.NewProc("GlobalMemoryStatusEx")
	procGetSystemPowerStatus = kernel32.NewProc("GetSystemPowerStatus")
)

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

func memStatus() (memoryStatusEx, bool) {
	var m memoryStatusEx
	m.Length = uint32(unsafe.Sizeof(m))
	r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&m)))
	return m, r != 0
}

type systemPowerStatus struct {
	ACLineStatus        byte
	BatteryFlag         byte
	BatteryLifePercent  byte
	SystemStatusFlag    byte
	BatteryLifeTime     uint32
	BatteryFullLifeTime uint32
}

func powerStatus() (hasBattery, onBattery bool) {
	var s systemPowerStatus
	r, _, _ := procGetSystemPowerStatus.Call(uintptr(unsafe.Pointer(&s)))
	if r == 0 {
		return false, false
	}
	// BatteryFlag 128 means "no system battery", 255 "unknown".
	has := s.BatteryFlag != 128 && s.BatteryFlag != 255
	return has, has && s.ACLineStatus == 0
}

func collectPlatform(ctx context.Context, o Options, c *proto.Capabilities) {
	if m, ok := memStatus(); ok {
		c.MemoryBytes = m.TotalPhys
	}
	c.CPU.Flags = goCPUFlags()
	c.HasBattery, _ = powerStatus()

	work := existingPath(o.WorkDir)
	if o.WorkDir == "" {
		work = os.Getenv("SystemDrive") + `\`
	}
	vol := filepath.VolumeName(work)
	drive := ""
	if len(vol) == 2 && vol[1] == ':' {
		drive = vol[:1]
	}
	psPath := "powershell.exe"
	out, _, ok := runTimeout(ctx, 30*time.Second, nil, psPath, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", "& {"+winScript+"} "+drive)
	media := ""
	if ok {
		if meta, err := applyWinReport(out, c); err == nil {
			setGPUMeta(meta)
		}
		if i := strings.Index(out, `"media":"`); i >= 0 {
			media = out[i+len(`"media":"`):]
			if j := strings.Index(media, `"`); j >= 0 {
				media = media[:j]
			}
		}
	}
	if vol != "" {
		root := vol + `\`
		rootPtr, err := windows.UTF16PtrFromString(root)
		if err == nil {
			var freeAvail, total, totalFree uint64
			if windows.GetDiskFreeSpaceEx(rootPtr, &freeAvail, &total, &totalFree) == nil {
				d := proto.Disk{Mount: root, TotalBytes: total, FreeBytes: freeAvail, Rotational: strings.EqualFold(media, "HDD") || media == "3"}
				var fsName [windows.MAX_PATH + 1]uint16
				if windows.GetVolumeInformation(rootPtr, nil, 0, nil, nil, nil, &fsName[0], uint32(len(fsName))) == nil {
					d.FS = windows.UTF16ToString(fsName[:])
				}
				c.Disks = append(c.Disks, d)
			}
		}
	}
	// Session 0 is the services session: no desktop to draw on.
	var session uint32
	if windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session) == nil && session != 0 {
		addDisplay(c, "win32")
	}
}

func filetime(ft windows.Filetime) uint64 {
	return uint64(ft.HighDateTime)<<32 | uint64(ft.LowDateTime)
}

func platformLoad(ctx context.Context, s *Sampler, l *proto.Load) {
	var idle, kernel, user windows.Filetime
	r, _, _ := procGetSystemTimes.Call(uintptr(unsafe.Pointer(&idle)), uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user)))
	if r != 0 {
		// Kernel time includes idle time.
		total := filetime(kernel) + filetime(user)
		l.CPUPercent = s.cpuDelta(total-filetime(idle), total)
	}
	if m, ok := memStatus(); ok {
		l.MemoryUsedBytes = m.TotalPhys - m.AvailPhys
	}
	_, l.OnBattery = powerStatus()
	meta := getGPUMeta()
	if len(meta) == 0 {
		return
	}
	l.GPUs = make([]proto.GPULoad, len(meta))
	// Only NVIDIA offers a cheap query. The "GPU Engine" performance
	// counters cover other vendors but take over a second to read through
	// PowerShell, too slow for a load sample; those GPUs report zero.
	var smi []smiGPU
	tried := false
	nv := 0
	for i, m := range meta {
		if m.vendorID != pciNvidia {
			continue
		}
		if !tried {
			smi, tried = nvidiaLoad(ctx), true
		}
		if nv < len(smi) {
			l.GPUs[i] = proto.GPULoad{UtilPercent: smi[nv].util, VRAMUsedBytes: smi[nv].memUsed}
		}
		nv++
	}
}
