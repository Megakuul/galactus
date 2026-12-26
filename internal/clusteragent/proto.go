// Package clusteragent runs on every server of a cluster (docs/cluster.md,
// "When a server dies"). It lets another server take over what a dead one ran,
// also while the control plane is away, and never lets a service with data run
// in two places that both believe to have the right one.
//
// How it is decided. The control plane arms a service: it names, for an epoch,
// the owner that runs it, one standby that may take it over, and the voters.
//
//   - The owner asks all voters every few seconds. It keeps a service with data
//     running only while a majority has answered within Timing.Lease.
//   - The standby takes over when a majority has voted that the owner was silent
//     for longer than that. A voter that voted never answers that owner again in
//     this epoch. So by the time there is a majority, the owner has stopped.
//   - There is one standby per epoch, so nobody else can win at the same time.
//   - Only the control plane begins a new epoch, and only after the standby has
//     closed the one before, or so many voters have that it cannot win any more.
//
// This is less than a consensus protocol and needs none: a cluster in which the
// control plane is away can move every service once.
package clusteragent

import (
	"slices"
	"time"
)

const (
	// Port is where the agents talk to each other, in the private network. The
	// firewall of nix/cluster-base.nix opens it with those of the services.
	Port = 29999
	// Control is the control plane as a voter, for clusters in which only two
	// servers are there.
	Control = "galactus"
)

// Config is what the control plane tells the agent of one machine.
type Config struct {
	// Seq grows with every change; an older one is ignored.
	Seq      int64     `json:"seq"`
	Me       string    `json:"me"`
	Machines []Machine `json:"machines"`
	// MemoryMB is what services may reserve here, UsedMB what those do that
	// were placed here by the control plane.
	MemoryMB int `json:"memory_mb"`
	UsedMB   int `json:"used_mb"`
	// Placed says for every service of the cluster where it belongs.
	Placed   map[string]string `json:"placed"`
	Services []Service         `json:"services"`
	// Copies are the services whose copy may stay on this machine although it is
	// not their standby now.
	Copies []string `json:"copies,omitempty"`
	// Cert is the certificate with its key that all agents of the cluster show
	// each other, as PEM.
	Cert string `json:"cert"`
	DNS  *DNS   `json:"dns,omitempty"`
}

type Machine struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Addr string `json:"addr"` // in the private network
	// Public are the addresses that DNS records lead to.
	Public []string `json:"public,omitempty"`
}

// Service is an armed service.
type Service struct {
	ID       string   `json:"id"`
	Epoch    int64    `json:"epoch"`
	Owner    string   `json:"owner"`
	Standby  string   `json:"standby"`
	Voters   []string `json:"voters"`
	Port     int      `json:"port"`
	MemoryMB int      `json:"memory_mb"`
	// Data: it has a directory, is copied, and stops when its owner is cut off.
	Data bool `json:"data,omitempty"`
	// LossSeconds is how much of its newest data may be missing after a
	// takeover, AfterSeconds how long the owner has to be silent before.
	LossSeconds  int `json:"loss_seconds,omitempty"`
	AfterSeconds int `json:"after_seconds"`
	// Unit is what the standby runs then, StorePath the package it names.
	Unit      string `json:"unit,omitempty"`
	StorePath string `json:"store_path,omitempty"`
	// Env has the secrets of the service, as systemd reads them, for the
	// standby alone: while the control plane is away nobody else has them.
	Env string `json:"env,omitempty"`
}

func (s Service) after(t Timing) time.Duration {
	return max(time.Duration(s.AfterSeconds)*time.Second, t.Floor())
}

func (s Service) majority() int { return len(s.Voters)/2 + 1 }

func (s Service) votes(id string) bool { return slices.Contains(s.Voters, id) }

// DNS has the names that lead to the servers of the cluster. The agents only
// look after them while the control plane is away.
type DNS struct {
	Provider string   `json:"provider"`
	Token    string   `json:"token"`
	Names    []string `json:"names"`
}

// Ref names a service in an epoch.
type Ref struct {
	ID    string `json:"id"`
	Epoch int64  `json:"epoch"`
}

// Tell is what the control plane says to an agent, over SSH.
type Tell struct {
	Config *Config `json:"config,omitempty"`
	// Close ends epochs: this machine does not vote or take over in them.
	Close []Ref `json:"close,omitempty"`
	// Votes are those of the control plane, for the standby.
	Votes []Ref `json:"votes,omitempty"`
	// Grants are the services it answers for as a voter. Boot and Clock are
	// those of the Status it has seen last: the answer counts from then.
	Grants []Ref         `json:"grants,omitempty"`
	Boot   string        `json:"boot,omitempty"`
	Clock  time.Duration `json:"clock,omitempty"`
}

// Status is the agent's answer.
type Status struct {
	Version string `json:"version"`
	Seq     int64  `json:"seq"`
	// Boot changes when the agent starts, Clock is its own.
	Boot     string                   `json:"boot"`
	Clock    time.Duration            `json:"clock"`
	Services map[string]ServiceStatus `json:"services"`
	DNSError string                   `json:"dns_error,omitempty"`
}

type ServiceStatus struct {
	Epoch  int64 `json:"epoch"`
	Closed int64 `json:"closed,omitempty"` // the last epoch closed here
	Voted  int64 `json:"voted,omitempty"`  // the last epoch voted in here
	// Taken is set once the standby has taken it over in Epoch, on every machine
	// that knows.
	Taken *Taken `json:"taken,omitempty"`
	// Stopped: this machine is the owner and does not run it, because it is
	// cut off from the others.
	Stopped bool `json:"stopped,omitempty"`
	// CopyAt is from when the copy on this machine is, if it is the standby.
	CopyAt    time.Time `json:"copy_at,omitzero"`
	CopyError string    `json:"copy_error,omitempty"` // of the owner
	// Why the standby could not take it over.
	Why string `json:"why,omitempty"`
}

type Taken struct {
	Epoch int64     `json:"epoch"`
	By    string    `json:"by"`
	At    time.Time `json:"at"`
	// Data is from when the data is that it goes on with.
	Data time.Time `json:"data,omitzero"`
	Done bool      `json:"done,omitempty"` // it was started
}

// What agents say to each other.
type (
	beat struct {
		From string `json:"from"`
		Seq  int64  `json:"seq"`
		Own  []Ref  `json:"own"`
		// Taken is every takeover the sender knows of.
		Taken map[string]Taken `json:"taken,omitempty"`
	}
	beatReply struct {
		Refused []string         `json:"refused,omitempty"`
		Taken   map[string]Taken `json:"taken,omitempty"`
	}
	ballot struct {
		Ref
		By string `json:"by"`
	}
	ballotReply struct {
		Yes bool   `json:"yes"`
		Why string `json:"why,omitempty"`
	}
)

// Timing are the waits of the protocol.
type Timing struct {
	Beat time.Duration
	// Lease is how long an answer of a voter counts.
	Lease time.Duration
	// Stop is how long a service may take to end before it is killed.
	Stop time.Duration
}

func DefaultTiming() Timing {
	return Timing{Beat: 5 * time.Second, Lease: 90 * time.Second, Stop: 15 * time.Second}
}

// Floor is the shortest silence after which anybody may vote: the owner has
// stopped by then, with some room for a machine that is slow.
func (t Timing) Floor() time.Duration { return t.Lease + t.Stop + 3*t.Beat }
