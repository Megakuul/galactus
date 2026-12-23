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

	Disks []ServerDisk `json:"disks"`
	// Usage is what Galactus's own files take, the largest first. It is
	// counted now and then in the background: UsageAt, zero before the first
	// time.
	Usage   []ServerUsage `json:"usage"`
	UsageAt time.Time     `json:"usage_at,omitzero"`
}

type ServerSample struct {
	Time          time.Time `json:"time"`
	CPUPercent    float64   `json:"cpu_percent"`
	MemoryPercent float64   `json:"memory_percent"`
}

type ServerDiskUse string

const (
	// DiskSystem: a file system with the system or the data directory.
	DiskSystem ServerDiskUse = "system"
	// DiskStorage: a further disk Galactus stores sessions on.
	DiskStorage ServerDiskUse = "storage"
	// DiskUnused: a disk Galactus found and leaves alone; Note says why.
	DiskUnused ServerDiskUse = "unused"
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
}

type ServerUsage struct {
	// What is sessions, working_trees, artifacts, caches, repositories,
	// database or other.
	What  string `json:"what"`
	Bytes uint64 `json:"bytes"`
}

// ServerMonitor reports on the machine galactusd runs on.
type ServerMonitor interface {
	Status(ctx context.Context) (ServerStatus, error)
}
