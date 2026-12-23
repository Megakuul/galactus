// deploy-vmtest drives internal/deploy from the command line for the NixOS
// VM tests (nix/tests/deploy.nix and cluster.nix). It is not part of the product: galactusd
// wires the same service to the real store and project packages. Here the
// store is a JSON file and the only project is "demo", whose repository is
// <data>/projects/demo/repo.git.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/deploy"
)

const projectID = "demo"

// watcher calls f once when text has passed through it.
type watcher struct {
	w    io.Writer
	text string
	seen string
	f    func()
}

func (w *watcher) Write(p []byte) (int, error) {
	if w.f != nil {
		if w.seen += string(p); strings.Contains(w.seen, w.text) {
			w.f()
			w.f = nil
		}
	}
	return w.w.Write(p)
}

// fileKV is the KV part of core.Store in one JSON file. Nothing else of the
// store is used by internal/deploy.
type fileKV struct {
	core.Store
	mu   sync.Mutex
	path string
	m    map[string]map[string][]byte
}

func openKV(path string) (*fileKV, error) {
	k := &fileKV{path: path, m: map[string]map[string][]byte{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return k, nil
	}
	if err != nil {
		return nil, err
	}
	return k, json.Unmarshal(b, &k.m)
}

func (k *fileKV) flush() error {
	b, err := json.Marshal(k.m)
	if err != nil {
		return err
	}
	if err := os.WriteFile(k.path+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(k.path+".tmp", k.path)
}

func (k *fileKV) KVGet(_ context.Context, ns, key string) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	v, ok := k.m[ns][key]
	if !ok {
		return nil, fmt.Errorf("%s/%s: %w", ns, key, core.ErrNotFound)
	}
	return v, nil
}

func (k *fileKV) KVPut(_ context.Context, ns, key string, value []byte) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.m[ns] == nil {
		k.m[ns] = map[string][]byte{}
	}
	k.m[ns][key] = value
	return k.flush()
}

func (k *fileKV) KVDelete(_ context.Context, ns, key string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.m[ns], key)
	return k.flush()
}

func (k *fileKV) KVList(_ context.Context, ns string) (map[string][]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := map[string][]byte{}
	for key, v := range k.m[ns] {
		out[key] = v
	}
	return out, nil
}

type oneProject struct {
	core.Projects
	repo string
}

func (oneProject) Get(_ context.Context, id string) (core.Project, error) {
	if id != projectID {
		return core.Project{}, core.ErrNotFound
	}
	return core.Project{ID: projectID, Slug: projectID, Name: projectID, DefaultBranch: "main"}, nil
}

type noBus struct{}

func (noBus) Publish(string, any)                               {}
func (noBus) Subscribe(...string) (<-chan core.Message, func()) { return nil, func() {} }

func printJSON(v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(string(b))
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "deploy-vmtest:", err)
		os.Exit(1)
	}
}

func run() error {
	data := flag.String("data", "/var/lib/galactus", "data directory")
	repo := flag.String("backup-repo", "", "restic repository for test targets")
	prodRepo := flag.String("prod-backup-repo", "", "restic repository for production targets")
	prodPwFile := flag.String("prod-backup-password-file", "", "password file of the production repository")
	pwFile := flag.String("backup-password-file", "", "password file of the test repository")
	schedule := flag.String("backup-schedule", "", "OnCalendar expression for scheduled backups")
	session := flag.String("session", "", "act as this agent session")
	ref := flag.String("ref", "", "commit to deploy")
	skipBackup := flag.Bool("skip-backup", false, "skip the backup before a production deploy")
	cancelOn := flag.String("cancel-on", "", "cancel the deployment when its log contains this")
	flag.Parse()
	args := flag.Args()
	if len(args) == 0 {
		return errors.New("usage: deploy-vmtest [flags] keygen|target|kind|check|deploy|rollback|exec|backup|snapshots|restore|status|audit|list|join|cluster|move|drain|watch ...")
	}
	arg := func(i int) string {
		if len(args) > i {
			return args[i]
		}
		return ""
	}
	if err := os.MkdirAll(*data, 0o700); err != nil {
		return err
	}
	kv, err := openKV(filepath.Join(*data, "kv.json"))
	if err != nil {
		return err
	}
	cfg := config.Default()
	cfg.DataDir = *data
	cfg.Backup = config.Backup{Repository: *repo, PasswordFile: *pwFile, Schedule: *schedule}
	cfg.BackupProduction = config.Backup{Repository: *prodRepo, PasswordFile: *prodPwFile, Schedule: *schedule}
	svc, err := deploy.New(cfg, kv, oneProject{repo: filepath.Join(*data, "projects", projectID, "repo.git")}, nil, noBus{})
	if err != nil {
		return err
	}
	defer svc.Close()
	ctx := context.Background()

	// follow prints the deployment's log and reports its final state.
	follow := func(d core.Deployment, want core.DeploymentState) error {
		var log io.Writer = os.Stderr
		if *cancelOn != "" {
			log = &watcher{w: log, text: *cancelOn, f: func() {
				if _, err := svc.Cancel(ctx, d.ID); err != nil {
					fmt.Fprintln(os.Stderr, "cancel:", err)
				}
			}}
		}
		if err := svc.Logs(ctx, d.ID, log, true); err != nil {
			return err
		}
		d, err := svc.Get(ctx, d.ID)
		if err != nil {
			return err
		}
		printJSON(d)
		if d.State != want {
			return fmt.Errorf("deployment ended %s: %s", d.State, d.Error)
		}
		return nil
	}

	// service finds a service of the cluster by its name.
	service := func(name string) (core.ClusterService, error) {
		v, err := svc.ClusterState(ctx)
		if err != nil {
			return core.ClusterService{}, err
		}
		for _, s := range v.Services {
			if s.Name == name {
				return s, nil
			}
		}
		return core.ClusterService{}, fmt.Errorf("no service %q", name)
	}
	machine := func(name string) (string, error) {
		v, err := svc.ClusterState(ctx)
		for _, m := range v.Machines {
			if m.Name == name {
				return m.ID, nil
			}
		}
		return "", fmt.Errorf("no machine %q (%v)", name, err)
	}
	// settled waits until the service is on a machine that ok accepts.
	settled := func(name string, ok func(machineID string) bool, wait time.Duration) error {
		for end := time.Now().Add(wait); time.Now().Before(end); time.Sleep(time.Second) {
			s, err := service(name)
			if err != nil {
				return err
			}
			if s.MoveError != "" {
				return fmt.Errorf("moving %s: %s", name, s.MoveError)
			}
			if !s.Moving && ok(s.MachineID) {
				return nil
			}
		}
		return fmt.Errorf("%s did not move within %s", name, wait)
	}

	switch args[0] {
	case "join": // join NAME HOST: a machine of the cluster
		keys, err := svc.ListKeys(ctx)
		if err != nil || len(keys) == 0 {
			return fmt.Errorf("no key: run keygen first (%v)", err)
		}
		m, err := svc.JoinCluster(ctx, core.ClusterJoin{Name: arg(1), MachineLogin: core.MachineLogin{Host: arg(2), KeyID: keys[0].ID}})
		if err != nil {
			return err
		}
		printJSON(m)
	case "cluster":
		v, err := svc.ClusterState(ctx)
		if err != nil {
			return err
		}
		printJSON(v)
	case "move": // move SERVICE MACHINE [backup]
		s, err := service(arg(1))
		if err != nil {
			return err
		}
		to, err := machine(arg(2))
		if err != nil {
			return err
		}
		req := core.MoveRequest{MachineID: to, FromBackup: arg(3) == "backup"}
		err = svc.MoveService(ctx, s.ID, req)
		// This process has just started: whether a machine is gone shows
		// after its first look at them.
		for end := time.Now().Add(time.Minute); req.FromBackup && errors.Is(err, core.ErrConflict) && time.Now().Before(end); err = svc.MoveService(ctx, s.ID, req) {
			time.Sleep(time.Second)
		}
		if err != nil {
			return err
		}
		return settled(arg(1), func(id string) bool { return id == to }, 5*time.Minute)
	case "drain": // drain MACHINE SERVICE: until SERVICE has left
		from, err := machine(arg(1))
		if err != nil {
			return err
		}
		if err := svc.DrainMachine(ctx, from, true); err != nil {
			return err
		}
		return settled(arg(2), func(id string) bool { return id != from }, 5*time.Minute)
	case "watch": // watch SERVICE: until it left its machine by itself
		s, err := service(arg(1))
		if err != nil {
			return err
		}
		return settled(arg(1), func(id string) bool { return id != s.MachineID }, 10*time.Minute)
	case "keygen":
		k, err := svc.GenerateKey(ctx, arg(1))
		if err != nil {
			return err
		}
		fmt.Println(k.PublicKey)
	case "target": // target NAME KIND HOST [USER]
		keys, err := svc.ListKeys(ctx)
		if err != nil || len(keys) == 0 {
			return fmt.Errorf("no key: run keygen first (%v)", err)
		}
		t, err := svc.PutTarget(ctx, core.DeployTarget{Name: arg(1), Kind: core.TargetKind(arg(2)), Host: arg(3), User: arg(4), KeyID: keys[0].ID})
		if err != nil {
			return err
		}
		printJSON(t)
	case "kind": // kind NAME KIND: change an existing target's kind
		t, err := svc.GetTarget(ctx, arg(1))
		if err != nil {
			return err
		}
		t.Kind = core.TargetKind(arg(2))
		if t, err = svc.PutTarget(ctx, t); err != nil {
			return err
		}
		printJSON(t)
	case "check":
		info, err := svc.CheckTarget(ctx, arg(1))
		printJSON(info)
		if err != nil {
			return err
		}
		if !info.Reachable || info.Error != "" {
			return fmt.Errorf("target not usable: %s", info.Error)
		}
	case "deploy":
		d, err := svc.Deploy(ctx, core.DeployRequest{ProjectID: projectID, SessionID: *session, Target: arg(1), Ref: *ref, SkipBackup: *skipBackup})
		if err != nil {
			return err
		}
		return follow(d, core.DeployLive)
	case "rollback":
		t, err := svc.GetTarget(ctx, arg(1))
		if err != nil {
			return err
		}
		d, err := svc.Rollback(ctx, projectID, t.ID, *session)
		if err != nil {
			return err
		}
		return follow(d, core.DeployRolledBack)
	case "exec":
		t, err := svc.GetTarget(ctx, arg(1))
		if err != nil {
			return err
		}
		argv := args[2:]
		if len(argv) > 0 && argv[0] == "--" {
			argv = argv[1:]
		}
		code, err := svc.Exec(ctx, t.ID, *session, argv, os.Stdin, os.Stdout, os.Stderr)
		if err != nil {
			return err
		}
		if code != 0 {
			svc.Close()
			os.Exit(code)
		}
	case "backup":
		t, err := svc.GetTarget(ctx, arg(1))
		if err != nil {
			return err
		}
		s, err := svc.Backup(ctx, projectID, t.ID, *session)
		if err != nil {
			return err
		}
		printJSON(s)
	case "snapshots":
		t, err := svc.GetTarget(ctx, arg(1))
		if err != nil {
			return err
		}
		l, err := svc.Snapshots(ctx, projectID, t.ID)
		if err != nil {
			return err
		}
		printJSON(l)
	case "restore":
		t, err := svc.GetTarget(ctx, arg(1))
		if err != nil {
			return err
		}
		return svc.Restore(ctx, projectID, t.ID, arg(2))
	case "status":
		t, err := svc.GetTarget(ctx, arg(1))
		if err != nil {
			return err
		}
		st, err := svc.BackupStatus(ctx, projectID, t.ID)
		if err != nil {
			return err
		}
		printJSON(st)
	case "audit":
		t, err := svc.GetTarget(ctx, arg(1))
		if err != nil {
			return err
		}
		l, err := svc.Audit(ctx, t.ID, 0)
		if err != nil {
			return err
		}
		printJSON(l)
	case "list":
		l, err := svc.List(ctx, projectID, "", 0)
		if err != nil {
			return err
		}
		printJSON(l)
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
	return nil
}

// GetSession: the driver has no sessions; a deploy on behalf of one is
// refused instead of reaching the nil embedded store.
func (k *fileKV) GetSession(_ context.Context, id string) (core.Session, error) {
	return core.Session{}, fmt.Errorf("session %s: %w", id, core.ErrNotFound)
}

// ResolveCommit is what internal/project provides beyond core.Projects. The
// driver has no sessions: every deploy is of the bare repository.
func (p oneProject) ResolveCommit(ctx context.Context, id, sessionID, ref string) (string, string, error) {
	if id != projectID || sessionID != "" {
		return "", "", core.ErrNotFound
	}
	if ref == "" {
		ref = "refs/heads/main"
	}
	out, err := exec.CommandContext(ctx, "git", "--git-dir="+p.repo, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}").Output()
	if err != nil {
		return "", "", fmt.Errorf("%w: ref %q does not name a commit", core.ErrInvalid, ref)
	}
	return p.repo, strings.TrimSpace(string(out)), nil
}
