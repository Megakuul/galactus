package core

import (
	"context"
	"time"
)

// BackupKind names one of the backups of an installation. Each has a
// repository of its own (decision D21).
type BackupKind string

const (
	// BackupOfState is Galactus itself: the control plane's data directory.
	BackupOfState BackupKind = "state"
	// BackupOfProjects is the data of persistent services in all clusters.
	BackupOfProjects BackupKind = "projects"
)

// BackupKinds is the order they are shown in.
var BackupKinds = []BackupKind{BackupOfState, BackupOfProjects}

// BackupRepository is everything restic needs, secrets included. It is only
// handed between the parts that run restic.
type BackupRepository struct {
	Repository string
	Password   string
	Env        [][2]string
	Schedule   string
	// Enabled is false for one that is set up and switched off: what is in it
	// can still be restored.
	Enabled bool
	// Version changes whenever any of the above does. It is no secret and
	// tells nothing about them.
	Version string
}

// String and GoString keep the secrets out of whatever prints one.
func (BackupRepository) String() string   { return "backup repository" }
func (BackupRepository) GoString() string { return "backup repository" }

// Where the settings of a backup come from.
const (
	BackupFromNowhere = "none"
	BackupFromConsole = "console"
	BackupFromConfig  = "config"
)

// BackupSetting is what the console shows of one backup. It holds no secret.
type BackupSetting struct {
	Kind   BackupKind `json:"kind"`
	Source string     `json:"source"`
	// SetIn names the option that sets it, when Source is "config".
	SetIn string `json:"set_in,omitempty"`
	// Unavailable says why it cannot be set up in the console.
	Unavailable string `json:"unavailable,omitempty"`

	Enabled     bool     `json:"enabled"`
	Repository  string   `json:"repository"`
	PasswordSet bool     `json:"password_set"`
	Keys        []string `json:"keys"` // the names of the access keys that are set
	Schedule    string   `json:"schedule"`
	// RecoveryConfirmed: somebody confirmed that the recovery password is
	// kept elsewhere. Until then the backup of the state does not run.
	RecoveryConfirmed bool `json:"recovery_confirmed"`

	// Problem keeps it from being used, e.g. a repository used twice.
	Problem     string    `json:"problem,omitempty"`
	LastSuccess time.Time `json:"last_success"`
	LastError   string    `json:"last_error"`
	// Warning is about a backup that succeeded, but not entirely.
	Warning string `json:"warning,omitempty"`
	Overdue bool   `json:"overdue"`
	Running bool   `json:"running"`
	// Items is what the backups of projects consist of.
	Items []BackupItem `json:"items"`
}

// BackupItem is the data of one persistent service.
type BackupItem struct {
	ProjectID   string    `json:"project_id"`
	Name        string    `json:"name"`
	Cluster     string    `json:"cluster"`
	LastSuccess time.Time `json:"last_success"`
	LastError   string    `json:"last_error"`
	// Warning: the backup was saved, but old ones could not be removed.
	Warning string `json:"warning,omitempty"`
	// Since is when its scheduled backup was set up.
	Since   time.Time `json:"since"`
	Overdue bool      `json:"overdue"`
}

// BackupChange sets up a backup.
type BackupChange struct {
	Enabled    bool   `json:"enabled"`
	Repository string `json:"repository"`
	Schedule   string `json:"schedule"`
	// Password is empty to keep the one that is set; the first time one is
	// made up then. NewPassword makes one up in any case.
	Password    string `json:"password"`
	NewPassword bool   `json:"new_password"`
	// Env replaces the access keys; nil keeps them.
	Env map[string]string `json:"env"`
}

func (BackupChange) String() string   { return "backup change" }
func (BackupChange) GoString() string { return "backup change" }

// BackupSettings are the backups as administrators set them up.
type BackupSettings interface {
	List(ctx context.Context) ([]BackupSetting, error)
	// Configure returns the password when it is a new one. It is never told
	// again.
	Configure(ctx context.Context, kind BackupKind, c BackupChange) (password string, warnings []string, err error)
	// Confirm records that the recovery password of the state is kept
	// elsewhere, and begins with its backups.
	Confirm(ctx context.Context) error
	Remove(ctx context.Context, kind BackupKind) error
	// Test tries the repository and says how it went.
	Test(ctx context.Context, kind BackupKind) (string, error)
	// Run begins a backup now.
	Run(ctx context.Context, kind BackupKind) error
	// Summary is cheap: which backups are on, and which need a look.
	Summary(ctx context.Context) map[BackupKind]BackupSummary
}

type BackupSummary struct {
	On bool `json:"on"`
	// Attention: it failed, is overdue or waits for a confirmation.
	Attention bool `json:"attention"`
}

// StorageRefuses matches, whatever the case, what a storage says to access keys
// that are wrong or lack a right. StorageRights says what to do then. Neither
// has a quote: both are used in scripts too.
const (
	StorageRefuses = `access ?denied|invalidaccesskey|access key id you provided|signaturedoesnotmatch|signature we calculated|403 forbidden`
	StorageRights  = `. The storage refuses the access keys. Check them in Settings > Backups; on S3 they need s3:ListBucket and s3:GetBucketLocation for the bucket, and s3:GetObject, s3:PutObject and s3:DeleteObject for its objects. The next backup then works by itself`
)
