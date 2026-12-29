package core

import (
	"context"
	"time"
)

// ServerStatus is how the machine galactusd runs on is doing.
type ServerStatus struct {
	Hostname  string `json:"hostname"`
	OSVersion string `json:"os_version"`
	Kernel    string `json:"kernel"`
	Arch      string `json:"arch"`
	CPUModel  string `json:"cpu_model"`
	Threads   int    `json:"threads"`

	// BootedAt is zero where the system does not tell.
	BootedAt time.Time `json:"booted_at,omitzero"`
	// StartedAt is when this galactusd started.
	StartedAt time.Time `json:"started_at"`
	Version   string    `json:"version"`

	CPUPercent float64 `json:"cpu_percent"` // the last seconds, 0 to 100
	// Load is the system's load average over 1, 5 and 15 minutes.
	Load            [3]float64 `json:"load"`
	MemoryBytes     uint64     `json:"memory_bytes"`
	MemoryUsedBytes uint64     `json:"memory_used_bytes"`
	SwapBytes       uint64     `json:"swap_bytes"`
	SwapUsedBytes   uint64     `json:"swap_used_bytes"`
	// History is the last hour, oldest first.
	History []ServerSample `json:"history"`

	SessionsOpen    int `json:"sessions_open"`
	SessionsWorking int `json:"sessions_working"`
	// SessionLoad is what was measured of them, nil where nothing is.
	SessionLoad *ServerLoad `json:"session_load,omitempty"`

	Disks []ServerDisk `json:"disks"`

	// Update is nil where the server does not update itself.
	Update *ServerUpdate `json:"update,omitempty"`
}

// ServerLoad is how many sessions the server carries, as measured, and what
// they did on it that belongs on a machine.
type ServerLoad struct {
	// Carries is how many can work at once with what else runs now; Working
	// how many do, Waiting how many wait for room.
	Carries int `json:"carries"`
	Working int `json:"working"`
	Waiting int `json:"waiting"`
	// SessionBytes is the memory one needs, an assumption until Measured.
	SessionBytes uint64 `json:"session_bytes"`
	Measured     bool   `json:"measured"`

	// The rest is about the last Days days. Most is how many sessions worked
	// at once at most.
	Days int `json:"days"`
	Most int `json:"most"`
	// Heavy counts the commands that took a minute of processor time or 1 GiB
	// of memory on the server, Stopped those that were ended because it ran
	// out of memory, Jobs what ran on machines as it should.
	Heavy    int            `json:"heavy"`
	Stopped  int            `json:"stopped"`
	Jobs     int            `json:"jobs"`
	Programs []HeavyProgram `json:"programs"`
}

type HeavyProgram struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// ServerUpdate is how the server's own update of Galactus is doing, as
// nix/self-update.sh writes it down. All of it is zero before its first run.
type ServerUpdate struct {
	// Phase is what is being done now; empty: nothing.
	Phase      ServerUpdatePhase `json:"phase,omitempty"`
	PhaseSince time.Time         `json:"phase_since,omitzero"`
	// Target is what is being installed.
	Target *ServerVersion `json:"target,omitempty"`
	// Current is the installed version.
	Current *ServerVersion `json:"current,omitempty"`
	// CheckedAt is when the repository was last looked at with success,
	// UpdatedAt when a new version was last installed.
	CheckedAt time.Time `json:"checked_at,omitzero"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
	// CheckError is why the last look failed.
	CheckError string `json:"check_error,omitempty"`
	// Failed is the newest version when it could not be installed. It is not
	// tried again.
	Failed *ServerUpdateFailure `json:"failed,omitempty"`
}

type ServerUpdatePhase string

const (
	ServerUpdateChecking  ServerUpdatePhase = "checking"
	ServerUpdateBuilding  ServerUpdatePhase = "building"
	ServerUpdateSwitching ServerUpdatePhase = "switching" // and waiting for the health check
	ServerUpdateReverting ServerUpdatePhase = "reverting"
)

type ServerVersion struct {
	Commit      string    `json:"commit"`
	CommittedAt time.Time `json:"committed_at,omitzero"`
	// Repository is its web address, empty where it has none.
	Repository string `json:"repository,omitempty"`
	Branch     string `json:"branch,omitempty"`
}

type ServerUpdateFailure struct {
	Commit string    `json:"commit"`
	Step   string    `json:"step"` // build, switch or health
	At     time.Time `json:"at"`
	Log    string    `json:"log,omitempty"` // the end of the build's output
	// Stuck: the version before did not come up again either.
	Stuck bool `json:"stuck,omitempty"`
}

type ServerSample struct {
	Time          time.Time `json:"time"`
	CPUPercent    float64   `json:"cpu_percent"`
	MemoryPercent float64   `json:"memory_percent"`
}

type ServerDiskUse string

const (
	// ServerDiskSystem: a file system with the system or the data directory.
	ServerDiskSystem ServerDiskUse = "system"
	// ServerDiskStorage: a further disk Galactus stores sessions on.
	ServerDiskStorage ServerDiskUse = "storage"
	// ServerDiskUnused: a disk Galactus found and leaves alone; Note says why.
	ServerDiskUnused ServerDiskUse = "unused"
)

type ServerDisk struct {
	Use ServerDiskUse `json:"use"`
	// Device is empty where it is not known.
	Device string `json:"device,omitempty"`
	Model  string `json:"model,omitempty"`
	Mount  string `json:"mount,omitempty"`
	// FreeBytes is not known of an unused disk.
	TotalBytes uint64 `json:"total_bytes"`
	FreeBytes  uint64 `json:"free_bytes"`
	Note       string `json:"note,omitempty"`
	// Erase is the command that empties an unused disk, after which Galactus
	// takes it. Empty where that would not help or is not advisable.
	Erase string `json:"erase,omitempty"`
	// Grown is when its file system was last enlarged because the disk grew.
	Grown *DiskGrowth `json:"grown,omitempty"`
}

type DiskGrowth struct {
	FromBytes uint64    `json:"from_bytes"`
	ToBytes   uint64    `json:"to_bytes"`
	At        time.Time `json:"at"`
}

// ServerMonitor reports on the machine galactusd runs on.
type ServerMonitor interface {
	Status(ctx context.Context) (ServerStatus, error)
}
