package core

import (
	"context"
	"io"
	"time"
)

// Installing whole machines (docs/machines.md): the control plane turns a
// machine it reaches over SSH into a fleet machine, a NixOS that is only a
// node. Owner: internal/deploy, which holds the SSH keys.

// MachineLogin is how to reach a machine as it is before the installation.
type MachineLogin struct {
	Host  string `json:"host"`
	Port  int    `json:"port,omitempty"` // default 22
	User  string `json:"user,omitempty"` // default root
	KeyID string `json:"key_id"`         // SSHKey.ID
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
	// Disk is erased. HostKey is the one of the MachineFacts the user agreed
	// to: another machine at the same address is left alone.
	Disk    string `json:"disk"`
	HostKey string `json:"host_key"`
	// AuthorizedKey is one more public key that may log in afterwards, next
	// to the control plane's.
	AuthorizedKey string `json:"authorized_key,omitempty"`
	// EnrolToken is made by the API, never by the client.
	EnrolToken string `json:"-"`
}

type MachineInstallState string

const (
	MachineInstalling MachineInstallState = "installing"
	MachineInstalled  MachineInstallState = "installed"
	MachineFailed     MachineInstallState = "failed"
)

type MachineInstall struct {
	ID        string              `json:"id"`
	Host      string              `json:"host"`
	Name      string              `json:"name"`
	Disk      string              `json:"disk"`
	KeyID     string              `json:"key_id"`
	State     MachineInstallState `json:"state"`
	Error     string              `json:"error,omitempty"`
	StartedAt time.Time           `json:"started_at"`
	EndedAt   time.Time           `json:"ended_at,omitzero"`
}

type Machines interface {
	// MachinesReady returns why this server cannot install machines, or nil.
	MachinesReady() error
	// LookAtMachine logs in and changes nothing.
	LookAtMachine(ctx context.Context, l MachineLogin) (MachineFacts, error)
	// InstallMachine erases the disk and installs. It returns at once; one
	// installation runs at a time, a second one returns ErrConflict.
	InstallMachine(ctx context.Context, req MachineInstallRequest) (MachineInstall, error)
	// MachineInstalls returns the latest installations, newest first.
	MachineInstalls(ctx context.Context) ([]MachineInstall, error)
	// MachineLog writes an installation's output to w. With follow it blocks
	// until the installation ends.
	MachineLog(ctx context.Context, id string, w io.Writer, follow bool) error
}
