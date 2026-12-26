// Package proto is the wire contract between galactusd (control plane) and
// galactus-node (helper). It has no dependencies inside this module.
//
// Transport: the node opens one WebSocket to
//
//	wss://<control-plane>/node/v1/connect
//
// authenticated with a client certificate (mutual TLS). Each WebSocket text
// frame is one JSON-encoded Envelope. Enrolment and workspace download are
// plain HTTPS requests, see the constants below.
package proto

import (
	"encoding/json"
	"fmt"
	"time"
)

// Version of the wire protocol. Bump on incompatible changes.
const Version = 1

// HTTP paths served by the control plane for nodes.
const (
	// POST, body EnrolRequest, response EnrolResponse. No client cert needed;
	// authenticated by the one-time token.
	PathEnrol = "/node/v1/enrol"
	// GET, WebSocket upgrade, client cert required.
	PathConnect = "/node/v1/connect"
	// GET /node/v1/workspaces/{workspaceID}/manifest?job={jobID} -> Manifest
	// (JSON). The job parameter is required: two jobs of one session may be
	// open on a node at once.
	// GET /node/v1/workspaces/{workspaceID}/blob/{sha256} -> raw file bytes.
	// Client cert required.
	PathWorkspaces = "/node/v1/workspaces/"
)

// EnrolRequest is sent once by a new node. CSR is a PEM PKCS#10 request for
// the node's client certificate.
type EnrolRequest struct {
	// Token is "<secret>.<fp>" where fp is the unpadded base64url SHA-256 of
	// the control plane CA certificate (DER). The helper must verify that the
	// server's certificate chains to a CA with that fingerprint BEFORE sending
	// the request, and sends the whole token. Errors come back as a plain
	// text body with status 400, 401, 409 or 429.
	Token string `json:"token"`
	Name  string `json:"name"`
	CSR   string `json:"csr"`
}

// EnrolResponse carries the signed client certificate and the CA to pin.
type EnrolResponse struct {
	NodeID string `json:"node_id"`
	Cert   string `json:"cert"` // PEM
	CA     string `json:"ca"`   // PEM
}

// Envelope wraps every WebSocket message.
type Envelope struct {
	Type    MsgType         `json:"type"`
	ID      string          `json:"id,omitempty"` // job ID or tunnel ID where relevant
	Payload json.RawMessage `json:"payload,omitempty"`
}

type MsgType string

const (
	// node -> control plane
	MsgHello        MsgType = "hello"        // Hello, first message
	MsgLoad         MsgType = "load"         // Load, every few seconds
	MsgCapabilities MsgType = "capabilities" // Capabilities, when they change while connected
	MsgJobOutput    MsgType = "job.output"   // JobOutput
	MsgJobExit      MsgType = "job.exit"     // JobExit
	MsgJobState     MsgType = "job.state"    // JobStateUpdate (syncing, preparing env, running)

	// control plane -> node
	MsgWelcome   MsgType = "welcome"    // Welcome, reply to hello
	MsgLimits    MsgType = "limits"     // Limits, applied live to running jobs
	MsgJobStart  MsgType = "job.start"  // JobSpec
	MsgJobStdin  MsgType = "job.stdin"  // JobInput
	MsgJobCancel MsgType = "job.cancel" // empty payload, ID = job ID
	MsgJobResize MsgType = "job.resize" // JobResize, TTY jobs only

	// both directions: TCP tunnels for preview URLs. ID = tunnel ID.
	MsgTunnelOpen  MsgType = "tunnel.open"  // TunnelOpen (control plane -> node)
	MsgTunnelData  MsgType = "tunnel.data"  // TunnelData
	MsgTunnelClose MsgType = "tunnel.close" // TunnelClose
	// MsgTunnelOpened (node -> control plane, empty payload) confirms that the
	// port accepted the connection; a refused connection is answered with
	// MsgTunnelClose carrying the error instead.
	MsgTunnelOpened MsgType = "tunnel.opened"
	// MsgTunnelWindow (both directions) grants the peer more bytes to send on
	// this tunnel. Each direction starts with TunnelInitialWindow; a sender
	// that has used its window waits. The receiver grants what it consumed.
	MsgTunnelWindow MsgType = "tunnel.window" // TunnelWindow

	// control plane -> node, node replies with MsgScreenshotResult
	// Envelope.ID is a request ID that the result echoes.
	MsgScreenshot       MsgType = "screenshot"        // empty
	MsgScreenshotResult MsgType = "screenshot.result" // Screenshot

	// control plane -> node: delete these workspaces, their project was
	// deleted. The node answers with those that are gone, which includes
	// the ones it never had, and is told again of the rest later.
	MsgWorkspacesRemove  MsgType = "workspaces.remove"  // Workspaces
	MsgWorkspacesRemoved MsgType = "workspaces.removed" // Workspaces
)

type Workspaces struct {
	IDs   []string `json:"ids"`
	Error string   `json:"error,omitempty"` // of an answer: why some remain
}

type Hello struct {
	Protocol  int    `json:"protocol"`
	HelperVer string `json:"helper_version"`
	// Jobs lists the IDs of jobs still running on the helper from before a
	// reconnect. The control plane re-attaches those it still tracks (output
	// continues, deduplicated by JobOutput.Seq) and sends job.cancel for the
	// rest. The helper keeps non-detached jobs alive for its disconnect
	// grace period, buffering their output.
	Jobs         []string     `json:"jobs,omitempty"`
	Capabilities Capabilities `json:"capabilities"`
}

type Welcome struct {
	NodeID string `json:"node_id"`
	Limits Limits `json:"limits"`
}

// Capabilities is the exact report of what a machine can do (requirement R7.2).
// Fields that cannot be determined are left at their zero value.
type Capabilities struct {
	Hostname  string `json:"hostname"`
	OS        string `json:"os"`         // linux, darwin, windows
	OSVersion string `json:"os_version"` // e.g. "NixOS 26.11", "macOS 15.2", "Windows 11 24H2"
	Kernel    string `json:"kernel"`
	Arch      string `json:"arch"` // GOARCH naming: amd64, arm64

	// Maker and Model are what the firmware calls the computer ("Dell Inc.",
	// "XPS 13 9310"), empty where it says nothing useful.
	Maker string `json:"maker,omitempty"`
	Model string `json:"model,omitempty"`

	CPU         CPU    `json:"cpu"`
	MemoryBytes uint64 `json:"memory_bytes"`
	SwapBytes   uint64 `json:"swap_bytes"`
	Disks       []Disk `json:"disks"` // at least the disk holding the work directory
	GPUs        []GPU  `json:"gpus"`

	// Isolation is what jobs get on this node right now: "container" (Linux,
	// rootless podman or bubblewrap, see ContainerRT), "sandbox" (macOS, its own sandbox) or "none".
	Isolation string `json:"isolation"`
	// IsolationLevel is the level in force, the stricter of the owner's and
	// the console's. Empty from helpers that predate levels.
	IsolationLevel Isolation `json:"isolation_level,omitempty"`
	// IsolationUnavailable says for each level that does not work on this
	// machine why; with such a level the node runs no jobs.
	IsolationUnavailable map[Isolation]string `json:"isolation_unavailable,omitempty"`
	// JobsRefused is why this node runs no jobs at all, empty when it does.
	JobsRefused string `json:"jobs_refused,omitempty"`
	// HardLimits is true when core and memory limits are enforced by the
	// kernel (cgroups, job objects) rather than best effort.
	HardLimits bool `json:"hard_limits"`
	// EndsAtMemoryLimit: without HardLimits, the helper itself ends a job that
	// holds more memory than it may (macOS). Cores stay best effort there.
	EndsAtMemoryLimit bool `json:"ends_at_memory_limit,omitempty"`

	KVM bool `json:"kvm"` // /dev/kvm usable
	// KVMJobs: jobs that ask for KVM get it. Helpers from before 2026-12-24
	// say KVM and start the job without it.
	KVMJobs     bool   `json:"kvm_jobs,omitempty"`
	ContainerRT string `json:"container_rt"` // what isolates jobs, e.g. "podman 5.4.0" or "bubblewrap 0.13.1"; empty if nothing
	CgroupV2    bool   `json:"cgroup_v2"`
	Nix         string `json:"nix"` // nix version, empty if not installed

	HasBattery bool `json:"has_battery"`
	// Display servers reachable for GUI tests: "wayland", "x11", "quartz",
	// "win32". Empty on headless machines.
	Displays []string `json:"displays"`
	// IsVM is true when the helper itself runs inside a virtual machine
	// (e.g. the Windows VM split off a Linux node, requirement R7.6).
	IsVM bool `json:"is_vm"`

	// Tools found on PATH that matter for scheduling, name -> version.
	Tools map[string]string `json:"tools,omitempty"`
	// Notes are human-readable remarks about this report, e.g. why limits
	// are soft or why an installed container runtime cannot be used.
	Notes []string `json:"notes,omitempty"`
	// Screenshots says whether the owner of this machine allows captures of
	// its real display session: "off" (default; the helper refuses) or "on"
	// (set locally on the node with `galactus-node run --allow-screenshots`).
	// Virtual displays created for a job are not covered by this switch.
	Screenshots string `json:"screenshots"`
	// VirtualDisplay: a job that asks for a display (JobSpec.Display) gets one
	// of its own, which shows nothing but what the job draws. False from
	// helpers that predate it.
	VirtualDisplay bool `json:"virtual_display,omitempty"`
	// LiveScreen is what may be done now with the machine's real display from
	// afar. Empty from helpers that predate it.
	LiveScreen LiveScreen `json:"live_screen,omitempty"`
	// Owner is everything the owner of the machine has decided about it on
	// the machine itself, for display: the helper enforces these whatever
	// the control plane believes. Nil from helpers that predate the field,
	// which is "not reported", not "nothing allowed".
	Owner *OwnerSettings `json:"owner,omitempty"`
	// Update is how the helper keeps itself current, for display. The control
	// plane has no say in it: there is no message that starts, stops or
	// chooses an update. Nil from helpers that predate it.
	Update *HelperUpdate `json:"update,omitempty"`
}

// HelperUpdate is the state of the helper's own updates.
type HelperUpdate struct {
	Mode UpdateMode `json:"mode"`
	// Available is the version of a newer signed build, empty when there is
	// none or nobody looked.
	Available string `json:"available,omitempty"`
	// Waiting: that build is downloaded and verified, and is installed once
	// the running jobs have ended.
	Waiting bool `json:"waiting,omitempty"`
	// Held: it has waited so long that the node took no new jobs for a while,
	// and some job still did not end. The node takes jobs again.
	Held bool `json:"held,omitempty"`
	// Reverted is a version that did not work here and was taken back.
	Reverted string `json:"reverted,omitempty"`
	// Error is why the last look for an update failed.
	Error string `json:"error,omitempty"`
}

type UpdateMode string

const (
	// UpdateAuto: the helper installs signed builds by itself.
	UpdateAuto UpdateMode = "auto"
	// UpdateOff: the owner of the machine switched that off.
	UpdateOff UpdateMode = "off"
	// UpdateNixOS: the helper comes from the machine's NixOS configuration.
	// It says when there is a newer build and does not install it.
	UpdateNixOS UpdateMode = "nixos"
	// UpdateNixOSTimer: the same, and a timer of that configuration does.
	UpdateNixOSTimer UpdateMode = "nixos-timer"
	// UpdateNone: a build that is not from a release, or has no key to verify
	// one with.
	UpdateNone UpdateMode = "none"
)

// RefusesJobs reports whether the node turns every job away because it only
// takes isolated ones (D33, D70) and cannot isolate them. The helper decides;
// whoever places jobs asks this to not send any there.
func (c Capabilities) RefusesJobs() bool { return c.Refusal() != "" }

// Refusal is why the node turns every job away, empty when it does not.
func (c Capabilities) Refusal() string {
	if c.IsolationLevel != "" {
		return c.JobsRefused
	}
	// A helper that predates levels leaves it to be worked out.
	if c.Owner != nil && c.Owner.RequireIsolation && c.Isolation != "container" {
		return "its owner only allows jobs in containers, and no rootless container runtime works there"
	}
	return ""
}

// DisplayRefusal is why jobs do not get the display this node has, empty when
// they do. Without isolation they run as its user and reach it anyway.
func (c Capabilities) DisplayRefusal() string {
	switch {
	case c.Isolation != "container" && c.Isolation != "sandbox":
	case c.IsolationLevel == IsolationStrong:
		return "strongly isolated jobs do not get its display"
	case c.Owner != nil && !c.Owner.AllowDisplay:
		return "its owner has not allowed jobs to use its display"
	}
	return ""
}

// JobDisplayRefusal is why a job that asks for a display gets none here, empty
// when it gets one. real: it asks for the machine's own.
func (c Capabilities) JobDisplayRefusal(real bool) string {
	switch {
	case !real && c.VirtualDisplay:
		return ""
	case len(c.Displays) == 0 && c.OS == "linux" && !real:
		return "has no display server (headless) and cannot make a display for a job (that takes a current helper and Nix or sway, and is not there for strongly isolated jobs)"
	case len(c.Displays) == 0:
		return "has no display server (headless)"
	}
	return c.DisplayRefusal()
}

// LiveScreen is what the owner of a machine allows with its real display:
// nothing, watching it live, or operating it too. It is a permission of its
// own: one for screenshots does not include it.
type LiveScreen string

const (
	LiveScreenOff     LiveScreen = "off"
	LiveScreenView    LiveScreen = "view"
	LiveScreenControl LiveScreen = "control"
)

// Shown reports whether the display may be watched.
func (l LiveScreen) Shown() bool { return l == LiveScreenView || l == LiveScreenControl }

// On is what of l there is on a system: only on Linux can a display be operated
// from afar so far.
func (l LiveScreen) On(os string) LiveScreen {
	if l == LiveScreenControl && os != "linux" {
		return LiveScreenView
	}
	return l
}

// ParseLiveScreen reads one of the three; empty is off.
func ParseLiveScreen(s string) (LiveScreen, error) {
	switch l := LiveScreen(s); l {
	case "":
		return LiveScreenOff, nil
	case LiveScreenOff, LiveScreenView, LiveScreenControl:
		return l, nil
	}
	return LiveScreenOff, fmt.Errorf("live screen %q: must be off, view or control", s)
}

// ScreenPort is the port number that stands for a screen in TunnelOpen and in
// previews: with a job, of the display the helper made for it; without one,
// of the machine's real display. Nothing listens on it; the helper answers
// (internal/screencast). TCP port 1 is not one a server would use.
const ScreenPort = 1

// OwnerSettings is the owner's local configuration of a node as the helper
// reports it (`galactus-node config` on the node shows and changes it).
type OwnerSettings struct {
	AllowScreenshots  bool `json:"allow_screenshots"`
	AllowLocalTunnels bool `json:"allow_local_tunnels"`
	AllowDisplay      bool `json:"allow_display"`
	// LiveScreen is empty from helpers that predate it.
	LiveScreen LiveScreen `json:"live_screen,omitempty"`
	// Isolation is the least the owner accepts; Limits.Isolation can only
	// raise it. Empty from helpers that predate levels.
	Isolation Isolation `json:"isolation,omitempty"`
	// RequireIsolation is true from IsolationStandard on. Older helpers
	// report only this.
	RequireIsolation bool `json:"require_isolation"`
	// MaxCores and MaxMemoryBytes cap what Limits can grant; zero is no cap.
	MaxCores       float64 `json:"max_cores,omitempty"`
	MaxMemoryBytes uint64  `json:"max_memory_bytes,omitempty"`
}

type CPU struct {
	Model   string   `json:"model"`
	Vendor  string   `json:"vendor"`
	Sockets int      `json:"sockets"`
	Cores   int      `json:"cores"`   // physical
	Threads int      `json:"threads"` // logical
	MaxMHz  float64  `json:"max_mhz"`
	Flags   []string `json:"flags"` // instruction set flags, e.g. avx2, avx512f, neon
	// Speed is what one busy core gets done and SpeedAll what all threads do
	// together, measured by the helper when it starts (probe.MeasureSpeed);
	// 1.0 is one core of a Ryzen 7 3800X. Unlike cores and clock rates they
	// compare across architectures. Zero from helpers that predate them.
	Speed    float64 `json:"speed,omitempty"`
	SpeedAll float64 `json:"speed_all,omitempty"`
}

// Assumed of a processor nobody measured: an average desktop.
const (
	unknownSpeed          = 1.0
	unknownSpeedPerThread = 0.6 // with every thread busy
)

// Power estimates how much work a job gets done per second that may use up to
// cores of the free threads: a few busy threads run at full speed, many share
// what the whole processor can do. The unit is that of Speed.
func (c CPU) Power(cores, free float64) float64 {
	one, all := c.Speed, c.SpeedAll
	if one <= 0 || all <= 0 {
		one, all = unknownSpeed, unknownSpeedPerThread*float64(c.Threads)
	}
	if c.Threads <= 0 || free <= 0 {
		return 0
	}
	return min(min(cores, free)*one, all*min(free/float64(c.Threads), 1))
}

// FreeThreads is how many of the granted cores are idle: what neither jobs nor
// the other programs on the machine use.
func (l Load) FreeThreads(c CPU, granted float64) float64 {
	busy := l.CPUPercent / 100 * float64(c.Threads)
	return max(min(granted-l.JobCores, float64(c.Threads)-busy), 0)
}

type Disk struct {
	Mount      string `json:"mount"`
	FS         string `json:"fs"`
	TotalBytes uint64 `json:"total_bytes"`
	FreeBytes  uint64 `json:"free_bytes"`
	Rotational bool   `json:"rotational"`
}

type GPU struct {
	Vendor     string `json:"vendor"` // nvidia, amd, intel, apple, other
	Model      string `json:"model"`
	VRAMBytes  uint64 `json:"vram_bytes"`
	Driver     string `json:"driver"` // e.g. "nvidia 565.77", "amdgpu", "i915"
	Integrated bool   `json:"integrated"`
	// APIs available on this GPU with version, keys: vulkan, opengl, cuda,
	// opencl, metal, directx.
	APIs map[string]string `json:"apis,omitempty"`
	// RenderNode is the DRM render node on Linux, e.g. /dev/dri/renderD128.
	RenderNode string `json:"render_node,omitempty"`
}

// Limits is what the user grants the agent on a node (requirement R7.3).
// Zero means "no limit set": the node then uses its own default, which is
// half the threads and half the memory. Granted resolves both and holds back
// what the machine needs for itself.
type Limits struct {
	Cores       float64 `json:"cores"` // may be fractional
	MemoryBytes uint64  `json:"memory_bytes"`
	// Paused stops new jobs from starting and freezes running ones.
	Paused bool `json:"paused"`
	// Isolation is the level asked for in the console. The node applies the
	// stricter of this and its owner's. Older helpers ignore it.
	Isolation Isolation `json:"isolation,omitempty"`
}

// Load is the live state of a node.
type Load struct {
	Time            time.Time `json:"time"`
	CPUPercent      float64   `json:"cpu_percent"` // whole machine, 0-100
	MemoryUsedBytes uint64    `json:"memory_used_bytes"`
	// What galactus jobs use right now, out of Limits.
	JobCores       float64 `json:"job_cores"`
	JobMemoryBytes uint64  `json:"job_memory_bytes"`
	RunningJobs    int     `json:"running_jobs"`
	OnBattery      bool    `json:"on_battery"`
	// MemoryAvailableBytes is what programs can still get without swapping.
	// Zero from helpers that predate it and where the system does not tell.
	MemoryAvailableBytes uint64 `json:"memory_available_bytes,omitempty"`
	// DiskLow: the disk with the workspaces is too full for another job.
	DiskLow bool `json:"disk_low,omitempty"`
	// Updating: the helper takes no new jobs because it is about to restart
	// as a newer version, once the running ones have ended.
	Updating bool      `json:"updating,omitempty"`
	GPUs     []GPULoad `json:"gpus,omitempty"` // same order as Capabilities.GPUs
}

type GPULoad struct {
	UtilPercent   float64 `json:"util_percent"`
	VRAMUsedBytes uint64  `json:"vram_used_bytes"`
}

// JobSpec tells a node to run one command.
type JobSpec struct {
	JobID string `json:"job_id"`
	// WorkspaceID names the working tree to sync before running. The node
	// keeps one directory per workspace so build caches survive between jobs.
	WorkspaceID string `json:"workspace_id"`
	// Argv is the command. It is executed without a shell.
	Argv []string `json:"argv"`
	// Dir is relative to the workspace root.
	Dir string            `json:"dir,omitempty"`
	Env map[string]string `json:"env,omitempty"`
	// Toolchain selects how the toolchain is provided.
	Toolchain Toolchain `json:"toolchain"`
	// Per-job share of the node limits. Zero means "whatever is free".
	Cores       float64 `json:"cores,omitempty"`
	MemoryBytes uint64  `json:"memory_bytes,omitempty"`
	GPU         bool    `json:"gpu,omitempty"`     // pass the GPU into the sandbox
	Display     bool    `json:"display,omitempty"` // a display of its own, or the machine's where there are none
	// RealDisplay, with Display: the machine's own display and no other.
	RealDisplay bool `json:"real_display,omitempty"`
	KVM         bool `json:"kvm,omitempty"` // pass /dev/kvm into the sandbox
	TimeoutSec  int  `json:"timeout_sec,omitempty"`
	TTY         bool `json:"tty,omitempty"`
	TTYCols     int  `json:"tty_cols,omitempty"` // 0 = 120
	TTYRows     int  `json:"tty_rows,omitempty"` // 0 = 40
	// Detach keeps the job running after the requesting command returns
	// (dev servers for previews).
	Detach bool `json:"detach,omitempty"`
}

type Toolchain string

const (
	// ToolchainAuto: use the flake's default devShell if the workspace has a
	// flake.nix and nix is installed, otherwise run on the bare environment.
	ToolchainAuto Toolchain = ""
	ToolchainNix  Toolchain = "nix"  // require `nix develop`
	ToolchainNone Toolchain = "none" // never wrap
)

type JobPhase string

const (
	PhaseSyncing   JobPhase = "syncing"
	PhasePreparing JobPhase = "preparing" // building the nix environment
	PhaseRunning   JobPhase = "running"
	// PhaseQueued: accepted by the node but held, e.g. while it is paused.
	PhaseQueued JobPhase = "queued"
)

type JobStateUpdate struct {
	Phase  JobPhase `json:"phase"`
	Detail string   `json:"detail,omitempty"`
	// Notice marks a message about the job (e.g. its memory limit was
	// lowered) that does not change the phase.
	Notice bool `json:"notice,omitempty"`
}

type JobOutput struct {
	Stream string `json:"stream"` // "stdout" or "stderr"
	// Seq counts the output chunks of a job from 1, across both streams. A
	// chunk resent after a reconnect keeps its Seq; receivers drop chunks
	// whose Seq is not greater than the last one seen.
	Seq  uint64 `json:"seq"`
	Data []byte `json:"data"` // base64 in JSON
}

type JobInput struct {
	Data []byte `json:"data"`
	EOF  bool   `json:"eof,omitempty"`
}

type JobExit struct {
	ExitCode int    `json:"exit_code"`
	Error    string `json:"error,omitempty"` // set when the job could not run at all
	// Peak usage, for the scheduler and the UI.
	PeakMemoryBytes uint64  `json:"peak_memory_bytes,omitempty"`
	CPUSeconds      float64 `json:"cpu_seconds,omitempty"`
	WallSeconds     float64 `json:"wall_seconds,omitempty"`
	// Reason says why the job ended when it was not its own exit: timeout,
	// cancelled, oom, shutdown, start_failed, node_lost,
	// low_memory. Empty otherwise.
	Reason string `json:"reason,omitempty"`
}

// Manifest lists every file of a workspace. Paths are slash-separated and
// relative. The node downloads blobs it does not have and deletes files that
// are tracked by a previous manifest but missing from this one; files the
// node created itself (build outputs, caches) are left alone.
type Manifest struct {
	WorkspaceID string          `json:"workspace_id"`
	Files       []ManifestEntry `json:"files"`
}

type ManifestEntry struct {
	Path   string `json:"path"`
	Mode   uint32 `json:"mode"` // unix permission bits; 0120000 set for symlinks
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`         // hex; empty for symlinks
	Link   string `json:"link,omitempty"` // symlink target
}

type TunnelOpen struct {
	// JobID scopes the tunnel to a job's network namespace when the job runs
	// in a container; empty means the node's localhost.
	JobID string `json:"job_id,omitempty"`
	Port  int    `json:"port"`
}

type TunnelData struct {
	Data []byte `json:"data"`
}

type TunnelClose struct {
	Error string `json:"error,omitempty"`
}

type Screenshot struct {
	PNG   []byte `json:"png,omitempty"`
	Error string `json:"error,omitempty"`
}

type JobResize struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

// TunnelInitialWindow is the number of bytes each side may send on a new
// tunnel before the first MsgTunnelWindow.
const TunnelInitialWindow = 1 << 20

type TunnelWindow struct {
	Bytes int `json:"bytes"`
}
