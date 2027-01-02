// Package config is the configuration of galactusd. It is read from a JSON
// file (path in -config or $GALACTUS_CONFIG); the NixOS module generates it.
// Secrets are never in this file, only paths to files holding them.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

type Config struct {
	// DataDir holds everything: galactus.db, projects/, accounts/, ca/.
	DataDir string `json:"data_dir"`
	// DisksDir is where further disks are mounted, one directory each; the
	// large directories are spread over them (internal/storage). Empty:
	// everything stays in DataDir.
	DisksDir string `json:"disks_dir"`
	// Listen is the address of the single HTTP listener, e.g. "127.0.0.1:8420".
	// TLS is terminated by a reverse proxy for browsers.
	Listen string `json:"listen"`
	// NodeListen is the address of the mutual-TLS listener for nodes, e.g.
	// ":8421". galactusd terminates TLS itself here with its own CA, so a
	// reverse proxy must pass this port through untouched.
	NodeListen string `json:"node_listen"`
	// PublicURL is how browsers reach the UI, e.g. "https://galactus.example.org".
	// It is the WebAuthn relying party origin.
	PublicURL string `json:"public_url"`
	// NodeURL is how nodes reach NodeListen, e.g. "https://galactus.example.org:8421".
	NodeURL string `json:"node_url"`

	// GitHubTokenFile holds a fine-grained personal access token.
	GitHubTokenFile string `json:"github_token_file"`
	// GitHubOwner is the user or organisation new repositories are created under.
	GitHubOwner string `json:"github_owner"`
	GitName     string `json:"git_name"`
	GitEmail    string `json:"git_email"`

	// GlobalConfigRepo is "owner/name" of the repository with the user's
	// defaults for all projects (requirement R5). Optional.
	GlobalConfigRepo string `json:"global_config_repo"`

	Discord Discord `json:"discord"`

	// Agents maps an agent kind (claude, codex, gemini) to the path of its CLI.
	Agents map[string]string `json:"agents"`
	// GalactusBin is the path of the `galactus` CLI made available inside sandboxes.
	GalactusBin string `json:"galactus_bin"`
	// DefaultModels is the model a session uses when none was chosen, per
	// agent kind (claude, codex, antigravity). A kind without an entry uses
	// the CLI's own default.
	DefaultModels map[string]string `json:"default_models"`
	// NodeHelperFlake is the flake the enrol command shown in the UI runs the
	// node helper from (`nix run <flake>#galactus-node`). Empty: the command
	// assumes galactus-node is installed.
	NodeHelperFlake string `json:"node_helper_flake"`
	// InstallUnit: a systemd unit outside galactusd's own runs
	// `galactusd run-install` when <data_dir>/deploy/install-requests/*.json
	// appears (the NixOS module's galactus-install.path). Otherwise galactusd
	// starts that itself, and a systemd service that restarts waits for it.
	InstallUnit bool `json:"install_unit"`
	// ClusterAgents are the programs that galactusd brings to the servers of
	// clusters, by system ("x86_64-linux"), so that they take over from each
	// other (internal/clusteragent). Without one for its system a server takes
	// no part in that.
	ClusterAgents map[string]string `json:"cluster_agents"`

	// PreviewDomain is the domain under which previews are served, each on
	// its own subdomain: "preview.example.org" serves <id>.preview.example.org.
	// It needs a wildcard DNS record and must not be a parent or child of the
	// PublicURL host. Empty disables previews.
	PreviewDomain string `json:"preview_domain"`
	// ACMEDirectory is the certificate authority for the addresses of projects
	// under a cluster's own domain. Empty: Let's Encrypt.
	ACMEDirectory string `json:"acme_directory"`
	// TrustProxy makes galactusd take the client address from the last
	// X-Forwarded-For element. Set it only behind a reverse proxy.
	TrustProxy bool `json:"trust_proxy"`
	// GitHubAPIURL and GitHubGitURL override the GitHub endpoints (GitHub
	// Enterprise, tests). Empty: api.github.com and github.com.
	GitHubAPIURL string `json:"github_api_url"`
	GitHubGitURL string `json:"github_git_url"`

	Sandbox Sandbox `json:"sandbox"`

	// BackupProduction is where the data of what runs in the clusters is
	// backed up. (There was a second repository, "backup", for test servers.)
	BackupProduction Backup `json:"backup_production"`
	// StateBackup is about the backup of DataDir itself, which galactusd
	// cannot make: a root service does.
	StateBackup StateBackup `json:"state_backup"`

	// UpdateStatusFile is where the self-update of the server, a root service
	// (nix/self-update.nix), says how it is going. Empty: there is none.
	UpdateStatusFile string `json:"update_status_file"`

	// SystemLimits says what of the operating system is cleaned by itself and
	// when, as the server is really set up; only to show it.
	SystemLimits []SystemLimit `json:"system_limits"`
}

type SystemLimit struct {
	Name  string `json:"name"`
	Limit string `json:"limit"`
}

// StateBackup is what the NixOS module tells about the backup of DataDir.
type StateBackup struct {
	// Dir is where the root service publishes its status (internal/backup).
	// Empty: there is none, and this backup cannot be set up in the console.
	Dir string `json:"dir"`
	// Repository and Schedule are those of services.galactus.stateBackup when
	// it is enabled, to show them. Empty: the console may set the backup up.
	Repository string `json:"repository"`
	Schedule   string `json:"schedule"`
}

type Discord struct {
	TokenFile string `json:"token_file"` // empty disables the bot
	GuildID   string `json:"guild_id"`
	// UserID is the only Discord user the bot obeys.
	UserID string `json:"user_id"`
}

type Sandbox struct {
	// Disabled runs agent CLIs without bubblewrap (development only).
	Disabled bool `json:"disabled"`
	// CPUQuota (cores) and MemoryMax (bytes) for the agent of a session with
	// all it starts; zero = unlimited. Load fills in what the file does not
	// name for this machine (limits.go).
	CPUQuota  float64 `json:"cpu_quota"`
	MemoryMax uint64  `json:"memory_max"`
	// ExtraROPaths are additional host paths visible read-only inside
	// sandboxes (/nix/store is always included).
	ExtraROPaths []string `json:"extra_ro_paths"`
}

func Default() Config {
	return Config{
		DataDir:         "/var/lib/galactus",
		Listen:          "127.0.0.1:8420",
		NodeListen:      ":8421",
		PublicURL:       "http://localhost:8420",
		NodeURL:         "https://localhost:8421",
		GitName:         "galactus",
		GitEmail:        "galactus@localhost",
		Agents:          map[string]string{"claude": "claude", "codex": "codex", "gemini": "gemini", "antigravity": "agy"},
		GalactusBin:     "galactus",
		DefaultModels:   map[string]string{"claude": "claude-opus-5-6"},
		NodeHelperFlake: "github:Megakuul/galactus",
	}
}

func Load(path string) (Config, error) {
	c := Default()
	if path == "" {
		return c, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	c.Sandbox.CPUQuota, c.Sandbox.MemoryMax = defaultLimits(runtime.NumCPU(), machineMemory("/proc/meminfo"))
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func (c Config) ProjectsDir() string { return filepath.Join(c.DataDir, "projects") }
func (c Config) AccountsDir() string { return filepath.Join(c.DataDir, "accounts") }
func (c Config) DBPath() string      { return filepath.Join(c.DataDir, "galactus.db") }

// SessionsDir holds per-session state outside the working tree.
func (c Config) SessionsDir() string { return filepath.Join(c.DataDir, "sessions") }

// CachesDir holds what the sessions of a project share: a directory per
// project ID.
func (c Config) CachesDir() string { return filepath.Join(c.DataDir, "caches") }

// JobLogsDir holds the stored output of jobs.
func (c Config) JobLogsDir() string { return filepath.Join(c.DataDir, "joblogs") }

// Secret reads a secret file and trims the trailing newline.
func Secret(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return string(b), nil
}

// Backup is where backups of deployed projects go (requirement R10.6).
type Backup struct {
	// Repository is a restic repository URL, e.g. "s3:https://host/bucket"
	// or "sftp:user@host:/path". Empty disables backups.
	Repository string `json:"repository"`
	// PasswordFile holds the repository encryption password.
	PasswordFile string `json:"password_file"`
	// EnvFile holds KEY=VALUE lines with storage credentials (e.g.
	// AWS_ACCESS_KEY_ID) passed to restic.
	EnvFile string `json:"env_file"`
	// Schedule is a systemd OnCalendar expression for scheduled backups on
	// the machines. Default "daily".
	Schedule string `json:"schedule"`
}
