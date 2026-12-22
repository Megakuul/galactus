package main

import (
	"errors"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// winPlans is powerPlans on Windows, through powrprof.dll: unlike the output
// of powercfg, which is translated, it can be read on every system language.
type winPlans struct{}

var (
	powrprof                    = windows.NewLazySystemDLL("powrprof.dll")
	procPowerEnumerate          = powrprof.NewProc("PowerEnumerate")
	procPowerReadACValueIndex   = powrprof.NewProc("PowerReadACValueIndex")
	procPowerReadDCValueIndex   = powrprof.NewProc("PowerReadDCValueIndex")
	procPowerWriteACValueIndex  = powrprof.NewProc("PowerWriteACValueIndex")
	procPowerWriteDCValueIndex  = powrprof.NewProc("PowerWriteDCValueIndex")
	procPowerGetActiveScheme    = powrprof.NewProc("PowerGetActiveScheme")
	procPowerSetActiveScheme    = powrprof.NewProc("PowerSetActiveScheme")
	procPowerSettingAccessCheck = powrprof.NewProc("PowerSettingAccessCheck")
	procGetPwrCapabilities      = powrprof.NewProc("GetPwrCapabilities")
)

const (
	powerAccessAC     = 0  // ACCESS_AC_POWER_SETTING_INDEX
	powerAccessDC     = 1  // ACCESS_DC_POWER_SETTING_INDEX
	powerAccessScheme = 16 // ACCESS_SCHEME
)

// powerCall calls a powrprof function that returns a Win32 error code.
func powerCall(p *windows.LazyProc, args ...uintptr) error {
	if err := p.Find(); err != nil {
		return err
	}
	if r, _, _ := p.Call(args...); r != 0 {
		return syscall.Errno(r)
	}
	return nil
}

func (winPlans) plans() ([]string, error) {
	var out []string
	for i := uintptr(0); ; i++ {
		var g windows.GUID
		size := uint32(unsafe.Sizeof(g))
		err := powerCall(procPowerEnumerate, 0, 0, 0, powerAccessScheme, i, uintptr(unsafe.Pointer(&g)), uintptr(unsafe.Pointer(&size)))
		if errors.Is(err, windows.ERROR_NO_MORE_ITEMS) {
			break
		}
		if err != nil {
			return nil, err
		}
		out = append(out, g.String())
	}
	if len(out) == 0 {
		return nil, errors.New("Windows reports none")
	}
	return out, nil
}

// powerGUIDs parses the three identifiers of one value of a plan.
func powerGUIDs(plan string, s powerSetting) (p, sub, set windows.GUID, err error) {
	if p, err = windows.GUIDFromString(plan); err != nil {
		return
	}
	if sub, err = windows.GUIDFromString(s.subgroup); err != nil {
		return
	}
	set, err = windows.GUIDFromString(s.guid)
	return
}

func (winPlans) read(plan string, s powerSetting, onBattery bool) (uint32, error) {
	p, sub, set, err := powerGUIDs(plan, s)
	if err != nil {
		return 0, err
	}
	proc := procPowerReadACValueIndex
	if onBattery {
		proc = procPowerReadDCValueIndex
	}
	var v uint32
	err = powerCall(proc, 0, uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&sub)), uintptr(unsafe.Pointer(&set)), uintptr(unsafe.Pointer(&v)))
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		err = errNoPowerSetting
	}
	return v, err
}

func (winPlans) write(plan string, s powerSetting, onBattery bool, value uint32) error {
	p, sub, set, err := powerGUIDs(plan, s)
	if err != nil {
		return err
	}
	proc := procPowerWriteACValueIndex
	if onBattery {
		proc = procPowerWriteDCValueIndex
	}
	return powerCall(proc, 0, uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&sub)), uintptr(unsafe.Pointer(&set)), uintptr(value))
}

func (winPlans) activate() error {
	var g *windows.GUID
	if err := powerCall(procPowerGetActiveScheme, 0, uintptr(unsafe.Pointer(&g))); err != nil {
		return err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(g)))
	return powerCall(procPowerSetActiveScheme, 0, uintptr(unsafe.Pointer(g)))
}

func (winPlans) policyForces(s powerSetting, onBattery bool) bool {
	g, err := windows.GUIDFromString(s.guid)
	if err != nil {
		return false
	}
	access := uintptr(powerAccessAC)
	if onBattery {
		access = powerAccessDC
	}
	return errors.Is(powerCall(procPowerSettingAccessCheck, access, uintptr(unsafe.Pointer(&g))), windows.ERROR_ACCESS_DISABLED_BY_POLICY)
}

// hibernation: the file it needs exists exactly while it is switched on.
func (winPlans) hibernation() (bool, error) {
	if err := procGetPwrCapabilities.Find(); err != nil {
		return false, err
	}
	// SYSTEM_POWER_CAPABILITIES is 76 bytes that start with one BOOLEAN
	// each; HiberFilePresent is the ninth.
	var caps [128]byte
	if r, _, err := procGetPwrCapabilities.Call(uintptr(unsafe.Pointer(&caps))); r == 0 {
		return false, err
	}
	return caps[8] != 0, nil
}

func (winPlans) setHibernation(on bool) error {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	arg := "off"
	if on {
		arg = "on"
	}
	exe := filepath.Join(dir, "powercfg.exe")
	if out, err := runCommand(exe, "/hibernate", arg); err != nil {
		return commandFailed(out, err, exe, "/hibernate", arg)
	}
	return nil
}
