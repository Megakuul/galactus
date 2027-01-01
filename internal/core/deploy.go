package core

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"
)

// Deployments (requirement R10): a project's services run in one or more
// clusters of servers (cluster.go), which the control plane reaches over SSH.
// Owner: internal/deploy.
//
// SSH private keys stay on the control plane host. They never enter a session
// sandbox; agents act on clusters only through this interface (via the
// `galactus` CLI), and everything they do is recorded.

// SSHKey is a key pair held by the control plane. The private half is not
// part of this type and is never returned by any method.
type SSHKey struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	PublicKey string    `json:"public_key"` // authorized_keys line
	CreatedAt time.Time `json:"created_at"`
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
	// DeployCanceled: stopped by Cancel, and the cluster runs what it ran
	// before. One that could not be put back is failed.
	DeployCanceled DeploymentState = "canceled"
)

type DeployRequest struct {
	ProjectID string `json:"project_id"`
	SessionID string `json:"session_id"` // empty when started by the user
	Cluster   string `json:"cluster"`    // ID or name
	// Ref is the commit to deploy. Empty: the tip of the session's branch, or
	// of the default branch when there is no session.
	Ref string `json:"ref"`
	// SkipBackup skips the backup that otherwise precedes a deployment
	// with persistent services.
	SkipBackup bool `json:"skip_backup"`
	// Address is the name the project gets under config.PreviewDomain in this
	// cluster. Empty: the one it has, or else one made from its name.
	Address string `json:"address,omitempty"`
	// Domains are host names of the user's own that lead to the project next to
	// its address, in this cluster. nil keeps those it has, an empty list takes
	// them away.
	Domains []string `json:"domains"`
	// Automatic: the project's default branch moved, and nobody asked for this
	// deployment. No request can say so.
	Automatic bool `json:"-"`
}

// UpdatedPlace is a cluster where a project runs, and where an update of its
// default branch is therefore deployed by itself.
type UpdatedPlace struct {
	ClusterID string `json:"-"`
	Cluster   string `json:"cluster,omitempty"`
	URL       string `json:"url,omitempty"` // "" for a project without an address
}

// UndeclaredError is why a deployment was refused at once: the commit has no
// galactus.json that says what to run, or one that is not valid. An agent can
// change that (internal/deploysetup).
type UndeclaredError struct {
	Cluster Cluster
	// URL is where the project will be reachable, "" without a preview domain.
	URL string
	// Err says what is missing or wrong.
	Err error
}

func (e *UndeclaredError) Error() string        { return e.Err.Error() }
func (e *UndeclaredError) Unwrap() error        { return e.Err }
func (e *UndeclaredError) Is(target error) bool { return target == ErrInvalid }

// MissingSecretsError is why a deployment was refused at once: a service lists
// secrets nobody has entered yet. Only the user can.
type MissingSecretsError struct {
	Cluster, Project string // names
	Names            []string
	// Waits: it is deployed by itself once they are entered.
	Waits bool
}

func (e *MissingSecretsError) Error() string {
	have, them := "has", "it"
	if len(e.Names) > 1 {
		have, them = "have", "them"
	}
	then := "Then deploy again"
	if e.Waits {
		then = "Then it is deployed by itself"
	}
	return fmt.Sprintf("%s needs %s, which %s no value in the cluster %s yet. Nothing was changed. Enter %s in the console: Deploy, %s, Secrets of the project. %s",
		e.Project, strings.Join(e.Names, ", "), have, e.Cluster, them, e.Cluster, then)
}
func (e *MissingSecretsError) Is(target error) bool { return target == ErrInvalid }

type Deployment struct {
	ID        string          `json:"id"`
	ProjectID string          `json:"project_id"`
	ClusterID string          `json:"cluster_id"`
	SessionID string          `json:"session_id"`
	Commit    string          `json:"commit"`
	State     DeploymentState `json:"state"`
	Error     string          `json:"error"`
	// Outcome refines State failed and canceled: "unchanged" (the cluster
	// still runs what it ran before and nothing was started), "reverted" (new
	// versions were started and then taken back), "unknown" (not every
	// machine could be put back yet; the user must look). Empty for other
	// states.
	Outcome string `json:"outcome"`
	// Canceling is true from Cancel until the deployment has ended.
	Canceling bool `json:"canceling,omitempty"`
	// Rollback is true for deployments created by Rollback.
	Rollback bool `json:"rollback"`
	// Automatic: started by an update of the project's default branch.
	Automatic bool `json:"automatic,omitempty"`
	// StartedBy is the user who started it by hand, "" for a session, an
	// update, Discord, and for those from before this was kept.
	StartedBy string `json:"started_by,omitempty"`
	// URL is the project's address in the cluster when this began.
	URL       string    `json:"url,omitempty"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
}

// ShippedBy is the session a deployment comes from, also when an update of the
// default branch started it: whose work that was is in the deliveries. "" when
// nobody knows, and when a user started it: then it is theirs, whoever wrote
// the commit.
func ShippedBy(d Deployment, deliveries []Delivered) string {
	if d.SessionID == "" && d.Automatic {
		for _, x := range deliveries {
			if x.Commit == d.Commit {
				return x.SessionID
			}
		}
	}
	return d.SessionID
}

type BackupSnapshot struct {
	ID        string    `json:"id"`
	Time      time.Time `json:"time"`
	SizeBytes uint64    `json:"size_bytes"`
	// Commit is what was deployed when the snapshot was taken.
	Commit string `json:"commit"`
	// LeftBehind: a server that the service had left made it, of old data.
	LeftBehind bool `json:"left_behind,omitempty"`
}

type BackupStatus struct {
	ProjectID   string    `json:"project_id"`
	ClusterID   string    `json:"cluster_id"`
	Configured  bool      `json:"configured"`
	LastSuccess time.Time `json:"last_success"`
	LastError   string    `json:"last_error"`
	// Warning: the backup was saved, but old ones could not be removed.
	Warning string `json:"warning,omitempty"`
}

// AuditEntry records one action taken on a cluster, or the installation of a
// machine.
type AuditEntry struct {
	Time      time.Time `json:"time"`
	ClusterID string    `json:"cluster_id"` // empty: a fleet machine
	ProjectID string    `json:"project_id"`
	SessionID string    `json:"session_id"` // empty: the user, or Automatic
	Automatic bool      `json:"automatic,omitempty"`
	Action    string    `json:"action"` // deploy, rollback, move, backup, restore, ...
	Detail    string    `json:"detail"`
	Result    string    `json:"result"`
}

const TopicDeployment = "deployment" // Deployment

type Deployments interface {
	GenerateKey(ctx context.Context, name string) (SSHKey, error)
	// ImportKey takes an unencrypted private key in OpenSSH or PEM format.
	ImportKey(ctx context.Context, name string, private []byte) (SSHKey, error)
	ListKeys(ctx context.Context) ([]SSHKey, error)
	// DeleteKey refuses while a machine uses the key.
	DeleteKey(ctx context.Context, id string) error

	// Clusters returns all clusters with what is in them, by name.
	Clusters(ctx context.Context) ([]ClusterView, error)
	Cluster(ctx context.Context, idOrName string) (ClusterView, error)

	// Deploy starts a deployment and returns at once; progress is published
	// on TopicDeployment and readable through Logs. One deployment of a
	// project per cluster runs at a time; a second one returns ErrConflict.
	Deploy(ctx context.Context, req DeployRequest) (Deployment, error)
	Get(ctx context.Context, deploymentID string) (Deployment, error)
	// List returns newest first; empty IDs match all.
	List(ctx context.Context, projectID, clusterID string, limit int) ([]Deployment, error)
	// Logs writes the deployment's output to w. With follow it blocks until
	// the deployment ends.
	Logs(ctx context.Context, deploymentID string, w io.Writer, follow bool) error
	// Cancel stops a deployment or rollback that has not ended. It returns
	// at once; the deployment ends in state canceled when the cluster
	// verifiably runs what it ran before. It returns ErrConflict when the
	// deployment has ended, is being confirmed or is being undone already.
	Cancel(ctx context.Context, deploymentID string) (Deployment, error)
	// Updates returns where the project runs. There every update of its default
	// branch is deployed without being asked for; a tip that failed, was
	// canceled or was rolled back is not tried again.
	Updates(ctx context.Context, projectID string) ([]UpdatedPlace, error)
	// Rollback returns to the version that ran before the project's latest
	// live deployment in the cluster.
	Rollback(ctx context.Context, projectID, clusterID, sessionID string) (Deployment, error)

	Backup(ctx context.Context, projectID, clusterID, sessionID string) (BackupSnapshot, error)
	Snapshots(ctx context.Context, projectID, clusterID string) ([]BackupSnapshot, error)
	BackupStatus(ctx context.Context, projectID, clusterID string) (BackupStatus, error)

	Audit(ctx context.Context, clusterID string, limit int) ([]AuditEntry, error)
}
