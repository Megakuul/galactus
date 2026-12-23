package core

import (
	"context"
	"io"
	"time"
)

// Deployment targets (requirement R10): long-lived NixOS servers the control
// plane deploys projects to over SSH. Owner: internal/deploy.
//
// SSH private keys stay on the control plane host. They never enter a session
// sandbox; agents act on targets only through this interface (via the
// `galactus` CLI), and everything they do is recorded.

type TargetKind string

const (
	TargetTest       TargetKind = "test"
	TargetProduction TargetKind = "production"
)

// SSHKey is a key pair held by the control plane. The private half is not
// part of this type and is never returned by any method.
type SSHKey struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	PublicKey string    `json:"public_key"` // authorized_keys line
	CreatedAt time.Time `json:"created_at"`
}

type DeployTarget struct {
	ID   string     `json:"id"`
	Name string     `json:"name"` // unique, [a-z0-9-]
	Kind TargetKind `json:"kind"`
	Host string     `json:"host"`
	Port int        `json:"port"` // 0 = 22
	User string     `json:"user"` // must be able to activate a system (root or sudo without password)
	// KeyID is the SSHKey used to log in.
	KeyID string `json:"key_id"`
	// HostKey is the pinned public host key (known_hosts format, without the
	// host name). It is recorded on the first successful check and every
	// later connection must match it.
	HostKey string `json:"host_key"`
	// AllowExec lets agents run commands and read logs on the target through
	// the control plane to debug a deployment. Default: true for test
	// targets, false for production.
	AllowExec bool `json:"allow_exec"`
	// BuildOn is where the system closure is built: "target" (default; the
	// control plane is too small) or the name of an enrolled node.
	BuildOn   string    `json:"build_on"`
	CreatedAt time.Time `json:"created_at"`
}

// TargetInfo is the result of probing a target.
type TargetInfo struct {
	Reachable    bool   `json:"reachable"`
	Error        string `json:"error,omitempty"`
	HostKey      string `json:"host_key"`
	NixOSVersion string `json:"nixos_version"`
	System       string `json:"system"` // e.g. x86_64-linux
	// CurrentSystem is the store path of the running system generation.
	CurrentSystem string `json:"current_system"`
}

type DeploymentState string

const (
	DeployPending    DeploymentState = "pending"
	DeployBackingUp  DeploymentState = "backing_up"
	DeployBuilding   DeploymentState = "building"
	DeployActivating DeploymentState = "activating"
	DeployLive       DeploymentState = "live"
	DeployFailed     DeploymentState = "failed"
	DeployRolledBack DeploymentState = "rolled_back"
	// DeployCanceled: stopped by Cancel, and the target runs what it ran
	// before. One whose target could not be put back is failed.
	DeployCanceled DeploymentState = "canceled"
)

type DeployRequest struct {
	ProjectID string `json:"project_id"`
	SessionID string `json:"session_id"` // empty when started by the user
	Target    string `json:"target"`     // ID or name
	// Ref is the commit to deploy. Empty: the tip of the session's branch, or
	// of the default branch when there is no session.
	Ref string `json:"ref"`
	// FlakeAttr is the nixosConfigurations attribute. Empty: taken from the
	// project's deploy declaration, falling back to the target name.
	FlakeAttr string `json:"flake_attr"`
	// SkipBackup skips the backup that otherwise precedes a production deploy.
	SkipBackup bool `json:"skip_backup"`
}

type Deployment struct {
	ID        string          `json:"id"`
	ProjectID string          `json:"project_id"`
	TargetID  string          `json:"target_id"`
	SessionID string          `json:"session_id"`
	Commit    string          `json:"commit"`
	FlakeAttr string          `json:"flake_attr"`
	State     DeploymentState `json:"state"`
	// System is the store path that was activated; PreviousSystem is what
	// ran before, which Rollback returns to.
	System         string `json:"system"`
	PreviousSystem string `json:"previous_system"`
	Error          string `json:"error"`
	// Outcome refines State failed and canceled: "unchanged" (the target still runs what
	// it ran before and nothing was activated), "reverted" (the new system
	// was activated and then reverted), "unknown" (the target could not be
	// reached to establish what it runs; the user must look). Empty for
	// other states.
	Outcome string `json:"outcome"`
	// Canceling is true from Cancel until the deployment has ended.
	Canceling bool `json:"canceling,omitempty"`
	// Rollback is true for deployments created by Rollback.
	Rollback  bool      `json:"rollback"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
}

type BackupSnapshot struct {
	ID        string    `json:"id"`
	Time      time.Time `json:"time"`
	SizeBytes uint64    `json:"size_bytes"`
	// Commit is what was deployed when the snapshot was taken.
	Commit string `json:"commit"`
}

type BackupStatus struct {
	ProjectID   string    `json:"project_id"`
	TargetID    string    `json:"target_id"`
	Configured  bool      `json:"configured"`
	LastSuccess time.Time `json:"last_success"`
	LastError   string    `json:"last_error"`
	Snapshots   int       `json:"snapshots"`
}

// AuditEntry records one action taken on a target.
type AuditEntry struct {
	Time      time.Time `json:"time"`
	TargetID  string    `json:"target_id"`
	ProjectID string    `json:"project_id"`
	SessionID string    `json:"session_id"` // empty: the user
	Action    string    `json:"action"`     // deploy, rollback, exec, backup, restore
	Detail    string    `json:"detail"`     // e.g. the command line
	Result    string    `json:"result"`
}

const (
	TopicDeployment = "deployment" // Deployment
	TopicTarget     = "target"     // DeployTarget
)

type Deployments interface {
	GenerateKey(ctx context.Context, name string) (SSHKey, error)
	// ImportKey takes an unencrypted private key in OpenSSH or PEM format.
	ImportKey(ctx context.Context, name string, private []byte) (SSHKey, error)
	ListKeys(ctx context.Context) ([]SSHKey, error)
	// DeleteKey refuses while a target uses the key.
	DeleteKey(ctx context.Context, id string) error

	PutTarget(ctx context.Context, t DeployTarget) (DeployTarget, error)
	GetTarget(ctx context.Context, idOrName string) (DeployTarget, error)
	ListTargets(ctx context.Context) ([]DeployTarget, error)
	DeleteTarget(ctx context.Context, id string) error
	// CheckTarget connects, pins the host key on first contact, and probes.
	CheckTarget(ctx context.Context, id string) (TargetInfo, error)

	// Deploy starts a deployment and returns at once; progress is published
	// on TopicDeployment and readable through Logs. One deployment per
	// target runs at a time; a second one returns ErrConflict.
	Deploy(ctx context.Context, req DeployRequest) (Deployment, error)
	Get(ctx context.Context, deploymentID string) (Deployment, error)
	// List returns newest first; empty IDs match all.
	List(ctx context.Context, projectID, targetID string, limit int) ([]Deployment, error)
	// Logs writes the deployment's output to w. With follow it blocks until
	// the deployment ends.
	Logs(ctx context.Context, deploymentID string, w io.Writer, follow bool) error
	// Cancel stops a deployment or rollback that has not ended. It returns
	// at once; the deployment ends in state canceled when the target
	// verifiably runs what it ran before. It returns ErrConflict when the
	// deployment has ended, is being confirmed or is being undone already.
	Cancel(ctx context.Context, deploymentID string) (Deployment, error)
	// Rollback activates the system that ran before the target's latest
	// live deployment of the project.
	Rollback(ctx context.Context, projectID, targetID, sessionID string) (Deployment, error)

	// Exec runs a command on the target. It returns an error wrapping
	// ErrForbidden when the target does not allow it for sessions
	// (sessionID non-empty and AllowExec false).
	Exec(ctx context.Context, targetID, sessionID string, argv []string, stdin io.Reader, stdout, stderr io.Writer) (exitCode int, err error)

	Backup(ctx context.Context, projectID, targetID, sessionID string) (BackupSnapshot, error)
	Snapshots(ctx context.Context, projectID, targetID string) ([]BackupSnapshot, error)
	// Restore is never available to sessions: it replaces live data.
	Restore(ctx context.Context, projectID, targetID, snapshotID string) error
	BackupStatus(ctx context.Context, projectID, targetID string) (BackupStatus, error)

	Audit(ctx context.Context, targetID string, limit int) ([]AuditEntry, error)
}
