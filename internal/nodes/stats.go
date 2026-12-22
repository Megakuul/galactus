package nodes

import (
	"sort"
	"sync/atomic"
	"time"
)

// counters are bumped on the data paths without taking Service.mu.
type counters struct {
	outputBytes    atomic.Uint64
	tunnels        atomic.Uint64
	tunnelBytesIn  atomic.Uint64
	tunnelBytesOut atomic.Uint64
	manifests      atomic.Uint64
	blobs          atomic.Uint64
	blobBytes      atomic.Uint64
}

// jobCounts are guarded by Service.mu.
type jobCounts struct {
	run      uint64
	failed   uint64
	lost     uint64
	requeued uint64
}

// Counters are totals since galactusd started. They are not persisted.
type Counters struct {
	// JobsRun counts the jobs handed to a node (job.start written).
	JobsRun uint64 `json:"jobs_run"`
	// JobsFailed counts placed jobs that ended in state "failed", whatever
	// the reason; JobsLost is the part of them that ended because the node
	// did not come back (reason "node_lost").
	JobsFailed uint64 `json:"jobs_failed"`
	JobsLost   uint64 `json:"jobs_lost"`
	// JobsRequeued counts placements that were undone because the node
	// dropped before the job was handed over.
	JobsRequeued uint64 `json:"jobs_requeued"`
	// OutputBytes is the job output (stdout and stderr) received from nodes,
	// without what a reconnect delivered twice.
	OutputBytes uint64 `json:"output_bytes"`
	// Tunnels counts the tunnels opened; the byte counts are the payload
	// received from the node (in) and sent to it (out).
	Tunnels        uint64 `json:"tunnels"`
	TunnelBytesIn  uint64 `json:"tunnel_bytes_in"`
	TunnelBytesOut uint64 `json:"tunnel_bytes_out"`
	// ManifestsServed, BlobsServed and BlobBytesServed show whether
	// incremental sync works: a node that already holds a workspace fetches
	// the manifest and few or no blobs.
	ManifestsServed uint64 `json:"manifests_served"`
	BlobsServed     uint64 `json:"blobs_served"`
	BlobBytesServed uint64 `json:"blob_bytes_served"`
	// Reconnects counts connections of a node after its first one since
	// galactusd started.
	Reconnects uint64 `json:"reconnects"`
}

type NodeStats struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Online bool   `json:"online"`
	// ConnectedSince is when the current connection was accepted; nil while
	// the node is offline.
	ConnectedSince *time.Time `json:"connected_since,omitempty"`
	// OpenJobs are the jobs placed on the node that have not ended;
	// OpenTunnels the tunnels of its current connection.
	OpenJobs    int `json:"open_jobs"`
	OpenTunnels int `json:"open_tunnels"`
	Counters
}

// Stats is a snapshot for the owner of the installation.
type Stats struct {
	Time time.Time `json:"time"`
	// QueueLength is the number of jobs waiting for a node and
	// OldestWaitSeconds how long the oldest of them has waited.
	QueueLength       int     `json:"queue_length"`
	OldestWaitSeconds float64 `json:"oldest_wait_seconds"`
	// OpenJobs are all jobs that have not ended, queued ones included.
	OpenJobs int `json:"open_jobs"`
	// Total includes what happened on nodes that were removed since.
	Total Counters    `json:"total"`
	Nodes []NodeStats `json:"nodes"` // sorted by name
}

func (c *counters) fill(out *Counters) {
	out.OutputBytes = c.outputBytes.Load()
	out.Tunnels = c.tunnels.Load()
	out.TunnelBytesIn = c.tunnelBytesIn.Load()
	out.TunnelBytesOut = c.tunnelBytesOut.Load()
	out.ManifestsServed = c.manifests.Load()
	out.BlobsServed = c.blobs.Load()
	out.BlobBytesServed = c.blobBytes.Load()
}

func (j jobCounts) fill(out *Counters) {
	out.JobsRun, out.JobsFailed, out.JobsLost, out.JobsRequeued = j.run, j.failed, j.lost, j.requeued
}

// Stats returns per-node and global numbers. It is cheap enough to poll.
func (s *Service) Stats() Stats {
	type open struct {
		c   *conn
		idx int
	}
	var conns []open
	s.mu.Lock()
	now := s.now()
	st := Stats{Time: now, QueueLength: len(s.queue), OpenJobs: len(s.jobs), Nodes: make([]NodeStats, 0, len(s.nodes))}
	for _, j := range s.queue {
		st.OldestWaitSeconds = max(st.OldestWaitSeconds, now.Sub(j.rec.CreatedAt).Seconds())
	}
	s.totals.fill(&st.Total)
	s.ctr.fill(&st.Total)
	for _, ns := range s.nodes {
		n := NodeStats{ID: ns.node.ID, Name: ns.node.Name, Online: ns.node.Online, OpenJobs: len(ns.jobs)}
		if ns.conn != nil {
			since := ns.connectedSince
			n.ConnectedSince = &since
			conns = append(conns, open{ns.conn, len(st.Nodes)})
		}
		ns.counts.fill(&n.Counters)
		ns.ctr.fill(&n.Counters)
		if ns.connects > 1 {
			n.Reconnects = ns.connects - 1
		}
		st.Total.Reconnects += n.Reconnects
		st.Nodes = append(st.Nodes, n)
	}
	st.Total.Reconnects += s.removedReconnects
	s.mu.Unlock()
	// Service.mu is never held while taking a connection's tmu.
	for _, o := range conns {
		o.c.tmu.Lock()
		st.Nodes[o.idx].OpenTunnels = len(o.c.tunnels)
		o.c.tmu.Unlock()
	}
	sort.Slice(st.Nodes, func(a, b int) bool {
		if st.Nodes[a].Name != st.Nodes[b].Name {
			return st.Nodes[a].Name < st.Nodes[b].Name
		}
		return st.Nodes[a].ID < st.Nodes[b].ID
	})
	return st
}
