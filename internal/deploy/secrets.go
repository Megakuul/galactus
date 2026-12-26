package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/megakuul/galactus/internal/core"
)

// Secrets of a project are the API keys and passwords its services need. The
// user enters them per cluster in the console. From then on a value is only
// here, readable by galactusd alone, and in a file that systemd reads on the
// machine where a service that gets it runs, and with the failover agent of the
// one that would go on with it (guard.go), for root alone as well. Nothing returns it: the API and
// sessions see names, and what a service or a deployment prints is masked.

const (
	maxSecret      = 64 << 10 // one environment variable can have 128 KiB
	maxSecretsSize = 256 << 10
	maxSecrets     = 100
	// minMasked: a shorter value is not masked in logs. It would be found in
	// words that have nothing to do with it.
	minMasked = 6
)

type secretValue struct {
	Value string    `json:"value"`
	SetAt time.Time `json:"set_at"`
}

// projectSecrets are those of one project in one cluster. The maps are never
// changed, only replaced.
type projectSecrets struct {
	ClusterID string                 `json:"cluster_id"`
	ProjectID string                 `json:"project_id"`
	Values    map[string]secretValue `json:"values"`
	// Wanted are names that a deployment was refused for.
	Wanted []string `json:"wanted,omitempty"`
}

func (s *Service) secretsDir() string { return filepath.Join(s.dir, "secrets") }

func (s *Service) secretsPath(h hold) string {
	return filepath.Join(s.secretsDir(), h.clusterID+"-"+h.projectID+".json")
}

func (s *Service) loadSecrets() error {
	s.secrets = map[hold]projectSecrets{}
	files, err := filepath.Glob(filepath.Join(s.secretsDir(), "*.json"))
	if err != nil {
		return err
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		var p projectSecrets
		if err := json.Unmarshal(b, &p); err != nil {
			// Not with the error of the decoder, which can quote the file.
			return fmt.Errorf("%s is damaged", f)
		}
		s.secrets[hold{p.ClusterID, p.ProjectID}] = p
	}
	return nil
}

func (s *Service) secretsOf(h hold) projectSecrets {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.secrets[h]
}

// changeSecrets replaces what is kept for h with what change makes of it.
func (s *Service) changeSecrets(h hold, change func(p *projectSecrets) error) error {
	s.secretsLock.Lock()
	defer s.secretsLock.Unlock()
	p := s.secretsOf(h)
	p.ClusterID, p.ProjectID, p.Wanted = h.clusterID, h.projectID, slices.Clone(p.Wanted)
	if p.Values = maps.Clone(p.Values); p.Values == nil {
		p.Values = map[string]secretValue{}
	}
	if err := change(&p); err != nil {
		return err
	}
	path := s.secretsPath(h)
	gone := len(p.Values) == 0 && len(p.Wanted) == 0
	if gone {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else {
		b, err := json.Marshal(p)
		if err != nil {
			return err
		}
		if err := writePrivate(path, b); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if gone {
		delete(s.secrets, h)
	} else {
		s.secrets[h] = p
	}
	return nil
}

// dropSecrets forgets those that match, of a project or cluster that is
// deleted.
func (s *Service) dropSecrets(match func(h hold) bool) error {
	s.mu.Lock()
	all := slices.Collect(maps.Keys(s.secrets))
	s.mu.Unlock()
	var errs []error
	for _, h := range all {
		if match(h) {
			errs = append(errs, s.changeSecrets(h, func(p *projectSecrets) error {
				p.Values, p.Wanted = nil, nil
				return nil
			}))
		}
	}
	return errors.Join(errs...)
}

// setByGalactus: a service gets this variable from Galactus.
func setByGalactus(name string) bool {
	return slices.Contains([]string{"PORT", "HOST", "STATE_DIRECTORY"}, name) || strings.HasPrefix(name, "GALACTUS_")
}

func checkSecret(name, value string) error {
	switch {
	case !envKeyRE.MatchString(name) || len(name) > 128:
		return invalidf("%q is not the name of an environment variable, like STRIPE_KEY", name)
	case setByGalactus(name):
		return invalidf("%s is set by Galactus; choose another name", name)
	case strings.TrimSpace(value) == "":
		return invalidf("%s has no value", name)
	case len(value) > maxSecret:
		return invalidf("the value of %s is longer than %d KiB", name, maxSecret>>10)
	case !utf8.ValidString(value) || strings.IndexByte(value, 0) >= 0:
		return invalidf("the value of %s has characters that an environment variable cannot have", name)
	}
	return nil
}

func (s *Service) clusterAndProject(ctx context.Context, clusterID, projectID string) error {
	var c core.Cluster
	if err := kvGetJSON(ctx, s.store, nsClusters, clusterID, &c); err != nil {
		return fmt.Errorf("cluster %q: %w", clusterID, err)
	}
	if _, err := s.projects.Get(ctx, projectID); err != nil {
		return fmt.Errorf("project %q: %w", projectID, err)
	}
	if !idRE.MatchString(clusterID) || !idRE.MatchString(projectID) {
		return invalidf("invalid ID")
	}
	return nil
}

// SetSecrets gives a project secrets in a cluster, or new values for some it
// has. Services that get them and run are restarted.
func (s *Service) SetSecrets(ctx context.Context, clusterID, projectID string, values map[string]string) error {
	if err := s.clusterAndProject(ctx, clusterID, projectID); err != nil {
		return err
	}
	names := sortedKeys(values)
	if len(names) == 0 {
		return invalidf("no secret was given")
	}
	for _, name := range names {
		if err := checkSecret(name, values[name]); err != nil {
			return err
		}
	}
	h := hold{clusterID, projectID}
	_, done := s.audit(core.AuditEntry{ClusterID: clusterID, ProjectID: projectID, Action: "set secret", Detail: strings.Join(names, ", ")})
	err := s.changeSecrets(h, func(p *projectSecrets) error {
		for _, name := range names {
			p.Values[name] = secretValue{values[name], s.now()}
		}
		p.Wanted = slices.DeleteFunc(p.Wanted, func(n string) bool { return p.Values[n].Value != "" })
		size := 0
		for _, v := range p.Values {
			size += len(v.Value)
		}
		if len(p.Values) > maxSecrets || size > maxSecretsSize {
			return invalidf("a project can have %d secrets with %d KiB in all in a cluster", maxSecrets, maxSecretsSize>>10)
		}
		return nil
	})
	if err = s.secretsChanged(clusterID, err, done, "set"); err == nil {
		s.background(func() {
			// An update of the default branch may have waited for them. Whoever
			// enters them to deploy goes first.
			select {
			case <-s.ctx.Done():
			case <-time.After(followSecrets):
				s.wakeFollow()
			}
		})
	}
	return err
}

// DeleteSecret takes a secret away, also from the services that run with it,
// or a name that was only wanted.
func (s *Service) DeleteSecret(ctx context.Context, clusterID, projectID, name string) error {
	h := hold{clusterID, projectID}
	p := s.secretsOf(h)
	if _, ok := p.Values[name]; !ok && !slices.Contains(p.Wanted, name) {
		return fmt.Errorf("secret %q: %w", name, core.ErrNotFound)
	}
	_, done := s.audit(core.AuditEntry{ClusterID: clusterID, ProjectID: projectID, Action: "delete secret", Detail: name})
	err := s.changeSecrets(h, func(p *projectSecrets) error {
		delete(p.Values, name)
		p.Wanted = slices.DeleteFunc(p.Wanted, func(n string) bool { return n == name })
		return nil
	})
	return s.secretsChanged(clusterID, err, done, "deleted")
}

// followSecrets is how long an update that waited for secrets waits for the
// console, which deploys after it has saved them.
const followSecrets = 5 * time.Second

func (s *Service) hasSecrets(h hold, names []string) bool {
	have := s.secretsOf(h).Values
	return !slices.ContainsFunc(names, func(n string) bool { return have[n].Value == "" })
}

// secretsChanged brings the machines up to date without having the caller
// wait: a deployment may hold the cluster. A machine that does not answer gets
// it with a later look.
func (s *Service) secretsChanged(clusterID string, err error, done func(string), said string) error {
	if err != nil {
		done("failed: " + err.Error())
		return err
	}
	done(said)
	s.publishClusters()
	s.background(func() {
		s.syncCluster(clusterID)
		s.publishClusters()
	})
	return nil
}

// getsSecret reports whether a service gets a secret of its project: all of
// them, unless its declaration lists some.
func getsSecret(spec core.ClusterServiceSpec, name string) bool {
	return spec.Secrets == nil || slices.Contains(spec.Secrets, name)
}

// checkSecrets refuses to run specs while a secret they list has no value, and
// remembers which, for the console to ask for them.
func (s *Service) checkSecrets(c core.Cluster, p core.Project, specs map[string]core.ClusterServiceSpec) error {
	h := hold{c.ID, p.ID}
	have := s.secretsOf(h)
	var missing []string
	for _, name := range sortedKeys(specs) {
		for _, n := range specs[name].Secrets {
			if _, ok := have.Values[n]; !ok && !slices.Contains(missing, n) {
				missing = append(missing, n)
			}
		}
	}
	slices.Sort(missing)
	if !slices.Equal(missing, have.Wanted) {
		if err := s.changeSecrets(h, func(p *projectSecrets) error {
			p.Wanted = slices.DeleteFunc(slices.Clone(missing), func(n string) bool { return p.Values[n].Value != "" })
			return nil
		}); err != nil {
			return err
		}
		s.publishClusters()
	}
	if len(missing) == 0 {
		return nil
	}
	return &core.MissingSecretsError{Cluster: c.Name, Project: p.Name, Names: missing}
}

// secretsLocked lists the secrets in a cluster without their values.
func (s *Service) secretsLocked(clusterID string) []core.ProjectSecret {
	out := []core.ProjectSecret{}
	for h, p := range s.secrets {
		if h.clusterID != clusterID {
			continue
		}
		for name, v := range p.Values {
			out = append(out, core.ProjectSecret{ProjectID: h.projectID, Name: name, SetAt: v.SetAt})
		}
		for _, name := range p.Wanted {
			out = append(out, core.ProjectSecret{ProjectID: h.projectID, Name: name, Missing: true})
		}
	}
	slices.SortFunc(out, func(a, b core.ProjectSecret) int {
		return strings.Compare(a.ProjectID+"\x00"+a.Name, b.ProjectID+"\x00"+b.Name)
	})
	return out
}

// ---------------------------------------------------------- to the machines

// secretEnv is what systemd reads the secrets of a service from, "" if it gets
// none (EnvironmentFile= in systemd.exec(5)). In double quotes everything is
// literal, line breaks too, but for the characters escaped here.
func (s *Service) secretEnv(v clusterService) string {
	p := s.secretsOf(hold{v.ClusterID, v.ProjectID})
	var b strings.Builder
	for _, name := range sortedKeys(p.Values) {
		if getsSecret(v.Spec, name) {
			b.WriteString(name + `="` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", `$`, `\$`).Replace(p.Values[name].Value) + "\"\n")
		}
	}
	return b.String()
}

// addUnit has spec run v on m.
func (s *Service) addUnit(spec *syncSpec, v clusterService, m clusterMachine, ms []clusterMachine, all []clusterService) {
	env := s.secretEnv(v)
	if env != "" {
		spec.Secrets[v.ID] = env
	}
	spec.Units[v.ID] = serviceUnit(v, m, ms, all, env != "")
}

func secretFile(base, serviceID string) string { return base + "/secrets/" + serviceID + ".env" }

// putSecrets is a script fragment that writes the secrets of the services. The
// directory and the files are for root, that is for systemd, alone; services
// cannot see where they are (InaccessiblePaths). A new value restarts the
// service, as a new unit does.
func putSecrets(b *strings.Builder, base string, secrets map[string]string) error {
	if len(secrets) == 0 {
		return nil
	}
	b.WriteString(`mkdir -p "$B/secrets" && chmod 700 "$B/secrets" || exit 1` + "\n")
	for _, id := range sortedKeys(secrets) {
		if !idRE.MatchString(id) {
			return fmt.Errorf("invalid service id %q", id)
		}
		d := heredoc(secrets[id])
		b.WriteString("(umask 077; put " + shellQuote(secretFile(base, id)) + " " + id + ") <<'" + d + "' || exit 1\n" + secrets[id] + d + "\n")
	}
	return nil
}

// tidySecrets is a script fragment that removes the files of services that are
// not here any more or get no secrets, once they run without.
func tidySecrets(secrets map[string]string) string {
	return `SECRETS=" ` + strings.Join(sortedKeys(secrets), " ") + ` "
for f in "$B/secrets"/*; do
  [ -e "$f" ] || continue
  n=${f##*/}
  ! taken "${n%.env}" || continue
  case "$SECRETS" in *" ${n%.env} "*) ;; *) rm -f "$f" ;; esac
done
`
}

// ------------------------------------------------------------------- logs

// masker replaces the secrets of a project in text that somebody reads; nil if
// it has none. A value of several lines is also found line by line, and one
// that was put into an address or JSON as it looks there.
func (s *Service) masker(h hold) *strings.Replacer {
	p := s.secretsOf(h)
	type pair struct{ find, say string }
	var all []pair
	for _, name := range sortedKeys(p.Values) {
		value, say := p.Values[name].Value, "[secret "+name+"]"
		add := func(v string) {
			if len(v) >= minMasked && !slices.ContainsFunc(all, func(p pair) bool { return p.find == v }) {
				all = append(all, pair{v, say})
			}
		}
		var quoted bytes.Buffer
		enc := json.NewEncoder(&quoted)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(value)
		add(value)
		add(strings.Trim(strings.TrimSpace(quoted.String()), `"`))
		add(url.QueryEscape(value))
		add(url.PathEscape(value))
		for l := range strings.Lines(value) {
			// The first and last line of a key say nothing.
			if l = strings.TrimSpace(l); !strings.HasPrefix(l, "-----") {
				add(l)
			}
		}
	}
	if len(all) == 0 {
		return nil
	}
	// At one place in the text the first that fits is taken.
	slices.SortStableFunc(all, func(a, b pair) int { return len(b.find) - len(a.find) })
	var args []string
	for _, p := range all {
		args = append(args, p.find, p.say)
	}
	return strings.NewReplacer(args...)
}

func (s *Service) mask(h hold, text string) string {
	if r := s.masker(h); r != nil {
		return r.Replace(text)
	}
	return text
}

// maskErr is err with the secrets taken out of what it says.
func (s *Service) maskErr(h hold, err error) error {
	if err == nil {
		return nil
	}
	if said := s.mask(h, err.Error()); said != err.Error() {
		return &maskedError{said, err}
	}
	return err
}

type maskedError struct {
	said string
	err  error
}

func (e *maskedError) Error() string { return e.said }
func (e *maskedError) Unwrap() error { return e.err }
