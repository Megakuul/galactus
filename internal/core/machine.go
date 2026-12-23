package core

import (
	"context"
	"io"
	"time"
)

// Installing whole machines (docs/machines.md): the control plane turns a
// machine it reaches over SSH into a fleet machine, a NixOS that is only a
// node, or into a machine of a cluster (docs/cluster.md).
// Owner: internal/deploy, which holds the SSH keys.

// MachineRole is what a machine becomes.
type MachineRole string

const (
	MachineFleet   MachineRole = "fleet" // also what an empty role means
	MachineCluster MachineRole = "cluster"
)

// MachineLogin is how to reach a machine as it is before the installation.
type MachineLogin struct {
	Host  string      `json:"host"`
	Port  int         `json:"port,omitempty"` // default 22
	User  string      `json:"user,omitempty"` // default root
	KeyID string      `json:"key_id"`         // SSHKey.ID
	Role  MachineRole `json:"role,omitempty"`
}

type MachineDisk struct {
	Path  string `json:"path"`
	Size  string `json:"size"` // for people: "476GB"
	Model string `json:"model"`
}

// MachineFacts is what a machine says about itself before it is erased.
type MachineFacts struct {
	System  string        `json:"system"`   // x86_64-linux
	Name    string        `json:"name"`     // its host name now
	HostKey string        `json:"host_key"` // SHA256:...
	Disks   []MachineDisk `json:"disks"`
}

type MachineInstallRequest struct {
	MachineLogin
	Name string `json:"name"`
	// ClusterID is the cluster a cluster machine joins.
	ClusterID string `json:"cluster_id,omitempty"`
	// Disk is erased. HostKey is the one of the MachineFacts the user agreed
	// to: another machine at the same address is left alone.
	Disk    string `json:"disk"`
	HostKey string `json:"host_key"`
	// AuthorizedKey is one more public key that may log in afterwards, next
	// to the control plane's.
	AuthorizedKey string `json:"authorized_key,omitempty"`
	// EnrolToken never comes from the client. Fleet machines only; when it is
	// empty, one is made as the installation starts.
	EnrolToken string `json:"-"`
}

type MachineInstallState string

const (
	MachineQueued     MachineInstallState = "queued" // waits for others, nothing is changed yet
	MachineInstalling MachineInstallState = "installing"
	MachineInstalled  MachineInstallState = "installed"
	MachineFailed     MachineInstallState = "failed"
	// MachineInterrupted: the installer was cut off, usually because the
	// server Galactus runs on went down. The machine may be half installed.
	MachineInterrupted MachineInstallState = "interrupted"
)

type MachineInstall struct {
	ID        string              `json:"id"`
	Host      string              `json:"host"`
	Name      string              `json:"name"`
	Disk      string              `json:"disk"`
	KeyID     string              `json:"key_id"`
	Role      MachineRole         `json:"role,omitempty"`
	ClusterID string              `json:"cluster_id,omitempty"`
	State     MachineInstallState `json:"state"`
	Error     string              `json:"error,omitempty"`
	StartedAt time.Time           `json:"started_at"`
	EndedAt   time.Time           `json:"ended_at,omitzero"`
	// HoldsRestart: Galactus was told to stop and waits for this one, which
	// would end with it.
	HoldsRestart bool `json:"holds_restart,omitempty"`
}

// TopicMachines carries every installation, as MachineInstalls returns them.
const TopicMachines = "machines" // []MachineInstall

type Machines interface {
	// MachinesReady returns why this server cannot install machines of a
	// role, or nil.
	MachinesReady(role MachineRole) error
	// LookAtMachine logs in and changes nothing.
	LookAtMachine(ctx context.Context, l MachineLogin) (MachineFacts, error)
	// InstallMachine erases the disk and installs. It returns at once, and
	// what runs goes on when galactusd restarts. Several
	// run side by side as far as the control plane's memory carries them, the
	// others are queued. A machine that is being installed already returns
	// ErrConflict.
	InstallMachine(ctx context.Context, req MachineInstallRequest) (MachineInstall, error)
	// MachineInstalls returns the latest installations, newest first.
	MachineInstalls(ctx context.Context) ([]MachineInstall, error)
	// RemoveMachineInstall takes one out of the queue, or forgets one that
	// ended. One that is running returns ErrConflict.
	RemoveMachineInstall(ctx context.Context, id string) error
	// MachineLog writes an installation's output to w. With follow it blocks
	// until the installation ends.
	MachineLog(ctx context.Context, id string, w io.Writer, follow bool) error
}
