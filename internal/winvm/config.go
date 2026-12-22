// Package winvm manages a Windows guest on QEMU/KVM that a Linux node splits
// off its own capacity (requirement R7.6, decision D6). The guest installs
// unattended from an ISO the owner supplies, runs the Windows build of
// galactus-node and enrols as a node of its own.
//
// The package only drives external programs (qemu-system-x86_64, qemu-img,
// swtpm, xorriso, systemd-run) and never links against them; nix/winvm.nix
// provides them. Background and the reasons for the choices made here are in
// docs/spikes/windows-vm.md.
package winvm

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Environment variables through which the Nix wrapper tells the package where
// the read-only pieces live. Config fields override them.
const (
	EnvOVMFCode  = "GALACTUS_WINVM_OVMF_CODE"
	EnvOVMFVars  = "GALACTUS_WINVM_OVMF_VARS"
	EnvVirtioWin = "GALACTUS_WINVM_VIRTIO_WIN"
)

// qemuOverheadBytes is added to the guest memory when sizing the cgroup:
// QEMU itself, firmware, video memory and device emulation live outside the
// guest's RAM. Too small a value makes the kernel kill QEMU under load.
const qemuOverheadBytes = 512 << 20

const (
	AccelKVM = "kvm"
	// AccelTCG is software emulation. It exists so the package can be tested
	// on machines without KVM; Windows is not usable on it.
	AccelTCG = "tcg"

	CgroupSystemd = "systemd"
	// CgroupNone starts QEMU as a plain daemon without resource limits.
	CgroupNone = "none"

	HelperStartTask    = "task"
	HelperStartService = "service"
)

// Config describes one Windows VM. The zero value is not usable; call
// (*Config).withDefaults via New.
type Config struct {
	// Name identifies the VM on this host: systemd unit names derive from
	// it. Lower-case letters, digits and dashes, at most 15 characters so it
	// is also a valid Windows computer name.
	Name string `json:"name"`
	// StateDir holds the disk image, firmware variables, TPM state, sockets
	// and logs. One directory per VM.
	StateDir string `json:"state_dir"`

	// InstallISO is the Windows installation medium the owner supplies. It
	// is only needed until the installation has finished.
	InstallISO string `json:"install_iso"`
	// DiskBytes is the virtual size of the system disk. The image is sparse.
	DiskBytes uint64 `json:"disk_bytes"`

	// CPUs is the number of vCPUs the guest boots with. MaxCPUs is the
	// ceiling for adding vCPUs to the running guest; it defaults to CPUs.
	// Windows cannot give vCPUs back, so shrinking is done by the cgroup.
	CPUs    int `json:"cpus"`
	MaxCPUs int `json:"max_cpus,omitempty"`
	// MemoryBytes is the guest's RAM. It is fixed until the VM restarts; the
	// share can be lowered below it at run time through the balloon.
	MemoryBytes uint64 `json:"memory_bytes"`

	// TPM adds an emulated TPM 2.0 (swtpm) and SecureBoot runs the firmware
	// with secure boot enforced. Windows 11 requires both; Windows Server
	// and the LTSC editions install without them.
	TPM        bool `json:"tpm"`
	SecureBoot bool `json:"secure_boot"`

	// Accel is AccelKVM (default) or AccelTCG.
	Accel string `json:"accel,omitempty"`
	// Cgroup is CgroupSystemd (default) or CgroupNone.
	Cgroup string `json:"cgroup,omitempty"`

	// OVMFCode and OVMFVars are the UEFI firmware image and the template for
	// its variable store. VirtioWinDir is the unpacked virtio-win driver
	// tree. All three default to the environment variables set by the Nix
	// wrapper.
	OVMFCode     string `json:"ovmf_code,omitempty"`
	OVMFVars     string `json:"ovmf_vars,omitempty"`
	VirtioWinDir string `json:"virtio_win_dir,omitempty"`

	Guest  Guest  `json:"guest"`
	Helper Helper `json:"helper"`
}

// Guest is what goes into the answer file of Windows Setup.
type Guest struct {
	// AcceptEULA must be set by the owner. The answer file accepts the
	// Microsoft licence terms on their behalf, so the package refuses to
	// generate one without an explicit yes.
	AcceptEULA bool `json:"accept_eula"`
	// ProductKey is the owner's own key. Leave empty for evaluation media,
	// which carry their own.
	ProductKey string `json:"product_key,omitempty"`
	// ImageName or ImageIndex select the edition inside the ISO's
	// install.wim, e.g. "Windows 11 Pro" or
	// "Windows Server 2025 Standard Evaluation (Desktop Experience)".
	// With both empty Setup takes the edition the product key implies.
	ImageName  string `json:"image_name,omitempty"`
	ImageIndex int    `json:"image_index,omitempty"`
	// DriverDir is the directory name virtio-win uses for the Windows
	// version: "w11", "w10", "2k22", "2k25".
	DriverDir string `json:"driver_dir"`

	ComputerName string `json:"computer_name,omitempty"` // defaults to Name
	Username     string `json:"username,omitempty"`      // defaults to "galactus"
	// Password of the local administrator the helper runs as. Generated on
	// Create when empty and stored in the state directory.
	Password string `json:"password,omitempty"`
	Locale   string `json:"locale,omitempty"`    // defaults to "en-US"
	Keyboard string `json:"keyboard,omitempty"`  // input locale, defaults to Locale
	TimeZone string `json:"time_zone,omitempty"` // Windows name, defaults to "UTC"
}

// Helper describes how the Windows build of galactus-node gets into the
// guest and enrols with the control plane.
type Helper struct {
	// BinaryPath is galactus-node.exe on the host.
	BinaryPath string `json:"binary_path"`
	// ControlPlaneURL and EnrolToken are handed to the guest on the config
	// drive. The token is the one-time enrolment token of requirement R6.4.
	ControlPlaneURL string `json:"control_plane_url"`
	EnrolToken      string `json:"enrol_token"`
	// NodeName is the name the guest registers under. Defaults to Name.
	NodeName string `json:"node_name,omitempty"`

	// EnrolArgs and RunArgs are the helper's command lines inside the guest.
	// "{server}" and "{name}" are replaced in both, "{token_file}" (the path
	// of a file holding the token) only in EnrolArgs. The defaults assume
	// `galactus-node enrol --server .. --token-file .. --name ..` and
	// `galactus-node run`.
	EnrolArgs []string `json:"enrol_args,omitempty"`
	RunArgs   []string `json:"run_args,omitempty"`
	// Start is HelperStartTask (default) or HelperStartService. A task runs
	// in the logged-on desktop session, which GUI tests need; a service
	// runs in session 0 and requires the helper to speak the service
	// control protocol.
	Start string `json:"start,omitempty"`
}

var nameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,13}[a-z0-9]$`)

// withDefaults returns a copy with defaults filled in and paths made
// absolute, or an error naming everything that is wrong at once.
func (c Config) withDefaults() (Config, error) {
	if c.Accel == "" {
		c.Accel = AccelKVM
	}
	if c.Cgroup == "" {
		c.Cgroup = CgroupSystemd
	}
	if c.MaxCPUs == 0 {
		c.MaxCPUs = c.CPUs
	}
	if c.OVMFCode == "" {
		c.OVMFCode = os.Getenv(EnvOVMFCode)
	}
	if c.OVMFVars == "" {
		c.OVMFVars = os.Getenv(EnvOVMFVars)
	}
	if c.VirtioWinDir == "" {
		c.VirtioWinDir = os.Getenv(EnvVirtioWin)
	}
	g := &c.Guest
	if g.ComputerName == "" {
		g.ComputerName = c.Name
	}
	if g.Username == "" {
		g.Username = "galactus"
	}
	if g.Locale == "" {
		g.Locale = "en-US"
	}
	if g.Keyboard == "" {
		g.Keyboard = g.Locale
	}
	if g.TimeZone == "" {
		g.TimeZone = "UTC"
	}
	h := &c.Helper
	if h.NodeName == "" {
		h.NodeName = c.Name
	}
	if h.Start == "" {
		h.Start = HelperStartTask
	}
	if h.EnrolArgs == nil {
		h.EnrolArgs = []string{"enrol", "--server", "{server}", "--token-file", "{token_file}", "--name", "{name}"}
	}
	if h.RunArgs == nil {
		h.RunArgs = []string{"run"}
	}

	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if !nameRE.MatchString(c.Name) {
		bad("name %q: need 2-15 characters of a-z, 0-9 and '-', starting with a letter", c.Name)
	}
	if c.StateDir == "" {
		bad("state_dir is required")
	} else if abs, err := filepath.Abs(c.StateDir); err != nil {
		bad("state_dir: %v", err)
	} else {
		c.StateDir = abs
		// QEMU and swtpm listen on unix sockets below it, and sun_path
		// holds 108 bytes including the terminator.
		if len(filepath.Join(abs, "swtpm.sock")) > 100 {
			bad("state_dir %q is too long for unix socket paths (keep it under 90 bytes)", abs)
		}
		// QEMU splits several option values at commas.
		if strings.ContainsAny(abs, ",\n") {
			bad("state_dir %q may not contain commas or newlines", abs)
		}
	}
	if strings.ContainsAny(c.InstallISO, ",\n") || strings.ContainsAny(c.OVMFCode, ",\n") {
		bad("install_iso and ovmf_code may not contain commas or newlines")
	}
	if c.CPUs < 1 {
		bad("cpus must be at least 1")
	}
	if c.MaxCPUs < c.CPUs {
		bad("max_cpus (%d) is below cpus (%d)", c.MaxCPUs, c.CPUs)
	}
	if c.MemoryBytes < 1<<30 {
		bad("memory_bytes must be at least 1 GiB")
	}
	if c.MemoryBytes%(1<<20) != 0 {
		bad("memory_bytes must be a multiple of 1 MiB")
	}
	if c.DiskBytes < 16<<30 {
		bad("disk_bytes must be at least 16 GiB (Windows 11 needs 64 GiB)")
	}
	switch c.Accel {
	case AccelKVM, AccelTCG:
	default:
		bad("accel %q: want %q or %q", c.Accel, AccelKVM, AccelTCG)
	}
	switch c.Cgroup {
	case CgroupSystemd, CgroupNone:
	default:
		bad("cgroup %q: want %q or %q", c.Cgroup, CgroupSystemd, CgroupNone)
	}
	if c.OVMFCode == "" || c.OVMFVars == "" {
		bad("UEFI firmware not configured: set ovmf_code and ovmf_vars or run under the Nix wrapper (%s, %s)", EnvOVMFCode, EnvOVMFVars)
	}
	switch h.Start {
	case HelperStartTask, HelperStartService:
	default:
		bad("helper.start %q: want %q or %q", h.Start, HelperStartTask, HelperStartService)
	}
	if g.ImageName != "" && g.ImageIndex != 0 {
		bad("guest.image_name and guest.image_index are mutually exclusive")
	}
	if g.ImageIndex < 0 {
		bad("guest.image_index must be positive")
	}
	return c, errors.Join(errs...)
}

// validateForInstall checks what is only needed to build the config drive
// and run Windows Setup, so that a VM that is already installed can still be
// started after the ISO or the helper binary has been moved away.
func (c Config) validateForInstall() error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	g, h := c.Guest, c.Helper

	if !g.AcceptEULA {
		bad("guest.accept_eula is false: the unattended installation accepts the Microsoft Software License Terms on your behalf, set it to true once you have read them")
	}
	if c.InstallISO == "" {
		bad("install_iso is required: supply your own Windows installation ISO, galactus does not download one")
	} else if _, err := os.Stat(c.InstallISO); err != nil {
		bad("install_iso: %v", err)
	}
	if c.VirtioWinDir == "" {
		bad("virtio-win drivers not configured: set virtio_win_dir or run under the Nix wrapper (%s)", EnvVirtioWin)
	}
	if g.DriverDir == "" {
		bad("guest.driver_dir is required (w11, w10, 2k22, 2k25: the virtio-win directory for the Windows version)")
	} else if strings.ContainsAny(g.DriverDir, `/\.`) {
		bad("guest.driver_dir %q must be a plain directory name", g.DriverDir)
	}
	if len(g.ComputerName) > 15 {
		bad("guest.computer_name %q is longer than 15 characters", g.ComputerName)
	}
	if g.Username == "" || strings.ContainsAny(g.Username, `"/\[]:;|=,+*?<>@ `) {
		bad("guest.username %q is not a valid Windows account name", g.Username)
	}
	if h.BinaryPath == "" {
		bad("helper.binary_path is required (the Windows build of galactus-node)")
	} else if _, err := os.Stat(h.BinaryPath); err != nil {
		bad("helper.binary_path: %v", err)
	}
	if h.ControlPlaneURL == "" {
		bad("helper.control_plane_url is required")
	}
	if h.EnrolToken == "" {
		bad("helper.enrol_token is required")
	}
	return errors.Join(errs...)
}

// Paths inside the state directory.
func (c Config) path(name string) string { return filepath.Join(c.StateDir, name) }

const (
	fileDisk      = "disk.qcow2"
	fileVars      = "OVMF_VARS.fd"
	fileConfigISO = "config.iso"
	fileState     = "state.json"
	fileQMP       = "qmp.sock"
	fileVNC       = "vnc.sock"
	fileSerial    = "serial.log"
	fileQEMULog   = "qemu.log"
	filePID       = "qemu.pid"
	fileTPMSock   = "swtpm.sock"
	fileTPMPID    = "swtpm.pid"
	fileTPMLog    = "swtpm.log"
	dirTPM        = "tpm"
)

// unit is the name of the systemd unit QEMU runs in.
func (c Config) unit() string { return "galactus-winvm-" + c.Name + ".service" }

// tpmUnit is the unit of the TPM emulator belonging to the VM.
func (c Config) tpmUnit() string { return "galactus-winvm-" + c.Name + "-tpm.service" }
