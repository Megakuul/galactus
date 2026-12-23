package nodes

import (
	"math"
	"time"
)

// Tunables are the caps and time bounds of the node service that an operator
// may want to change. New fills in the defaults; set a field on the Service
// (they are promoted: svc.ReconnectGrace = ...) before its handler serves the
// first connection. They are not safe to change afterwards.
type Tunables struct {
	// ReconnectGrace is how long the jobs of a node that lost its connection
	// wait for it to come back before they fail with reason "node_lost". It
	// must match the helper's disconnect grace period (60 s), during which
	// the helper keeps the jobs alive and buffers their output. Detached
	// jobs are not subject to it: the helper keeps those running without a
	// limit, so they wait until the node is back.
	// Default 60 s.
	ReconnectGrace time.Duration

	// ReattachSettle is how long a job the helper did not list in its hello
	// may still show up (its buffered output or exit) after a reconnect
	// before it counts as lost. The helper sends the output and exits of
	// jobs that ended while it was away first, so this only has to cover
	// that backlog.
	// Default 10 s.
	ReattachSettle time.Duration

	// JobLogBytes caps the stored output of one job (see joblog.go for which
	// part of a longer output is kept).
	// Default 16 MiB.
	JobLogBytes int64

	// JobLogDirBytes caps the stored output of all jobs together; the output
	// of the jobs written to longest ago is deleted first, never that of an
	// open job.
	// Default 256 MiB.
	JobLogDirBytes int64

	// JobLogMaxAge is how long the output of a job that has ended is stored
	// after its last write.
	// Default 30 days.
	JobLogMaxAge time.Duration

	// MaxJobsFactor bounds the open jobs of one node to
	// max(1, ceil(MaxJobsFactor x core limit)); see "job cap" in sched.go.
	// Default 2.
	MaxJobsFactor float64

	// StarvationAfter is how long a queued job may be passed by jobs that fit
	// more easily before a node is reserved for it; see "Aging" in sched.go.
	// Zero disables reservations.
	// Default 5 min.
	StarvationAfter time.Duration

	// StartAttempts is how often a job is placed at most when the node it was
	// placed on drops before job.start is known to be written; after the last
	// attempt it fails with reason "start_failed".
	// Default 3 (the first placement and two more).
	StartAttempts int

	// StdinBufferBytes bounds the stdin a job buffers while its node is
	// away; see job.Stdin.
	// Default 64 KiB.
	StdinBufferBytes int

	// SyncedWorkspaces is how many workspace IDs are remembered per node as
	// "already synced there" (most recently used kept), in memory and in the
	// store.
	// Default 64.
	SyncedWorkspaces int

	// DetailInterval is the shortest time between two publications of one
	// job on core.TopicJob that only differ in Job.Detail.
	// Default 2 s.
	DetailInterval time.Duration
}

func defaultTunables() Tunables {
	return Tunables{
		ReconnectGrace:   60 * time.Second,
		ReattachSettle:   10 * time.Second,
		JobLogBytes:      16 << 20,
		JobLogDirBytes:   256 << 20,
		JobLogMaxAge:     30 * 24 * time.Hour,
		MaxJobsFactor:    2,
		StarvationAfter:  5 * time.Minute,
		StartAttempts:    3,
		StdinBufferBytes: 64 << 10,
		SyncedWorkspaces: 64,
		DetailInterval:   2 * time.Second,
	}
}

// maxJobs is the cap on open jobs of a node whose core limit is limit.
func (s *Service) maxJobs(limit float64) int {
	f := s.MaxJobsFactor
	if f <= 0 || math.IsNaN(f) {
		f = 2
	}
	n := math.Ceil(f * limit)
	if n > 1<<20 {
		return 1 << 20
	}
	return max(1, int(n))
}
