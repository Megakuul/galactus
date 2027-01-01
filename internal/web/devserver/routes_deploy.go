package main

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// nameRE is what clusters, their machines and keys may be called.
var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

func deployEnded(st core.DeploymentState) bool {
	return st == core.DeployLive || st == core.DeployFailed || st == core.DeployRolledBack || st == core.DeployCanceled
}

// addAudit: locked.
func (s *server) addAudit(cluster, project, session, action, detail, result string, at time.Time) {
	s.audit = append(s.audit, core.AuditEntry{Time: at.UTC(), ClusterID: cluster, ProjectID: project, SessionID: session,
		Action: action, Detail: detail, Result: result})
}

// fakePublicKey is a well-formed ed25519 authorized_keys line.
func fakePublicKey(name string) string {
	blob := []byte{0, 0, 0, 11}
	blob = append(blob, "ssh-ed25519"...)
	blob = append(blob, 0, 0, 0, 32)
	blob = append(blob, randBytes(32)...)
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(blob) + " galactus@" + name
}

func fakeHostKey() string {
	return strings.TrimSuffix(fakePublicKey(""), " galactus@")
}

// depStep is one timed change of a running deployment.
type depStep struct {
	wait  time.Duration
	state core.DeploymentState // empty: only log output
	log   string
	err   string // with state failed
}

// advance applies the steps of a deployment one after the other: locked. It
// schedules itself, so user-started deployments move even with -quiet.
func (s *server) advance(id string, steps []depStep) {
	if len(steps) == 0 {
		return
	}
	st := steps[0]
	s.after(st.wait, func() {
		d := s.deployments[id]
		if d == nil || d.Canceling || deployEnded(d.State) {
			return
		}
		s.logAppend("dep:"+id, st.log)
		if st.state != "" {
			d.State = st.state
			if deployEnded(st.state) {
				d.EndedAt = time.Now().UTC()
				d.Error = st.err
				s.logs["dep:"+id].done = true
				action, result := "deploy", "live"
				switch st.state {
				case core.DeployFailed:
					result = "failed: " + st.err
				case core.DeployRolledBack:
					action, result = "rollback", "rolled back"
				}
				s.addAudit(d.ClusterID, d.ProjectID, d.SessionID, action, d.Commit, result, d.EndedAt)
			}
			s.publish(core.TopicDeployment, d)
		}
		s.advance(id, steps[1:])
	})
}

// deploySteps is the course of a deployment that succeeds, about 40 s.
func deploySteps(d *core.Deployment, c *core.ClusterView, backup bool) []depStep {
	steps := []depStep{{wait: 1500 * time.Millisecond, log: fmt.Sprintf("galactus: deploying %s to %s (%d servers)\n", d.Commit, c.Name, len(c.Machines))}}
	if backup {
		steps = append(steps,
			depStep{wait: 1500 * time.Millisecond, state: core.DeployBackingUp, log: "galactus: backing up the services that keep data\nrepository 8f1c2a9e opened (version 2, compression level auto)\n"},
			depStep{wait: 2500 * time.Millisecond, log: "using parent snapshot 5b2e9d41\n\nFiles:          12 new,    47 changed, 18342 unmodified\nDirs:            2 new,    31 changed,  2210 unmodified\nAdded to the repository: 38.412 MiB (11.207 MiB stored)\n\nprocessed 18401 files, 2.318 GiB in 0:02\nsnapshot c41f07aa saved\n"})
	}
	steps = append(steps,
		depStep{wait: 2 * time.Second, state: core.DeployBuilding, log: fmt.Sprintf("galactus: building .#web and .#sync\nevaluating derivation 'git+file:///var/lib/galactus/deploy/%s#web'...\n", d.ProjectID)},
		depStep{wait: 3 * time.Second, log: "these 3 derivations will be built:\n  /nix/store/1q8x5c0lhs3yq7nvd2b6m4w9zr0k7j5a-orbit-notes-assets-0.9.2.drv\n  /nix/store/4h2m9s7d0v6c1x3z8b5n2k7q0w4r6y1f-orbit-notes-web-0.9.2.drv\n  /nix/store/7c5v1b9n3m6x2z8l4k0j7h5g3f1d9s6a-orbit-notes-sync-0.9.2.drv\nthese 14 paths will be fetched (38.21 MiB download, 142.60 MiB unpacked):\n  /nix/store/0m4k8j2h6g0f4d8s2a6p0o4i8u2y6t0r-go-1.27.4\n  /nix/store/3r7e1w5q9l3k7j1h5g9f3d7s1a5p9o3i-nodejs-24.21.0\n  ...\n"},
		depStep{wait: 4 * time.Second, log: "copying path '/nix/store/0m4k8j2h6g0f4d8s2a6p0o4i8u2y6t0r-go-1.27.4' from 'https://cache.nixos.org'...\ncopying path '/nix/store/3r7e1w5q9l3k7j1h5g9f3d7s1a5p9o3i-nodejs-24.21.0' from 'https://cache.nixos.org'...\nbuilding '/nix/store/1q8x5c0lhs3yq7nvd2b6m4w9zr0k7j5a-orbit-notes-assets-0.9.2.drv'...\norbit-notes-assets> Running phase: buildPhase\norbit-notes-assets> vite v7.3.1 building for production...\norbit-notes-assets> transforming...\n"},
		depStep{wait: 5 * time.Second, log: "orbit-notes-assets> \x1b[32m✓\x1b[39m 412 modules transformed.\norbit-notes-assets> dist/index.html                   0.82 kB │ gzip:  0.44 kB\norbit-notes-assets> dist/assets/index-DkZ3q1vN.css   18.40 kB │ gzip:  4.31 kB\norbit-notes-assets> dist/assets/index-Bx7Lm2aP.js   214.77 kB │ gzip: 68.92 kB\norbit-notes-assets> \x1b[32m✓ built in 3.91s\x1b[39m\nbuilding '/nix/store/4h2m9s7d0v6c1x3z8b5n2k7q0w4r6y1f-orbit-notes-web-0.9.2.drv'...\norbit-notes-web> Running phase: buildPhase\norbit-notes-web> Building subPackage ./cmd/notesd\n"},
		depStep{wait: 6 * time.Second, log: "orbit-notes-web> Running phase: checkPhase\norbit-notes-web> ok  \torbit/notes/internal/store\t0.412s\norbit-notes-web> ok  \torbit/notes/internal/sync\t1.127s\norbit-notes-web> Running phase: installPhase\nbuilding '/nix/store/7c5v1b9n3m6x2z8l4k0j7h5g3f1d9s6a-orbit-notes-sync-0.9.2.drv'...\n"},
		depStep{wait: 3 * time.Second, state: core.DeployActivating, log: fmt.Sprintf("galactus: copying the services to %s\ncopying 23 paths...\n%s: starting web on port 20000\n", c.Machines[0].Name, c.Machines[0].Name)},
		depStep{wait: 5 * time.Second, log: "web: GET /healthz: 200 OK after 1.2s\n"},
		depStep{wait: 3 * time.Second, state: core.DeployLive, log: "galactus: requests go to the new version, the one before is stopped\ngalactus: live\n"},
	)
	// The canned output was recorded for Orbit Notes.
	for i := range steps {
		steps[i].log = strings.ReplaceAll(steps[i].log, "orbit-notes", d.ProjectID)
	}
	return steps
}

// startDeployment creates a deployment and sets it in motion: locked.
func (s *server) startDeployment(req core.DeployRequest) (*core.Deployment, error) {
	c := s.clusterNamed(req.Cluster)
	p := s.projects[req.ProjectID]
	switch {
	case p == nil:
		return nil, notFound("project")
	case c == nil:
		return nil, notFound("cluster")
	case len(c.Machines) == 0:
		return nil, invalid("the cluster %s has no machines yet; the user adds them in the control panel", c.Name)
	}
	if err := s.idle(p.ID, c); err != nil {
		return nil, err
	}
	commit := req.Ref
	if commit == "" {
		commit = fmt.Sprintf("%x", randBytes(20))[:12]
	}
	d := &core.Deployment{ID: core.NewID(), ProjectID: p.ID, ClusterID: c.ID, SessionID: req.SessionID, Commit: commit,
		State: core.DeployPending, StartedAt: time.Now().UTC()}
	s.deployments[d.ID] = d
	s.logs["dep:"+d.ID] = &logBuf{}
	s.publish(core.TopicDeployment, d)
	if commit == "broken" { // the easy way to see a failure
		s.advance(d.ID, []depStep{{wait: 2500 * time.Millisecond, state: core.DeployFailed,
			log: fmt.Sprintf("galactus: deploying %s to %s\nerror: attribute 'web' missing\n", commit, c.Name), err: "build failed: error: attribute 'web' missing"}})
		return d, nil
	}
	s.advance(d.ID, deploySteps(d, c, !req.SkipBackup))
	return d, nil
}

// deployed: locked.
func (s *server) deployed(project string) bool {
	for _, d := range s.deployments {
		if d.ProjectID == project {
			return true
		}
	}
	return false
}

// setAddress gives the project another name in the cluster of d: locked.
func (s *server) setAddress(d *core.Deployment, name string) {
	domain := previewDomain
	if c := s.clusters[d.ClusterID]; c != nil && c.Domain != "" {
		domain = c.Domain
	}
	d.URL = "https://" + name + "." + domain
	c := s.clusters[d.ClusterID]
	for i := range c.Services {
		if v := &c.Services[i]; v.ProjectID == d.ProjectID && (v.Spec.Public || len(v.Spec.Domains) > 0) {
			v.URL = d.URL
			break
		}
	}
	s.publishClusters()
}

// setOwnDomains gives the project of d the user's domains: locked.
func (s *server) setOwnDomains(d *core.Deployment, domains []string) {
	c := s.clusters[d.ClusterID]
	for i := range c.Services {
		v := &c.Services[i]
		if v.ProjectID != d.ProjectID || (!v.Spec.Public && len(v.Spec.Domains) == 0) {
			continue
		}
		v.Spec.Public = true
		v.Spec.Domains = slices.DeleteFunc(slices.Clone(v.Spec.Domains), func(d string) bool { return slices.Contains(v.OwnDomains, d) })
		v.Spec.Domains, v.OwnDomains = append(v.Spec.Domains, domains...), domains
		break
	}
	s.publishClusters()
}

// idle refuses while a deployment of the project to the cluster runs: locked.
func (s *server) idle(project string, c *core.ClusterView) error {
	for _, d := range s.deployments {
		if d.ProjectID == project && d.ClusterID == c.ID && !deployEnded(d.State) {
			return conflict("a deployment of this project to %s is running", c.Name)
		}
	}
	return nil
}

// earlierCommit is what a rollback of the project in the cluster returns to,
// or "": locked.
func (s *server) earlierCommit(project, cluster string) string {
	live := ""
	for _, d := range sorted(s.deployments, func(a, b *core.Deployment) bool { return a.StartedAt.After(b.StartedAt) }) {
		switch {
		case d.ProjectID != project || d.ClusterID != cluster || (d.State != core.DeployLive && d.State != core.DeployRolledBack):
		case live == "":
			if d.State == core.DeployRolledBack {
				return "" // there is no second one
			}
			live = d.Commit
		case d.Commit != live:
			return d.Commit
		}
	}
	return ""
}

func (s *server) backupSet(project, cluster string) *backupSet {
	if b := s.backups[project+"|"+cluster]; b != nil {
		return b
	}
	return &backupSet{status: core.BackupStatus{ProjectID: project, ClusterID: cluster}}
}

func (s *server) deployRoutes(api apiFunc, raw rawFunc) {
	// slow is a JSON route that takes a while (an SSH round trip, a backup).
	// The wait happens before the lock is taken.
	slow := func(pattern string, d time.Duration, f func(r *http.Request) (any, error)) {
		raw(pattern, func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(s.scaled(d))
			s.respond(w, r, f)
		})
	}
	s.clusterRoutes(api, raw)

	// --- machines
	api("GET /machines", func(r *http.Request) (any, error) {
		return map[string]any{"installs": s.installList()}, nil
	})
	api("POST /machines/look", func(r *http.Request) (any, error) {
		var in core.MachineLogin
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		switch {
		case s.keys[in.KeyID] == nil:
			return nil, notFound("key")
		case in.Host == "" || strings.HasPrefix(in.Host, "192.0.2."):
			return nil, invalid("cannot log in to root@%s", in.Host)
		}
		return core.MachineFacts{System: "x86_64-linux", Name: "rescue", HostKey: "SHA256:5zEmHpTmFJ0yXoVnbM0Fj1yJ4uVq9mQ2rTgkJ8nXw3s",
			Disks: []core.MachineDisk{{Path: "/dev/disk/by-id/nvme-SAMSUNG_MZVL2512HCJQ-00B00_S675NX0T", Size: "476GB", Model: "SAMSUNG MZVL2512HCJQ"}, {Path: "/dev/disk/by-id/ata-ST4000NM0245-1Z2107_ZC1A", Size: "3726GB", Model: "ST4000NM0245"}}}, nil
	})
	api("POST /machines", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		var in core.MachineInstallRequest
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if (in.Role == core.MachineCluster) != (in.ClusterID != "") {
			return nil, invalid("a cluster machine needs a cluster, and only a cluster machine has one")
		}
		if in.ClusterID != "" && s.clusters[in.ClusterID] == nil {
			return nil, notFound("cluster")
		}
		for _, m := range s.machines {
			if (m.State == core.MachineInstalling || m.State == core.MachineQueued) && (m.Host == in.Host || m.Name == in.Name) {
				return nil, conflict("%s (%s) is being installed already", m.Name, m.Host)
			}
		}
		m := &core.MachineInstall{ID: core.NewID(), Host: in.Host, Name: in.Name, Disk: in.Disk, KeyID: in.KeyID, Role: in.Role, ClusterID: in.ClusterID, State: core.MachineQueued, StartedAt: time.Now().UTC()}
		s.machines[m.ID] = m
		s.logs["machine:"+m.ID] = &logBuf{}
		s.startInstalls(s.userL(r).ID)
		if m.State == core.MachineQueued {
			s.logAppend("machine:"+m.ID, "waiting: this server has no memory for one more installation until another one ends\n")
		}
		s.publishInstalls()
		return *m, nil
	})
	api("DELETE /machines/{id}", func(r *http.Request) (any, error) {
		m := s.machines[r.PathValue("id")]
		switch {
		case m == nil:
			return nil, notFound("installation")
		case m.State == core.MachineInstalling:
			return nil, conflict("%s is being installed; that cannot be stopped", m.Name)
		}
		s.logs["machine:"+m.ID].done = true
		delete(s.machines, m.ID)
		s.publishInstalls()
		return empty{}, nil
	})
	raw("GET /machines/{id}/logs", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		m := s.machines[r.PathValue("id")]
		s.mu.Unlock()
		if m == nil {
			writeErr(w, notFound("installation"))
			return
		}
		s.streamLog(w, r, "machine:"+m.ID)
	})

	// --- keys
	api("GET /deploy/keys", func(r *http.Request) (any, error) {
		return sorted(s.keys, func(a, b *core.SSHKey) bool { return a.CreatedAt.Before(b.CreatedAt) }), nil
	})
	newKey := func(name string) (*core.SSHKey, error) {
		name = strings.TrimSpace(name)
		if !nameRE.MatchString(name) {
			return nil, invalid("the key name must be lowercase letters, digits and dashes")
		}
		for _, k := range s.keys {
			if k.Name == name {
				return nil, conflict("a key named %q already exists", name)
			}
		}
		k := &core.SSHKey{ID: core.NewID(), Name: name, PublicKey: fakePublicKey(name), CreatedAt: time.Now().UTC()}
		s.keys[k.ID] = k
		return k, nil
	}
	api("POST /deploy/keys", func(r *http.Request) (any, error) {
		var in struct {
			Name string `json:"name"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		return newKey(in.Name)
	})
	api("POST /deploy/keys/import", func(r *http.Request) (any, error) {
		var in struct {
			Name       string `json:"name"`
			PrivateKey string `json:"private_key"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		pk := strings.TrimSpace(in.PrivateKey)
		switch {
		case !strings.HasPrefix(pk, "-----BEGIN ") || !strings.Contains(pk, "PRIVATE KEY-----") || !strings.Contains(pk, "-----END "):
			return nil, invalid("this is not a private key in OpenSSH or PEM format")
		case strings.Contains(pk, "ENCRYPTED"):
			return nil, invalid("the key is encrypted; remove the passphrase first (ssh-keygen -p)")
		}
		return newKey(in.Name)
	})
	api("DELETE /deploy/keys/{id}", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		id := r.PathValue("id")
		if s.keys[id] == nil {
			return nil, notFound("key")
		}
		for _, c := range s.clusters {
			for _, m := range c.Machines {
				if m.KeyID == id {
					return nil, conflict("key %q is used by the cluster machine %s", s.keys[id].Name, m.Name)
				}
			}
		}
		delete(s.keys, id)
		return empty{}, nil
	})

	// --- deployments
	api("GET /deployments", func(r *http.Request) (any, error) {
		pid, cid := r.URL.Query().Get("project"), r.URL.Query().Get("cluster")
		out := []*core.Deployment{}
		for _, d := range sorted(s.deployments, func(a, b *core.Deployment) bool { return a.StartedAt.After(b.StartedAt) }) {
			if (pid == "" || d.ProjectID == pid) && (cid == "" || d.ClusterID == cid) {
				out = append(out, d)
			}
		}
		return limited(r, out)
	})
	api("POST /deployments", func(r *http.Request) (any, error) {
		var in core.DeployRequest
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		// As on the server, a project that was never deployed gets a session
		// that prepares it. (There is no repository here to look into.)
		if in.Ref == "" && in.SessionID == "" && s.projects[in.ProjectID] != nil && s.clusterNamed(in.Cluster) != nil && !s.deployed(in.ProjectID) {
			c := s.clusterNamed(in.Cluster)
			ss, err := s.startSession(s.userL(r), core.StartSession{ProjectID: in.ProjectID, Title: "Deploy to " + c.Name,
				Prompt: "Make this project deployable and deploy it to the cluster " + c.Name + "."})
			if err != nil {
				return nil, err
			}
			return map[string]any{"session": ss}, nil
		}
		if c := s.clusterNamed(in.Cluster); c != nil {
			missing := &core.MissingSecretsError{Cluster: c.Name}
			for _, x := range c.Secrets {
				if x.Missing && x.ProjectID == in.ProjectID {
					missing.Project, missing.Names = s.projects[in.ProjectID].Name, append(missing.Names, x.Name)
				}
			}
			if len(missing.Names) > 0 {
				return nil, missing
			}
		}
		d, err := s.startDeployment(in)
		if err == nil && in.Address != "" {
			s.setAddress(d, in.Address)
		}
		if err == nil && in.Domains != nil {
			s.setOwnDomains(d, in.Domains)
		}
		return d, err
	})
	api("GET /deployments/{id}", func(r *http.Request) (any, error) {
		if d := s.deployments[r.PathValue("id")]; d != nil {
			return d, nil
		}
		return nil, notFound("deployment")
	})
	api("POST /deployments/{id}/cancel", func(r *http.Request) (any, error) {
		d := s.deployments[r.PathValue("id")]
		switch {
		case d == nil:
			return nil, notFound("deployment")
		case deployEnded(d.State):
			return nil, conflict("the deployment has already ended")
		case d.Canceling:
			return d, nil
		}
		d.Canceling = true
		s.addAudit(d.ClusterID, d.ProjectID, "", "cancel", "cancel "+d.ID, "requested", time.Now())
		s.publish(core.TopicDeployment, d)
		s.after(2*time.Second, func() {
			d.Error, d.Outcome = "canceled; nothing was changed", "unchanged"
			if d.State == core.DeployActivating {
				d.Error, d.Outcome = "canceled; the cluster runs the version from before again", "reverted"
			}
			d.State, d.Canceling, d.EndedAt = core.DeployCanceled, false, time.Now().UTC()
			s.logAppend("dep:"+d.ID, "galactus: "+d.Error+"\n")
			s.logs["dep:"+d.ID].done = true
			s.addAudit(d.ClusterID, d.ProjectID, d.SessionID, "deploy", d.Commit, d.Error, d.EndedAt)
			s.publish(core.TopicDeployment, d)
		})
		return d, nil
	})
	raw("GET /deployments/{id}/logs", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		d := s.deployments[r.PathValue("id")]
		s.mu.Unlock()
		if d == nil {
			writeErr(w, notFound("deployment"))
			return
		}
		s.streamLog(w, r, "dep:"+r.PathValue("id"))
	})
	api("POST /deployments/rollback", func(r *http.Request) (any, error) {
		var in struct {
			ProjectID string `json:"project_id"`
			ClusterID string `json:"cluster_id"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		c := s.clusters[in.ClusterID]
		switch {
		case s.projects[in.ProjectID] == nil:
			return nil, notFound("project")
		case c == nil:
			return nil, notFound("cluster")
		}
		if err := s.idle(in.ProjectID, c); err != nil {
			return nil, err
		}
		commit := s.earlierCommit(in.ProjectID, c.ID)
		if commit == "" {
			return nil, conflict("there is no earlier version in the cluster %s to go back to", c.Name)
		}
		d := &core.Deployment{ID: core.NewID(), ProjectID: in.ProjectID, ClusterID: c.ID, Commit: commit, Rollback: true,
			State: core.DeployPending, StartedBy: s.userL(r).ID, StartedAt: time.Now().UTC()}
		s.deployments[d.ID] = d
		s.logs["dep:"+d.ID] = &logBuf{}
		s.publish(core.TopicDeployment, d)
		s.advance(d.ID, []depStep{
			{wait: 1200 * time.Millisecond, state: core.DeployActivating, log: fmt.Sprintf("galactus: going back to %s in %s\n%s: starting web on port 20000\n", commit, c.Name, c.Machines[0].Name)},
			{wait: 3 * time.Second, state: core.DeployRolledBack, log: "web: GET /healthz: 200 OK after 0.8s\ngalactus: rolled back\n"},
		})
		return d, nil
	})

	// --- backups
	api("GET /backups", func(r *http.Request) (any, error) {
		c := s.clusters[r.URL.Query().Get("cluster")]
		pid := r.URL.Query().Get("project")
		switch {
		case s.projects[pid] == nil:
			return nil, notFound("project")
		case c == nil:
			return nil, notFound("cluster")
		}
		b := s.backupSet(pid, c.ID)
		snaps := append([]core.BackupSnapshot{}, b.snapshots...)
		return obj{"status": b.status, "snapshots": snaps}, nil
	})
	slow("POST /backups", 2*time.Second, func(r *http.Request) (any, error) {
		var in struct {
			ProjectID string `json:"project_id"`
			ClusterID string `json:"cluster_id"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		c := s.clusters[in.ClusterID]
		switch {
		case s.projects[in.ProjectID] == nil:
			return nil, notFound("project")
		case c == nil:
			return nil, notFound("cluster")
		}
		key := in.ProjectID + "|" + c.ID
		b := s.backups[key]
		if b == nil {
			b = s.backupSet(in.ProjectID, c.ID)
			b.status.Configured = true
			s.backups[key] = b
		}
		commit := "0000000"
		for _, d := range sorted(s.deployments, func(a, b *core.Deployment) bool { return a.StartedAt.After(b.StartedAt) }) {
			if d.ProjectID == in.ProjectID && d.ClusterID == c.ID && d.State == core.DeployLive {
				commit = d.Commit
				break
			}
		}
		now := time.Now().UTC()
		snap := core.BackupSnapshot{ID: fmt.Sprintf("%x", randBytes(4)), Time: now, SizeBytes: 2_489_000_000 + uint64(now.Unix()%90_000_000), Commit: commit}
		b.snapshots = append([]core.BackupSnapshot{snap}, b.snapshots...)
		b.status.LastSuccess, b.status.LastError = now, ""
		s.addAudit(c.ID, in.ProjectID, "", "backup", "snapshot "+snap.ID, "ok", now)
		return snap, nil
	})
}
