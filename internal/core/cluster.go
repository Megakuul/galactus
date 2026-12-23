package core

import (
	"context"
	"io"
	"time"
)

// The production cluster (docs/cluster.md): a few servers of the user that
// together run the services projects declare, instead of one server per
// project. The control plane decides where a service runs, moves it when its
// machine is gone or emptied, and tells every machine where to send requests.
// Owner: internal/deploy.

// ClusterTarget is the name under which the cluster is deployed to, and the
// Deployment.TargetID of what was deployed there.
const ClusterTarget = "cluster"

type ClusterMachine struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Host  string `json:"host"`
	Port  int    `json:"port"`
	KeyID string `json:"key_id"`
	// HostKey is pinned when the machine joins.
	HostKey string `json:"host_key"`
	// Address is the machine's address in the cluster's private network.
	Address string `json:"address"`
	// NetKey is its public WireGuard key.
	NetKey string `json:"net_key"`
	System string `json:"system"` // x86_64-linux
	// MemoryMB is what services may reserve here: the machine's memory less
	// what the system and builds need.
	MemoryMB int `json:"memory_mb"`
	// Drained machines get no services; those they had are moved away.
	Drained   bool      `json:"drained"`
	CreatedAt time.Time `json:"created_at"`

	// What follows is observed, not stored.
	Reachable bool      `json:"reachable"`
	LastSeen  time.Time `json:"last_seen,omitzero"`
	Error     string    `json:"error,omitempty"`
}

type ClusterServiceState string

const (
	ServiceRunning ClusterServiceState = "running"
	// ServiceFailing: its process keeps ending; systemd keeps starting it.
	ServiceFailing ClusterServiceState = "failing"
	// ServiceDown: its machine cannot be reached.
	ServiceDown ClusterServiceState = "down"
)

// ClusterServiceSpec is what a project declares for a service (galactus.json,
// "cluster"), with the defaults filled in.
type ClusterServiceSpec struct {
	Package       string            `json:"package"`
	Command       []string          `json:"command"`
	MemoryMB      int               `json:"memory_mb"`
	Domains       []string          `json:"domains,omitempty"`
	HealthPath    string            `json:"health_path,omitempty"`
	HealthSeconds int               `json:"health_timeout_seconds"`
	Env           map[string]string `json:"env,omitempty"`
	// Persistent services have a directory that survives restarts and
	// deployments, is backed up, and moves with them.
	Persistent bool `json:"persistent,omitempty"`
}

type ClusterService struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	Name      string `json:"name"`
	MachineID string `json:"machine_id"`
	// Port is the same on every machine, so it survives a move.
	Port         int                `json:"port"`
	Commit       string             `json:"commit"`
	DeploymentID string             `json:"deployment_id"`
	StorePath    string             `json:"store_path"`
	Spec         ClusterServiceSpec `json:"spec"`
	UpdatedAt    time.Time          `json:"updated_at"`
	// MoveError is why the last attempt to move it failed.
	MoveError string `json:"move_error,omitempty"`

	// Observed, not stored.
	State  ClusterServiceState `json:"state,omitempty"`
	Moving bool                `json:"moving,omitempty"`
}

type ClusterView struct {
	Machines []ClusterMachine `json:"machines"`
	Services []ClusterService `json:"services"`
}

type ClusterJoin struct {
	MachineLogin
	Name string `json:"name"`
}

// MoveRequest moves a service. An empty MachineID lets the control plane
// choose.
type MoveRequest struct {
	MachineID string `json:"machine_id"`
	// FromBackup starts a persistent service with its latest backup instead
	// of its current data. It is for a machine that is gone: whatever was
	// written since that backup is lost.
	FromBackup bool `json:"from_backup"`
}

const TopicCluster = "cluster" // ClusterView

// Cluster is what the user does with the cluster. Projects deploy to it with
// Deployments.Deploy and the target ClusterTarget.
type Cluster interface {
	ClusterState(ctx context.Context) (ClusterView, error)
	// JoinCluster adds a machine that runs the cluster-machine NixOS module.
	JoinCluster(ctx context.Context, req ClusterJoin) (ClusterMachine, error)
	// DrainMachine stops or resumes placing services on a machine. Draining
	// moves away what runs there, in the background.
	DrainMachine(ctx context.Context, machineID string, drain bool) error
	// RemoveMachine refuses while services are placed on the machine.
	RemoveMachine(ctx context.Context, machineID string) error
	// MoveService returns when the move has started.
	MoveService(ctx context.Context, serviceID string, req MoveRequest) error
	// RemoveService stops a service. Its data stays on the machine.
	RemoveService(ctx context.Context, serviceID string) error
	// ServiceLogs writes the last lines the service printed.
	ServiceLogs(ctx context.Context, serviceID string, lines int, w io.Writer) error
	ServiceSnapshots(ctx context.Context, serviceID string) ([]BackupSnapshot, error)
	// RestoreService replaces the live data of a service. Never available to
	// sessions.
	RestoreService(ctx context.Context, serviceID, snapshotID string) error
}
