// deploy-vmtest drives internal/deploy from the command line for the NixOS
// VM test (nix/tests/cluster.nix). It is not part of the product: galactusd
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
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/megakuul/galactus/internal/backup"
	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/deploy"
	"github.com/megakuul/galactus/internal/preview"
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
	k := &fileKV{path: path}
	return k, k.with(false, func() {})
}

// with calls f with what is in the file now: several of these processes run at
// once, and each has to see what another one changed.
func (k *fileKV) with(write bool, f func()) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	l, err := os.OpenFile(k.path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer l.Close()
	if err := unix.Flock(int(l.Fd()), unix.LOCK_EX); err != nil {
		return err
	}
	k.m = map[string]map[string][]byte{}
	b, err := os.ReadFile(k.path)
	if err == nil {
		err = json.Unmarshal(b, &k.m)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f()
	if !write {
		return nil
	}
	if b, err = json.Marshal(k.m); err != nil {
		return err
	}
	if err := os.WriteFile(k.path+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(k.path+".tmp", k.path)
}

func (k *fileKV) KVGet(_ context.Context, ns, key string) (v []byte, err error) {
	ok := false
	if err := k.with(false, func() { v, ok = k.m[ns][key] }); err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%s/%s: %w", ns, key, core.ErrNotFound)
	}
	return v, nil
}

func (k *fileKV) KVPut(_ context.Context, ns, key string, value []byte) error {
	return k.with(true, func() {
		if k.m[ns] == nil {
			k.m[ns] = map[string][]byte{}
		}
		k.m[ns][key] = value
	})
}

func (k *fileKV) KVDelete(_ context.Context, ns, key string) error {
	return k.with(true, func() { delete(k.m[ns], key) })
}

func (k *fileKV) KVList(_ context.Context, ns string) (map[string][]byte, error) {
	out := map[string][]byte{}
	return out, k.with(false, func() { maps.Copy(out, k.m[ns]) })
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

type noNodes struct{ core.Nodes }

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
	prodRepo := flag.String("prod-backup-repo", "", "restic repository")
	prodPwFile := flag.String("prod-backup-password-file", "", "password file of the repository")
	schedule := flag.String("backup-schedule", "", "OnCalendar expression for scheduled backups")
	session := flag.String("session", "", "act as this agent session")
	ref := flag.String("ref", "", "commit to deploy")
	skipBackup := flag.Bool("skip-backup", false, "skip the backup before a deploy")
	cancelOn := flag.String("cancel-on", "", "cancel the deployment when its log contains this")
	publicURL := flag.String("public-url", "http://control.test:8080", "where serve is reached")
	acme := flag.String("acme", "", "directory of the certificate authority")
	agent := flag.String("agent", "", "the failover agent for the servers")
	flag.Parse()
	args := flag.Args()
	if len(args) == 0 {
		return errors.New("usage: deploy-vmtest [flags] keygen|create|delete|join|cluster|deploy|rollback|set-backups|backup|snapshots|restore|ask|serve|status|audit|list|move|copy|failover|drain|watch|secrets|updates ... (a cluster comes first where one is meant)")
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
	cfg.PreviewDomain = "preview.test"
	if *agent != "" {
		cfg.ClusterAgents = map[string]string{"x86_64-linux": *agent}
	}
	cfg.PublicURL, cfg.ACMEDirectory = *publicURL, *acme
	cfg.BackupProduction = config.Backup{Repository: *prodRepo, PasswordFile: *prodPwFile, Schedule: *schedule}
	svc, err := deploy.New(cfg, kv, oneProject{repo: filepath.Join(*data, "projects", projectID, "repo.git")}, nil, noBus{})
	if err != nil {
		return err
	}
	defer svc.Close()
	ctx := context.Background()
	backups, err := backup.New(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err != nil {
		return err
	}
	backups.UseProjects(svc)
	svc.SetBackups(backups.ProjectRepository)
	svc.Begin()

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

	// service finds a service of a cluster by its name.
	service := func(cluster, name string) (core.ClusterService, error) {
		v, err := svc.Cluster(ctx, cluster)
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
	machine := func(cluster, name string) (string, error) {
		v, err := svc.Cluster(ctx, cluster)
		for _, m := range v.Machines {
			if m.Name == name {
				return m.ID, nil
			}
		}
		return "", fmt.Errorf("no machine %q (%v)", name, err)
	}
	// settled waits until the service is on a machine that ok accepts.
	settled := func(cluster, name string, ok func(machineID string) bool, wait time.Duration) error {
		for end := time.Now().Add(wait); time.Now().Before(end); time.Sleep(time.Second) {
			s, err := service(cluster, name)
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
	case "ask": // NAME PATH: a request to a project's address, as galactusd passes it on
		c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return svc.DialApp(ctx, arg(1)) }}}
		res, err := c.Get("http://" + arg(1) + arg(2))
		if err != nil {
			return err
		}
		defer res.Body.Close()
		_, err = io.Copy(os.Stdout, res.Body)
		return err
	case "serve": // serve CLUSTER DOMAIN: gives it the domain and does for its machines what galactusd does
		gate, err := preview.New(cfg, kv, noNodes{}, noBus{})
		if err != nil {
			return err
		}
		defer gate.Close()
		gate.UseApps(svc)
		mux := http.NewServeMux()
		answer := func(w http.ResponseWriter, said string, err error) {
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			fmt.Fprintln(w, said)
		}
		// These stand for the console.
		mux.HandleFunc("/login/{name}", func(w http.ResponseWriter, r *http.Request) {
			to, err := gate.OpenURL(r.Context(), r.PathValue("name"), "vmtest")
			answer(w, to, err)
		})
		mux.HandleFunc("/publish/{service}/{public}", func(w http.ResponseWriter, r *http.Request) {
			v, err := service(arg(1), r.PathValue("service"))
			if err == nil {
				err = svc.PublishService(r.Context(), v.ID, r.PathValue("public") == "on")
			}
			answer(w, "ok", err)
		})
		mux.HandleFunc("/check/{service}/{domain}", func(w http.ResponseWriter, r *http.Request) {
			v, err := service(arg(1), r.PathValue("service"))
			var got core.DomainCheck
			if err == nil {
				got, err = svc.CheckDomain(r.Context(), v.ID, r.PathValue("domain"))
			}
			b, _ := json.Marshal(got)
			answer(w, string(b), err)
		})
		mux.HandleFunc("/reissue/{service}", func(w http.ResponseWriter, r *http.Request) {
			v, err := service(arg(1), r.PathValue("service"))
			if err == nil {
				err = svc.ReissueCertificate(r.Context(), v.ID, r.URL.Query().Get("domain"))
			}
			answer(w, "ok", err)
		})
		c, err := svc.Cluster(ctx, arg(1))
		if err == nil {
			_, err = svc.SetClusterDomain(ctx, c.ID, arg(2))
		}
		if err != nil {
			return err
		}
		return http.ListenAndServe(":8080", gate.Route(mux))
	case "create": // create CLUSTER
		c, err := svc.CreateCluster(ctx, arg(1))
		if err != nil {
			return err
		}
		printJSON(c)
	case "delete": // delete CLUSTER
		c, err := svc.Cluster(ctx, arg(1))
		if err != nil {
			return err
		}
		return svc.DeleteCluster(ctx, c.ID)
	case "join": // join CLUSTER NAME HOST
		keys, err := svc.ListKeys(ctx)
		if err != nil || len(keys) == 0 {
			return fmt.Errorf("no key: run keygen first (%v)", err)
		}
		c, err := svc.Cluster(ctx, arg(1))
		if err != nil {
			return err
		}
		m, err := svc.JoinCluster(ctx, core.ClusterJoin{ClusterID: c.ID, Name: arg(2), MachineLogin: core.MachineLogin{Host: arg(3), KeyID: keys[0].ID}})
		if err != nil {
			return err
		}
		printJSON(m)
	case "cluster": // cluster CLUSTER
		v, err := svc.Cluster(ctx, arg(1))
		if err != nil {
			return err
		}
		printJSON(v)
	case "dns": // dns CLUSTER
		v, err := svc.ClusterDNS(ctx, arg(1))
		if err != nil {
			return err
		}
		printJSON(v)
	case "move": // move CLUSTER SERVICE MACHINE [backup]
		s, err := service(arg(1), arg(2))
		if err != nil {
			return err
		}
		to, err := machine(arg(1), arg(3))
		if err != nil {
			return err
		}
		req := core.MoveRequest{MachineID: to, FromBackup: arg(4) == "backup"}
		err = svc.MoveService(ctx, s.ID, req)
		// This process has just started: whether a machine is gone shows
		// after its first look at them.
		for end := time.Now().Add(time.Minute); (errors.Is(err, core.ErrRestarting) || req.FromBackup && errors.Is(err, core.ErrConflict)) && time.Now().Before(end); err = svc.MoveService(ctx, s.ID, req) {
			time.Sleep(time.Second)
		}
		if err != nil {
			return err
		}
		return settled(arg(1), arg(2), func(id string) bool { return id == to }, 5*time.Minute)
	case "copy": // copy CLUSTER SERVICE LOSS: until there is one to go on with
		s, err := service(arg(1), arg(2))
		if err != nil {
			return err
		}
		loss, err := strconv.Atoi(arg(3))
		if err != nil {
			return err
		}
		if s.FailoverLossMinutes != loss {
			if err := svc.SetFailover(ctx, s.ID, core.Failover{LossMinutes: loss}); err != nil {
				return err
			}
		}
		said := ""
		for end := time.Now().Add(5 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
			if s, err = service(arg(1), arg(2)); err != nil {
				return err
			}
			if s.IfLost == nil {
				continue
			}
			if said != s.IfLost.Text {
				said = s.IfLost.Text
				fmt.Println(said)
			}
			if s.IfLost.Does == core.LostCopy {
				return nil
			}
		}
		return errors.New("it got no copy")
	case "failover": // failover CLUSTER SERVICE MINUTES
		s, err := service(arg(1), arg(2))
		if err != nil {
			return err
		}
		minutes, err := strconv.Atoi(arg(3))
		if err != nil {
			return err
		}
		return svc.SetFailover(ctx, s.ID, core.Failover{Minutes: minutes})
	case "drain": // drain CLUSTER MACHINE SERVICE: until SERVICE has left
		from, err := machine(arg(1), arg(2))
		if err != nil {
			return err
		}
		if err := svc.DrainMachine(ctx, from, true); err != nil {
			return err
		}
		return settled(arg(1), arg(3), func(id string) bool { return id != from }, 5*time.Minute)
	case "secrets": // secrets CLUSTER FILE|-NAME: enters those of a JSON file, or deletes one
		c, err := svc.Cluster(ctx, arg(1))
		if err != nil {
			return err
		}
		if name, ok := strings.CutPrefix(arg(2), "-"); ok {
			err = svc.DeleteSecret(ctx, c.ID, projectID, name)
		} else {
			var b []byte
			values := map[string]string{}
			if b, err = os.ReadFile(arg(2)); err == nil {
				err = json.Unmarshal(b, &values)
			}
			if err == nil {
				err = svc.SetSecrets(ctx, c.ID, projectID, values)
			}
		}
		// The machines hear of it in the background.
		time.Sleep(5 * time.Second)
		return err
	case "watch": // watch CLUSTER SERVICE: until it left its machine by itself
		s, err := service(arg(1), arg(2))
		if err != nil {
			return err
		}
		return settled(arg(1), arg(2), func(id string) bool { return id != s.MachineID }, 10*time.Minute)
	case "updates": // updates CLUSTER [again MACHINE]: until none is being set up
		c, err := svc.Cluster(ctx, arg(1))
		if err != nil {
			return err
		}
		said := map[string]string{}
		looked := map[string]time.Time{}
		again := arg(2) == "again"
		for end := time.Now().Add(20 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
			if c, err = svc.Cluster(ctx, c.ID); err != nil {
				return err
			}
			open := again
			failed := slices.ContainsFunc(c.Machines, func(m core.ClusterMachine) bool { return m.Update == core.SystemUpdateSetupFailed })
			for _, m := range c.Machines {
				if again && m.Name == arg(3) && m.Update != "" {
					if err := svc.SetUpUpdates(ctx, m.ID); err != nil {
						return err
					}
					again = false
				}
				if s := fmt.Sprintf("%s: %s %s", m.Name, m.Update, m.UpdateDetail); s != said[m.Name] {
					said[m.Name] = s
					fmt.Println(s)
				}
				switch {
				case m.Update == core.SystemUpdateOff && (m.UpdateDetail == "" || !failed), m.Update == core.SystemUpdateSetup, m.Update == "":
					looked[m.Name] = time.Time{}
				case looked[m.Name].IsZero():
					looked[m.Name] = time.Now()
				}
				open = open || looked[m.Name].IsZero() || time.Since(looked[m.Name]) < 5*time.Second
			}
			if !open {
				return nil
			}
		}
		return errors.New("it does not end")
	case "keygen":
		k, err := svc.GenerateKey(ctx, arg(1))
		if err != nil {
			return err
		}
		fmt.Println(k.PublicKey)
	case "logs": // logs CLUSTER SERVICE
		s, err := service(arg(1), arg(2))
		if err != nil {
			return err
		}
		return svc.ServiceLogs(ctx, s.ID, 200, os.Stdout)
	case "deploy":
		d, err := svc.Deploy(ctx, core.DeployRequest{ProjectID: projectID, SessionID: *session, Cluster: arg(1), Ref: *ref, SkipBackup: *skipBackup})
		if err != nil {
			return err
		}
		return follow(d, core.DeployLive)
	case "rollback":
		d, err := svc.Rollback(ctx, projectID, arg(1), *session)
		if err != nil {
			return err
		}
		return follow(d, core.DeployRolledBack)
	case "set-backups": // set-backups REPOSITORY SCHEDULE|off, as the console does
		c := core.BackupChange{Enabled: arg(2) != "off", Repository: arg(1)}
		if c.Enabled {
			c.Schedule = arg(2)
		}
		if _, _, err := backups.Configure(ctx, core.BackupOfProjects, c); err != nil {
			return err
		}
		// Until every service has it, or has it no more.
		for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
			items, err := svc.BackupItems(ctx)
			if err != nil {
				return err
			}
			open := slices.ContainsFunc(items, func(i core.BackupItem) bool { return i.Since.IsZero() == c.Enabled || i.LastError != "" })
			if open {
				continue
			}
			if c.Enabled {
				said, err := backups.Test(ctx, core.BackupOfProjects)
				if err != nil {
					return err
				}
				fmt.Println(said)
			}
			return nil
		}
		return errors.New("the settings did not reach the servers")
	case "backup":
		s, err := svc.Backup(ctx, projectID, arg(1), *session)
		if err != nil {
			return err
		}
		printJSON(s)
	case "snapshots":
		l, err := svc.Snapshots(ctx, projectID, arg(1))
		if err != nil {
			return err
		}
		printJSON(l)
	case "restore": // restore CLUSTER SERVICE SNAPSHOT
		s, err := service(arg(1), arg(2))
		if err != nil {
			return err
		}
		if err := svc.RestoreService(ctx, s.ID, arg(3)); err != nil {
			return err
		}
		for {
			if s, err = service(arg(1), arg(2)); err != nil {
				return err
			}
			if r := s.Restore; r != nil && !r.EndedAt.IsZero() {
				if r.Error != "" {
					return errors.New(r.Error)
				}
				return nil
			}
			time.Sleep(200 * time.Millisecond)
		}
	case "status":
		st, err := svc.BackupStatus(ctx, projectID, arg(1))
		if err != nil {
			return err
		}
		printJSON(st)
	case "audit":
		c, err := svc.Cluster(ctx, arg(1))
		if err != nil {
			return err
		}
		l, err := svc.Audit(ctx, c.ID, 0)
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
