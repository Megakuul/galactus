package core

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"
)

// Clusters (docs/cluster.md): each is a few servers of the user that together
// run the services projects declare, instead of one server per project. The
// control plane decides where a service runs, moves it when its machine is
// gone or emptied, and tells every machine where to send requests. Clusters
// share nothing: a machine is in one of them, and each has its own private
// network and proxy. Owner: internal/deploy.

type Cluster struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"` // unique, [a-z0-9-]
	CreatedAt time.Time `json:"created_at"`
	// Domain is where its projects have their addresses, <name>.<Domain>,
	// which its machines answer themselves. Empty: the addresses are under
	// config.PreviewDomain and lead through the control plane.
	Domain string `json:"domain,omitempty"`
	// DNS says how Galactus keeps its DNS records, nil: it does not. Observed.
	DNS *DNSKeeper `json:"dns,omitempty"`
}

// DNSKeeper is how the DNS records of a cluster are kept at the servers that
// answer, with the user's token for their DNS provider.
type DNSKeeper struct {
	Provider string `json:"provider"`
	// Working: the last try went well for every domain.
	Working bool         `json:"working"`
	Trouble []DNSTrouble `json:"trouble,omitempty"`
}

type DNSTrouble struct {
	Domain string `json:"domain,omitempty"` // empty: all of them
	Error  string `json:"error"`
	// Yours: Galactus leaves this one alone, because of how it is set.
	Yours bool `json:"yours,omitempty"`
}

// ClusterGatePath is where the proxies of the clusters ask the control plane
// whether a request to an address may pass (internal/preview answers). Below
// it, at /acme/<token>, are the answers to a certificate authority's checks.
// The headers name the request that is asked about.
const (
	ClusterGatePath    = "/api/v1/cluster-gate"
	ClusterGateHost    = "Galactus-Host"
	ClusterGateMethod  = "Galactus-Method"
	ClusterGateURI     = "Galactus-Uri"
	ClusterGateUpgrade = "Galactus-Upgrade"
)

// DeployedApp is what the address of a deployed project stands for.
type DeployedApp struct {
	ProjectID string
	// Public: everyone may open it, without a login.
	Public bool
	// Origin is where the machines of its cluster answer for it
	// ("https://shop.apps.example.org"). Empty: the control plane does, under
	// the preview domain.
	Origin string
}

type ClusterMachine struct {
	ID        string `json:"id"`
	ClusterID string `json:"cluster_id"`
	Name      string `json:"name"` // unique in its cluster
	Host      string `json:"host"`
	Port      int    `json:"port"`
	KeyID     string `json:"key_id"`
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
	// Gone: silent for so long that its services start elsewhere, as far as
	// they can (ClusterService.Waiting).
	Gone bool `json:"gone,omitempty"`
	// Update is how its base system follows its flake; empty: not known yet.
	Update SystemUpdate `json:"update,omitempty"`
	// UpdateDetail is what is being done while updates are set up, why that
	// failed, or what it waits for.
	UpdateDetail string `json:"update_detail,omitempty"`
	// UpdateRetryAt is when a setup that failed is tried again by itself.
	UpdateRetryAt time.Time `json:"update_retry_at,omitzero"`
	// Stranded are the services on it that would find no room on the other
	// machines if it was lost. Empty where there is no other.
	Stranded []string `json:"stranded,omitempty"`
}

// SystemUpdate is how a cluster machine keeps its base system up to date
// (nix/machine-update.nix).
type SystemUpdate string

const (
	SystemUpdateOn SystemUpdate = "on"
	// SystemUpdateOff: not set up on the machine yet; Galactus will do it.
	SystemUpdateOff SystemUpdate = "off"
	// SystemUpdateSetup: Galactus is setting it up.
	SystemUpdateSetup SystemUpdate = "setup"
	// SystemUpdateSetupFailed: that did not work. The machine runs what it ran.
	SystemUpdateSetupFailed SystemUpdate = "setup_failed"
	// SystemUpdateDisabled: the machine's configuration switches it off.
	SystemUpdateDisabled SystemUpdate = "disabled"
	// SystemUpdateManual: a NixOS of the user's own, which Galactus does not
	// change.
	SystemUpdateManual SystemUpdate = "manual"
	// SystemUpdateFailed: the newest version could not be fetched or built, or
	// was taken back.
	SystemUpdateFailed SystemUpdate = "failed"
	// SystemUpdateRestart: up to date, but a new kernel waits for a restart.
	SystemUpdateRestart SystemUpdate = "restart"
)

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
	Package  string   `json:"package"`
	Command  []string `json:"command"`
	MemoryMB int      `json:"memory_mb"`
	Domains  []string `json:"domains,omitempty"`
	// Public marks the one service of the project that its address leads to.
	Public        bool              `json:"public,omitempty"`
	HealthPath    string            `json:"health_path,omitempty"`
	HealthSeconds int               `json:"health_timeout_seconds"`
	Env           map[string]string `json:"env,omitempty"`
	// Secrets are the names of the project's secrets the service needs; it is
	// not deployed without. nil: it gets all there are. Empty: none.
	Secrets []string `json:"secrets,omitzero"`
	// Persistent services have a directory that survives restarts and
	// deployments, is backed up, and moves with them.
	Persistent bool `json:"persistent,omitempty"`
}

type ClusterService struct {
	ID        string `json:"id"`
	ClusterID string `json:"cluster_id"`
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
	// FailoverMinutes, if not 0, is how long its machine may be silent before a
	// persistent service starts elsewhere from its latest backup. Otherwise it
	// waits for the user. Set by users only.
	FailoverMinutes int `json:"failover_minutes,omitempty"`
	// FailoverLossMinutes, if not 0, keeps a copy of its data on a second
	// server that is at most so old. The servers go on with that by themselves
	// when its own dies. Set by users only.
	FailoverLossMinutes int `json:"failover_loss_minutes,omitempty"`
	// FailoverChosen: a user decided on the two above. Until then they are
	// DefaultFailoverLoss.
	FailoverChosen bool `json:"failover_chosen,omitempty"`
	// PlacedAt is when it got to its machine; not known for old records.
	// Backups that another machine made since are of data it left behind.
	PlacedAt time.Time `json:"placed_at,omitzero"`
	// Restored says that it runs with a backup since its machine was lost,
	// until its next deployment or move.
	Restored *ServiceRestored `json:"restored,omitempty"`

	// Observed, not stored.

	// Restore is the last restore a user asked for, while it runs and after
	// that until the next deployment or move.
	Restore *ServiceRestore     `json:"restore,omitempty"`
	State   ClusterServiceState `json:"state,omitempty"`
	Moving  bool                `json:"moving,omitempty"`
	// Waiting: its machine is gone and it does not start elsewhere by itself,
	// or not before FailoverAt. The user has to decide.
	Waiting bool `json:"waiting,omitempty"`
	// FailoverAt is when it starts from its latest backup, if its machine does
	// not answer before. Zero when that is not due or failed (MoveError).
	FailoverAt time.Time `json:"failover_at,omitzero"`
	// CopyProblem is why no server went on with the copy of its data, while it
	// is Waiting.
	CopyProblem string `json:"copy_problem,omitempty"`
	// Halted is why its server stopped it although nothing is wrong with it: the
	// other servers may have taken it over.
	Halted string `json:"halted,omitempty"`
	// IfLost is what would happen if its machine died now; nil when it has.
	IfLost *IfLost `json:"if_lost,omitempty"`
	// LastBackup is the last successful one of a persistent service.
	LastBackup time.Time `json:"last_backup,omitzero"`
	// URL is the project's address in this cluster, on the service it leads to.
	URL string `json:"url,omitempty"`
	// AddressError is why that address does not work under the cluster's
	// domain yet, or will not for much longer.
	AddressError string `json:"address_error,omitempty"`
	// Certificate is the one for the address under the cluster's domain; nil
	// where there is no such address.
	Certificate *AddressCertificate `json:"certificate,omitempty"`
	// DomainCertificates are those the control plane keeps for Spec.Domains.
	// Until there is a valid one, the machines order their own, so a domain can
	// work whatever is said here.
	DomainCertificates []AddressCertificate `json:"domain_certificates,omitempty"`
	// OwnDomains are the host names the user gave the project when deploying
	// (DeployRequest.Domains). Those in use are in Spec.Domains.
	OwnDomains []string `json:"own_domains,omitempty"`
	// Published: everyone can open URL, without a login.
	Published bool `json:"published,omitempty"`
}

type CertificateState string

const (
	CertificateValid CertificateState = "valid"
	// CertificateOrdering: it is being ordered, or will be within a minute.
	CertificateOrdering CertificateState = "ordering"
	// CertificateWaiting: the name does not lead to the cluster yet, so
	// nothing is ordered. It is looked at again every minute.
	CertificateWaiting CertificateState = "waiting"
	// CertificateFailed: the certificate authority refused it.
	CertificateFailed CertificateState = "failed"
)

// ServiceRestored: the data of a service is that of a backup, because its
// machine was lost. What was written on that machine since is not in it.
type ServiceRestored struct {
	MachineID string    `json:"machine_id"` // the lost one
	Machine   string    `json:"machine"`
	Backup    time.Time `json:"backup"`
	At        time.Time `json:"at"`
	// Copy: it was no backup but the copy that a second server had, of the
	// time in Backup.
	Copy bool `json:"copy,omitempty"`
}

// Data names what it runs with, and from when that is, for messages.
func (r ServiceRestored) Data(at string) string {
	if r.Copy {
		return "the copy of its data of " + at
	}
	return "its backup of " + at
}

// What becomes of a service whose server dies.
const (
	LostMoves  = "moves"  // it starts on another server; it has no data
	LostCopy   = "copy"   // ... with the copy of its data there
	LostBackup = "backup" // ... with its latest backup
	LostWaits  = "waits"  // nothing, until the server is back or the user decides
)

// IfLost is what would happen to a service if its server died now.
type IfLost struct {
	Does string `json:"does"`
	// MachineID is where it would go on, as things are now.
	MachineID    string `json:"machine_id,omitempty"`
	AfterMinutes int    `json:"after_minutes,omitempty"`
	// LossMinutes is how much of its newest data would be missing at most.
	LossMinutes int `json:"loss_minutes,omitempty"`
	// NeedsGalactus: it does not happen while Galactus is away.
	NeedsGalactus bool `json:"needs_galactus,omitempty"`
	// Why it waits, or why the servers cannot do it without Galactus.
	Why  string `json:"why,omitempty"`
	Text string `json:"text"` // all of it, for the user
}

// Failover is the choice of what becomes of a service with data whose machine
// is lost: it starts from its latest backup after Minutes, goes on with a copy
// that is at most LossMinutes old, or waits for the user when both are 0.
type Failover struct {
	Minutes     int `json:"minutes"`
	LossMinutes int `json:"loss_minutes"`
}

// The steps of a ServiceRestore, in order.
const (
	RestoreSave  = "save"  // back up the data that is replaced
	RestoreStop  = "stop"  // the service
	RestoreCopy  = "copy"  // the data from the backup
	RestoreStart = "start" // the service
	RestoreCheck = "check" // whether it works
)

// ServiceRestore is a restore of a service's data and how far it is.
type ServiceRestore struct {
	Snapshot  string    `json:"snapshot"`
	Backup    time.Time `json:"backup"` // when the snapshot was made
	SizeBytes uint64    `json:"size_bytes"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at,omitzero"` // zero while it runs
	// Step is the one under way, the last one, or the one that failed.
	Step  string `json:"step"`
	Error string `json:"error,omitempty"`
	// SavedAt is when the data that was replaced was backed up; SaveError why
	// that could not be done. The restore goes on without.
	SavedAt   time.Time `json:"saved_at,omitzero"`
	SaveError string    `json:"save_error,omitempty"`
	// Touched: copying had begun, so the data may be a mixture until the end.
	Touched bool `json:"touched,omitempty"`
}

// MinFailover and MaxFailover are the bounds of ClusterService.FailoverMinutes.
const (
	MinFailover = 5
	MaxFailover = 24 * 60
	// DefaultFailoverLoss is what services with data start with, in
	// ClusterService.FailoverLossMinutes.
	DefaultFailoverLoss = 1
	// MaxFailoverLoss is that of ClusterService.FailoverLossMinutes.
	MaxFailoverLoss = 24 * 60
)

// AddressCertificate is the certificate the control plane keeps for a
// project's address under the domain of its cluster, or for a domain of the
// user's own.
type AddressCertificate struct {
	Domain string           `json:"domain"`
	State  CertificateState `json:"state"`
	Issuer string           `json:"issuer,omitempty"`
	// StartsAt and EndsAt are set while there is a valid one, whatever State says.
	StartsAt time.Time `json:"starts_at,omitzero"`
	EndsAt   time.Time `json:"ends_at,omitzero"`
	// Error is how the last attempt went, also for a renewal.
	Error string `json:"error,omitempty"`
	// NextTryAt is when it is ordered again after a failure.
	NextTryAt time.Time `json:"next_try_at,omitzero"`
}

type CheckState string

const (
	CheckOK      CheckState = "ok"
	CheckWarning CheckState = "warning"
	CheckFailed  CheckState = "failed"
	CheckWaiting CheckState = "waiting"
	CheckSkipped CheckState = "skipped"
)

// The steps of a DomainCheck, in this order.
const (
	CheckDNS         = "dns"
	CheckReach       = "reach"
	CheckCertificate = "certificate"
)

type CheckStep struct {
	Name   string     `json:"name"`
	State  CheckState `json:"state"`
	Detail string     `json:"detail"`
	// Hint is what to do about it.
	Hint string `json:"hint,omitempty"`
}

// ServedCertificate is what visitors of a domain get: from the servers, or
// from a proxy in front of them.
type ServedCertificate struct {
	Issuer   string    `json:"issuer"`
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
}

// DomainCheck is a look at a domain from outside.
type DomainCheck struct {
	Domain string      `json:"domain"`
	Steps  []CheckStep `json:"steps"`
	// Addresses are where the name leads. Proxied: none is a server of the
	// cluster, which is fine for a proxy that passes requests on.
	Addresses []string `json:"addresses"`
	Proxied   bool     `json:"proxied,omitempty"`
	// Record is the name of the DNS record to create, Records what all
	// machines of the cluster would need there.
	Record      string             `json:"record"`
	Records     []DNSRecord        `json:"records"`
	Certificate *ServedCertificate `json:"certificate,omitempty"`
	CheckedAt   time.Time          `json:"checked_at"`
}

// ClusterLeftover is a service with data that is not run any more, as it was
// last. Its data is still on its machine, or only in the backups if that
// machine has left the cluster. A service of the same name gets it back.
type ClusterLeftover struct {
	ClusterService
	RemovedAt time.Time `json:"removed_at"`
}

// ClusterView is a cluster with what is in it.
type ClusterView struct {
	Cluster
	Machines  []ClusterMachine  `json:"machines"`
	Services  []ClusterService  `json:"services"`
	Leftovers []ClusterLeftover `json:"leftovers"`
	Secrets   []ProjectSecret   `json:"secrets"`
}

// ProjectSecret is a secret of a project in a cluster, such as an API key,
// which its services get as an environment variable. Its value is part of no
// type here: nothing returns it.
type ProjectSecret struct {
	ProjectID string `json:"project_id"`
	Name      string `json:"name"`
	// Missing: a deployment was refused because it has no value.
	Missing bool      `json:"missing,omitempty"`
	SetAt   time.Time `json:"set_at,omitzero"`
}

// LostServer is a machine that is gone while services on it wait for the user.
type LostServer struct {
	Cluster  Cluster
	Machine  ClusterMachine
	Services []ClusterService
}

func LostServers(all []ClusterView) []LostServer {
	var out []LostServer
	for _, c := range all {
		for _, m := range c.Machines {
			l := LostServer{Cluster: c.Cluster, Machine: m}
			for _, v := range c.Services {
				if m.Gone && v.MachineID == m.ID && v.Waiting {
					l.Services = append(l.Services, v)
				}
			}
			if len(l.Services) > 0 {
				out = append(out, l)
			}
		}
	}
	return out
}

// FailedOver lists the services that run from a backup because this machine
// was lost.
func FailedOver(all []ClusterView, machineID string) []ClusterService {
	var out []ClusterService
	for _, c := range all {
		for _, v := range c.Services {
			if v.Restored != nil && v.Restored.MachineID == machineID {
				out = append(out, v)
			}
		}
	}
	return out
}

// TookOver lists the services that a server went on with by itself, with the
// copy of their data, in the last day.
func TookOver(all []ClusterView, now time.Time) []ClusterService {
	var out []ClusterService
	for _, c := range all {
		for _, v := range c.Services {
			if v.Restored != nil && v.Restored.Copy && now.Sub(v.Restored.At) < 24*time.Hour {
				out = append(out, v)
			}
		}
	}
	return out
}

// Outlook says what becomes of a service that waits because its machine is
// gone, to follow its name.
func (v ClusterService) Outlook(now time.Time) string {
	switch {
	case !v.FailoverAt.IsZero():
		return fmt.Sprintf("starts from its latest backup in about %d min unless the server answers", max(1, int(v.FailoverAt.Sub(now).Round(time.Minute).Minutes())))
	case v.FailoverMinutes > 0 && v.MoveError != "":
		why, _, _ := strings.Cut(v.MoveError, "\n")
		return "could not start from its backup: " + why
	case v.CopyProblem != "":
		return "did not go on with the copy of its data: " + v.CopyProblem + ". It waits for your decision"
	}
	return "waits for your decision"
}

// ServerSettled reports whether nothing is left to decide about a machine that
// was a LostServer: it answers, was removed, or nothing on it waits. After a
// restart of Galactus the silence counts anew, which settles nothing.
func ServerSettled(all []ClusterView, machineID string) bool {
	for _, c := range all {
		for _, m := range c.Machines {
			if m.ID != machineID {
				continue
			}
			for _, v := range c.Services {
				if !m.Reachable && v.MachineID == m.ID && (v.Waiting || !m.Gone) {
					return false
				}
			}
		}
	}
	return true
}

// DNSRecord leads a domain to a machine of a cluster.
type DNSRecord struct {
	MachineID string `json:"machine_id"`
	Type      string `json:"type"` // A or AAAA
	Value     string `json:"value"`
	// Private: the address cannot be reached from the internet.
	Private bool `json:"private,omitempty"`
}

type DomainState string

const (
	// DomainOK: the check of a certificate authority would arrive at the
	// cluster, directly or through a proxy.
	DomainOK DomainState = "ok"
	// DomainPartly: at some of its addresses.
	DomainPartly DomainState = "partly"
	// DomainDown: only machines of the cluster that do not answer.
	DomainDown DomainState = "down"
	// DomainBlocked: it points to machines of the cluster, but the check does
	// not arrive there.
	DomainBlocked DomainState = "blocked"
	// DomainElsewhere: no address of the cluster, and no proxy that passes
	// the check on to it.
	DomainElsewhere DomainState = "elsewhere"
	DomainMissing   DomainState = "missing"
	// DomainUnknown: the lookup failed, or nothing could be checked.
	DomainUnknown DomainState = "unknown"
)

// ClusterDomain is where the DNS leads a domain that a service declares, or
// with a leading "*." the names under the cluster's own domain, which belong
// to no project and should lead to every machine.
type ClusterDomain struct {
	Domain    string      `json:"domain"`
	ProjectID string      `json:"project_id"`
	State     DomainState `json:"state"`
	// Records are those that lead to machines of the cluster, Others the
	// addresses that do not: those of a proxy, or wrong ones.
	Records []DNSRecord `json:"records"`
	Others  []string    `json:"others"`
	// Problems has the addresses at which the check did not arrive.
	Problems []DomainProblem `json:"problems"`
	Error    string          `json:"error,omitempty"`
}

// DomainProblem says what a certificate authority would meet at an address.
type DomainProblem struct {
	Address string `json:"address"`
	Why     string `json:"why"`
}

// ClusterDNS is what the DNS of a cluster's domains should say, and says.
type ClusterDNS struct {
	// Records has those of every machine. A domain works with those of one, and
	// goes on working without that machine only with the others.
	Records []DNSRecord     `json:"records"`
	Domains []ClusterDomain `json:"domains"`
}

type ClusterJoin struct {
	MachineLogin
	ClusterID string `json:"cluster_id"`
	Name      string `json:"name"`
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

// TopicClusters carries every cluster, as Clusters returns them.
const TopicClusters = "clusters" // []ClusterView

// Clusters is what the user does with the clusters. Projects deploy to one
// with Deployments.Deploy.
type Clusters interface {
	// Clusters returns all of them, by name.
	Clusters(ctx context.Context) ([]ClusterView, error)
	// ClusterDNS looks up the domains of a cluster now, and asks them.
	ClusterDNS(ctx context.Context, clusterID string) (ClusterDNS, error)
	CreateCluster(ctx context.Context, name string) (Cluster, error)
	// RenameCluster changes only the name: what runs there stays.
	RenameCluster(ctx context.Context, clusterID, name string) (Cluster, error)
	// SetClusterDomain gives the cluster the domain its projects have their
	// addresses under, "" for none. Each address moves there once it has a
	// certificate, and works where it was until then.
	SetClusterDomain(ctx context.Context, clusterID, domain string) (Cluster, error)
	// DeleteCluster refuses while the cluster has machines.
	DeleteCluster(ctx context.Context, clusterID string) error
	// JoinCluster adds a machine that runs the cluster-machine NixOS module.
	JoinCluster(ctx context.Context, req ClusterJoin) (ClusterMachine, error)
	// DrainMachine stops or resumes placing services on a machine. Draining
	// moves away what runs there, in the background.
	DrainMachine(ctx context.Context, machineID string, drain bool) error
	// SetUpUpdates turns on the updates of a machine's base system now, which
	// otherwise happens by itself, also with a version that failed before. It
	// returns when that has started.
	SetUpUpdates(ctx context.Context, machineID string) error
	// RemoveMachine refuses while services are placed on the machine.
	RemoveMachine(ctx context.Context, machineID string) error
	// MoveService returns when the move has started.
	MoveService(ctx context.Context, serviceID string, req MoveRequest) error
	// SetFailover chooses what becomes of a persistent service whose machine is
	// lost. Never available to sessions.
	SetFailover(ctx context.Context, serviceID string, f Failover) error
	// SetClusterDNS has Galactus, and the servers while it is away, keep the
	// domains of the cluster at the servers that answer, with an API token of
	// the user's DNS provider. An empty provider ends that. Never available to
	// sessions.
	SetClusterDNS(ctx context.Context, clusterID, provider, token string) error
	// SetSecrets gives a project secrets in a cluster, by name, or new values
	// for some it has; DeleteSecret takes one away. Services that run and get
	// it are restarted soon after. Never available to sessions.
	SetSecrets(ctx context.Context, clusterID, projectID string, values map[string]string) error
	DeleteSecret(ctx context.Context, clusterID, projectID, name string) error
	// PublishService opens the project's address, which has to lead to the
	// service, to everyone, or puts it behind the login again. Never available
	// to sessions.
	PublishService(ctx context.Context, serviceID string, public bool) error
	// CheckDomain looks at a domain of a service, or at the project's address
	// under the cluster's domain, from outside.
	CheckDomain(ctx context.Context, serviceID, domain string) (DomainCheck, error)
	// ReissueCertificate orders the certificate for a domain of the service
	// again, "" for the address that leads to it, and returns when that has
	// started.
	ReissueCertificate(ctx context.Context, serviceID, domain string) error
	// RemoveService stops a service. Its data stays on the machine and is
	// listed in ClusterView.Leftovers.
	RemoveService(ctx context.Context, serviceID string) error
	// DeleteLeftover deletes the data of a service that was removed, for good.
	// Never available to sessions.
	DeleteLeftover(ctx context.Context, serviceID string) error
	// ServiceLogs writes the last lines the service printed.
	ServiceLogs(ctx context.Context, serviceID string, lines int, w io.Writer) error
	ServiceSnapshots(ctx context.Context, serviceID string) ([]BackupSnapshot, error)
	// RestoreService begins to replace the live data of a service, which goes
	// on whatever becomes of ctx; ClusterService.Restore says how it goes.
	// Never available to sessions.
	RestoreService(ctx context.Context, serviceID, snapshotID string) error
}
