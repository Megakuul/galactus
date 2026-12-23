package core

import (
	"errors"
	"fmt"
	"time"
)

// ErrNoSpace: refused because the disk of the control plane is nearly full.
var ErrNoSpace = errors.New("the server's disk is nearly full")

// DiskSettings are the limits for free space on the disk with the data
// directory, in GiB.
type DiskSettings struct {
	// WarnGB: with less than this free, the console says so on every page.
	WarnGB int `json:"warn_gb"`
	// StopGB: with less than this free, nothing new starts.
	StopGB int `json:"stop_gb"`
}

// DefaultDiskSettings apply until the user changes them. A session that
// builds a Nix environment of its own takes about 3.5 GB.
var DefaultDiskSettings = DiskSettings{WarnGB: 6, StopGB: 3}

const maxDiskGB = 100_000

func (s DiskSettings) Validate() error {
	if s.StopGB < 0 || s.WarnGB > maxDiskGB || s.WarnGB < s.StopGB {
		return fmt.Errorf("%w: warn_gb and stop_gb must be between 0 and %d, and warn_gb not the smaller one", ErrInvalid, maxDiskGB)
	}
	return nil
}

type DiskLevel string

const (
	DiskOK   DiskLevel = "ok"
	DiskLow  DiskLevel = "low"  // below WarnGB
	DiskFull DiskLevel = "full" // below StopGB
	// DiskUnknown: the space cannot be read. Nothing is refused then.
	DiskUnknown DiskLevel = "unknown"
)

type DiskStatus struct {
	Settings   DiskSettings `json:"settings"`
	Level      DiskLevel    `json:"level"`
	FreeBytes  uint64       `json:"free_bytes"`
	TotalBytes uint64       `json:"total_bytes"`
	CheckedAt  time.Time    `json:"checked_at"`
}

// TopicDisk is published when the level changes, and with every look while
// space is short.
const TopicDisk = "disk" // DiskStatus

// DiskKind is a kind of data on the disk of the control plane.
type DiskKind string

const (
	DiskSessions DiskKind = "sessions" // without their caches
	DiskCaches   DiskKind = "caches"   // of sessions and projects; can be made again
	DiskProjects DiskKind = "projects" // repositories and working trees
	DiskLogs     DiskKind = "logs"     // of jobs and deployments
	DiskSystem   DiskKind = "system"   // everything else on the disk
)

type DiskKindUsage struct {
	Kind  DiskKind `json:"kind"`
	Bytes uint64   `json:"bytes"`
}

// DiskUsage is what uses the disk, as last measured.
type DiskUsage struct {
	Kinds      []DiskKindUsage `json:"kinds"`       // null before the first measurement
	MeasuredAt time.Time       `json:"measured_at"` // zero before it
	Measuring  bool            `json:"measuring"`   // a new measurement is under way
}

// CacheCleanup is what deleting the caches gave.
type CacheCleanup struct {
	FreedBytes int64 `json:"freed_bytes"`
	// AtWork is how many sessions had a process running. Their caches and
	// those of their projects stayed.
	AtWork int `json:"at_work"`
}
