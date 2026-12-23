package main

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

var targetName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

func deployEnded(st core.DeploymentState) bool {
	return st == core.DeployLive || st == core.DeployFailed || st == core.DeployRolledBack || st == core.DeployCanceled
}

// target finds a target by ID or name: locked.
func (s *server) target(idOrName string) *core.DeployTarget {
	if t := s.targets[idOrName]; t != nil {
		return t
	}
	for _, t := range s.targets {
		if t.Name == idOrName {
			return t
		}
	}
	return nil
}

// addAudit: locked.
func (s *server) addAudit(target, project, session, action, detail, result string, at time.Time) {
	s.audit = append(s.audit, core.AuditEntry{Time: at.UTC(), TargetID: target, ProjectID: project, SessionID: session,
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
					action, result = "rollback", "rolled back to "+d.System
				}
				s.addAudit(d.TargetID, d.ProjectID, d.SessionID, action, d.FlakeAttr+" @ "+d.Commit, result, d.EndedAt)
			}
			s.publish(core.TopicDeployment, d)
		}
		s.advance(id, steps[1:])
	})
}

// deploySteps is the course of a deployment that succeeds, about 40 s.
func deploySteps(d *core.Deployment, t *core.DeployTarget, backup bool) []depStep {
	host := t.User + "@" + t.Host
	builder := "the target"
	if t.BuildOn != "" && t.BuildOn != "target" {
		builder = "node " + t.BuildOn
	}
	steps := []depStep{{wait: 1500 * time.Millisecond, log: fmt.Sprintf("galactus: deploying %s to %s (%s), flake attribute %s\ngalactus: connecting to %s, host key matches the pinned key\n", d.Commit, t.Name, t.Kind, d.FlakeAttr, host)}}
	if backup {
		steps = append(steps,
			depStep{wait: 1500 * time.Millisecond, state: core.DeployBackingUp, log: "galactus: backing up before a production deploy\nrepository 8f1c2a9e opened (version 2, compression level auto)\n"},
			depStep{wait: 2500 * time.Millisecond, log: "using parent snapshot 5b2e9d41\n\nFiles:          12 new,    47 changed, 18342 unmodified\nDirs:            2 new,    31 changed,  2210 unmodified\nAdded to the repository: 38.412 MiB (11.207 MiB stored)\n\nprocessed 18401 files, 2.318 GiB in 0:02\nsnapshot c41f07aa saved\n"})
	}
	steps = append(steps,
		depStep{wait: 2 * time.Second, state: core.DeployBuilding, log: fmt.Sprintf("galactus: building .#nixosConfigurations.%s.config.system.build.toplevel on %s\nwarning: Git tree '/var/lib/galactus/deploy/%s' is dirty\nevaluating derivation 'git+file:///var/lib/galactus/deploy/%s#nixosConfigurations.%s.config.system.build.toplevel'...\n", d.FlakeAttr, builder, d.ProjectID, d.ProjectID, d.FlakeAttr)},
		depStep{wait: 3 * time.Second, log: "these 9 derivations will be built:\n  /nix/store/1q8x5c0lhs3yq7nvd2b6m4w9zr0k7j5a-orbit-notes-web-0.9.2.drv\n  /nix/store/4h2m9s7d0v6c1x3z8b5n2k7q0w4r6y1f-orbit-notes-0.9.2.drv\n  /nix/store/7c5v1b9n3m6x2z8l4k0j7h5g3f1d9s6a-unit-orbit-notes.service.drv\n  /nix/store/9z3x7c1v5b8n2m6l0k4j8h2g6f0d4s8a-system-units.drv\n  /nix/store/b6n2m8l4k0j6h2g8f4d0s6a2p8o4i0u6-etc.drv\n  /nix/store/d0s6a2p8o4i0u6y2t8r4e0w6q2l8k4j0-nixos-system-" + t.Name + "-26.11.drv\n  ...\nthese 14 paths will be fetched (38.21 MiB download, 142.60 MiB unpacked):\n  /nix/store/0m4k8j2h6g0f4d8s2a6p0o4i8u2y6t0r-go-1.27.4\n  /nix/store/3r7e1w5q9l3k7j1h5g9f3d7s1a5p9o3i-nodejs-24.21.0\n  ...\n"},
		depStep{wait: 4 * time.Second, log: "copying path '/nix/store/0m4k8j2h6g0f4d8s2a6p0o4i8u2y6t0r-go-1.27.4' from 'https://cache.nixos.org'...\ncopying path '/nix/store/3r7e1w5q9l3k7j1h5g9f3d7s1a5p9o3i-nodejs-24.21.0' from 'https://cache.nixos.org'...\nbuilding '/nix/store/1q8x5c0lhs3yq7nvd2b6m4w9zr0k7j5a-orbit-notes-web-0.9.2.drv'...\norbit-notes-web> Running phase: buildPhase\norbit-notes-web> vite v7.3.1 building for production...\norbit-notes-web> transforming...\n"},
		depStep{wait: 5 * time.Second, log: "orbit-notes-web> \x1b[32m✓\x1b[39m 412 modules transformed.\norbit-notes-web> dist/index.html                   0.82 kB │ gzip:  0.44 kB\norbit-notes-web> dist/assets/index-DkZ3q1vN.css   18.40 kB │ gzip:  4.31 kB\norbit-notes-web> dist/assets/index-Bx7Lm2aP.js   214.77 kB │ gzip: 68.92 kB\norbit-notes-web> \x1b[32m✓ built in 3.91s\x1b[39m\nbuilding '/nix/store/4h2m9s7d0v6c1x3z8b5n2k7q0w4r6y1f-orbit-notes-0.9.2.drv'...\norbit-notes> Running phase: buildPhase\norbit-notes> Building subPackage ./cmd/notesd\n"},
		depStep{wait: 6 * time.Second, log: "orbit-notes> Running phase: checkPhase\norbit-notes> ok  \torbit/notes/internal/store\t0.412s\norbit-notes> ok  \torbit/notes/internal/sync\t1.127s\norbit-notes> Running phase: installPhase\nbuilding '/nix/store/7c5v1b9n3m6x2z8l4k0j7h5g3f1d9s6a-unit-orbit-notes.service.drv'...\nbuilding '/nix/store/9z3x7c1v5b8n2m6l0k4j8h2g6f0d4s8a-system-units.drv'...\nbuilding '/nix/store/b6n2m8l4k0j6h2g8f4d0s6a2p8o4i0u6-etc.drv'...\nbuilding '/nix/store/d0s6a2p8o4i0u6y2t8r4e0w6q2l8k4j0-nixos-system-" + t.Name + "-26.11.drv'...\n" + d.System + "\n"},
		depStep{wait: 3 * time.Second, state: core.DeployActivating, log: fmt.Sprintf("galactus: copying the closure to %s\ncopying 23 paths...\ngalactus: activating %s\nstopping the following units: orbit-notes.service\nactivating the configuration...\nsetting up /etc...\nreloading user units for %s...\nrestarting sysinit-reactivation.target\n", host, d.System, t.User)},
		depStep{wait: 5 * time.Second, log: "reloading the following units: dbus.service, nginx.service\nstarting the following units: orbit-notes.service\nthe following new units were started: orbit-notes-migrate.service\n"},
		depStep{wait: 3 * time.Second, state: core.DeployLive, log: "galactus: health check http://127.0.0.1:8080/healthz: 200 OK after 1.2s\ngalactus: live. Previous system kept for rollback: " + d.PreviousSystem + "\n"},
	)
	// The canned output was recorded for Orbit Notes.
	for i := range steps {
		steps[i].log = strings.ReplaceAll(steps[i].log, "orbit-notes", d.ProjectID)
	}
	return steps
}

// startDeployment creates a deployment and sets it in motion: locked.
func (s *server) startDeployment(req core.DeployRequest) (*core.Deployment, error) {
	t := s.target(req.Target)
	p := s.projects[req.ProjectID]
	switch {
	case p == nil:
		return nil, notFound("project")
	case t == nil:
		return nil, notFound("target")
	}
	for _, d := range s.deployments {
		if d.TargetID == t.ID && !deployEnded(d.State) && (t.ID != core.ClusterTarget || d.ProjectID == p.ID) {
			return nil, conflict("a deployment to %s is already running", t.Name)
		}
	}
	commit := req.Ref
	if commit == "" {
		commit = fmt.Sprintf("%x", randBytes(20))[:12]
	}
	attr := req.FlakeAttr
	if attr == "" {
		attr = t.Name
	}
	now := time.Now().UTC()
	d := &core.Deployment{ID: core.NewID(), ProjectID: p.ID, TargetID: t.ID, SessionID: req.SessionID, Commit: commit,
		FlakeAttr: attr, State: core.DeployPending, System: storePath(t.Name + "-26.11." + commit[:7]),
		PreviousSystem: s.currentSystem(p.ID, t.ID), StartedAt: now}
	s.deployments[d.ID] = d
	s.logs["dep:"+d.ID] = &logBuf{}
	s.publish(core.TopicDeployment, d)
	if t.HostKey == "" {
		// A target that was never checked has no pinned host key, which the
		// real control plane refuses; it is also the easy way to see a failure.
		d.System = ""
		s.advance(d.ID, []depStep{{wait: 2500 * time.Millisecond, state: core.DeployFailed,
			log: fmt.Sprintf("galactus: deploying %s to %s\ngalactus: connecting to %s@%s\nssh: connect to host %s port 22: Connection timed out\n", commit, t.Name, t.User, t.Host, t.Host),
			err: fmt.Sprintf("%s has no pinned host key and could not be reached: check the target first", t.Name)}})
		return d, nil
	}
	s.advance(d.ID, deploySteps(d, t, t.Kind == core.TargetProduction && !req.SkipBackup))
	return d, nil
}

// currentSystem is the store path of the project's latest live deployment on
// the target: locked.
func (s *server) currentSystem(project, target string) string {
	var latest *core.Deployment
	for _, d := range s.deployments {
		if d.ProjectID == project && d.TargetID == target && (d.State == core.DeployLive || d.State == core.DeployRolledBack) &&
			(latest == nil || d.EndedAt.After(latest.EndedAt)) {
			latest = d
		}
	}
	if latest == nil {
		return ""
	}
	return latest.System
}

func (s *server) backupSet(project, target string) *backupSet {
	if b := s.backups[project+"|"+target]; b != nil {
		return b
	}
	return &backupSet{status: core.BackupStatus{ProjectID: project, TargetID: target}}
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
	// gatedSlow is slow for a route that needs a confirmed login session. The
	// refusal must not take as long as the action would.
	gatedSlow := func(pattern string, d time.Duration, f func(r *http.Request) (any, error)) {
		raw(pattern, func(w http.ResponseWriter, r *http.Request) {
			s.mu.Lock()
			err := s.fresh(r)
			s.mu.Unlock()
			if err != nil {
				writeErr(w, err)
				return
			}
			time.Sleep(s.scaled(d))
			s.respond(w, r, f)
		})
	}

	s.clusterRoutes(api, raw)

	// --- machines
	api("GET /machines", func(r *http.Request) (any, error) {
		return map[string]any{"installs": sorted(s.machines, func(a, b *core.MachineInstall) bool { return a.StartedAt.After(b.StartedAt) })}, nil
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
		for _, m := range s.machines {
			if m.State == core.MachineInstalling {
				return nil, conflict("%s is being installed; one machine at a time", m.Name)
			}
		}
		m := &core.MachineInstall{ID: core.NewID(), Host: in.Host, Name: in.Name, Disk: in.Disk, KeyID: in.KeyID, Role: in.Role, State: core.MachineInstalling, StartedAt: time.Now().UTC()}
		s.machines[m.ID] = m
		s.publish(core.TopicMachine, *m)
		key := "machine:" + m.ID
		s.logs[key] = &logBuf{}
		owner := s.userL(r).ID
		last := m.Name + " is connected to the control plane."
		if m.Role == core.MachineCluster {
			last = m.Name + " is in the cluster."
		}
		for i, line := range []string{"looking at root@" + m.Host, "### Gathering machine facts ###", "### Formatting hard drive with disko ###", "### Building the system closure ###", "### Installing NixOS ###", "### Rebooting ###", "waiting for " + m.Name + " to start", last} {
			s.after(time.Duration(i)*1500*time.Millisecond, func() { s.logAppend(key, line+"\n") })
		}
		s.after(12*time.Second, func() {
			m.State, m.EndedAt = core.MachineInstalled, time.Now().UTC()
			s.logs[key].done = true
			s.publish(core.TopicMachine, *m)
			if m.Role == core.MachineCluster {
				s.joinCluster(m.Name, m.Host, m.KeyID)
				return
			}
			s.enrolGanymede(owner)
		})
		return m, nil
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
		if !targetName.MatchString(name) {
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
		for _, t := range s.targets {
			if t.KeyID == id {
				return nil, conflict("target %q still uses this key", t.Name)
			}
		}
		delete(s.keys, id)
		return empty{}, nil
	})

	// --- targets
	api("GET /deploy/targets", func(r *http.Request) (any, error) {
		return sorted(s.targets, func(a, b *core.DeployTarget) bool { return a.CreatedAt.Before(b.CreatedAt) }), nil
	})
	putTarget := func(r *http.Request, old *core.DeployTarget) (any, error) {
		var in core.DeployTarget
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		in.Name, in.Host, in.User = strings.TrimSpace(in.Name), strings.TrimSpace(in.Host), strings.TrimSpace(in.User)
		switch {
		case !targetName.MatchString(in.Name):
			return nil, invalid("the target name must be lowercase letters, digits and dashes")
		case in.Kind != core.TargetTest && in.Kind != core.TargetProduction:
			return nil, invalid("kind must be test or production")
		case in.Host == "":
			return nil, invalid("the target needs a host")
		case in.Port < 0 || in.Port > 65535:
			return nil, invalid("port must be between 0 and 65535")
		case s.keys[in.KeyID] == nil:
			return nil, invalid("choose an SSH key for the target")
		}
		if other := s.target(in.Name); other != nil && other != old {
			return nil, conflict("a target named %q already exists", in.Name)
		}
		if in.User == "" {
			in.User = "root"
		}
		if in.BuildOn == "" {
			in.BuildOn = "target"
		}
		if in.BuildOn != "target" {
			return nil, invalid("build_on %q: building on a node is not implemented, only %q is", in.BuildOn, "target")
		}
		if old == nil {
			in.ID, in.CreatedAt, in.HostKey = core.NewID(), time.Now().UTC(), ""
			old = &in
			s.targets[in.ID] = old
		} else {
			in.ID, in.CreatedAt = old.ID, old.CreatedAt
			// The body replaces the target whole: its host_key is the pin now,
			// and an empty one un-pins the target until the next check.
			*old = in
		}
		s.publish(core.TopicTarget, old)
		return old, nil
	}
	api("POST /deploy/targets", func(r *http.Request) (any, error) { return putTarget(r, nil) })
	api("PUT /deploy/targets/{id}", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		t := s.targets[r.PathValue("id")]
		if t == nil {
			return nil, notFound("target")
		}
		return putTarget(r, t)
	})
	api("DELETE /deploy/targets/{id}", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		id := r.PathValue("id")
		if s.targets[id] == nil {
			return nil, notFound("target")
		}
		for _, d := range s.deployments {
			if d.TargetID == id && !deployEnded(d.State) {
				return nil, conflict("a deployment to this target is running")
			}
		}
		delete(s.targets, id)
		return empty{}, nil
	})
	slow("POST /deploy/targets/{id}/check", 1200*time.Millisecond, func(r *http.Request) (any, error) {
		t := s.targets[r.PathValue("id")]
		if t == nil {
			return nil, notFound("target")
		}
		// Documentation addresses (TEST-NET-3) stand for hosts that do not
		// answer, so a target the reviewer adds there fails like "edge" does.
		if strings.HasPrefix(t.Host, "203.0.113.") || strings.HasSuffix(t.Host, ".invalid") {
			port := t.Port
			if port == 0 {
				port = 22
			}
			return core.TargetInfo{Reachable: false, Error: fmt.Sprintf("ssh: connect to host %s port %d: Connection timed out", t.Host, port)}, nil
		}
		if t.HostKey == "" {
			t.HostKey = fakeHostKey()
			s.publish(core.TopicTarget, t)
		}
		cur := ""
		for _, d := range sorted(s.deployments, func(a, b *core.Deployment) bool { return a.EndedAt.After(b.EndedAt) }) {
			if d.TargetID == t.ID && (d.State == core.DeployLive || d.State == core.DeployRolledBack) {
				cur = d.System
				break
			}
		}
		if cur == "" {
			cur = storePath(t.Name + "-26.11.20261201.a3f9c1e")
		}
		return core.TargetInfo{Reachable: true, HostKey: t.HostKey, NixOSVersion: "26.11.20261201.a3f9c1e (Yarara)",
			System: "x86_64-linux", CurrentSystem: cur}, nil
	})
	api("GET /deploy/targets/{id}/audit", func(r *http.Request) (any, error) {
		id := r.PathValue("id")
		if s.targets[id] == nil {
			return nil, notFound("target")
		}
		out := []core.AuditEntry{}
		for i := len(s.audit) - 1; i >= 0; i-- {
			if s.audit[i].TargetID == id {
				out = append(out, s.audit[i])
			}
		}
		// Seeded and live entries are appended out of order.
		sortAudit(out)
		return limited(r, out)
	})

	// --- deployments
	api("GET /deployments", func(r *http.Request) (any, error) {
		pid, tid := r.URL.Query().Get("project"), r.URL.Query().Get("target")
		if t := s.target(tid); t != nil {
			tid = t.ID
		}
		out := []*core.Deployment{}
		for _, d := range sorted(s.deployments, func(a, b *core.Deployment) bool { return a.StartedAt.After(b.StartedAt) }) {
			if (pid == "" || d.ProjectID == pid) && (tid == "" || d.TargetID == tid) {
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
		return s.startDeployment(in)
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
		s.addAudit(d.TargetID, d.ProjectID, "", "cancel", "cancel "+d.ID, "requested", time.Now())
		s.publish(core.TopicDeployment, d)
		s.after(2*time.Second, func() {
			d.Error, d.Outcome = "canceled; nothing was changed", "unchanged"
			if d.State == core.DeployActivating {
				d.Error, d.Outcome = "canceled; the target runs the previous system "+d.PreviousSystem+" again", "reverted"
			}
			d.State, d.Canceling, d.EndedAt = core.DeployCanceled, false, time.Now().UTC()
			s.logAppend("dep:"+d.ID, "galactus: "+d.Error+"\n")
			s.logs["dep:"+d.ID].done = true
			s.addAudit(d.TargetID, d.ProjectID, d.SessionID, "deploy", d.FlakeAttr+" @ "+d.Commit, d.Error, d.EndedAt)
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
			TargetID  string `json:"target_id"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		t := s.target(in.TargetID)
		switch {
		case s.projects[in.ProjectID] == nil:
			return nil, notFound("project")
		case t == nil:
			return nil, notFound("target")
		}
		var last *core.Deployment
		for _, d := range s.deployments {
			if d.TargetID != t.ID {
				continue
			}
			if !deployEnded(d.State) {
				return nil, conflict("a deployment to %s is running", t.Name)
			}
			if d.ProjectID == in.ProjectID && d.State == core.DeployLive && (last == nil || d.EndedAt.After(last.EndedAt)) {
				last = d
			}
		}
		if last == nil || last.PreviousSystem == "" {
			return nil, conflict("there is no earlier system on %s to roll back to", t.Name)
		}
		d := &core.Deployment{ID: core.NewID(), ProjectID: in.ProjectID, TargetID: t.ID, Commit: last.Commit, FlakeAttr: last.FlakeAttr,
			State: core.DeployPending, System: last.PreviousSystem, PreviousSystem: last.System, StartedAt: time.Now().UTC()}
		s.deployments[d.ID] = d
		s.logs["dep:"+d.ID] = &logBuf{}
		s.publish(core.TopicDeployment, d)
		s.advance(d.ID, []depStep{
			{wait: 1200 * time.Millisecond, state: core.DeployActivating, log: fmt.Sprintf("galactus: rolling %s back to the system before %s\ngalactus: activating %s\nstopping the following units: orbit-notes.service\nactivating the configuration...\nsetting up /etc...\n", t.Name, last.Commit, d.System)},
			{wait: 3 * time.Second, state: core.DeployRolledBack, log: "starting the following units: orbit-notes.service\ngalactus: health check http://127.0.0.1:8080/healthz: 200 OK after 0.8s\ngalactus: rolled back\n"},
		})
		return d, nil
	})

	// --- backups
	api("GET /backups", func(r *http.Request) (any, error) {
		t := s.target(r.URL.Query().Get("target"))
		pid := r.URL.Query().Get("project")
		switch {
		case s.projects[pid] == nil:
			return nil, notFound("project")
		case t == nil:
			return nil, notFound("target")
		}
		b := s.backupSet(pid, t.ID)
		snaps := append([]core.BackupSnapshot{}, b.snapshots...)
		return obj{"status": b.status, "snapshots": snaps}, nil
	})
	slow("POST /backups", 2*time.Second, func(r *http.Request) (any, error) {
		var in struct {
			ProjectID string `json:"project_id"`
			TargetID  string `json:"target_id"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		t := s.target(in.TargetID)
		switch {
		case s.projects[in.ProjectID] == nil:
			return nil, notFound("project")
		case t == nil:
			return nil, notFound("target")
		}
		key := in.ProjectID + "|" + t.ID
		b := s.backups[key]
		if b == nil {
			b = s.backupSet(in.ProjectID, t.ID)
			b.status.Configured = true
			s.backups[key] = b
		}
		commit := "0000000"
		for _, d := range sorted(s.deployments, func(a, b *core.Deployment) bool { return a.StartedAt.After(b.StartedAt) }) {
			if d.ProjectID == in.ProjectID && d.TargetID == t.ID && d.State == core.DeployLive {
				commit = d.Commit
				break
			}
		}
		now := time.Now().UTC()
		snap := core.BackupSnapshot{ID: fmt.Sprintf("%x", randBytes(4)), Time: now, SizeBytes: 2_489_000_000 + uint64(now.Unix()%90_000_000), Commit: commit}
		b.snapshots = append([]core.BackupSnapshot{snap}, b.snapshots...)
		b.status.LastSuccess, b.status.LastError, b.status.Snapshots = now, "", len(b.snapshots)
		s.addAudit(t.ID, in.ProjectID, "", "backup", "snapshot "+snap.ID, "ok", now)
		return snap, nil
	})
	gatedSlow("POST /backups/restore", 2*time.Second, func(r *http.Request) (any, error) {
		var in struct {
			ProjectID  string `json:"project_id"`
			TargetID   string `json:"target_id"`
			SnapshotID string `json:"snapshot_id"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		t := s.target(in.TargetID)
		if t == nil {
			return nil, notFound("target")
		}
		for _, sn := range s.backupSet(in.ProjectID, t.ID).snapshots {
			if sn.ID == in.SnapshotID {
				s.addAudit(t.ID, in.ProjectID, "", "restore", "snapshot "+sn.ID+" from "+sn.Time.Format("2006-01-02 15:04"), "ok", time.Now())
				return empty{}, nil
			}
		}
		return nil, notFound("snapshot")
	})
}

func sortAudit(a []core.AuditEntry) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j].Time.After(a[j-1].Time); j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}
