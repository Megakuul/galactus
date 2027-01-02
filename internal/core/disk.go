package core

import (
	"errors"
	"fmt"
	"time"
)

// ErrNoSpace: refused because the disk of the control plane is nearly full.
var ErrNoSpace = errors.New("the server's disk is nearly full")

// DiskSettings are the limits for free space on each disk Galactus uses, in
// GiB.
type DiskSettings struct {
	// WarnGB: with less than this free, the console says so on every page.
	WarnGB int `json:"warn_gb"`
	// StopGB: with less than this free on the disk with the data directory,
	// nothing new starts; a further disk gets nothing new.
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

// DiskStatus is about the disk with the data directory, and Further about
// the others that hold files of Galactus.
type DiskStatus struct {
	Settings   DiskSettings `json:"settings"`
	Level      DiskLevel    `json:"level"`
	FreeBytes  uint64       `json:"free_bytes"`
	TotalBytes uint64       `json:"total_bytes"`
	CheckedAt  time.Time    `json:"checked_at"`
	Further    []DiskSpace  `json:"further,omitempty"`
	// Doing says in a sentence what Galactus is doing about the disk with the
	// data directory while it is short. Everybody reads it: no names in it.
	Doing string `json:"doing,omitempty"`
	Holds bool   `json:"holds,omitempty"` // as in DiskSpace
	// ReserveBytes are kept back on it, for the cleanup and the database.
	ReserveBytes uint64 `json:"reserve_bytes,omitempty"`
	// NoReserve: there was no room for the reserve yet, or it is used up.
	NoReserve bool `json:"no_reserve,omitempty"`
}

// DiskSpace is the space on one disk.
type DiskSpace struct {
	// Dir is Galactus's directory on a further disk, "" on the one with the
	// data directory.
	Dir        string    `json:"-"`
	Name       string    `json:"name"` // as people know it; "" with Dir
	Level      DiskLevel `json:"level"`
	FreeBytes  uint64    `json:"free_bytes"`
	TotalBytes uint64    `json:"total_bytes"`
	Doing      string    `json:"doing,omitempty"` // as in DiskStatus
	// Holds: sessions wait until there is room on it.
	Holds bool `json:"holds,omitempty"`
}

// DiskHold says which sessions must not write for now.
type DiskHold string

const (
	DiskHoldNone    DiskHold = ""
	DiskHoldWriters DiskHold = "writers" // those that fill it, with room left
	DiskHoldFiles   DiskHold = "files"   // all with files on it: below StopGB
	DiskHoldAll     DiskHold = "all"     // every one: the last of the main disk
)

// DiskPressure is what a look at a disk means for the sessions.
type DiskPressure struct {
	DiskSpace
	Hold DiskHold
	// Gone: the disk is not in use any more, which ends every hold for it.
	Gone bool
	// Now: there is no time to wait for a command to end.
	Now bool
	// FullIn is when it is full at the speed of the last minute, 0 if it
	// does not fill.
	FullIn time.Duration
}

// TopicDisk is published when the level of a disk changes, and with every look while
// space is short.
const TopicDisk = "disk" // DiskStatus

// DiskKind is a kind of data on the disk of the control plane.
type DiskKind string

const (
	DiskSessions DiskKind = "sessions" // without their caches
	DiskCaches   DiskKind = "caches"   // of sessions and projects; can be made again
	DiskProjects DiskKind = "projects" // repositories and working trees
	DiskLogs     DiskKind = "logs"     // of jobs and deployments
	DiskDatabase DiskKind = "database" // of Galactus, without the old events of sessions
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
	// Disks is the same by disk, the one with the data directory first. Kinds
	// is of all of them together.
	Disks []DiskShare `json:"disks"`
	// Work is what is being done about them and what was done lately, the
	// newest first.
	Work []DiskWork `json:"work"`
	// Limits is what is cleaned by itself, and when.
	Limits []CleanLimit `json:"limits"`
	// Store is about the server's own Nix store; nil where there is none.
	Store *StoreCleanup `json:"store,omitempty"`
}

// CleanLimit says for something that grows how long or how much of it stays.
type CleanLimit struct {
	Name  string `json:"name"`
	Limit string `json:"limit"`
}

// StoreCleanup is the last collection of garbage in the server's Nix store.
type StoreCleanup struct {
	At         time.Time `json:"at,omitzero"` // when it ended; zero: none yet
	FreedBytes uint64    `json:"freed_bytes"`
	Error      string    `json:"error,omitempty"`
	// Stage is how short space was then: 1 below BelowBytes, 2 below WarnGB, 3
	// below StopGB.
	Stage   int  `json:"stage,omitempty"`
	Running bool `json:"running,omitempty"`
	// BelowBytes: with less free on its disk, garbage is collected.
	BelowBytes uint64 `json:"below_bytes,omitempty"`
}

// DiskMain is the ID of the disk with the data directory.
const DiskMain = "main"

// DiskShare is what one disk holds.
type DiskShare struct {
	ID string `json:"id"` // DiskMain or the name of its mount point
	DiskSpace
	// Projects are those with files on it, the largest first.
	Projects []DiskProject `json:"projects"`
	// Others is what belongs to no project.
	Others []DiskKindUsage `json:"others"`
	// CacheBytes is how much of it caches take, FinishedBytes the files of
	// closed sessions without them.
	CacheBytes    uint64 `json:"cache_bytes"`
	FinishedBytes uint64 `json:"finished_bytes"`
}

// DiskProject is what a project has on one disk.
type DiskProject struct {
	ProjectID string `json:"project_id"`
	Name      string `json:"name"`
	Bytes     uint64 `json:"bytes"`
	// RepoBytes, CacheBytes and ChatBytes are what its sessions share.
	RepoBytes  uint64        `json:"repo_bytes"`
	CacheBytes uint64        `json:"cache_bytes"`
	ChatBytes  uint64        `json:"chat_bytes"`
	Sessions   []DiskSession `json:"sessions"` // the largest first
}

// DiskSession is what a session has on one disk.
type DiskSession struct {
	SessionID string       `json:"session_id"`
	Title     string       `json:"title"`
	State     SessionState `json:"state"`
	Bytes     uint64       `json:"bytes"`
	// CacheBytes is how much of it are caches, which go when it is closed.
	CacheBytes uint64 `json:"cache_bytes"`
	// TreeBytes is its working tree, SavedBytes the copy of its commits.
	TreeBytes  uint64 `json:"tree_bytes,omitempty"`
	SavedBytes uint64 `json:"saved_bytes,omitempty"`
}

// What DiskWork.Kind can be.
const (
	DiskWorkMove   = "move"
	DiskWorkFree   = "free"
	DiskWorkRemove = "remove"
)

type DiskWorkState string

const (
	DiskWorkWaiting DiskWorkState = "waiting" // for its turn, or for a session to stand still
	DiskWorkRunning DiskWorkState = "running"
	DiskWorkDone    DiskWorkState = "done"
	DiskWorkFailed  DiskWorkState = "failed"
)

// DiskWork is something done to give a disk room.
type DiskWork struct {
	ID    string        `json:"id"`
	Kind  string        `json:"kind"` // DiskWorkMove, DiskWorkFree or DiskWorkRemove
	State DiskWorkState `json:"state"`
	// Auto: Galactus began it by itself.
	Auto bool `json:"auto"`
	// What it is about: a session, else a project, else the disk From.
	ProjectID string `json:"project_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Title     string `json:"title"`
	From      string `json:"from,omitempty"` // names of disks
	To        string `json:"to,omitempty"`
	// Bytes is about how much there is to do, DoneBytes how much is done.
	Bytes     uint64 `json:"bytes"`
	DoneBytes uint64 `json:"done_bytes"`
	// FreedBytes is how much room it gave.
	FreedBytes uint64    `json:"freed_bytes"`
	Detail     string    `json:"detail,omitempty"`
	StartedAt  time.Time `json:"started_at"`
	EndedAt    time.Time `json:"ended_at,omitzero"`
}

// DiskMove asks for a session or a whole project to be moved to a disk.
type DiskMove struct {
	ProjectID string `json:"project_id"`
	SessionID string `json:"session_id"`
	To        string `json:"to"` // DiskShare.ID
}

// DiskFiles says what removing the files of a session gives and takes.
type DiskFiles struct {
	SessionID string       `json:"session_id"`
	State     SessionState `json:"state"`
	Bytes     uint64       `json:"bytes"`
	// Lost is work that is nowhere else, "" for none. With it the removal has
	// to be asked for with discard.
	Lost string `json:"lost,omitempty"`
}

// CacheCleanup is what deleting the caches gave.
type CacheCleanup struct {
	FreedBytes int64 `json:"freed_bytes"`
	// AtWork is how many sessions had a process running. Their caches and
	// those of their projects stayed.
	AtWork int `json:"at_work"`
}
