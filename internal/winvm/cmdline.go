package winvm

import (
	"crypto/sha256"
	"fmt"
	"math"
	"strconv"
)

// Hyper-V enlightenments that make Windows guests cheap on KVM: without them
// an idle Windows guest burns CPU on timer and APIC exits. The list follows
// QEMU's docs/system/i386/hyperv.rst.
const hvFlags = "hv-relaxed,hv-vapic,hv-spinlocks=0xfff,hv-vpindex,hv-runtime,hv-time,hv-synic,hv-stimer,hv-stimer-direct,hv-tlbflush,hv-ipi,hv-frequencies"

// qemuArgs builds the QEMU command line. withInstallMedia attaches the
// Windows ISO and the config drive; it is false once the guest is installed
// so the enrolment data is no longer reachable from inside the guest.
// daemonize is used without systemd, where nothing else would detach QEMU.
func qemuArgs(c Config, mac string, withInstallMedia, daemonize bool) []string {
	machine := "q35,accel=" + c.Accel + ",hpet=off"
	if c.SecureBoot {
		// Secure boot is only enforceable when the variable store is
		// writable from system management mode alone.
		machine += ",smm=on"
	}
	cpu := "host," + hvFlags
	if c.Accel == AccelTCG {
		cpu = "max"
	}

	a := []string{
		"-name", "galactus-winvm-" + c.Name,
		"-nodefaults", "-no-user-config",
		"-machine", machine,
		"-cpu", cpu,
		// One socket: Windows client editions use at most two sockets and
		// would ignore vCPUs presented as further sockets.
		"-smp", fmt.Sprintf("cpus=%d,sockets=1,cores=%d,threads=1,maxcpus=%d", c.CPUs, c.MaxCPUs, c.MaxCPUs),
		"-m", fmt.Sprintf("size=%dM", c.MemoryBytes>>20),
		// Windows keeps the hardware clock in local time and catches up
		// missed ticks badly unless they are re-injected.
		"-rtc", "base=localtime,driftfix=slew",
	}
	if c.SecureBoot {
		a = append(a, "-global", "driver=cfi.pflash01,property=secure,value=on")
	}
	a = append(a,
		"-drive", "if=pflash,format=raw,unit=0,readonly=on,file="+c.OVMFCode,
		"-drive", "if=pflash,format=raw,unit=1,file="+c.path(fileVars),

		"-drive", "if=none,id=disk0,format=qcow2,discard=unmap,detect-zeroes=unmap,file="+c.path(fileDisk),
		"-device", "virtio-blk-pci,drive=disk0,bootindex=1",

		// User-mode networking: the helper only dials out, and nothing on
		// the host or the LAN can connect into the guest.
		"-netdev", "user,id=net0",
		"-device", "virtio-net-pci,netdev=net0,mac="+mac,

		// The balloon is how the share of memory is lowered while the
		// guest runs. The Windows driver has no free page reporting, so
		// memory only comes back when the host asks for it.
		"-device", "virtio-balloon-pci,id=balloon0",

		"-device", "VGA",
		"-display", "none",
		"-vnc", "unix:"+c.path(fileVNC),
		// A tablet gives absolute pointer positions, which input injection
		// for screen streaming needs.
		"-device", "qemu-xhci,id=usb",
		"-device", "usb-tablet,bus=usb.0",
		"-device", "usb-kbd,bus=usb.0",

		"-chardev", "socket,id=qmp0,server=on,wait=off,path="+c.path(fileQMP),
		"-mon", "chardev=qmp0,mode=control",
		// COM1 is the one channel to the host that Windows has a driver
		// for out of the box; the first-boot script reports progress on it.
		"-chardev", "file,id=serial0,path="+c.path(fileSerial),
		"-serial", "chardev:serial0",
		"-pidfile", c.path(filePID),
	)
	if c.TPM {
		a = append(a,
			"-chardev", "socket,id=chrtpm0,path="+c.path(fileTPMSock),
			"-tpmdev", "emulator,id=tpm0,chardev=chrtpm0",
			"-device", "tpm-crb,tpmdev=tpm0",
		)
	}
	if withInstallMedia {
		// Both on the built-in AHCI controller, which Windows Setup can
		// read without extra drivers. The disk boots first; while it is
		// blank the firmware falls through to the installation medium.
		a = append(a,
			"-drive", "if=none,id=cd0,media=cdrom,readonly=on,format=raw,file="+c.InstallISO,
			"-device", "ide-cd,drive=cd0,bus=ide.0,bootindex=2",
			"-drive", "if=none,id=cd1,media=cdrom,readonly=on,format=raw,file="+c.path(fileConfigISO),
			"-device", "ide-cd,drive=cd1,bus=ide.1",
		)
	}
	if daemonize {
		a = append(a, "-daemonize")
	}
	return a
}

// swtpmArgs builds the command line of the TPM emulator. It exits by itself
// when QEMU closes the connection.
func swtpmArgs(c Config, daemonize bool) []string {
	a := []string{
		"socket", "--tpm2",
		"--tpmstate", "dir=" + c.path(dirTPM),
		"--ctrl", "type=unixio,path=" + c.path(fileTPMSock),
		"--log", "file=" + c.path(fileTPMLog) + ",level=1",
		"--terminate",
	}
	if daemonize {
		a = append(a, "--daemon", "--pid", "file="+c.path(fileTPMPID))
	}
	return a
}

// xorrisoArgs builds the command that packs dir into the config drive. The
// volume label is how the first-boot script finds the drive.
func xorrisoArgs(dir, out string) []string {
	return []string{
		"-as", "mkisofs",
		"-V", configLabel,
		"-J", "-joliet-long", "-r", "-iso-level", "3",
		"-o", out,
		dir,
	}
}

// cgroupProps are the systemd resource properties for a share of cores and
// guest memory. They are used both when the unit starts and for live changes.
func cgroupProps(cores float64, guestMemory uint64) []string {
	return []string{
		"CPUQuota=" + strconv.Itoa(int(math.Round(cores*100))) + "%",
		"MemoryMax=" + strconv.FormatUint(guestMemory+qemuOverheadBytes, 10),
	}
}

// systemdRunArgs wraps a command into a transient service. A service rather
// than a scope so the VM is owned by systemd and survives a restart of the
// node helper that started it.
func systemdRunArgs(userManager bool, unit, description, logFile string, props []string, argv []string) []string {
	var a []string
	if userManager {
		a = append(a, "--user")
	}
	a = append(a,
		"--unit="+unit,
		"--description="+description,
		// Without --collect a failed unit stays around and blocks the name.
		"--collect", "--quiet",
		"-p", "StandardOutput=append:"+logFile,
		"-p", "StandardError=append:"+logFile,
	)
	for _, p := range props {
		a = append(a, "-p", p)
	}
	a = append(a, "--")
	return append(a, argv...)
}

// macFor derives a stable, locally administered MAC address so the guest
// keeps its network identity across restarts without storing extra state.
func macFor(name string) string {
	h := sha256.Sum256([]byte("galactus-winvm/" + name))
	return fmt.Sprintf("52:54:00:%02x:%02x:%02x", h[0], h[1], h[2])
}
