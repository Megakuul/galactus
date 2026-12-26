package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/clusteragent"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/dnsapi"
)

// Every server answers for every domain, so a domain goes on working without one
// of them once its records lead to the others only. With an API token of the
// user's DNS provider Galactus sees to that, and the agents on the servers do
// while it is away (internal/clusteragent/dns.go).
//
// The token is in a file, not in the store: like SSH keys it opens something
// outside of Galactus.

// dnsAccess is what the user gave.
type dnsAccess struct {
	Provider string `json:"provider"`
	Token    string `json:"token"`
}

// dnsSeen is how the records of a cluster are kept.
type dnsSeen struct {
	dnsAccess
	errs  []core.DNSTrouble
	tried bool
	done  string // what they were last set to
	at    time.Time
}

// dnsKeepAgain is when records are compared although nothing changed here.
const dnsKeepAgain = 10 * time.Minute

func (s *Service) dnsPath(clusterID string) string {
	return filepath.Join(s.dir, "dns", clusterID+".json")
}

func (s *Service) loadDNS() error {
	files, err := filepath.Glob(s.dnsPath("*"))
	if err != nil {
		return err
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		var a dnsAccess
		if err := json.Unmarshal(b, &a); err != nil {
			slog.Warn("deploy: the access to a DNS provider cannot be read", "file", f, "err", err)
			continue
		}
		s.dnsSaw[strings.TrimSuffix(filepath.Base(f), ".json")] = dnsSeen{dnsAccess: a}
	}
	return nil
}

func (s *Service) dnsState(clusterID string) *core.DNSKeeper {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.dnsSaw[clusterID]
	if d.Provider == "" {
		return nil
	}
	return &core.DNSKeeper{Provider: d.Provider, Working: d.tried && len(d.errs) == 0, Trouble: slices.Clone(d.errs)}
}

func (s *Service) SetClusterDNS(ctx context.Context, id, provider, token string) error {
	token = strings.TrimSpace(token)
	if provider != "" {
		if !slices.Contains(dnsapi.Providers, provider) {
			return invalidf("the DNS provider is one of %s", strings.Join(dnsapi.Providers, ", "))
		}
		if token == "" || len(token) > 500 || strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' }) {
			return invalidf("enter the API token as the provider shows it")
		}
	}
	unlock, err := s.lockClusterSoon(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	var c core.Cluster
	if err := kvGetJSON(ctx, s.store, nsClusters, id, &c); err != nil {
		return fmt.Errorf("cluster %q: %w", id, err)
	}
	if provider != "" {
		// A wrong token is said now, not when a server is gone.
		names, err := s.dnsNames(ctx, c)
		if err != nil {
			return err
		}
		if len(names) > 0 {
			p, err := s.openDNS(provider, token)
			if err != nil {
				return err
			}
			tctx, cancel := context.WithTimeout(ctx, s.tm.probe)
			defer cancel()
			good, last := false, error(nil)
			for _, n := range names {
				if err := p.Check(tctx, n); err != nil {
					last = err
				} else {
					good = true
					break
				}
			}
			if !good {
				return invalidf("%v", last)
			}
		}
	}
	_, done := s.audit(core.AuditEntry{ClusterID: id, Action: "set DNS provider", Detail: orDash(provider)})
	if provider == "" {
		if err = os.Remove(s.dnsPath(id)); errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	} else {
		b, _ := json.Marshal(dnsAccess{provider, token})
		if err = mkPrivateDir(filepath.Dir(s.dnsPath(id))); err == nil {
			err = writePrivate(s.dnsPath(id), b)
		}
	}
	if err != nil {
		done("failed: " + err.Error())
		return err
	}
	s.mu.Lock()
	if provider == "" {
		delete(s.dnsSaw, id)
	} else {
		s.dnsSaw[id] = dnsSeen{dnsAccess: dnsAccess{provider, token}}
	}
	s.mu.Unlock()
	done("set")
	s.publishClusters()
	select {
	case s.dnsWake <- struct{}{}:
	default:
	}
	s.wakeLook(id)
	return nil
}

// namesOf are the names that should lead to the servers of a cluster.
func namesOf(domain string, svcs []clusterService) []string {
	names := []string{}
	if domain != "" {
		names = append(names, "*."+domain)
	}
	for _, v := range svcs {
		names = append(names, v.Spec.Domains...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func (s *Service) dnsNames(ctx context.Context, c core.Cluster) ([]string, error) {
	svcs, err := s.clusterServices(ctx, c.ID)
	return namesOf(c.Domain, svcs), err
}

// publicOf are the addresses of a machine that DNS records can lead to, as they
// were found last.
func (s *Service) publicOf(machineID string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.publics[machineID]
}

func (s *Service) agentDNS(clusterID string, svcs []clusterService) *clusteragent.DNS {
	domain := s.domainOf(clusterID)
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.dnsSaw[clusterID]
	names := namesOf(domain, svcs)
	if d.Provider == "" || len(names) == 0 {
		return nil
	}
	return &clusteragent.DNS{Provider: d.Provider, Token: d.Token, Names: names}
}

func (s *Service) startDNS() {
	if s.tm.dnsTick <= 0 {
		return
	}
	s.background(func() {
		for {
			if cs, err := s.clusterList(s.ctx); err == nil {
				changed := false
				for _, c := range cs {
					changed = s.keepDNS(c) || changed
				}
				if changed {
					s.publishClusters()
				}
			}
			select {
			case <-s.ctx.Done():
				return
			case <-s.dnsWake:
			case <-time.After(s.tm.dnsTick):
			}
		}
	})
}

// keepDNS makes the names of a cluster lead to its servers that answer. It
// reports whether there is anything new to show.
func (s *Service) keepDNS(c core.Cluster) (news bool) {
	s.mu.Lock()
	d := s.dnsSaw[c.ID]
	s.mu.Unlock()
	if d.Provider == "" {
		return false
	}
	ms, err := s.clusterMachines(s.ctx, c.ID)
	if err != nil {
		return false
	}
	names, err := s.dnsNames(s.ctx, c)
	if err != nil {
		return false
	}
	var want, ours []netip.Addr
	up, unknown := 0, ""
	for _, m := range ms {
		found, err := s.addrsOf(s.ctx, m.Host)
		if err == nil && len(found) > 0 {
			pub := []string{}
			for _, a := range found {
				if !dnsRecord(m.ID, a).Private {
					pub = append(pub, a.String())
				}
			}
			s.mu.Lock()
			s.publics[m.ID] = pub
			s.mu.Unlock()
		}
		s.mu.Lock()
		gone, looked := s.goneLocked(m.ID), s.clusterSeen[m.ID].looked
		s.mu.Unlock()
		addrs := s.publicOf(m.ID)
		if !looked || (len(addrs) == 0 && err != nil) {
			unknown = m.Name // decided when it is known
		}
		for _, p := range addrs {
			a := netip.MustParseAddr(p)
			ours = append(ours, a)
			if !gone {
				want = append(want, a)
			}
		}
		if !gone && looked {
			up++
		}
	}
	// None there: more likely this server is cut off.
	if unknown != "" || up == 0 || len(want) == 0 || len(names) == 0 {
		return false
	}
	slices.SortFunc(want, netip.Addr.Compare)
	key := fmt.Sprint(names, want)
	if d.done == key && s.now().Sub(d.at) < dnsKeepAgain && (len(d.errs) == 0 || s.now().Sub(d.at) < time.Minute) {
		return false
	}
	var errs []core.DNSTrouble
	p, err := s.openDNS(d.Provider, d.Token)
	if err != nil {
		errs = append(errs, core.DNSTrouble{Error: err.Error()})
	} else {
		for _, n := range names {
			ctx, cancel := context.WithTimeout(s.ctx, s.tm.probe)
			changed, err := p.Ensure(ctx, n, want, ours)
			cancel()
			if changed {
				to := []string{}
				for _, a := range want {
					to = append(to, a.String())
				}
				slog.Info("deploy: the DNS records were changed", "name", n, "addresses", to)
				_, done := s.audit(core.AuditEntry{ClusterID: c.ID, Action: "change DNS", Detail: n + " to " + strings.Join(to, ", ")})
				if err != nil {
					done("failed: " + err.Error())
				} else {
					done("changed")
				}
			}
			if err != nil && s.ctx.Err() == nil {
				errs = append(errs, core.DNSTrouble{Domain: n, Error: err.Error(), Yours: errors.Is(err, dnsapi.ErrForeign) || errors.Is(err, dnsapi.ErrNoRecord)})
			}
		}
	}
	if s.ctx.Err() != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.dnsSaw[c.ID]
	if now.dnsAccess != d.dnsAccess {
		return false
	}
	news = !now.tried || !slices.Equal(now.errs, errs)
	now.tried, now.errs, now.done, now.at = true, errs, key, s.now()
	s.dnsSaw[c.ID] = now
	return news
}
