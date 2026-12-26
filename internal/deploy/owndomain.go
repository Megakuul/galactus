package deploy

import (
	"context"
	"errors"
	"maps"
	"net"
	"net/url"
	"slices"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// A project can have host names of the user's own next to its address. The
// user gives them when deploying, not in galactus.json, so no commit is needed
// and no agent is involved. They belong to the service that the address leads
// to and from there on work like the "domains" of the declaration: the
// machines of the cluster answer for them.

const nsOwnDomains = "deploy.domains"

type ownDomains struct {
	ProjectID string   `json:"project_id"`
	ClusterID string   `json:"cluster_id"`
	Domains   []string `json:"domains"`
}

func (s *Service) loadOwnDomains(ctx context.Context) error {
	all, err := kvListJSON[ownDomains](ctx, s.store, nsOwnDomains)
	if err != nil {
		return err
	}
	s.ownDomains = map[hold][]string{}
	for _, d := range all {
		s.ownDomains[hold{d.ClusterID, d.ProjectID}] = d.Domains
	}
	return nil
}

func (s *Service) ownDomainsOf(h hold) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ownDomains[h]
}

func ownDomainsKey(h hold) string { return h.projectID + "/" + h.clusterID }

func (s *Service) setOwnDomains(ctx context.Context, h hold, domains []string) error {
	if slices.Equal(domains, s.ownDomainsOf(h)) {
		return nil
	}
	var err error
	if len(domains) == 0 {
		if err = s.store.KVDelete(ctx, nsOwnDomains, ownDomainsKey(h)); errors.Is(err, core.ErrNotFound) {
			err = nil
		}
	} else {
		err = kvPutJSON(ctx, s.store, nsOwnDomains, ownDomainsKey(h), ownDomains{h.projectID, h.clusterID, domains})
	}
	if err != nil {
		return err
	}
	s.mu.Lock()
	if len(domains) == 0 {
		delete(s.ownDomains, h)
	} else {
		s.ownDomains[h] = domains
	}
	s.mu.Unlock()
	s.publishClusters()
	return nil
}

// reservedDomain refuses names that Galactus gives out itself, whoever asks for
// them: a project that takes one would be open to everyone there, although
// opening an address is an administrator's to do.
func (s *Service) reservedDomain(d string) error {
	preview := strings.ToLower(strings.TrimSpace(s.cfg.PreviewDomain))
	var console string
	if u, err := url.Parse(s.cfg.PublicURL); err == nil {
		console = strings.ToLower(u.Hostname())
	}
	switch {
	case preview != "" && (d == preview || strings.HasSuffix(d, "."+preview)):
		return invalidf("%s is under the preview domain, which leads to Galactus: choose the project's address for that", d)
	case console != "" && d == console:
		return invalidf("%s is the address of Galactus itself", d)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.domains {
		if c != "" && underDomain([]string{d}, c) != "" {
			return invalidf("names under %s are the addresses of projects: choose %s as the project's address when you deploy", c, d)
		}
	}
	return nil
}

// wantedDomains checks the domains a deployment asks for. Without any (nil)
// they are those the project has.
func (s *Service) wantedDomains(h hold, want []string, svcs []clusterService) ([]string, error) {
	if want == nil {
		return s.ownDomainsOf(h), nil
	}
	out := []string{}
	for _, d := range want {
		if !publicHostRE.MatchString(d) || len(d) > 253 || net.ParseIP(d) != nil {
			return nil, invalidf("the domain %q must be a full lowercase host name, like app.example.org", d)
		}
		if err := s.reservedDomain(d); err != nil {
			return nil, err
		}
		for _, v := range svcs {
			if v.ProjectID != h.projectID && slices.Contains(v.Spec.Domains, d) {
				return nil, invalidf("the domain %s belongs to the service %s of another project", d, v.Name)
			}
		}
		if !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out, nil
}

// withDomains adds the user's domains to the service the address leads to. ok
// is false if there is no such service. A domain that the declaration gives to
// a service stays there.
func withDomains(specs map[string]core.ClusterServiceSpec, domains []string) (out map[string]core.ClusterServiceSpec, ok bool) {
	var svcs []clusterService
	declared := map[string]bool{}
	for _, name := range sortedKeys(specs) {
		svcs = append(svcs, clusterService{Name: name, Spec: specs[name]})
		for _, d := range specs[name].Domains {
			declared[d] = true
		}
	}
	i := entry(svcs, "")
	if i < 0 {
		return specs, false
	}
	spec := svcs[i].Spec
	spec.Domains = slices.Clone(spec.Domains)
	for _, d := range domains {
		if !declared[d] {
			spec.Domains = append(spec.Domains, d)
		}
	}
	out = maps.Clone(specs)
	out[svcs[i].Name] = spec
	return out, true
}

// specsOf is what a deployment runs: what its commit declares, with the
// domains the project has now. They are not part of a version, so a rollback
// keeps them.
func (s *Service) specsOf(rec *record) map[string]core.ClusterServiceSpec {
	specs, _ := withDomains(rec.Services, s.ownDomainsOf(hold{rec.ClusterID, rec.ProjectID}))
	return specs
}
