package deploy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// Every project that is deployed is reachable at <name>.<preview domain>.
// The wildcard record of that domain points to the control plane, so nobody
// has to set up DNS or a certificate for it: internal/preview answers for the
// name, checks the login and passes requests on through DialApp. The user can
// open an address to everyone (PublishService).

const nsAddresses = "deploy.addresses"

// address is a name and what has it: a project in a cluster. A project has at
// most one in each.
type address struct {
	Name      string    `json:"name"`
	ProjectID string    `json:"project_id"`
	ClusterID string    `json:"cluster_id"`
	CreatedAt time.Time `json:"created_at"`
	// Public is the service that everyone may reach here without a login, ""
	// for none. It is the name of one and not a yes, because what the user
	// opened is that service: a commit that leads the address to another one
	// must not open that too.
	Public string `json:"public,omitempty"`
}

func (s *Service) loadAddresses(ctx context.Context) error {
	as, err := kvListJSON[address](ctx, s.store, nsAddresses)
	if err != nil {
		return err
	}
	s.addresses = map[string]address{}
	for _, a := range as {
		s.addresses[a.Name] = a
	}
	return nil
}

func (s *Service) addressURL(name string) string {
	scheme := "https"
	if u, err := url.Parse(s.cfg.PublicURL); err == nil && u.Scheme != "" {
		scheme = u.Scheme
	}
	return scheme + "://" + name + "." + strings.ToLower(strings.TrimSpace(s.cfg.PreviewDomain))
}

func (s *Service) addressOf(projectID, clusterID string) (address, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.addresses {
		if a.ProjectID == projectID && a.ClusterID == clusterID {
			return a, true
		}
	}
	return address{}, false
}

// projectURL is where the project is reachable, "" if nowhere.
func (s *Service) projectURL(projectID, clusterID string) string {
	if a, ok := s.addressOf(projectID, clusterID); ok && s.cfg.PreviewDomain != "" {
		return s.addressURL(a.Name)
	}
	return ""
}

// entry is the index of the service a project's address leads to: the one
// marked public, else the only one with domains. -1: there is none.
func entry(svcs []clusterService, projectID string) int {
	found := -1
	for i, v := range svcs {
		switch {
		case v.ProjectID != projectID:
		case v.Spec.Public:
			return i
		case len(v.Spec.Domains) > 0 && found == -1:
			found = i
		case len(v.Spec.Domains) > 0:
			found = -2
		}
	}
	return max(found, -1)
}

// addressFor gives the project its address for a deployment after which the
// cluster runs next, and returns the URL. Without a service that takes
// requests, or without a preview domain, there is none.
func (s *Service) addressFor(ctx context.Context, p core.Project, c core.Cluster, want string, next []clusterService) (string, error) {
	if entry(next, p.ID) < 0 {
		if want != "" {
			return "", invalidf("no service of the project can have the address %s: set \"public\": true in %s on the one that answers requests", want, DeclarationFile)
		}
		return "", nil
	}
	if want == "" && s.cfg.PreviewDomain == "" {
		return "", nil
	}
	return s.claimAddress(ctx, p, c, want)
}

// claimWanted keeps the address the user asked for, for the deployment that
// follows once there is something to deploy.
func (s *Service) claimWanted(ctx context.Context, p core.Project, c core.Cluster, want string) (string, error) {
	if want == "" {
		return s.projectURL(p.ID, c.ID), nil
	}
	return s.claimAddress(ctx, p, c, want)
}

func (s *Service) claimAddress(ctx context.Context, p core.Project, c core.Cluster, want string) (string, error) {
	if s.cfg.PreviewDomain == "" {
		return "", invalidf("the project cannot have an address: no preview domain is configured on this server")
	}
	if want != "" && (!nameRE.MatchString(want) || len(want) > 63) {
		return "", invalidf("the address %q must be a single name of lowercase letters, digits and dashes, which %s is added to", want, s.cfg.PreviewDomain)
	}
	s.addressLock.Lock()
	defer s.addressLock.Unlock()
	old, had := s.addressOf(p.ID, c.ID)
	name := cmp.Or(want, old.Name)
	if name == "" {
		base := addressName(cmp.Or(p.Slug, p.Name))
		for i := 1; name == ""; i++ {
			try := base
			switch i {
			case 1:
			case 2:
				try = addressName(base + "-" + c.Name)
			default:
				try = fmt.Sprintf("%s-%d", base, i-1)
			}
			if s.addressTaken(ctx, try, p.ID, c.ID) == "" {
				name = try
			}
		}
	}
	if had && name == old.Name {
		return s.addressURL(name), nil
	}
	if by := s.addressTaken(ctx, name, p.ID, c.ID); by != "" {
		return "", fmt.Errorf("%w: the address %s belongs to %s", core.ErrConflict, strings.TrimPrefix(s.addressURL(name), "https://"), by)
	}
	a := address{Name: name, ProjectID: p.ID, ClusterID: c.ID, CreatedAt: s.now(), Public: old.Public}
	if err := kvPutJSON(ctx, s.store, nsAddresses, name, a); err != nil {
		return "", err
	}
	if had {
		if err := s.store.KVDelete(ctx, nsAddresses, old.Name); err != nil && !errors.Is(err, core.ErrNotFound) {
			return "", err
		}
	}
	s.mu.Lock()
	if had {
		delete(s.addresses, old.Name)
	}
	s.addresses[name] = a
	s.mu.Unlock()
	s.publishClusters()
	return s.addressURL(name), nil
}

// addressTaken names what else has the address. One whose project or cluster
// is gone is free.
func (s *Service) addressTaken(ctx context.Context, name, projectID, clusterID string) string {
	s.mu.Lock()
	a, ok := s.addresses[name]
	s.mu.Unlock()
	if !ok || (a.ProjectID == projectID && a.ClusterID == clusterID) {
		return ""
	}
	p, err := s.projects.Get(ctx, a.ProjectID)
	if errors.Is(err, core.ErrNotFound) {
		return ""
	}
	c, err := s.clusterNamed(ctx, a.ClusterID)
	if errors.Is(err, core.ErrNotFound) {
		return ""
	}
	return fmt.Sprintf("%s in the cluster %s", cmp.Or(p.Name, p.Slug, "another project"), cmp.Or(c.Name, a.ClusterID))
}

// addressName makes a DNS label of a project's name.
func addressName(v string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(v) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
			b.WriteByte('-')
		}
	}
	// Room for a number behind it.
	out := b.String()
	return cmp.Or(strings.Trim(out[:min(len(out), 50)], "-"), "app")
}

// PublishService opens the address that leads to a service to everyone, or
// puts it behind the login again.
func (s *Service) PublishService(ctx context.Context, id string, public bool) error {
	v, _, err := s.clusterServiceByID(ctx, id)
	if err != nil {
		return err
	}
	// Held, so that no deployment leads the address elsewhere meanwhile.
	unlock, err := s.lockClusterSoon(ctx, v.ClusterID)
	if err != nil {
		return err
	}
	defer unlock()
	svcs, err := s.clusterServices(ctx, v.ClusterID)
	if err != nil {
		return err
	}
	a, has := s.addressOf(v.ProjectID, v.ClusterID)
	if i := entry(svcs, v.ProjectID); !has || s.cfg.PreviewDomain == "" || i < 0 || svcs[i].ID != id {
		return invalidf("no address leads to %s, so there is nothing to open", v.Name)
	}
	what, name, result := "close address", "", "behind the login"
	if public {
		what, name, result = "open address", v.Name, "open to everyone"
	}
	_, done := s.audit(core.AuditEntry{ClusterID: v.ClusterID, ProjectID: v.ProjectID, Action: what, Detail: s.addressURL(a.Name) + " (" + v.Name + ")"})
	if err := s.setPublic(ctx, v.ProjectID, v.ClusterID, name); err != nil {
		done("failed: " + err.Error())
		return err
	}
	done(result)
	s.publishClusters()
	return nil
}

// setPublic records which service a project's address is open for.
func (s *Service) setPublic(ctx context.Context, projectID, clusterID, service string) error {
	s.addressLock.Lock()
	defer s.addressLock.Unlock()
	a, ok := s.addressOf(projectID, clusterID)
	if !ok || a.Public == service {
		return nil
	}
	a.Public = service
	if err := kvPutJSON(ctx, s.store, nsAddresses, a.Name, a); err != nil {
		return err
	}
	s.mu.Lock()
	s.addresses[a.Name] = a
	s.mu.Unlock()
	return nil
}

// closeUnlessSame puts the project's address behind the login again if it
// will not lead to the service it was opened for once the cluster runs next.
// It is called before the switch: should that fail, the address is closed
// without need, which is better than open for a moment. closed is the service
// it was open for.
func (s *Service) closeUnlessSame(ctx context.Context, projectID, clusterID string, next []clusterService) (closed string, err error) {
	a, ok := s.addressOf(projectID, clusterID)
	if !ok || a.Public == "" {
		return "", nil
	}
	if i := entry(next, projectID); i >= 0 && next[i].Name == a.Public {
		return "", nil
	}
	if err := s.setPublic(ctx, projectID, clusterID, ""); err != nil {
		return "", fmt.Errorf("the project's address could not be put behind the login again: %w", err)
	}
	s.publishClusters()
	return a.Public, nil
}

// App returns the project whose address name is, and whether everyone may
// open it.
func (s *Service) App(name string) (projectID string, public, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.addresses[name]
	return a.ProjectID, a.Public != "", ok
}

// DialApp connects to the service the address leads to, where it runs now.
func (s *Service) DialApp(ctx context.Context, name string) (net.Conn, error) {
	s.mu.Lock()
	a, ok := s.addresses[name]
	s.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("address %q: %w", name, core.ErrNotFound)
	}
	ms, svcs, err := s.clusterRecords(ctx, a.ClusterID)
	if err != nil {
		return nil, err
	}
	i := entry(svcs, a.ProjectID)
	if i < 0 {
		return nil, fmt.Errorf("nothing is deployed at this address yet: %w", core.ErrNotFound)
	}
	v := svcs[i]
	at := slices.IndexFunc(ms, func(m clusterMachine) bool { return m.ID == v.MachineID })
	if at < 0 {
		return nil, fmt.Errorf("the machine of %s is gone", v.Name)
	}
	c, err := s.rem.dial(ctx, ms[at], serviceAddr(v, ms))
	if err != nil {
		return nil, fmt.Errorf("%s on %s does not answer: %w", v.Name, ms[at].Name, err)
	}
	return c, nil
}
