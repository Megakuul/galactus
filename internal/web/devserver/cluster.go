package main

import (
	"cmp"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/dnsapi"
)

// The clusters of the fake: hetzer has three machines, one of which does not
// answer, and the services of three projects; staging is a single machine.
// The first has the ID it got when there could be only one, as on servers
// that were set up before there were several.
const (
	hetzer  = "cluster"
	staging = "cl-staging"

	stagingDomain = "staging.example.net"
)

func (s *server) seedClusters(ago func(time.Duration) time.Time) {
	const day = 24 * time.Hour
	machine := func(cluster, id, host, address, key string, mb int, age, seen time.Duration) core.ClusterMachine {
		return core.ClusterMachine{ID: id, ClusterID: cluster, Name: id, Host: host, Port: 22, KeyID: key, HostKey: fakeHostKey(), Address: address,
			System: "x86_64-linux", MemoryMB: mb, CreatedAt: ago(age), Reachable: true, LastSeen: ago(seen), Update: core.SystemUpdateOn}
	}
	gone := machine(hetzer, "node-3", "198.51.100.13", "10.87.0.3", "key-hetzner", 3200, 20*day, 26*time.Minute)
	gone.Reachable, gone.Gone, gone.Error = false, true, "ssh: connect to host 198.51.100.13 port 22: Connection timed out"
	node2 := machine(hetzer, "node-2", "198.51.100.12", "10.87.0.2", "key-hetzner", 7300, 20*day, 9*time.Second)
	node2.Update = core.SystemUpdateRestart
	stage := machine(staging, "stage-1", "198.51.100.40", "10.87.0.1", "key-deploy", 3200, 10*day, 7*time.Second)
	stage.Update, stage.UpdateRetryAt = core.SystemUpdateSetupFailed, ago(-5*time.Hour)
	stage.UpdateDetail = "the new version was taken back: SSH does not answer"
	service := func(cluster, id, project, name, machine, commit string, port int, spec core.ClusterServiceSpec) core.ClusterService {
		spec.Package, spec.Command, spec.HealthSeconds = name, []string{"bin/" + name}, 60
		url := ""
		if len(spec.Domains) > 0 {
			url = "https://" + project + "." + previewDomain
			if cluster != hetzer {
				url = "https://" + project + "-staging." + stagingDomain
			}
		}
		return core.ClusterService{URL: url, ID: id, ClusterID: cluster, ProjectID: project, Name: name, MachineID: machine, Port: port, Commit: commit,
			StorePath: storePath(name), Spec: spec, UpdatedAt: ago(2 * day), State: core.ServiceRunning}
	}
	db := service(hetzer, "svc-orbit-sync", "orbit-notes", "sync", "node-3", "9d1b55e03c6f", 20001, core.ClusterServiceSpec{MemoryMB: 1024, Persistent: true})
	db.State, db.Waiting, db.LastBackup = core.ServiceDown, true, ago(7*time.Hour)
	s.machines["install-node-4"] = &core.MachineInstall{ID: "install-node-4", Host: "198.51.100.14", Name: "node-4", Disk: "/dev/sda", KeyID: "key-hetzner", Role: core.MachineCluster, ClusterID: hetzer,
		State: core.MachineInterrupted, StartedAt: ago(3 * time.Hour), EndedAt: ago(170 * time.Minute),
		Error: "the server that runs Galactus restarted or crashed during the installation. The machine may be half installed"}
	s.logs["machine:install-node-4"] = &logBuf{done: true}
	s.clusters[hetzer] = &core.ClusterView{
		Cluster: core.Cluster{ID: hetzer, Name: "hetzer", CreatedAt: ago(20 * day)},
		Machines: []core.ClusterMachine{machine(hetzer, "node-1", "198.51.100.11", "10.87.0.1", "key-hetzner", 3200, 20*day, 9*time.Second),
			node2, gone},
		Services: []core.ClusterService{
			service(hetzer, "svc-orbit-web", "orbit-notes", "web", "node-1", "9d1b55e03c6f", 20000, core.ClusterServiceSpec{MemoryMB: 512, Domains: []string{"notes.example.org", "www.notes.example.org"}, HealthPath: "/healthz"}),
			db,
			service(hetzer, "svc-home-status", "homelab-infra", "status", "node-2", "b27710ce4f19", 20002, core.ClusterServiceSpec{MemoryMB: 256, Domains: []string{"status.example.org"}}),
			service(hetzer, "svc-galactus-docs", "galactus", "docs", "node-2", "3f9a2c1b88d0", 20003, core.ClusterServiceSpec{MemoryMB: 128, Domains: []string{"docs.galactus.example.org"}}),
		},
	}
	old := service(hetzer, "svc-home-metrics", "homelab-infra", "metrics", "node-1", "77d0c2e91a4b", 20004, core.ClusterServiceSpec{MemoryMB: 256, Persistent: true})
	s.clusters[hetzer].Leftovers = []core.ClusterLeftover{{ClusterService: old, RemovedAt: ago(4 * day)}}
	s.clusters[hetzer].Secrets = []core.ProjectSecret{
		{ProjectID: "orbit-notes", Name: "SMTP_PASSWORD", SetAt: ago(6 * day)},
		{ProjectID: "orbit-notes", Name: "STRIPE_KEY", SetAt: ago(2 * day)},
		{ProjectID: "pathtracer", Name: "MAPS_API_KEY", Missing: true},
	}
	defer s.seedCertificates(ago)
	s.clusters[staging] = &core.ClusterView{
		Cluster:  core.Cluster{ID: staging, Name: "staging", Domain: stagingDomain, CreatedAt: ago(10 * day)},
		Machines: []core.ClusterMachine{stage},
		Services: []core.ClusterService{
			service(staging, "svc-stage-web", "orbit-notes", "web", "stage-1", "a41c9e7d02b6", 20000, core.ClusterServiceSpec{MemoryMB: 512, Domains: []string{"staging.notes.example.org"}, HealthPath: "/healthz"}),
			service(staging, "svc-stage-sync", "orbit-notes", "sync", "stage-1", "a41c9e7d02b6", 20001, core.ClusterServiceSpec{MemoryMB: 512, Persistent: true}),
			service(staging, "svc-stage-viewer", "pathtracer", "viewer", "stage-1", "c8e2f1a09b34", 20002, core.ClusterServiceSpec{MemoryMB: 256, Domains: []string{"viewer.example.org"}}),
		},
		Leftovers: []core.ClusterLeftover{},
		Secrets:   []core.ProjectSecret{},
	}
}

// seedCertificates: the address of one project has its certificate, that of
// the other waits for the DNS.
func (s *server) seedCertificates(ago func(time.Duration) time.Time) {
	for i := range s.clusters[staging].Services {
		v := &s.clusters[staging].Services[i]
		v.DomainCertificates = fakeCertificates(v.Spec.Domains, ago(9*24*time.Hour))
		if v.URL == "" {
			continue
		}
		v.Certificate = fakeCertificate(strings.TrimPrefix(v.URL, "https://"), ago(9*24*time.Hour))
		if v.ProjectID == "pathtracer" {
			v.AddressError = v.Certificate.Domain + " has no DNS record. Point *." + stagingDomain + " to every server of the cluster, and open their port 80"
			v.URL = "https://" + v.ProjectID + "." + previewDomain
			v.Certificate = &core.AddressCertificate{Domain: v.Certificate.Domain, State: core.CertificateWaiting, Error: v.AddressError}
		}
	}
}

func fakeCertificate(domain string, from time.Time) *core.AddressCertificate {
	return &core.AddressCertificate{Domain: domain, State: core.CertificateValid, Issuer: "Let's Encrypt", StartsAt: from, EndsAt: from.Add(90 * 24 * time.Hour)}
}

func fakeCertificates(domains []string, from time.Time) []core.AddressCertificate {
	var out []core.AddressCertificate
	for _, d := range domains {
		out = append(out, *fakeCertificate(d, from))
	}
	return out
}

// fakeCheck: an address is as its certificate says; domains of the user's own
// are behind a proxy, or have no server that answers, by turns.
func fakeCheck(c *core.ClusterView, v *core.ClusterService, domain string) core.DomainCheck {
	now := time.Now().UTC()
	out := core.DomainCheck{Domain: domain, Record: domain, Records: fakeDNS(c).Records, Addresses: []string{}, CheckedAt: now}
	add := func(name string, state core.CheckState, detail, hint string) {
		out.Steps = append(out.Steps, core.CheckStep{Name: name, State: state, Detail: detail, Hint: hint})
	}
	served := func() {
		out.Certificate = &core.ServedCertificate{Issuer: "Let's Encrypt", StartsAt: now.Add(-9 * 24 * time.Hour), EndsAt: now.Add(81 * 24 * time.Hour)}
		add(core.CheckCertificate, core.CheckOK, "Visitors get a valid certificate from Let's Encrypt.", "")
	}
	own := v.Certificate == nil || v.Certificate.Domain != domain
	if !own {
		out.Record = "*." + c.Domain
	}
	switch {
	case !own && v.Certificate.State != core.CertificateValid:
		add(core.CheckDNS, core.CheckFailed, "There is no DNS record for "+domain+".", "Create the record below where you manage the domain. If you just did, name servers may remember for a while that it was missing.")
		add(core.CheckReach, core.CheckSkipped, "Not checked: the step before has to work first.", "")
		add(core.CheckCertificate, core.CheckSkipped, "Not checked: the step before has to work first.", "")
	case own && slices.Index(v.Spec.Domains, domain)%2 == 1:
		out.Addresses = []string{"198.51.100.13"}
		add(core.CheckDNS, core.CheckOK, "Leads to node-3.", "")
		add(core.CheckReach, core.CheckFailed, domain+" does not answer on port 80 in time.", "Port 80 of the servers has to be open, also in the firewall of your provider.")
		add(core.CheckCertificate, core.CheckFailed, "Port 443 does not answer in time.", "")
	case own:
		out.Proxied, out.Addresses = true, []string{"203.0.113.9"}
		add(core.CheckDNS, core.CheckOK, "Leads to 203.0.113.9, which is no server of this cluster.", "")
		add(core.CheckReach, core.CheckOK, "Requests arrive at this cluster.", "")
		served()
	default:
		out.Addresses = []string{"198.51.100.40"}
		add(core.CheckDNS, core.CheckOK, "Leads to stage-1.", "")
		add(core.CheckReach, core.CheckOK, "Requests arrive at this cluster.", "")
		served()
	}
	return out
}

// clusterList is every cluster, by name: locked.
func (s *server) clusterList() []*core.ClusterView {
	for _, c := range s.clusters {
		for i := range c.Services {
			c.Services[i].IfLost = fakeIfLost(c, c.Services[i])
		}
	}
	return sorted(s.clusters, func(a, b *core.ClusterView) bool { return a.Name < b.Name })
}

// fakeIfLost is what would happen to a service if its server died now: nil when
// it has.
func fakeIfLost(c *core.ClusterView, v core.ClusterService) *core.IfLost {
	to := ""
	for _, m := range c.Machines {
		switch {
		case m.ID == v.MachineID && !m.Reachable:
			return nil
		case m.ID != v.MachineID && m.Reachable && !m.Drained && to == "":
			to = m.ID
		}
	}
	waits := func(why string) *core.IfLost {
		return &core.IfLost{Does: core.LostWaits, Why: why, Text: "It would be down until the server is back or you decide: " + why + "."}
	}
	switch {
	case to == "" && len(c.Machines) < 2:
		return waits("the cluster has no other server")
	case to == "":
		return waits("no other server has room for it")
	case v.FailoverLossMinutes > 0:
		return &core.IfLost{Does: core.LostCopy, MachineID: to, AfterMinutes: 3, LossMinutes: v.FailoverLossMinutes,
			Text: fmt.Sprintf("After about 4 minutes it would go on on %s with a copy of its data. What was written in the last %d min could be lost. This works without Galactus too.", to, v.FailoverLossMinutes)}
	case v.FailoverMinutes > 0:
		return &core.IfLost{Does: core.LostBackup, MachineID: to, AfterMinutes: v.FailoverMinutes, NeedsGalactus: true,
			Text: fmt.Sprintf("After %d minutes Galactus would start it on another server from its latest backup. Everything written since that backup would be lost.", v.FailoverMinutes)}
	case v.Spec.Persistent:
		return waits("it has data and is set to wait for you")
	}
	return &core.IfLost{Does: core.LostMoves, MachineID: to, AfterMinutes: 3, Text: "After about 4 minutes it would run on " + to + ". This works without Galactus too."}
}

// clusterNamed finds a cluster by ID or name: locked.
func (s *server) clusterNamed(idOrName string) *core.ClusterView {
	for _, c := range s.clusters {
		if c.ID == idOrName || c.Name == idOrName {
			return c
		}
	}
	return nil
}

// publishClusters: locked.
func (s *server) publishClusters() {
	s.publish(core.TopicClusters, s.clusterList())
	s.publish(core.TopicTrouble, s.trouble())
}

// joinCluster: locked.
func (s *server) joinCluster(c *core.ClusterView, name, host, key string) core.ClusterMachine {
	now := time.Now().UTC()
	m := core.ClusterMachine{ID: core.NewID(), ClusterID: c.ID, Name: name, Host: host, Port: 22, KeyID: key, HostKey: fakeHostKey(),
		Address: fmt.Sprintf("10.87.0.%d", len(c.Machines)+1), System: "x86_64-linux", MemoryMB: 3200, CreatedAt: now, Reachable: true, LastSeen: now, Update: core.SystemUpdateOn}
	c.Machines = append(c.Machines, m)
	s.addAudit(c.ID, "", "", "join", name+" ("+host+")", "joined", now)
	s.publishClusters()
	return m
}

// moveTo puts a service on a machine after a moment: locked.
func (s *server) moveTo(v *core.ClusterService, machineID string) {
	v.Moving = true
	s.publishClusters()
	id := v.ID
	s.after(3*time.Second, func() {
		if c, v := s.clusterService(id); v != nil {
			v.MachineID, v.Moving, v.Waiting, v.State, v.UpdatedAt = machineID, false, false, core.ServiceRunning, time.Now().UTC()
			s.addAudit(c.ID, v.ProjectID, "", "move", v.Name, "ok", v.UpdatedAt)
		}
		s.publishClusters()
	})
}

// restoreStep goes through a restore: locked. The oldest snapshot fails.
func (s *server) restoreStep(id string, r core.ServiceRestore, fails bool, i int) {
	c, v := s.clusterService(id)
	if v == nil {
		return
	}
	steps := []string{core.RestoreSave, core.RestoreStop, core.RestoreCopy, core.RestoreStart, core.RestoreCheck}
	switch {
	case i == len(steps), fails && i == 3:
		r.EndedAt = time.Now().UTC()
		if fails {
			r.Error = "the restore stopped halfway, so the data may be a mixture of old and restored files: restore again, this snapshot or the one made just before. The storage does not answer"
		}
		result := "restored; the data before it is saved"
		if v.State = core.ServiceRunning; fails {
			v.State, result = core.ServiceFailing, r.Error
		}
		s.addAudit(c.ID, v.ProjectID, "", "restore", v.Name, result, r.EndedAt)
	default:
		if r.Step = steps[i]; i == 1 {
			r.SavedAt = time.Now().UTC()
		}
		s.after(1500*time.Millisecond, func() { s.restoreStep(id, r, fails, i+1) })
	}
	v.Restore = &r
	s.publishClusters()
}

// clusterService finds a service and its cluster: locked.
func (s *server) clusterService(id string) (*core.ClusterView, *core.ClusterService) {
	for _, c := range s.clusters {
		for i := range c.Services {
			if c.Services[i].ID == id {
				return c, &c.Services[i]
			}
		}
	}
	return nil, nil
}

// clusterMachine finds a machine and its cluster: locked.
func (s *server) clusterMachine(id string) (*core.ClusterView, *core.ClusterMachine) {
	for _, c := range s.clusters {
		for i := range c.Machines {
			if c.Machines[i].ID == id {
				return c, &c.Machines[i]
			}
		}
	}
	return nil, nil
}

// emptiest is the machine of the cluster with the most memory free besides
// not: locked.
func (s *server) emptiest(c *core.ClusterView, not string) (string, error) {
	best, most := "", -1
	for _, m := range c.Machines {
		free := m.MemoryMB
		for _, v := range c.Services {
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

// fakeDNS has a domain in every state, by turns.
func fakeDNS(c *core.ClusterView) core.ClusterDNS {
	out := core.ClusterDNS{Records: []core.DNSRecord{}, Domains: []core.ClusterDomain{}}
	up, down := []core.DNSRecord{}, []core.DNSRecord{}
	for _, m := range c.Machines {
		rec := core.DNSRecord{MachineID: m.ID, Type: "A", Value: m.Host}
		out.Records = append(out.Records, rec)
		if m.Reachable {
			up = append(up, rec)
		} else {
			down = append(down, rec)
		}
	}
	// The first server is missing in the record of the cluster's own domain.
	if c.Domain != "" {
		d := core.ClusterDomain{Domain: "*." + c.Domain, State: core.DomainMissing, Records: []core.DNSRecord{}, Others: []string{}, Problems: []core.DomainProblem{}}
		if len(up) > 0 {
			d.State, d.Records = core.DomainOK, up[min(1, len(up)-1):]
		}
		out.Domains = append(out.Domains, d)
	}
	for _, v := range c.Services {
		for _, name := range v.Spec.Domains {
			d := core.ClusterDomain{Domain: name, ProjectID: v.ProjectID, State: core.DomainMissing, Records: []core.DNSRecord{}, Others: []string{}, Problems: []core.DomainProblem{}}
			switch i := len(out.Domains) % 8; {
			case i == 0 && len(up) > 0:
				d.State, d.Records = core.DomainOK, up[len(up)-1:]
			case i == 6:
				d.State, d.Others = core.DomainElsewhere, []string{"203.0.113.9"}
				d.Problems = []core.DomainProblem{{Address: "203.0.113.9", Why: "something else answers there (status 404)"}}
			case i == 2 && len(down) > 0:
				d.State, d.Records = core.DomainDown, down[:1]
			case i == 4 && len(up) > 0:
				d.State, d.Records, d.Others = core.DomainPartly, up[:1], []string{"2001:db8::9"}
				d.Problems = []core.DomainProblem{{Address: "2001:db8::9", Why: "no answer on port 80"}}
			case i == 5:
				d.State, d.Error = core.DomainUnknown, "the name server did not answer in time"
			case i == 1:
				d.State, d.Others = core.DomainOK, []string{"104.16.0.1", "104.16.0.2"}
			case i == 7 && len(up) > 0:
				d.State, d.Records = core.DomainBlocked, up[:1]
				d.Problems = []core.DomainProblem{{Address: up[0].Value, Why: "no answer on port 80: connection refused"}}
			}
			out.Domains = append(out.Domains, d)
		}
	}
	return out
}

var secretRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (s *server) clusterRoutes(api apiFunc, raw rawFunc) {
	cluster := func(r *http.Request) (*core.ClusterView, error) {
		if c := s.clusters[r.PathValue("id")]; c != nil {
			return c, nil
		}
		return nil, notFound("cluster")
	}
	machine := func(r *http.Request) (*core.ClusterView, *core.ClusterMachine, error) {
		if c, m := s.clusterMachine(r.PathValue("id")); m != nil {
			return c, m, nil
		}
		return nil, nil, notFound("machine")
	}
	service := func(r *http.Request) (*core.ClusterView, *core.ClusterService, error) {
		if c, v := s.clusterService(r.PathValue("id")); v != nil {
			return c, v, nil
		}
		return nil, nil, notFound("service")
	}
	// name reads the name for the cluster id, "" for a new one.
	name := func(r *http.Request, id string) (string, error) {
		var in struct {
			Name string `json:"name"`
		}
		if err := decode(r, &in); err != nil {
			return "", err
		}
		if !nameRE.MatchString(in.Name) {
			return "", invalid("cluster name %q: use lowercase letters, digits and dashes", in.Name)
		}
		if o := s.clusterNamed(in.Name); o != nil && o.ID != id {
			return "", conflict("the name %q belongs to another cluster", in.Name)
		}
		return in.Name, nil
	}
	api("GET /clusters", func(*http.Request) (any, error) { return s.clusterList(), nil })
	api("POST /clusters", func(r *http.Request) (any, error) {
		n, err := name(r, "")
		if err != nil {
			return nil, err
		}
		c := &core.ClusterView{Cluster: core.Cluster{ID: core.NewID(), Name: n, CreatedAt: time.Now().UTC()},
			Machines: []core.ClusterMachine{}, Services: []core.ClusterService{}, Leftovers: []core.ClusterLeftover{}, Secrets: []core.ProjectSecret{}}
		s.clusters[c.ID] = c
		s.addAudit(c.ID, "", "", "create cluster", n, "created", c.CreatedAt)
		s.publishClusters()
		return c.Cluster, nil
	})
	api("PUT /clusters/{id}", func(r *http.Request) (any, error) {
		c, err := cluster(r)
		if err != nil {
			return nil, err
		}
		n, err := name(r, c.ID)
		if err != nil {
			return nil, err
		}
		s.addAudit(c.ID, "", "", "rename cluster", c.Name+" to "+n, "renamed", time.Now())
		c.Name = n
		s.publishClusters()
		return c.Cluster, nil
	})
	api("PUT /clusters/{id}/domain", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		c, err := cluster(r)
		if err != nil {
			return nil, err
		}
		var in struct {
			Domain string `json:"domain"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if in.Domain != "" && !strings.Contains(in.Domain, ".") {
			return nil, invalid("%q is not a domain name such as apps.example.org", in.Domain)
		}
		for _, o := range s.clusters {
			if o != c && in.Domain != "" && o.Domain == in.Domain {
				return nil, conflict("%s is the domain of the cluster %s", in.Domain, o.Name)
			}
		}
		// As if the certificates came at once.
		for i := range c.Services {
			if v := &c.Services[i]; v.URL != "" {
				name, _, _ := strings.Cut(strings.TrimPrefix(v.URL, "https://"), ".")
				v.URL = "https://" + name + "." + cmp.Or(in.Domain, previewDomain)
				v.AddressError, v.Certificate = "", nil
				if in.Domain != "" {
					v.Certificate = fakeCertificate(name+"."+in.Domain, time.Now().UTC())
				}
			}
		}
		s.addAudit(c.ID, "", "", "set domain", cmp.Or(c.Domain, "-")+" to "+cmp.Or(in.Domain, "-"), "set", time.Now())
		c.Domain = in.Domain
		s.publishClusters()
		return c.Cluster, nil
	})
	api("PUT /clusters/{id}/projects/{project}/secrets", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		c, err := cluster(r)
		if err != nil {
			return nil, err
		}
		var in struct {
			Values map[string]string `json:"values"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		project := r.PathValue("project")
		if s.projects[project] == nil {
			return nil, notFound("project")
		}
		now := time.Now().UTC()
		for name, value := range in.Values {
			if !secretRE.MatchString(name) || strings.TrimSpace(value) == "" {
				return nil, invalid("%q needs the name of an environment variable and a value", name)
			}
		}
		if len(in.Values) == 0 {
			return nil, invalid("no secret was given")
		}
		// As on the server, the values go nowhere from here.
		c.Secrets = slices.DeleteFunc(slices.Clone(c.Secrets), func(x core.ProjectSecret) bool {
			_, again := in.Values[x.Name]
			return x.ProjectID == project && again
		})
		for name := range in.Values {
			c.Secrets = append(c.Secrets, core.ProjectSecret{ProjectID: project, Name: name, SetAt: now})
			s.addAudit(c.ID, project, "", "set secret", name, "set", now)
		}
		s.publishClusters()
		return empty{}, nil
	})
	api("DELETE /clusters/{id}/projects/{project}/secrets/{name}", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		c, err := cluster(r)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(c.Secrets, func(x core.ProjectSecret) bool {
			return x.ProjectID == r.PathValue("project") && x.Name == r.PathValue("name")
		})
		if i < 0 {
			return nil, notFound("secret")
		}
		s.addAudit(c.ID, r.PathValue("project"), "", "delete secret", r.PathValue("name"), "deleted", time.Now())
		c.Secrets = slices.Delete(slices.Clone(c.Secrets), i, i+1)
		s.publishClusters()
		return empty{}, nil
	})
	api("DELETE /clusters/{id}", func(r *http.Request) (any, error) {
		c, err := cluster(r)
		if err != nil {
			return nil, err
		}
		if len(c.Machines) > 0 {
			return nil, conflict("%s still has %d machine(s); remove them first", c.Name, len(c.Machines))
		}
		for _, m := range s.machines {
			if m.ClusterID == c.ID && (m.State == core.MachineInstalling || m.State == core.MachineQueued) {
				return nil, conflict("%s is being installed for %s", m.Name, c.Name)
			}
		}
		delete(s.clusters, c.ID)
		s.publishClusters()
		return empty{}, nil
	})
	api("GET /clusters/{id}/dns", func(r *http.Request) (any, error) {
		c, err := cluster(r)
		if err != nil {
			return nil, err
		}
		return fakeDNS(c), nil
	})
	api("PUT /clusters/{id}/dns", func(r *http.Request) (any, error) {
		var in struct {
			Provider string `json:"provider"`
			Token    string `json:"token"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		c, err := cluster(r)
		if err != nil {
			return nil, err
		}
		if in.Provider == "" {
			c.DNS = nil
			s.publishClusters()
			return empty{}, nil
		}
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		if !slices.Contains(dnsapi.Providers, in.Provider) {
			return nil, invalid("the DNS provider is one of %s", strings.Join(dnsapi.Providers, ", "))
		}
		if in.Token == "" {
			return nil, invalid("enter the API token as the provider shows it")
		}
		c.DNS = &core.DNSKeeper{Provider: in.Provider, Working: true}
		s.publishClusters()
		return empty{}, nil
	})
	api("GET /clusters/{id}/audit", func(r *http.Request) (any, error) {
		c, err := cluster(r)
		if err != nil {
			return nil, err
		}
		out := []core.AuditEntry{}
		for _, a := range s.audit {
			if a.ClusterID == c.ID {
				out = append(out, a)
			}
		}
		// Seeded and live entries are appended out of order.
		slices.SortStableFunc(out, func(a, b core.AuditEntry) int { return b.Time.Compare(a.Time) })
		return limited(r, out)
	})
	api("POST /clusters/{id}/machines", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		c, err := cluster(r)
		if err != nil {
			return nil, err
		}
		var in core.ClusterJoin
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		switch {
		case !nameRE.MatchString(in.Name) || in.Host == "":
			return nil, invalid("a machine needs a name and a host")
		case s.keys[in.KeyID] == nil:
			return nil, notFound("key")
		}
		for _, o := range s.clusters {
			for _, m := range o.Machines {
				if (o == c && m.Name == in.Name) || m.Host == in.Host {
					return nil, conflict("%s (%s) is in %s already", m.Name, m.Host, o.Name)
				}
			}
		}
		return s.joinCluster(c, in.Name, in.Host, in.KeyID), nil
	})
	api("POST /clusters/machines/{id}/updates", func(r *http.Request) (any, error) {
		_, m, err := machine(r)
		if err != nil {
			return nil, err
		}
		if m.Update != core.SystemUpdateSetupFailed {
			return nil, conflict("there is nothing to set up on %s", m.Name)
		}
		m.Update, m.UpdateDetail, m.UpdateRetryAt = core.SystemUpdateSetup, "builds the new version", time.Time{}
		s.publishClusters()
		id := m.ID
		s.after(6*time.Second, func() {
			if _, m := s.clusterMachine(id); m != nil {
				m.Update, m.UpdateDetail = core.SystemUpdateOn, ""
			}
			s.publishClusters()
		})
		return struct{}{}, nil
	})
	api("POST /clusters/machines/{id}/drain", func(r *http.Request) (any, error) {
		var in struct {
			Drain bool `json:"drain"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		c, m, err := machine(r)
		if err != nil {
			return nil, err
		}
		m.Drained = in.Drain
		if in.Drain {
			for i := range c.Services {
				if v := &c.Services[i]; v.MachineID == m.ID {
					if to, err := s.emptiest(c, m.ID); err == nil {
						s.moveTo(v, to)
					} else {
						v.MoveError = err.Error()
					}
				}
			}
		}
		s.publishClusters()
		return empty{}, nil
	})
	api("DELETE /clusters/machines/{id}", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		c, m, err := machine(r)
		if err != nil {
			return nil, err
		}
		for _, v := range c.Services {
			if v.MachineID == m.ID {
				return nil, conflict("%s still has %s; move it away first", m.Name, v.Name)
			}
		}
		id := m.ID
		c.Machines = slices.DeleteFunc(slices.Clone(c.Machines), func(m core.ClusterMachine) bool { return m.ID == id })
		s.publishClusters()
		return empty{}, nil
	})
	api("DELETE /clusters/leftovers/{id}", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		for _, c := range s.clusters {
			for i, l := range c.Leftovers {
				if l.ID == r.PathValue("id") {
					c.Leftovers = slices.Delete(slices.Clone(c.Leftovers), i, i+1)
					s.addAudit(c.ID, l.ProjectID, "", "delete data", l.Name, "deleted", time.Now())
					s.publishClusters()
					return empty{}, nil
				}
			}
		}
		return nil, notFound("data of a removed service")
	})
	api("POST /clusters/services/{id}/move", func(r *http.Request) (any, error) {
		var in core.MoveRequest
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if in.FromBackup {
			if err := s.fresh(r); err != nil {
				return nil, err
			}
		}
		c, v, err := service(r)
		if err != nil {
			return nil, err
		}
		if v.State == core.ServiceDown && v.Spec.Persistent && !in.FromBackup {
			return nil, conflict("the machine of %s does not answer, so its data cannot be copied; move it from its backup", v.Name)
		}
		to := in.MachineID
		if to == "" {
			if to, err = s.emptiest(c, v.MachineID); err != nil {
				return nil, err
			}
		}
		s.moveTo(v, to)
		return empty{}, nil
	})
	api("POST /clusters/services/{id}/publish", func(r *http.Request) (any, error) {
		var in struct {
			Public bool `json:"public"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if in.Public {
			if err := s.fresh(r); err != nil {
				return nil, err
			}
		}
		c, v, err := service(r)
		if err != nil {
			return nil, err
		}
		if v.URL == "" {
			return nil, invalid("no address leads to %s, so there is nothing to open", v.Name)
		}
		v.Published = in.Public
		what, result := "close address", "behind the login"
		if in.Public {
			what, result = "open address", "open to everyone"
		}
		s.addAudit(c.ID, v.ProjectID, "", what, v.URL+" ("+v.Name+")", result, time.Now().UTC())
		s.publishClusters()
		return empty{}, nil
	})
	api("PUT /clusters/services/{id}/failover", func(r *http.Request) (any, error) {
		var in core.Failover
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if in != (core.Failover{}) {
			if err := s.fresh(r); err != nil {
				return nil, err
			}
		}
		c, v, err := service(r)
		if err != nil {
			return nil, err
		}
		if !v.Spec.Persistent {
			return nil, invalid("%s has no data, so it starts on another server by itself anyway", v.Name)
		}
		if in.Minutes != 0 && (in.Minutes < core.MinFailover || in.Minutes > core.MaxFailover) {
			return nil, invalid("between %d and %d minutes, or 0 to wait for you", core.MinFailover, core.MaxFailover)
		}
		if in.LossMinutes != 0 && (in.Minutes != 0 || in.LossMinutes < 1 || in.LossMinutes > core.MaxFailover) {
			return nil, invalid("lose at most 1 to %d minutes, without a time for the backup", core.MaxFailover)
		}
		v.FailoverMinutes, v.FailoverLossMinutes, v.FailoverAt = in.Minutes, in.LossMinutes, time.Time{}
		if v.Waiting && in.Minutes > 0 {
			v.FailoverAt = time.Now().UTC().Add(time.Duration(in.Minutes) * time.Minute)
		}
		s.addAudit(c.ID, v.ProjectID, "", "set failover", v.Name, "set", time.Now().UTC())
		s.publishClusters()
		return empty{}, nil
	})
	api("POST /clusters/services/{id}/check", func(r *http.Request) (any, error) {
		var in struct {
			Domain string `json:"domain"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		c, v, err := service(r)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(v.Spec.Domains, in.Domain) && (v.Certificate == nil || v.Certificate.Domain != in.Domain) {
			return nil, invalid("%q is no domain of %s", in.Domain, v.Name)
		}
		return fakeCheck(c, v, in.Domain), nil
	})
	api("POST /clusters/services/{id}/certificate", func(r *http.Request) (any, error) {
		c, v, err := service(r)
		if err != nil {
			return nil, err
		}
		var in struct {
			Domain string `json:"domain"`
		}
		if r.ContentLength != 0 {
			if err := decode(r, &in); err != nil {
				return nil, err
			}
		}
		if slices.Contains(v.Spec.Domains, in.Domain) {
			v.DomainCertificates = slices.DeleteFunc(slices.Clone(v.DomainCertificates), func(c core.AddressCertificate) bool { return c.Domain == in.Domain })
			v.DomainCertificates = append(v.DomainCertificates, *fakeCertificate(in.Domain, time.Now().UTC()))
			s.addAudit(c.ID, v.ProjectID, "", "reissue certificate", in.Domain, "issued", time.Now().UTC())
			s.publishClusters()
			return empty{}, nil
		}
		if v.Certificate == nil {
			return nil, invalid("no address under a domain of the cluster leads to %s, so Galactus orders no certificate for it", v.Name)
		}
		if v.Certificate.State == core.CertificateOrdering {
			return nil, conflict("the certificate for %s is being ordered already", v.Certificate.Domain)
		}
		// Copied: what was published before may still be being written.
		busy := *v.Certificate
		busy.State = core.CertificateOrdering
		v.Certificate = &busy
		s.addAudit(c.ID, v.ProjectID, "", "reissue certificate", busy.Domain, "issued", time.Now().UTC())
		s.publishClusters()
		id := v.ID
		s.after(3*time.Second, func() {
			if _, v := s.clusterService(id); v != nil && v.Certificate != nil {
				v.Certificate, v.AddressError = fakeCertificate(v.Certificate.Domain, time.Now().UTC()), ""
				v.URL = "https://" + v.Certificate.Domain
			}
			s.publishClusters()
		})
		return empty{}, nil
	})
	api("DELETE /clusters/services/{id}", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		c, v, err := service(r)
		if err != nil {
			return nil, err
		}
		id := v.ID
		c.Services = slices.DeleteFunc(slices.Clone(c.Services), func(v core.ClusterService) bool { return v.ID == id })
		s.publishClusters()
		return empty{}, nil
	})
	raw("GET /clusters/services/{id}/logs", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		_, v, err := service(r)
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
	api("GET /clusters/services/{id}/snapshots", func(r *http.Request) (any, error) {
		_, v, err := service(r)
		if err != nil {
			return nil, err
		}
		out := []core.BackupSnapshot{}
		for i := range 3 {
			out = append(out, core.BackupSnapshot{ID: fmt.Sprintf("%s-%d", v.ID, i), Time: time.Now().UTC().Add(-time.Duration(1+24*i) * time.Hour), Commit: v.Commit, SizeBytes: 48 << 20})
		}
		return out, nil
	})
	api("POST /clusters/services/{id}/restore", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		var in struct {
			SnapshotID string `json:"snapshot_id"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		_, v, err := service(r)
		if err != nil {
			return nil, err
		}
		n, ok := strings.CutPrefix(in.SnapshotID, v.ID+"-")
		i, err := strconv.Atoi(n)
		if !ok || err != nil {
			return nil, notFound("snapshot")
		}
		if v.Restore != nil && v.Restore.EndedAt.IsZero() {
			return nil, conflict("the project's services there are busy with a restore of %s", v.Name)
		}
		now := time.Now().UTC()
		s.restoreStep(v.ID, core.ServiceRestore{Snapshot: in.SnapshotID, Backup: now.Add(-time.Duration(1+24*i) * time.Hour), SizeBytes: 48 << 20, StartedAt: now}, i == 2, 0)
		return empty{}, nil
	})
}
