// Package backup sets up and watches the backups of an installation: of
// Galactus itself (its data directory) and of the data of projects. Each has a
// repository of its own, because the servers of the clusters hold the
// credentials of the second one (decision D21).
//
// A backup is set in the NixOS configuration or in the console, never both:
// what the configuration sets is only shown here.
//
// Project data is saved by the servers themselves (internal/deploy), which
// this package hands the settings. The state is saved by a small root service,
// which is the other half of this package (runner.go, files.go).
package backup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
)

// Projects makes the backups of project data (*deploy.Service).
type Projects interface {
	// BackupItems is what is backed up, as last seen. It has a newer look in
	// the background.
	BackupItems(ctx context.Context) ([]core.BackupItem, error)
	// BackupSettingsChanged tells the servers about new settings.
	BackupSettingsChanged()
	// TestBackup opens the repository from the servers; false when there is
	// none that could.
	TestBackup(ctx context.Context, r core.BackupRepository) (said string, tested bool, err error)
	// BackupAll begins a backup of everything.
	BackupAll() error
	BackingUpAll() bool
}

type Service struct {
	cfg      config.Config
	projects Projects
	log      *slog.Logger

	// answerIn is how long the root service may take to answer.
	answerIn time.Duration
	// allowLocal: a directory may be the repository (tests).
	allowLocal bool

	mu sync.Mutex // orders changes
}

var _ core.BackupSettings = (*Service)(nil)

// projectFile is what the console set for the data of projects.
type projectFile struct {
	Repository string            `json:"repository"`
	Password   string            `json:"password"`
	Env        map[string]string `json:"env"`
	Schedule   string            `json:"schedule"`
	Enabled    bool              `json:"enabled"`
	Version    string            `json:"version"`
}

func New(cfg config.Config, log *slog.Logger) (*Service, error) {
	s := &Service{cfg: cfg, log: log, answerIn: 20 * time.Second}
	dir := requestsDir(cfg.DataDir)
	for _, d := range []string{dir, filepath.Dir(s.projectPath())} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, fmt.Errorf("backup: %w", err)
		}
	}
	// The root service deletes requests by the right of our group, instead of
	// one over all files. Nobody else gets as far as this directory.
	if err := os.Chmod(dir, 0o770); err != nil {
		return nil, fmt.Errorf("backup: %w", err)
	}
	// Nobody waits any more for the answer to what an earlier galactusd asked.
	old, _ := filepath.Glob(filepath.Join(dir, "*"))
	for _, f := range old {
		os.Remove(f)
	}
	return s, nil
}

// UseProjects is called once, before the service is used.
func (s *Service) UseProjects(p Projects) { s.projects = p }

func (s *Service) projectPath() string {
	return filepath.Join(s.cfg.DataDir, "settings", "backup-projects.json")
}

func (s *Service) projectFile() (projectFile, error) {
	var f projectFile
	err := readJSON(s.projectPath(), &f)
	if errors.Is(err, os.ErrNotExist) {
		return projectFile{}, nil
	}
	if a := resticAddress(f.Repository); a != f.Repository {
		// Saved by an earlier version. The servers have to get it anew.
		f.Repository, f.Version = a, f.Version+"-address"
	}
	return f, err
}

// ErrNone: no repository is set up.
var ErrNone = errors.New("no backup repository is configured (Settings > Backups, or backup_production.repository)")

// ProjectRepository is where the data of projects goes.
func (s *Service) ProjectRepository() (core.BackupRepository, error) {
	if s.cfg.BackupProduction.Repository != "" {
		return FromConfig(s.cfg.BackupProduction)
	}
	f, err := s.projectFile()
	if err != nil {
		return core.BackupRepository{}, fmt.Errorf("the backup settings cannot be read: %w", err)
	}
	if f.Repository == "" {
		return core.BackupRepository{}, ErrNone
	}
	// The configuration may have got the same repository since.
	if st := s.stateRepository(); st != "" && overlap(f.Repository, st) {
		return core.BackupRepository{}, errSame(core.BackupOfState)
	}
	return core.BackupRepository{Repository: f.Repository, Password: f.Password, Env: envList(f.Env), Schedule: f.Schedule, Enabled: f.Enabled, Version: f.Version}, nil
}

func errSame(other core.BackupKind) error {
	name := "Galactus itself"
	if other == core.BackupOfProjects {
		name = "project data"
	}
	return fmt.Errorf("%w: the backup of %s uses this repository, or one inside it. Each needs its own: the servers of the clusters hold the credentials of the one for project data, and must not reach the keys and logins of this installation", core.ErrConflict, name)
}

// stateRepository is the address used for the state, "" when there is none.
func (s *Service) stateRepository() string {
	if s.cfg.StateBackup.Repository != "" {
		return s.cfg.StateBackup.Repository
	}
	if s.cfg.StateBackup.Dir == "" {
		return ""
	}
	st, _ := readStatus(s.cfg.StateBackup.Dir)
	return st.Repository
}

const noRootService = "this installation has no root service for it. It comes with the NixOS module; elsewhere, back up the data directory yourself"

func (s *Service) List(ctx context.Context) ([]core.BackupSetting, error) {
	state, err := s.stateSetting()
	if err != nil {
		return nil, err
	}
	projects, err := s.projectSetting(ctx)
	if err != nil {
		return nil, err
	}
	return []core.BackupSetting{state, projects}, nil
}

func (s *Service) stateSetting() (core.BackupSetting, error) {
	out := core.BackupSetting{Kind: core.BackupOfState, Source: core.BackupFromNowhere, Keys: []string{}, Items: []core.BackupItem{}}
	dir := s.cfg.StateBackup.Dir
	configured := s.cfg.StateBackup.Repository != ""
	if dir == "" && !configured {
		out.Unavailable = noRootService
		return out, nil
	}
	var st stateStatus
	if dir != "" {
		var err error
		if st, err = readStatus(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
			return out, fmt.Errorf("the status of the backup cannot be read: %w", err)
		}
	}
	if configured {
		out.Source, out.SetIn = core.BackupFromConfig, "services.galactus.stateBackup"
		out.Repository, out.Schedule = hidePassword(s.cfg.StateBackup.Repository), s.cfg.StateBackup.Schedule
		out.Enabled, out.PasswordSet, out.RecoveryConfirmed = true, true, true
	} else if st.Configured {
		out.Source = core.BackupFromConsole
		out.Repository, out.Schedule, out.Keys = st.Repository, st.Schedule, append(out.Keys, st.Keys...)
		out.Enabled, out.PasswordSet, out.RecoveryConfirmed = st.Enabled, true, st.Confirmed
	} else {
		return out, nil
	}
	out.LastSuccess, out.LastError, out.Warning, out.Running = st.LastSuccess, st.LastError, st.Warning, !st.Running.IsZero()
	out.Trial = st.Trial
	out.Overdue = out.Enabled && out.RecoveryConfirmed && !out.Running && overdue(out.Schedule, st.LastSuccess, st.Since, time.Now())
	return out, nil
}

func (s *Service) projectSetting(ctx context.Context) (core.BackupSetting, error) {
	out := core.BackupSetting{Kind: core.BackupOfProjects, Source: core.BackupFromNowhere, Keys: []string{}, Items: []core.BackupItem{}, RecoveryConfirmed: true}
	r, err := s.ProjectRepository()
	if b := s.cfg.BackupProduction; b.Repository != "" {
		out.Source, out.SetIn = core.BackupFromConfig, "services.galactus.backup.production"
		out.Repository, out.Schedule, out.Enabled, out.PasswordSet = hidePassword(b.Repository), b.Schedule, true, true
	} else {
		f, ferr := s.projectFile()
		if ferr != nil {
			return out, ferr
		}
		if f.Repository != "" {
			out.Source = core.BackupFromConsole
			out.Repository, out.Schedule, out.Enabled, out.PasswordSet = f.Repository, f.Schedule, f.Enabled, true
			out.Keys = append(out.Keys, slices.Sorted(maps.Keys(f.Env))...)
		}
	}
	if err != nil && !errors.Is(err, ErrNone) {
		out.Problem = err.Error()
	}
	for _, kv := range r.Env {
		if out.Source == core.BackupFromConfig {
			out.Keys = append(out.Keys, kv[0])
		}
	}
	items, err := s.projects.BackupItems(ctx)
	if err != nil {
		return out, err
	}
	out.Running = s.projects.BackingUpAll()
	for i, it := range items {
		it.Overdue = out.Enabled && overdue(out.Schedule, it.LastSuccess, it.Since, time.Now())
		out.Overdue = out.Overdue || it.Overdue
		// As good as the worst of them.
		if i == 0 || it.LastSuccess.Before(out.LastSuccess) {
			out.LastSuccess = it.LastSuccess
		}
		if it.LastError != "" && out.LastError == "" {
			out.LastError = it.Name + ": " + it.LastError
		}
		if it.Warning != "" && out.Warning == "" {
			out.Warning = it.Name + ": " + it.Warning
		}
		out.Items = append(out.Items, it)
	}
	return out, nil
}

func (s *Service) Summary(ctx context.Context) map[core.BackupKind]core.BackupSummary {
	out := map[core.BackupKind]core.BackupSummary{}
	for _, k := range core.BackupKinds {
		var b core.BackupSetting
		var err error
		if k == core.BackupOfState {
			b, err = s.stateSetting()
		} else {
			b, err = s.projectSetting(ctx)
		}
		on := b.Enabled && b.RecoveryConfirmed && b.Problem == ""
		// A typed password that is wrong says nothing about the backup.
		useless := b.Trial != nil && b.Trial.Error != "" && !b.Trial.Unfinished && !b.Trial.OwnPassword
		out[k] = core.BackupSummary{On: on, Attention: err != nil || b.Problem != "" || b.Enabled && (!b.RecoveryConfirmed || b.Overdue || b.LastError != "" || useless)}
	}
	return out
}

func (s *Service) fromConfig(kind core.BackupKind) error {
	set := s.cfg.StateBackup.Repository
	name := "services.galactus.stateBackup"
	switch kind {
	case core.BackupOfState:
		if set == "" && s.cfg.StateBackup.Dir == "" {
			return fmt.Errorf("%w: %s", core.ErrConflict, noRootService)
		}
	case core.BackupOfProjects:
		set, name = s.cfg.BackupProduction.Repository, "services.galactus.backup.production"
	default:
		return fmt.Errorf("backup %q: %w", kind, core.ErrNotFound)
	}
	if set != "" {
		return fmt.Errorf("%w: this backup is set in the NixOS configuration of the server (%s)", core.ErrConflict, name)
	}
	return nil
}

func (s *Service) Configure(ctx context.Context, kind core.BackupKind, c core.BackupChange) (password string, warnings []string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.fromConfig(kind); err != nil {
		return "", nil, err
	}
	repo, err := checkRepository(c.Repository, s.allowLocal)
	if err != nil {
		return "", nil, err
	}
	if _, err := parseSchedule(c.Schedule); err != nil {
		return "", nil, err
	}
	if strings.TrimSpace(c.Schedule) == "" {
		c.Schedule = "daily"
	}
	if err := checkPassword(c.Password); err != nil {
		return "", nil, err
	}
	if c.Env, err = checkEnv(repo.scheme, c.Env); err != nil {
		return "", nil, err
	}
	c.Repository, c.Schedule = resticAddress(c.Repository), strings.TrimSpace(c.Schedule)

	own, err := s.projectFile()
	if err != nil {
		return "", nil, err
	}
	other, otherKind, isSet := s.stateRepository(), core.BackupOfState, own.Password != ""
	if kind == core.BackupOfState {
		st, _ := readStatus(s.cfg.StateBackup.Dir)
		other, otherKind, isSet = own.Repository, core.BackupOfProjects, st.Configured
		if s.cfg.BackupProduction.Repository != "" {
			other = s.cfg.BackupProduction.Repository
		}
	}
	if other != "" && overlap(c.Repository, other) {
		return "", nil, errSame(otherKind)
	}
	password = c.Password
	if c.NewPassword || password == "" && !isSet {
		password = makePassword()
	}

	if kind == core.BackupOfState {
		warnings = s.sharedWith(password, c.Env)
		_, err = s.ask(ctx, request{Op: opConfigure, Repository: c.Repository, Schedule: c.Schedule, Enabled: c.Enabled,
			Password: password, Env: c.Env, ReplaceEnv: c.Env != nil && len(c.Env) > 0}, s.answerIn)
		return password, warnings, err
	}
	next := projectFile{Repository: c.Repository, Password: own.Password, Env: own.Env, Schedule: c.Schedule, Enabled: c.Enabled, Version: core.NewID()}
	if password != "" {
		next.Password = password
	}
	if len(c.Env) > 0 {
		next.Env = c.Env
	} else if next.Env, err = checkEnv(repo.scheme, own.Env); err != nil {
		return "", nil, err
	}
	if err := writeJSON(s.projectPath(), next, 0o600, -1); err != nil {
		return "", nil, fmt.Errorf("saving the backup settings: %w", err)
	}
	s.projects.BackupSettingsChanged()
	return password, nil, nil
}

// sharedWith warns when the state gets credentials that the servers of the
// clusters hold as well. That is only known at the moment they are entered.
func (s *Service) sharedWith(password string, env map[string]string) []string {
	r, err := s.ProjectRepository()
	if err != nil {
		return nil
	}
	var out []string
	if password != "" && password == r.Password {
		out = append(out, "This is also the password of the backup of project data, which the servers of the clusters know.")
	}
	for _, kv := range r.Env {
		if len(kv[1]) >= 8 && env[kv[0]] == kv[1] && !strings.HasSuffix(kv[0], "_REGION") {
			out = append(out, "The access keys are those of the backup of project data. The servers of the clusters have them too and can delete this backup: use keys that only reach this repository.")
			break
		}
	}
	return out
}

func (s *Service) Confirm(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.fromConfig(core.BackupOfState); err != nil {
		return err
	}
	if _, err := s.ask(ctx, request{Op: opConfirm}, s.answerIn); err != nil {
		return err
	}
	if st, err := readStatus(s.cfg.StateBackup.Dir); err != nil || !st.Enabled {
		return err
	}
	_, err := s.ask(ctx, request{Op: opRun}, s.answerIn)
	return err
}

func (s *Service) Remove(ctx context.Context, kind core.BackupKind) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.fromConfig(kind); err != nil {
		return err
	}
	if kind == core.BackupOfState {
		_, err := s.ask(ctx, request{Op: opRemove}, s.answerIn)
		return err
	}
	if err := os.Remove(s.projectPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	s.projects.BackupSettingsChanged()
	return nil
}

func (s *Service) Test(ctx context.Context, kind core.BackupKind) (string, error) {
	if kind == core.BackupOfState {
		if s.cfg.StateBackup.Dir == "" {
			return "", errors.New(noRootService)
		}
		return s.ask(ctx, request{Op: opTest}, testTimeout+s.answerIn)
	}
	r, err := s.ProjectRepository()
	if err != nil {
		return "", err
	}
	said, tested, err := s.projects.TestBackup(ctx, r)
	if tested || err != nil {
		return said, err
	}
	if p, err := parseRepository(r.Repository); err == nil && (p.scheme == "sftp" || p.scheme == "local") {
		return "", errors.New("this storage is reached from the servers of the clusters, with their own SSH keys, and there is no server yet that could try it")
	}
	said, err = testRepository(ctx, r, filepath.Join(s.cfg.DataDir, ".cache", "restic"))
	if err == nil {
		said += " Tried from this server; the servers of the clusters have to reach it too."
	}
	return said, err
}

func (s *Service) Run(ctx context.Context, kind core.BackupKind) error {
	if kind == core.BackupOfState {
		if s.cfg.StateBackup.Dir == "" {
			return errors.New(noRootService)
		}
		_, err := s.ask(ctx, request{Op: opRun}, s.answerIn)
		return err
	}
	if _, err := s.ProjectRepository(); err != nil {
		return err
	}
	return s.projects.BackupAll()
}

func (s *Service) TryRestore(ctx context.Context, password string) error {
	b, err := s.stateSetting()
	if err != nil {
		return err
	}
	if b.Source == core.BackupFromNowhere || s.cfg.StateBackup.Dir == "" {
		return fmt.Errorf("%w: %s", core.ErrConflict, cmp.Or(b.Unavailable, "the backup of Galactus itself is not set up"))
	}
	if err := checkPassword(password); err != nil {
		return err
	}
	_, err = s.ask(ctx, request{Op: opTry, Password: password}, s.answerIn)
	return err
}

// ask hands a request to the root service and waits for its answer.
func (s *Service) ask(ctx context.Context, q request, wait time.Duration) (string, error) {
	dir := s.cfg.StateBackup.Dir
	if dir == "" {
		return "", errors.New(noRootService)
	}
	id := core.NewID()
	path := filepath.Join(requestsDir(s.cfg.DataDir), id+".json")
	if err := writeJSON(path, q, 0o600, -1); err != nil {
		return "", fmt.Errorf("asking the root service: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for {
		if st, err := readStatus(dir); err == nil {
			if res, ok := st.Results[id]; ok {
				if res.Error != "" {
					return "", fmt.Errorf("%w: %s", core.ErrConflict, res.Error)
				}
				return res.Message, nil
			}
		}
		select {
		case <-ctx.Done():
			// It may hold a password.
			if os.Remove(path) == nil {
				return "", errors.New("the root service for this backup does not answer; see systemctl status galactus-state-backup.path galactus-state-backup.service on the server")
			}
			return "", errors.New("the root service for this backup took the request, but has not answered yet; look again in a moment")
		case <-time.After(runnerPoll / 2):
		}
	}
}
