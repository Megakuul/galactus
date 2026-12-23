package main

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// The production cluster of the fake: three machines, one of which does not
// answer, and the services of two projects.

func (s *server) seedCluster(ago func(time.Duration) time.Time) {
	const day = 24 * time.Hour
	s.targets[core.ClusterTarget] = &core.DeployTarget{ID: core.ClusterTarget, Name: core.ClusterTarget, Kind: core.TargetProduction,
		Host: "3 machines", BuildOn: "target", HostKey: fakeHostKey(), CreatedAt: ago(20 * day)}
	machine := func(id, host, address string, mb int, seen time.Duration) core.ClusterMachine {
		return core.ClusterMachine{ID: id, Name: id, Host: host, Port: 22, KeyID: "key-hetzner", HostKey: fakeHostKey(), Address: address,
			System: "x86_64-linux", MemoryMB: mb, CreatedAt: ago(20 * day), Reachable: true, LastSeen: ago(seen)}
	}
	gone := machine("node-3", "198.51.100.13", "10.87.0.3", 3200, 26*time.Minute)
	gone.Reachable, gone.Error = false, "ssh: connect to host 198.51.100.13 port 22: Connection timed out"
	service := func(id, project, name, machine, commit string, port int, spec core.ClusterServiceSpec) core.ClusterService {
		spec.Package, spec.Command, spec.HealthSeconds = name, []string{"bin/" + name}, 60
		return core.ClusterService{ID: id, ProjectID: project, Name: name, MachineID: machine, Port: port, Commit: commit,
			StorePath: storePath(name), Spec: spec, UpdatedAt: ago(2 * day), State: core.ServiceRunning}
	}
	db := service("svc-orbit-sync", "orbit-notes", "sync", "node-3", "9d1b55e03c6f", 20001, core.ClusterServiceSpec{MemoryMB: 1024, Persistent: true})
	db.State = core.ServiceDown
	s.machines["install-node-4"] = &core.MachineInstall{ID: "install-node-4", Host: "198.51.100.14", Name: "node-4", Disk: "/dev/sda", KeyID: "key-hetzner", Role: core.MachineCluster,
		State: core.MachineInterrupted, StartedAt: ago(3 * time.Hour), EndedAt: ago(170 * time.Minute),
		Error: "the server that runs Galactus restarted or crashed during the installation. The machine may be half installed"}
	s.logs["machine:install-node-4"] = &logBuf{done: true}
	s.cluster = core.ClusterView{
		Machines: []core.ClusterMachine{machine("node-1", "198.51.100.11", "10.87.0.1", 3200, 9*time.Second), machine("node-2", "198.51.100.12", "10.87.0.2", 7300, 9*time.Second), gone},
		Services: []core.ClusterService{
			service("svc-orbit-web", "orbit-notes", "web", "node-1", "9d1b55e03c6f", 20000, core.ClusterServiceSpec{MemoryMB: 512, Domains: []string{"notes.example.org", "www.notes.example.org"}, HealthPath: "/healthz"}),
			db,
			service("svc-home-status", "homelab-infra", "status", "node-2", "b27710ce4f19", 20002, core.ClusterServiceSpec{MemoryMB: 256, Domains: []string{"status.example.org"}}),
		},
	}
}

// publishCluster: locked.
func (s *server) publishCluster() { s.publish(core.TopicCluster, s.cluster) }

// joinCluster: locked.
func (s *server) joinCluster(name, host, key string) core.ClusterMachine {
	now := time.Now().UTC()
	m := core.ClusterMachine{ID: core.NewID(), Name: name, Host: host, Port: 22, KeyID: key, HostKey: fakeHostKey(),
		Address: fmt.Sprintf("10.87.0.%d", len(s.cluster.Machines)+1), System: "x86_64-linux", MemoryMB: 3200, CreatedAt: now, Reachable: true, LastSeen: now}
	s.cluster.Machines = append(slices.Clone(s.cluster.Machines), m)
	s.publishCluster()
	return m
}

// moveTo puts a service on a machine after a moment: locked.
func (s *server) moveTo(v *core.ClusterService, machineID string) {
	v.Moving = true
	s.publishCluster()
	id := v.ID
	s.after(3*time.Second, func() {
		for i := range s.cluster.Services {
			if v := &s.cluster.Services[i]; v.ID == id {
				v.MachineID, v.Moving, v.State, v.UpdatedAt = machineID, false, core.ServiceRunning, time.Now().UTC()
			}
		}
		s.publishCluster()
	})
}

// emptiest is the machine with the most memory free besides not: locked.
func (s *server) emptiest(not string) (string, error) {
	best, most := "", -1
	for _, m := range s.cluster.Machines {
		free := m.MemoryMB
		for _, v := range s.cluster.Services {
			if v.MachineID == m.ID {
				free -= v.Spec.MemoryMB
			}
		}
		if m.ID != not && m.Reachable && !m.Drained && free > most {
			best, most = m.ID, free
		}
	}
	if best == "" {
		return "", conflict("no other machine has room")
	}
	return best, nil
}

func (s *server) clusterRoutes(api apiFunc, raw rawFunc) {
	machine := func(r *http.Request) (*core.ClusterMachine, error) {
		for i := range s.cluster.Machines {
			if s.cluster.Machines[i].ID == r.PathValue("id") {
				return &s.cluster.Machines[i], nil
			}
		}
		return nil, notFound("machine")
	}
	service := func(r *http.Request) (*core.ClusterService, error) {
		for i := range s.cluster.Services {
			if s.cluster.Services[i].ID == r.PathValue("id") {
				return &s.cluster.Services[i], nil
			}
		}
		return nil, notFound("service")
	}
	api("GET /cluster", func(*http.Request) (any, error) { return s.cluster, nil })
	api("POST /cluster/machines", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		var in core.ClusterJoin
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		switch {
		case !targetName.MatchString(in.Name) || in.Host == "":
			return nil, invalid("a machine needs a name and a host")
		case s.keys[in.KeyID] == nil:
			return nil, notFound("key")
		}
		for _, m := range s.cluster.Machines {
			if m.Name == in.Name || m.Host == in.Host {
				return nil, conflict("%s (%s) is in the cluster already", m.Name, m.Host)
			}
		}
		return s.joinCluster(in.Name, in.Host, in.KeyID), nil
	})
	api("POST /cluster/machines/{id}/drain", func(r *http.Request) (any, error) {
		var in struct {
			Drain bool `json:"drain"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		m, err := machine(r)
		if err != nil {
			return nil, err
		}
		m.Drained = in.Drain
		if in.Drain {
			for i := range s.cluster.Services {
				if v := &s.cluster.Services[i]; v.MachineID == m.ID {
					if to, err := s.emptiest(m.ID); err == nil {
						s.moveTo(v, to)
					} else {
						v.MoveError = err.Error()
					}
				}
			}
		}
		s.publishCluster()
		return empty{}, nil
	})
	api("DELETE /cluster/machines/{id}", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		m, err := machine(r)
		if err != nil {
			return nil, err
		}
		for _, v := range s.cluster.Services {
			if v.MachineID == m.ID {
				return nil, conflict("%s still has %s; move it away first", m.Name, v.Name)
			}
		}
		id := m.ID
		s.cluster.Machines = slices.DeleteFunc(slices.Clone(s.cluster.Machines), func(m core.ClusterMachine) bool { return m.ID == id })
		s.publishCluster()
		return empty{}, nil
	})
	api("POST /cluster/services/{id}/move", func(r *http.Request) (any, error) {
		var in core.MoveRequest
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if in.FromBackup {
			if err := s.fresh(r); err != nil {
				return nil, err
			}
		}
		v, err := service(r)
		if err != nil {
			return nil, err
		}
		if v.State == core.ServiceDown && v.Spec.Persistent && !in.FromBackup {
			return nil, conflict("the machine of %s does not answer, so its data cannot be copied; move it from its backup", v.Name)
		}
		to := in.MachineID
		if to == "" {
			if to, err = s.emptiest(v.MachineID); err != nil {
				return nil, err
			}
		}
		s.moveTo(v, to)
		return empty{}, nil
	})
	api("DELETE /cluster/services/{id}", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		v, err := service(r)
		if err != nil {
			return nil, err
		}
		id := v.ID
		s.cluster.Services = slices.DeleteFunc(slices.Clone(s.cluster.Services), func(v core.ClusterService) bool { return v.ID == id })
		s.publishCluster()
		return empty{}, nil
	})
	raw("GET /cluster/services/{id}/logs", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		v, err := service(r)
		var name string
		if err == nil {
			name = v.Name
			if v.State == core.ServiceDown {
				err = conflict("the machine of %s does not answer", name)
			}
		}
		s.mu.Unlock()
		if err != nil {
			writeErr(w, err)
			return
		}
		var b strings.Builder
		for i := range 40 {
			fmt.Fprintf(&b, "%s node-1 %s[812]: GET / 200 in %d ms\n", time.Now().Add(time.Duration(i-40)*time.Minute).Format("2006-01-02T15:04:05-0700"), name, 3+i%7)
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(b.String()))
	})
	api("GET /cluster/services/{id}/snapshots", func(r *http.Request) (any, error) {
		v, err := service(r)
		if err != nil {
			return nil, err
		}
		out := []core.BackupSnapshot{}
		for i := range 3 {
			out = append(out, core.BackupSnapshot{ID: fmt.Sprintf("%s-%d", v.ID, i), Time: time.Now().UTC().Add(-time.Duration(1+24*i) * time.Hour), Commit: v.Commit, SizeBytes: 48 << 20})
		}
		return out, nil
	})
	api("POST /cluster/services/{id}/restore", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		var in struct {
			SnapshotID string `json:"snapshot_id"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		v, err := service(r)
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(in.SnapshotID, v.ID+"-") {
			return nil, notFound("snapshot")
		}
		return empty{}, nil
	})
}
