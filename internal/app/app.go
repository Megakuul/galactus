// Package app wires the packages of galactusd into one running control
// plane. It is the only package that imports the implementations; they talk
// to each other through the interfaces of internal/core.
//
// Lifecycle: New constructs every service and binds both listeners, Run
// serves until its context ends or a listener fails, Close shuts down in
// dependency order. cmd/galactusd is a thin main around these three; tests
// build the same App with a temporary data directory and port 0.
package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/accounts"
	"github.com/megakuul/galactus/internal/agentapi"
	"github.com/megakuul/galactus/internal/api"
	"github.com/megakuul/galactus/internal/approval"
	"github.com/megakuul/galactus/internal/attach"
	"github.com/megakuul/galactus/internal/autoidea"
	"github.com/megakuul/galactus/internal/backup"
	"github.com/megakuul/galactus/internal/bus"
	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/deploy"
	"github.com/megakuul/galactus/internal/discord"
	"github.com/megakuul/galactus/internal/disk"
	"github.com/megakuul/galactus/internal/diskroom"
	"github.com/megakuul/galactus/internal/guard"
	"github.com/megakuul/galactus/internal/hoststat"
	"github.com/megakuul/galactus/internal/inbox"
	"github.com/megakuul/galactus/internal/nodes"
	"github.com/megakuul/galactus/internal/onward"
	"github.com/megakuul/galactus/internal/preview"
	"github.com/megakuul/galactus/internal/project"
	"github.com/megakuul/galactus/internal/proto"
	"github.com/megakuul/galactus/internal/session"
	"github.com/megakuul/galactus/internal/settings"
	"github.com/megakuul/galactus/internal/storage"
	"github.com/megakuul/galactus/internal/store"
	"github.com/megakuul/galactus/internal/testlog"
	"github.com/megakuul/galactus/internal/trouble"
	"github.com/megakuul/galactus/internal/web"
)

// Version is reported by GET /api/v1/meta and in the start log line. main
// sets it before New from its -X main.version value; empty lets the API fall
// back to the VCS revision of the build.
var Version = ""

// ShutdownTimeout bounds a graceful shutdown. It matches TimeoutStopSec of
// the systemd unit: what is still running after it is killed by systemd.
const ShutdownTimeout = 30 * time.Second

// App is a constructed galactusd. The exported service fields are set by New
// and are never nil on an App that New returned without error.
type App struct {
	boot        string // names this start of galactusd
	Store       *store.Store
	Access      *access.Service
	Guard       *guard.Service
	Approval    *approval.Service
	Bus         *bus.Bus
	Projects    *project.Service
	Settings    *settings.Store
	tests       *testlog.Service
	Accounts    *accounts.Pool
	Inbox       *inbox.Inbox
	Nodes       *nodes.Service
	Sessions    *session.Manager
	Deployments *deploy.Service
	Backups     *backup.Service
	Previews    *preview.Service
	AgentAPI    *agentapi.Server
	API         *api.Server
	Discord     *discord.Bot
	AutoIdeas   *autoidea.Service
	Onward      *onward.Service
	Attachments *attach.Store
	Host        *hoststat.Monitor
	Disk        *disk.Guard
	DiskRoom    *diskroom.Service
	nixGarbage  *disk.NixStore // nil where there is none
	Trouble     *trouble.Watch

	// Event retention (see maintenance.go). Change these before Run; a zero
	// or negative EventRetention or EventPruneInterval switches pruning off.
	//
	// EventRetention is how long events of the kinds in EventPruneKinds are
	// kept, EventPruneInterval how often they are pruned, and
	// MaintenanceDelay how long after start the first run happens (so that a
	// daemon that is restarted more often than the interval still prunes).
	EventRetention     time.Duration
	EventPruneInterval time.Duration
	EventPruneKinds    []core.EventKind
	MaintenanceDelay   time.Duration

	cfg config.Config
	log *slog.Logger

	webLn, nodeLn   net.Listener
	webSrv, nodeSrv *http.Server
	webNew, nodeNew unusedConns
	// built is closed when every service exists.
	built chan struct{}
	// webSocket is the path of the web listener when it is a unix socket.
	webSocket string

	// ctx ends when Close begins; it stops the background loops and makes
	// Run return even when the context Run was given is still alive.
	ctx    context.Context
	cancel context.CancelFunc
	bg     sync.WaitGroup
	// deleting: one project is deleted at a time.
	deleting sync.Mutex

	// mu orders the start of Run against the start of Close, so that Close
	// waits for exactly the goroutines Run started.
	mu        sync.Mutex
	started   atomic.Bool
	ready     atomic.Bool
	closing   atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

// New validates cfg, prepares the data directory, constructs every service
// in dependency order and binds the web and the node listener. Nothing is
// served until Run. On error everything that was already constructed is
// closed again.
func New(cfg config.Config, log *slog.Logger) (*App, error) {
	if log == nil {
		log = slog.Default()
	}
	takeNotifySocket()
	rep := Check(cfg)
	for _, w := range rep.Warnings {
		log.Warn("config: " + w)
	}
	if err := rep.Err(); err != nil {
		return nil, err
	}
	if discordUnconfigured(cfg) {
		// Warned about above; the bot is off as with an empty token_file.
		cfg.Discord.TokenFile = ""
	}
	if err := prepareDataDir(cfg.DataDir); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(context.Background())
	a := &App{
		cfg: cfg, log: log, ctx: ctx, cancel: cancel, built: make(chan struct{}),
		EventRetention:     DefaultEventRetention,
		EventPruneInterval: DefaultEventPruneInterval,
		EventPruneKinds:    []core.EventKind{core.EventRaw},
		MaintenanceDelay:   DefaultMaintenanceDelay,
	}
	if err := a.build(); err != nil {
		// A failed start must not leave listeners, the database lock or
		// background goroutines behind: tests construct many Apps in one
		// process.
		closeCtx, done := context.WithTimeout(context.Background(), ShutdownTimeout)
		defer done()
		_ = a.Close(closeCtx)
		return nil, err
	}
	return a, nil
}

func (a *App) build() error {
	cfg, log := a.cfg, a.log
	var err error

	if a.Store, err = store.Open(cfg.DBPath()); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	a.Bus = bus.New()
	a.boot = core.NewID()
	a.clearMoving()
	a.Disk = disk.New(a.Store, a.Bus, cfg.DataDir, log)

	if a.Projects, err = project.New(cfg, a.Store, a.Bus); err != nil {
		return fmt.Errorf("projects: %w", err)
	}
	a.Projects.Log = log
	a.Projects.KeepFree(a.Disk.Keep)
	disks := storage.New(cfg.DataDir, cfg.DisksDir)
	disks.KeepFree(a.Disk.Keep)
	a.clearLeftovers(disks)
	a.placeShared(cfg, disks)
	a.Store.ArchiveTo(filepath.Join(cfg.DataDir, "events"), disks)
	// What the owner sets in the console (Settings > Integrations) wins
	// over the configuration file, and is read at every operation.
	if a.Settings, err = settings.New(cfg); err != nil {
		return err
	}
	a.Projects.TokenSource = a.Settings.GitHubToken
	a.Projects.TokenFor = a.Settings.GitHubTokenFor
	a.Projects.Apps = a.Settings
	a.Projects.UserIdentity = func(userID string) (name, email string) {
		id := a.Settings.IdentityFor(userID)
		return id.Name, id.Email
	}
	a.Projects.Identity = func() (owner, name, email string) {
		v := a.Settings.Get()
		return v.GitHubOwner, v.GitName, v.GitEmail
	}
	a.Projects.ConsoleChecks = func() []core.DeliveryCheck { return a.Settings.Get().Checks }
	a.Projects.ConsoleRules = func() (text, repo string) {
		v := a.Settings.Get()
		return v.Rules, v.RulesRepo
	}
	a.Projects.CoAuthorEmail = func() string { return a.Settings.Get().GalactusEmail }
	a.Accounts = accounts.New(cfg, a.Store, a.Bus)
	a.Inbox = inbox.New(a.Store, a.Bus)
	a.Attachments = attach.New(filepath.Join(cfg.DataDir, "attachments"))
	a.Attachments.Room = a.Disk.Room
	a.Inbox.KeepImages = a.keepImages
	a.Inbox.Reached = func(ctx context.Context, projectID string) (shipped, proposed map[string]bool, err error) {
		return a.Projects.Reached(ctx, projectID)
	}
	a.Inbox.Merged = func(ctx context.Context, projectID string, sessionIDs []string) (bool, error) {
		return a.Projects.Merged(ctx, projectID, sessionIDs)
	}

	// One answer to "who may use what" for every part that enforces it:
	// the web API, the session manager, the scheduler and the agent API.
	a.Access = access.New(a.Store)
	a.Access.OnlyAdminsDrive = cfg.Sandbox.Disabled
	a.Inbox.Concerns, a.Inbox.MayAnswer = a.Access.Concerns, a.Access.MayAnswer
	a.Access.OnPeople(a.readdress())
	a.Guard = guard.New(a.Store, a.Access, a.Bus, log)
	a.Guard.OnBlock = a.onBlock()
	a.Guard.Dropped = func(i core.Idea) {
		if err := a.Attachments.DropIdea(i.ID); err != nil {
			log.Warn("app: the files of an idea that was refused could not be deleted", "idea", i.ID, "err", err)
		}
	}
	a.Approval = approval.New(a.Store, a.Access, a.Bus, log)
	a.Projects.Gate = a.Approval
	a.Inbox.Barred = func(ctx context.Context, sessionID string) bool {
		return a.Guard.Barred(ctx, a.Access.SessionActor(ctx, sessionID))
	}

	if a.Nodes, err = nodes.New(cfg, a.Store, a.Bus); err != nil {
		return fmt.Errorf("nodes: %w", err)
	}
	a.Nodes.Access = a.Access
	// deploy asserts ResolveCommit on its Projects value, so it gets the
	// concrete service, as does everything else below.
	if a.Deployments, err = deploy.New(cfg, a.Store, a.Projects, a.Nodes, a.Bus); err != nil {
		return fmt.Errorf("deployments: %w", err)
	}
	if a.Backups, err = backup.New(cfg, log); err != nil {
		return err
	}
	a.Deployments.Gate = a.Approval
	a.Backups.UseProjects(a.Deployments)
	a.Deployments.SetBackups(a.Backups.ProjectRepository)
	if a.Previews, err = preview.New(cfg, a.Store, a.Nodes, a.Bus); err != nil {
		return fmt.Errorf("previews: %w", err)
	}
	a.Previews.UseApps(a.Deployments)
	// Sessions made these before they lost the command (D159). What they show
	// is not what is deployed. Live screens are no ports and outlive a restart.
	old, err := a.Previews.List(a.ctx, "")
	if err != nil {
		return fmt.Errorf("previews: %w", err)
	}
	for _, p := range old {
		if p.Port == proto.ScreenPort {
			continue
		}
		if err := a.Previews.Delete(a.ctx, p.ID); err != nil {
			return fmt.Errorf("previews: %w", err)
		}
	}

	a.tests = testlog.New(a.Store, a.Projects.TestsInFull, log)
	a.Projects.TestNotes = a.tests.Notes
	a.AgentAPI = agentapi.New(agentapi.Deps{
		Tests:       a.tests,
		Nodes:       a.Nodes,
		Inbox:       a.Inbox,
		Projects:    a.Projects,
		Bus:         a.Bus,
		Deployments: a.Deployments,
		Previews:    a.Previews,
		Accounts:    a.Accounts,
		Access:      a.Access,
		Attachments: a.Attachments,
		Session:     a.Store.GetSession,
		ServerLoad: func(ctx context.Context) *core.ServerLoad {
			if a.Sessions == nil {
				return nil // still starting
			}
			return a.Sessions.ServerLoad(ctx)
		},
		// Unix socket paths are limited to about 100 bytes, so the sockets
		// live directly under the data dir.
		SocketDir:    filepath.Join(cfg.DataDir, "sock"),
		ArtifactsDir: filepath.Join(cfg.DataDir, "artifacts"),
		Disks:        disks,
		// a.Sessions exists by the time a session can ask.
		SignCommit: func(sessionID string, commit []byte) (string, error) {
			return a.Settings.SignCommit(a.Sessions.Prompter(sessionID), commit)
		},
		Report: func(ctx context.Context, sessionID, quote, reason string) error {
			return a.Sessions.ReportMessage(ctx, sessionID, quote, reason)
		},
		// agentapi cannot name the result types of internal/project. The
		// conversions stop compiling when the two shapes drift apart, which
		// is the moment somebody has to look.
		Sync: func(ctx context.Context, projectID, checkoutID string) (core.SyncResult, error) {
			r, err := a.Projects.SyncCheckout(ctx, projectID, checkoutID)
			return core.SyncResult(r), err
		},
		CheckoutStatus: func(ctx context.Context, projectID, checkoutID string) (core.CheckoutStatus, error) {
			r, err := a.Projects.CheckoutStatus(ctx, projectID, checkoutID)
			return core.CheckoutStatus(r), err
		},
	})

	if a.Sessions, err = session.New(cfg, session.Deps{
		Store:       a.Store,
		Projects:    a.Projects,
		Accounts:    a.Accounts,
		Inbox:       a.Inbox,
		Bus:         a.Bus,
		AgentSocket: a.AgentAPI,
		Access:      a.Access,
		Tests:       a.tests,
		MayDrive:    a.mayDrive,
		Guard:       a.Guard,
		Logger:      log,
		AgentPolicy: func(ctx context.Context, projectID string) (session.AgentPolicy, error) {
			p, err := a.Projects.AgentPolicy(ctx, projectID)
			var out session.AgentPolicy
			for _, f := range p.Skills {
				out.Skills = append(out.Skills, session.SkillFile{RelPath: f.RelPath, Content: f.Content})
			}
			return out, err
		},
		Identity:    a.Settings.IdentityFor,
		CommitHook:  a.Projects.CommitHook,
		Deployments: a.deploymentsFor,
		Deploying:   a.deploying,
		Approvals:   a.Approval.Waiting,
		Foreign:     a.Approval.Foreign,
		DiskFull:    a.Disk.Refuse,
		IdeaFiles:   a.Attachments,
		OwnIdea: func(ctx context.Context, projectID, ideaID string) (core.OwnPreset, string) {
			return a.Onward.ForIdea(ctx, projectID, ideaID)
		},
	}); err != nil {
		return fmt.Errorf("sessions: %w", err)
	}
	a.Approval.Sessions = a.Sessions
	a.Disk.OnShort = a.Sessions.TellDiskFull
	a.Disk.Hold = a.Sessions.HoldDisk
	a.Disk.Reserve, a.Disk.ReserveBytes = filepath.Join(cfg.DataDir, ".reserve"), 1<<30
	a.Sessions.KeepFree(a.Disk.Keep)
	a.Disk.OnLow = func(dir string) {
		go func() {
			if _, err := a.Sessions.CleanDisk(context.Background(), dir); err != nil {
				log.Warn("disk: deleting caches while space is short", "disk", dir, "err", err)
			}
		}()
	}
	a.Disk.Extra = disks.Extra
	a.Disk.Further = disks.InUse
	a.DiskRoom = diskroom.New(diskroom.Deps{
		Guard: a.Disk, Disks: disks, Projects: a.Projects, Sessions: a.Sessions, KV: a.Store, Log: log,
		WhileArtifactsRest: a.AgentAPI.WhileArtifactsRest,
		Events:             a.Store, Database: cfg.DBPath(),
		BackingUp: func(ctx context.Context) bool {
			all, err := a.Backups.List(ctx)
			return err == nil && slices.ContainsFunc(all, func(b core.BackupSetting) bool { return b.Kind == core.BackupOfState && b.Running })
		},
		Upkeep:  a.upkeep,
		DataDir: cfg.DataDir,
		Logs:    []string{cfg.JobLogsDir(), filepath.Join(cfg.DataDir, "deploy", "logs"), filepath.Join(cfg.DataDir, "deploy", "cluster")},
	})
	a.nixGarbage = a.nixStore()
	a.Disk.Places = a.DiskRoom.Places
	a.Disk.Doing, a.Disk.Copied = a.DiskRoom.Doing, a.DiskRoom.Copied

	// `galactus delegate` starts sessions; the manager exists only now.
	a.AgentAPI.SetDelegates(a.Sessions)

	if a.Discord, err = discord.New(cfg, discord.Deps{
		Store:       a.Store,
		Projects:    a.Projects,
		Sessions:    a.Sessions,
		Inbox:       a.Inbox,
		Nodes:       a.Nodes,
		Bus:         a.Bus,
		Accounts:    a.Accounts,
		Deployments: a.Deployments,
		Picture:     a.Attachments.QuestionImage,
		People:      a.Access,
		Approvals:   a.Approval,
		Deliveries:  a.Projects.Deliveries,
		Logger:      log,
	}); err != nil {
		return fmt.Errorf("discord: %w", err)
	}

	// Before the API, which shows and configures it.
	a.Onward = onward.New(onward.Deps{
		Store: a.Store, Ideas: a.Inbox, Sessions: a.Sessions, Projects: a.Projects, Log: log,
		Wake: func() { a.AutoIdeas.Wake() },
	})
	a.AgentAPI.SetRounds(a.Onward)
	a.AutoIdeas = autoidea.New(autoidea.Deps{
		Own:      a.Onward,
		Store:    a.Store,
		Ideas:    a.Inbox,
		Projects: a.Projects,
		Accounts: a.Accounts,
		Sessions: a.Sessions,
		Nodes:    a.Nodes,
		Access:   a.Access,
		Models:   cfg.DefaultModels,
		MayDrive: a.mayDrive,
		Files:    ideaFiles{discord: a.Discord, store: a.Attachments, ideas: a.Inbox, sessions: a.Sessions, log: log},
		DiskFull: a.Disk.Refuse,
		Room:     a.Sessions.Room,
		Log:      log,
	})

	a.Host = hoststat.New(hoststat.Options{
		DataDir: cfg.DataDir, DisksDir: cfg.DisksDir, UpdateStatusFile: cfg.UpdateStatusFile, Version: Version, Log: log, Load: a.Sessions.ServerLoad,
		Sessions: func(ctx context.Context) (open, working int, err error) {
			all, err := a.Sessions.List(ctx, "")
			for _, s := range all {
				if s.State != core.SessionClosed {
					open++
				}
				if s.AtWork() {
					working++
				}
			}
			return open, working, err
		},
	})
	a.Disk.Name = a.Host.DiskName
	a.Trouble = trouble.New(trouble.Sources{Clusters: a.Deployments.Clusters, Backups: a.Backups.List, Disk: a.Disk.Status,
		Update: a.Host.Update, Project: a.Projects.Get}, a.Store, a.Bus, log)

	if a.API, err = api.New(cfg, api.Deps{
		Store:    a.Store,
		Projects: a.Projects,
		// With Delete added; see sessionsForAPI.
		Sessions:    sessionsForAPI{Manager: a.Sessions, store: a.Store, artifacts: a.AgentAPI},
		Accounts:    a.Accounts,
		Nodes:       a.Nodes,
		Inbox:       a.Inbox,
		Bus:         a.Bus,
		Static:      web.Handler(),
		Attachments: a.Attachments,
		Access:      a.Access,
		Guard:       a.Guard,
		Approvals:   a.Approval,
		Deployments: a.Deployments,
		Machines:    a.Deployments,
		Clusters:    a.Deployments,
		Server:      a.Host,
		// The *preview.Service itself: api asserts OpenURL, RevokeLogin,
		// Withdraw and HostAllowed on it, which a wrapper would hide.
		Previews: a.Previews,
		CheckoutStatus: func(ctx context.Context, projectID, checkoutID string) (any, error) {
			return a.Projects.CheckoutStatus(ctx, projectID, checkoutID)
		},
		SyncCheckout: func(ctx context.Context, projectID, checkoutID string) (any, error) {
			return a.Projects.SyncCheckout(ctx, projectID, checkoutID)
		},
		UpdateProject: func(ctx context.Context, id string, in core.UpdateProject) (core.Project, error) {
			p, err := a.Projects.Update(ctx, id, in)
			if err == nil && in.AITraces != nil {
				// A turn that runs would go on naming Galactus, or not.
				a.Sessions.RefreshIdentity()
			}
			return p, err
		},
		DeleteProject:        a.DeleteProject,
		ExportLook:           a.ExportLook,
		ExportProject:        a.ExportProject,
		ImportProject:        a.ImportProject,
		CodeStates:           a.Projects.CodeStates,
		LookBack:             a.Projects.LookBack,
		GoBack:               a.Projects.GoBack,
		SetRepository:        a.Projects.SetRepository,
		CreateRepository:     a.Projects.CreateRepository,
		Audiences:            a.Projects.Audiences,
		AudienceInstructions: a.Projects.AudienceInstructions,
		Audience:             a.Projects.AudienceByID,
		OpenPR:               a.Projects.OpenPRAs,
		Deliver:              a.Projects.Deliver,
		Deliveries:           a.Projects.Deliveries,
		AutoIdeas:            a.AutoIdeas,
		Onward:               a.Onward,
		Backups:              a.Backups,
		Disk:                 a.Disk,
		DiskRoom:             a.DiskRoom,
		Trouble:              a.Trouble,
		Checks: &api.Checks{
			Console: func() []core.DeliveryCheck { return a.Settings.Get().Checks },
			SetConsole: func(l []core.DeliveryCheck) error {
				return a.Settings.Update(func(v *settings.Values) { v.Checks = l })
			},
			Shared: a.Projects.SharedChecks, Repo: a.Projects.GlobalRepo, Outdated: a.Projects.GlobalOutdated, Project: a.Projects.Checks,
		},
		Rules: &api.Rules{
			Get: func() (text, repo string) { return a.Settings.Get().Rules, a.Projects.GlobalRepo() },
			Set: func(text, repo string) error {
				defer a.Sessions.RefreshInstructions()
				return a.Settings.Update(func(v *settings.Values) { v.Rules, v.RulesRepo = text, repo })
			},
			Fixed: cfg.GlobalConfigRepo != "", Check: a.Projects.CheckGlobalRepo, Problem: a.Projects.GlobalProblem,
		},
		Integrations: &api.Integrations{
			TokenSource: a.Settings.GitHubTokenSource,
			SetToken:    a.Settings.SetGitHubToken,
			CheckToken:  a.Projects.GitHubLogin,
			Identity: func() (owner, name, email string) {
				v := a.Settings.Get()
				return v.GitHubOwner, v.GitName, v.GitEmail
			},
			SetOwner: func(owner string) error {
				return a.Settings.Update(func(v *settings.Values) { v.GitHubOwner = owner })
			},
			SetGitIdentity: func(name, email string) error {
				defer a.Sessions.RefreshIdentity()
				return a.Settings.Update(func(v *settings.Values) { v.GitName, v.GitEmail = name, email })
			},
			Accounts:        a.Settings,
			Apps:            a.Projects,
			Users:           a.Settings,
			IdentityChanged: a.Sessions.RefreshIdentity,
			GalactusEmail:   func() string { return a.Settings.Get().GalactusEmail },
			SetGalactusEmail: func(email string) error {
				defer a.Sessions.RefreshIdentity()
				return a.Settings.Update(func(v *settings.Values) { v.GalactusEmail = email })
			},
		},
		ProjectIcon: func(ctx context.Context, projectID string) (api.ProjectIcon, error) {
			ic, err := a.Projects.Icon(ctx, projectID)
			return api.ProjectIcon{Data: ic.Data, ContentType: ic.ContentType, ETag: ic.ETag}, err
		},
		Artifacts: func(sessionID string) (any, error) {
			return a.AgentAPI.Artifacts(sessionID)
		},
		OpenArtifact: func(sessionID, name string) (io.ReadSeekCloser, error) {
			f, _, err := a.AgentAPI.OpenArtifact(sessionID, name)
			return f, err
		},
		Version: Version,
		Log:     log,
	}); err != nil {
		return fmt.Errorf("api: %w", err)
	}

	// Streams (SSE, terminals, previews, logs) set their own per-write
	// deadlines, so there is no WriteTimeout.
	a.webSrv = &http.Server{
		// Host routing first: nothing under the preview domain may reach the
		// UI and API handler, and /healthz must not shadow a path of a
		// previewed app.
		Handler:           a.untilClose(a.Previews.Route(a.healthz(a.API.Handler()))),
		ConnState:         a.webNew.track,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.With("listener", "web").Handler(), slog.LevelDebug),
	}
	a.nodeSrv = &http.Server{
		Handler:           a.Nodes.Handler(),
		ConnState:         a.nodeNew.track,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		// Failed handshakes of port scanners end up here; they are not
		// worth more than debug level.
		ErrorLog: slog.NewLogLogger(log.With("listener", "nodes").Handler(), slog.LevelDebug),
	}

	if path, ok := unixSocketPath(cfg.Listen); ok {
		if a.webLn, err = listenUnix(path); err != nil {
			return fmt.Errorf("listen %s (listen): %w", cfg.Listen, err)
		}
		a.webSocket = path
	} else if a.webLn, err = net.Listen("tcp", cfg.Listen); err != nil {
		return fmt.Errorf("listen %s (listen): %w", cfg.Listen, err)
	}
	// nodes.TLSConfig offers only http/1.1: the node WebSocket needs a
	// hijackable connection.
	if a.nodeLn, err = tls.Listen("tcp", cfg.NodeListen, a.Nodes.TLSConfig()); err != nil {
		return fmt.Errorf("listen %s (node_listen): %w", cfg.NodeListen, err)
	}
	close(a.built)
	if err := a.settleOwners(a.ctx); err != nil {
		return fmt.Errorf("owners of projects: %w", err)
	}
	a.Deployments.Begin()
	return nil
}

// readdress has the inbox look again at whom its questions are for after people
// or what they may do changed. Several changes at once are looked at once.
func (a *App) readdress() func() {
	wake := make(chan struct{}, 1)
	go func() {
		for {
			select {
			case <-a.ctx.Done():
				return
			case <-wake:
			}
			if err := a.Inbox.Readdress(a.ctx); err != nil && a.ctx.Err() == nil {
				a.log.Warn("the questions of somebody who cannot answer any more were not passed on", "err", err)
			}
		}
	}()
	return func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

// onBlock is what ends for a user the guard has just blocked: their logins,
// the sessions that work for them, and the jobs of those. A session may be
// judged before all of that exists, hence the wait.
func (a *App) onBlock() []func(context.Context, string) {
	after := func(f func(context.Context, string)) func(context.Context, string) {
		return func(ctx context.Context, userID string) {
			select {
			case <-a.built:
				f(ctx, userID)
			case <-a.ctx.Done():
			}
		}
	}
	return []func(context.Context, string){
		after(func(ctx context.Context, userID string) { a.API.EndLogins(ctx, userID) }),
		after(func(ctx context.Context, userID string) { a.Sessions.StopUser(ctx, userID) }),
		after(a.cancelJobs),
	}
}

// cancelJobs stops what the sessions of a user run on the fleet.
func (a *App) cancelJobs(ctx context.Context, userID string) {
	all, err := a.Store.ListSessions(ctx, "")
	if err != nil {
		a.log.Error("guard: the jobs of a blocked user could not be listed", "user", userID, "err", err)
		return
	}
	for _, s := range all {
		if a.Access.SessionActor(ctx, s.ID) != userID {
			continue
		}
		jobs, err := a.Nodes.Jobs(ctx, s.ID)
		if err != nil {
			a.log.Error("guard: the jobs of a blocked user could not be listed", "user", userID, "session", s.ID, "err", err)
		}
		for _, j := range jobs {
			if !j.EndedAt.IsZero() {
				continue
			}
			if err := a.Nodes.CancelJob(ctx, j.ID); err != nil && !errors.Is(err, core.ErrNotFound) && !errors.Is(err, core.ErrConflict) {
				a.log.Error("guard: a job of a blocked user could not be stopped", "user", userID, "job", j.ID, "err", err)
			}
		}
	}
}

// mayDrive is the API's rule for who may tell an agent what to do, for
// sessions that start on a user's behalf without a request of theirs: with
// the sandbox off only administrators may.
func (a *App) mayDrive(ctx context.Context, userID string) error {
	if userID == "" {
		return nil
	}
	u, err := a.Access.User(ctx, userID)
	if err == nil && !u.Active() {
		return errors.New("its user is blocked or disabled")
	}
	if a.cfg.Sandbox.Disabled && (err != nil || !u.Admin()) {
		return errors.New("the session sandbox is switched off, so agents only work on their own for administrators")
	}
	return nil
}

// deploymentsFor is what the project chat tells a user about deployments.
// As in the API, not everybody may see them.
func (a *App) deploymentsFor(ctx context.Context, userID, projectID string) ([]core.Deployment, error) {
	if userID != "" {
		if u, err := a.Access.User(ctx, userID); err != nil || !u.Can(access.ManageInstance) {
			return nil, err
		}
	}
	ds, err := a.Deployments.List(ctx, projectID, "", 5)
	if err != nil || len(ds) == 0 {
		return nil, err
	}
	clusters, err := a.Deployments.Clusters(ctx)
	if err != nil {
		return nil, err
	}
	for i := range ds {
		for _, c := range clusters {
			if c.ID == ds[i].ClusterID {
				ds[i].ClusterID = c.Name
			}
		}
	}
	return ds, nil
}

// deploying reports whether one of the sessions has a deployment under way.
func (a *App) deploying(ctx context.Context, projectID string, sessionIDs []string) (bool, error) {
	ds, err := a.Deployments.List(ctx, projectID, "", 0)
	return slices.ContainsFunc(ds, func(d core.Deployment) bool {
		switch d.State {
		case core.DeployPending, core.DeployBackingUp, core.DeployBuilding, core.DeployActivating:
			return slices.Contains(sessionIDs, d.SessionID)
		}
		return false
	}), err
}

// WebAddr is the address the web listener is bound to ("127.0.0.1:41873"),
// which differs from config.Listen when that names port 0. For a unix socket
// it is config.Listen as it is ("unix:/run/galactus/web.sock").
func (a *App) WebAddr() string {
	if a.webSocket != "" {
		return a.cfg.Listen
	}
	return a.webLn.Addr().String()
}

// NodeAddr is the address the mutual-TLS node listener is bound to.
func (a *App) NodeAddr() string { return a.nodeLn.Addr().String() }

// Run serves both listeners and runs the Discord bot and the maintenance
// loops. It blocks until ctx ends or Close is called (nil), or until a
// listener fails (its error). It does not shut anything down: call Close
// afterwards. Run may be called once.
func (a *App) Run(ctx context.Context) error {
	if !a.started.CompareAndSwap(false, true) {
		return errors.New("app: Run was already called")
	}
	a.mu.Lock()
	if a.closing.Load() {
		a.mu.Unlock()
		return errors.New("app: Run after Close")
	}
	// Background work ends with whichever comes first: the caller's context
	// or Close.
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	defer context.AfterFunc(a.ctx, stop)()

	errc := make(chan error, 2)
	go func() { errc <- serve("web", a.webSrv, a.webLn) }()
	go func() { errc <- serve("node", a.nodeSrv, a.nodeLn) }()

	a.bg.Add(1)
	go func() {
		defer a.bg.Done()
		if err := a.Discord.Run(runCtx); err != nil && !errors.Is(err, context.Canceled) {
			a.log.Error("discord bot stopped", "error", err)
		}
	}()
	a.bg.Add(1)
	go func() {
		defer a.bg.Done()
		a.AutoIdeas.Run(runCtx)
	}()
	a.bg.Add(1)
	go func() {
		defer a.bg.Done()
		a.Host.Run(runCtx)
	}()
	a.bg.Add(1)
	go func() {
		defer a.bg.Done()
		a.Disk.Run(runCtx)
	}()
	a.bg.Add(1)
	go func() {
		defer a.bg.Done()
		a.DiskRoom.Run(runCtx)
	}()
	if a.nixGarbage != nil {
		a.bg.Add(1)
		go func() {
			defer a.bg.Done()
			a.nixGarbage.Run(runCtx)
		}()
	}
	a.bg.Add(1)
	go func() {
		defer a.bg.Done()
		a.Trouble.Run(runCtx)
	}()
	a.bg.Add(1)
	go func() {
		defer a.bg.Done()
		a.Projects.Recover(runCtx)
	}()
	a.bg.Add(1)
	go func() {
		defer a.bg.Done()
		a.serverRequests(runCtx)
	}()
	a.startMaintenance(runCtx)

	a.ready.Store(true)
	a.log.Info("galactusd started", "version", Version, "web", a.WebAddr(), "nodes", a.NodeAddr(),
		"public_url", a.cfg.PublicURL, "data_dir", a.cfg.DataDir)
	if err := sdNotify("READY=1"); err != nil {
		a.log.Warn("systemd readiness notification failed", "error", err)
	}
	a.mu.Unlock()

	select {
	case <-runCtx.Done():
		return nil
	case err := <-errc:
		// nil here means a server was closed, which only Close does.
		return err
	}
}

func serve(name string, s *http.Server, ln net.Listener) error {
	if err := s.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("%s listener: %w", name, err)
	}
	return nil
}

// Close shuts down in dependency order: sessions first so that no agent
// process outlives the daemon, then deployments, the API and its listener,
// the nodes, and the store last. ctx bounds the waiting parts; when it ends,
// what is left is cut off rather than waited for. Close is safe to call more
// than once and on a partly constructed App; later calls return the first
// result.
func (a *App) Close(ctx context.Context) error {
	a.closeOnce.Do(func() { a.closeErr = a.close(ctx) })
	return a.closeErr
}

func (a *App) close(ctx context.Context) error {
	a.mu.Lock()
	a.closing.Store(true)
	a.mu.Unlock()
	// A start that failed in New is not a shutdown: systemd was never told
	// READY and the caller reports the error.
	if a.ready.Swap(false) {
		if err := sdNotify("STOPPING=1"); err != nil {
			a.log.Warn("systemd stop notification failed", "error", err)
		}
		a.log.Info("shutting down")
	}
	// Maintenance and the Discord bot stop taking new work now; they are
	// waited for below, before the store closes.
	a.cancel()

	var errs []error
	step := func(name string, fn func() error) {
		start := time.Now()
		if err := fn(); err != nil {
			a.log.Error("shutdown: "+name, "error", err)
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			return
		}
		a.log.Debug("shutdown: "+name+" done", "took", time.Since(start).Round(time.Millisecond))
	}

	if a.AgentAPI != nil {
		a.AgentAPI.Stopping()
	}
	if a.API != nil {
		a.API.Stopping()
	}
	if a.Sessions != nil {
		// Sessions get most of the budget but not all of it, so the steps
		// after them still run inside the bound when an agent is slow to die.
		sctx, done := reserve(ctx, 3*time.Second)
		step("sessions", func() error { return a.Sessions.Shutdown(sctx) })
		done()
	}
	if a.AgentAPI != nil {
		// After the sessions: each session closes its own socket, this only
		// ends the bus subscription.
		step("agent api", a.AgentAPI.Close)
	}
	if a.Deployments != nil {
		step("deployments", a.Deployments.Close)
	}
	// API and previews end their long-lived streams themselves; without that
	// http.Server.Shutdown would wait for every open SSE stream.
	if a.API != nil {
		step("api", a.API.Close)
	}
	if a.Previews != nil {
		step("previews", a.Previews.Close)
	}
	step("web listener", func() error { return a.shutdownServer(ctx, "web", a.webSrv, a.webLn, &a.webNew) })
	if a.webSocket != "" {
		// The listener unlinks it on close; this covers a socket whose
		// listener was replaced or never closed cleanly.
		if err := os.Remove(a.webSocket); err != nil && !errors.Is(err, os.ErrNotExist) {
			a.log.Warn("shutdown: removing the web socket", "error", err)
		}
	}
	if a.Nodes != nil {
		step("nodes", a.Nodes.Close)
	}
	step("node listener", func() error { return a.shutdownServer(ctx, "node", a.nodeSrv, a.nodeLn, &a.nodeNew) })

	step("background loops", func() error { return waitGroup(ctx, &a.bg) })
	if a.Accounts != nil {
		a.Accounts.Close()
	}
	if a.Store != nil {
		step("store", a.Store.Close)
	}
	return errors.Join(errs...)
}

// reserve returns ctx with its deadline moved forward by keep, when there is
// a deadline with more than twice that left.
func reserve(ctx context.Context, keep time.Duration) (context.Context, context.CancelFunc) {
	dl, ok := ctx.Deadline()
	if !ok || time.Until(dl) < 2*keep {
		return context.WithCancel(ctx)
	}
	return context.WithDeadline(ctx, dl.Add(-keep))
}

// unusedConns holds the connections of a server on which no request has
// arrived yet. Browsers open such connections ahead of need, and
// http.Server.Shutdown waits five seconds for each before it gives up on it,
// which would make every shutdown take that long.
type unusedConns struct {
	mu    sync.Mutex
	conns map[net.Conn]struct{}
}

func (u *unusedConns) track(c net.Conn, state http.ConnState) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if state == http.StateNew {
		if u.conns == nil {
			u.conns = map[net.Conn]struct{}{}
		}
		u.conns[c] = struct{}{}
		return
	}
	delete(u.conns, c)
}

func (u *unusedConns) closeAll() {
	u.mu.Lock()
	defer u.mu.Unlock()
	for c := range u.conns {
		c.Close()
	}
}

// shutdownServer stops accepting, gives requests in flight a moment and then
// cuts off what is left. The listener is closed separately because a server
// that never served (New failed, or Run was never called) does not own it.
func (a *App) shutdownServer(ctx context.Context, name string, srv *http.Server, ln net.Listener, unused *unusedConns) error {
	if ln != nil {
		defer ln.Close()
	}
	if srv == nil {
		return nil
	}
	ctx, done := context.WithTimeout(ctx, 5*time.Second)
	defer done()
	result := make(chan error, 1)
	go func() { result <- srv.Shutdown(ctx) }()
	// Shutdown closes the listener first. A connection that was accepted
	// just before that shows up a moment later, hence the second sweep.
	unused.closeAll()
	sweep := time.AfterFunc(200*time.Millisecond, unused.closeAll)
	defer sweep.Stop()
	if err := <-result; err != nil && ctx.Err() != nil {
		// Long-lived streams end with their services, which were closed
		// before this; whatever is still open gets no more time.
		a.log.Warn("shutdown: cutting off requests that did not finish", "listener", name, "error", err)
		return srv.Close()
	}
	return nil
}

func waitGroup(ctx context.Context, wg *sync.WaitGroup) error {
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("still running: %w", ctx.Err())
	}
}

// prepareDataDir creates the data directory and makes it private. It holds
// the node CA key, deploy SSH keys, agent logins and passkeys, so nobody but
// the service user may even list it.
func prepareDataDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("data_dir: %w", err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("data_dir: %w", err)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("data_dir %s has mode %04o and cannot be made private (run: chmod 700 %s): %w",
				dir, fi.Mode().Perm(), dir, err)
		}
	}
	if err := probeWritable(dir); err != nil {
		return fmt.Errorf("data_dir %s is not writable for this user: %w", dir, err)
	}
	return nil
}

// sessionsForAPI is the session manager as the API sees it. The API deletes
// a closed session through an optional Delete method and otherwise only
// removes the store row, which would leave the session's artifacts on disk
// for good: nothing else knows that the session is gone. Every other method,
// including the optional ones the API finds by type assertion, is the
// manager's own.
type sessionsForAPI struct {
	*session.Manager
	store     core.Store
	artifacts interface{ DeleteArtifacts(sessionID string) error }
}

func (s sessionsForAPI) Delete(ctx context.Context, sessionID string) error {
	// Should the manager grow its own Delete, it knows more about what a
	// session owns than this does.
	if d, ok := any(s.Manager).(interface {
		Delete(ctx context.Context, sessionID string) error
	}); ok {
		if err := d.Delete(ctx, sessionID); err != nil {
			return err
		}
	} else if err := s.store.DeleteSession(ctx, sessionID); err != nil {
		return err
	}
	if err := s.artifacts.DeleteArtifacts(sessionID); err != nil {
		return fmt.Errorf("session deleted, but its artifacts could not be removed: %w", err)
	}
	return nil
}
