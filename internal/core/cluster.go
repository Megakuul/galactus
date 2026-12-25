package core

import (
	"context"
	"io"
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
	// Update is how its base system follows its flake; empty: not known yet.
	Update SystemUpdate `json:"update,omitempty"`
}

// SystemUpdate is how a cluster machine keeps its base system up to date
// (nix/machine-update.nix).
type SystemUpdate string

const (
	SystemUpdateOn SystemUpdate = "on"
	// SystemUpdateOff: it is not set up on the machine.
	SystemUpdateOff SystemUpdate = "off"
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

	// Observed, not stored.
	State  ClusterServiceState `json:"state,omitempty"`
	Moving bool                `json:"moving,omitempty"`
	// URL is the project's address in this cluster, on the service it leads to.
	URL string `json:"url,omitempty"`
	// AddressError is why that address does not work under the cluster's
	// domain yet, or will not for much longer.
	AddressError string `json:"address_error,omitempty"`
	// Certificate is the one for the address under the cluster's domain; nil
	// where there is no such address.
	Certificate *AddressCertificate `json:"certificate,omitempty"`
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

// AddressCertificate is the certificate the control plane keeps for a
// project's address under the domain of its cluster.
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

// ClusterView is a cluster with what is in it.
type ClusterView struct {
	Cluster
	Machines []ClusterMachine `json:"machines"`
	Services []ClusterService `json:"services"`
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
	// Records has those of every machine; a domain of a service needs those of one.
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
	// RemoveMachine refuses while services are placed on the machine.
	RemoveMachine(ctx context.Context, machineID string) error
	// MoveService returns when the move has started.
	MoveService(ctx context.Context, serviceID string, req MoveRequest) error
	// PublishService opens the project's address, which has to lead to the
	// service, to everyone, or puts it behind the login again. Never available
	// to sessions.
	PublishService(ctx context.Context, serviceID string, public bool) error
	// CheckDomain looks at a domain of a service, or at the project's address
	// under the cluster's domain, from outside.
	CheckDomain(ctx context.Context, serviceID, domain string) (DomainCheck, error)
	// ReissueCertificate orders the certificate of the address that leads to
	// the service again, and returns when that has started.
	ReissueCertificate(ctx context.Context, serviceID string) error
	// RemoveService stops a service. Its data stays on the machine.
	RemoveService(ctx context.Context, serviceID string) error
	// ServiceLogs writes the last lines the service printed.
	ServiceLogs(ctx context.Context, serviceID string, lines int, w io.Writer) error
	ServiceSnapshots(ctx context.Context, serviceID string) ([]BackupSnapshot, error)
	// RestoreService replaces the live data of a service. Never available to
	// sessions.
	RestoreService(ctx context.Context, serviceID, snapshotID string) error
}
