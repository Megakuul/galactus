// Package preview serves ports of nodes to the user's browser, each under its
// own hostname <id>.<config.PreviewDomain>.
//
// What is previewed is written by an agent and is not trusted. Giving every
// preview its own origin, outside the UI's site, lets the browser's
// same-origin policy keep it away from the Galactus API, the UI's storage and
// other previews. docs/spikes/preview-security.md has the reasoning.
//
// The package has three parts: the registry (this file, core.Previews), the
// access gate (gate.go: one-time tokens from the UI origin exchanged for a
// cookie that is valid for one preview host only) and the reverse proxy
// (proxy.go).
package preview

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/config"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

const (
	nsPreviews = "preview.previews"

	// TopicRemoved is published with the preview ID (a string) when a preview
	// is deleted or pruned. core names it next to TopicPreview.
	TopicRemoved = "preview.removed"

	idLen = 16

	reconcileInterval = time.Minute
)

var (
	idRe = regexp.MustCompile(`^[a-z][a-z0-9]{15}$`)
	// labelRe also admits the names of deployed projects (Apps).
	labelRe  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	domainRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)*[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// Apps are the deployed projects that have a name of their own. They are
// behind the same login as previews unless the user opened them to everyone,
// but are not in the registry: internal/deploy knows them. Under the preview
// domain they are served like previews; where the cluster has a domain, its
// machines serve them and only ask who may pass (clustergate.go).
type Apps interface {
	// App returns what has the name. After a change core.TopicClusters is
	// published.
	App(name string) (core.DeployedApp, bool)
	// AppAt returns the name of the project that a cluster serves at host.
	AppAt(host string) (name string, ok bool)
	// DialApp connects to what runs for it now.
	DialApp(ctx context.Context, name string) (net.Conn, error)
	// ACMEResponse is the answer to a certificate authority's check.
	ACMEResponse(token string) (string, bool)
}

// Service implements core.Previews and serves the preview hosts.
type Service struct {
	store core.Store
	nodes core.Nodes
	bus   core.Bus
	log   *slog.Logger
	apps  Apps

	// domain is the host name part of config.PreviewDomain, lower case; empty
	// when previews are disabled. hostSuffix additionally carries the port
	// when one was configured (development setups without a reverse proxy).
	domain     string
	hostSuffix string
	scheme     string
	secure     bool
	// uiOrigin is the origin of config.PublicURL, where logins happen.
	uiOrigin   string
	cookieName string

	now func() time.Time

	mu       sync.RWMutex
	previews map[string]core.Preview
	// reserved keeps the ID of a session's preview on a port beyond the
	// life of the preview itself. Guarded by mu.
	reserved map[string]reservation
	tokens   map[string]ticket
	grants   map[string]ticket
	live     map[uint64]liveConn
	liveSeq  uint64

	transport *http.Transport
	proxy     *httputil.ReverseProxy

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

var _ core.Previews = (*Service)(nil)

// New loads the registry from the store and starts pruning previews whose
// job has ended or whose node was removed. Call Close to stop it.
//
// An empty config.PreviewDomain is not an error: the service then holds no
// previews, Create fails with core.ErrInvalid and no host is served.
func New(cfg config.Config, store core.Store, nodes core.Nodes, bus core.Bus) (*Service, error) {
	if store == nil || nodes == nil || bus == nil {
		return nil, errors.New("preview: store, nodes and bus are required")
	}
	u, err := url.Parse(cfg.PublicURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, fmt.Errorf("preview: public_url %q must be http(s)://host[:port]", cfg.PublicURL)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{
		store:      store,
		nodes:      nodes,
		bus:        bus,
		log:        slog.Default(),
		scheme:     u.Scheme,
		secure:     u.Scheme == "https",
		uiOrigin:   u.Scheme + "://" + strings.ToLower(u.Host),
		cookieName: "galactus_preview",
		now:        time.Now,
		previews:   map[string]core.Preview{},
		reserved:   map[string]reservation{},
		tokens:     map[string]ticket{},
		grants:     map[string]ticket{},
		live:       map[uint64]liveConn{},
		ctx:        ctx,
		cancel:     cancel,
	}
	if s.secure {
		// With the __Host- prefix a browser only accepts the cookie when it is
		// Secure, for Path=/ and without Domain. A sibling preview can set
		// cookies for the shared parent domain from script, but never one
		// with this name, so it cannot plant its own access cookie on another
		// preview's host.
		s.cookieName = "__Host-galactus_preview"
	}
	if cfg.PreviewDomain != "" {
		if s.domain, s.hostSuffix, err = parseDomain(cfg.PreviewDomain, strings.ToLower(u.Hostname())); err != nil {
			cancel()
			return nil, fmt.Errorf("preview: preview_domain %q: %w", cfg.PreviewDomain, err)
		}
	}
	s.newProxy()

	if s.domain != "" {
		lctx, lcancel := context.WithTimeout(ctx, 10*time.Second)
		all, err := store.KVList(lctx, nsPreviews)
		lcancel()
		if err != nil {
			cancel()
			return nil, fmt.Errorf("preview: loading previews: %w", err)
		}
		for key, raw := range all {
			var p core.Preview
			if json.Unmarshal(raw, &p) != nil || p.ID != key || !idRe.MatchString(p.ID) {
				s.log.Warn("preview: dropping unreadable registry entry", "key", key)
				continue
			}
			// The domain may have been changed in the configuration since.
			p.URL = s.origin(p.ID)
			s.previews[p.ID] = p
		}
		lctx, lcancel = context.WithTimeout(ctx, 10*time.Second)
		err = s.loadReservations(lctx)
		lcancel()
		if err != nil {
			cancel()
			return nil, fmt.Errorf("preview: loading reserved names: %w", err)
		}
	}
	s.start()
	return s, nil
}

// UseApps serves deployed projects too. It is called before the first request.
func (s *Service) UseApps(a Apps) { s.apps = a }

// parseDomain validates the configured preview domain and returns its host
// name and the suffix used in URLs (host name plus optional port).
func parseDomain(raw, uiHost string) (domain, hostSuffix string, err error) {
	hostSuffix = strings.ToLower(strings.TrimSpace(raw))
	domain = hostSuffix
	if h, port, splitErr := net.SplitHostPort(hostSuffix); splitErr == nil {
		if n, convErr := strconv.Atoi(port); convErr != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return "", "", errors.New("the port must be a number")
		}
		domain = h
	}
	if !domainRe.MatchString(domain) || len(domain) > 200 || net.ParseIP(domain) != nil {
		return "", "", errors.New("must be a DNS name, optionally with a port")
	}
	// A preview under the UI's host could use the UI's passkey relying party
	// ID and set cookies for the UI's host; the UI under the preview domain
	// would itself be a preview host.
	if domain == uiHost || strings.HasSuffix(domain, "."+uiHost) || strings.HasSuffix(uiHost, "."+domain) {
		return "", "", fmt.Errorf("must not be the host of public_url (%s), nor a parent or child of it", uiHost)
	}
	return domain, hostSuffix, nil
}

// Close stops the pruning and ends every proxied connection.
func (s *Service) Close() error {
	s.cancel()
	s.wg.Wait()
	s.transport.CloseIdleConnections()
	return nil
}

// origin is the URL of a preview: the scheme of the UI, since both sit behind
// the same TLS-terminating proxy.
func (s *Service) origin(id string) string {
	return s.scheme + "://" + id + "." + s.hostSuffix
}

func hostName(hostport string) string {
	h := hostport
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		h = host
	}
	return strings.TrimSuffix(strings.ToLower(h), ".")
}

// Hosts reports whether a request with this Host header belongs to the
// preview handler: the preview domain itself and everything below it, whether
// or not a preview with that name exists. Nothing under the preview domain
// may ever reach the UI and API handler.
func (s *Service) Hosts(host string) bool {
	if s.domain == "" {
		return false
	}
	h := hostName(host)
	return h == s.domain || strings.HasSuffix(h, "."+s.domain)
}

// hostID returns the preview ID a Host header names.
func (s *Service) hostID(host string) (string, bool) {
	if s.domain == "" {
		return "", false
	}
	id, ok := strings.CutSuffix(hostName(host), "."+s.domain)
	if !ok || !labelRe.MatchString(id) {
		return "", false
	}
	return id, true
}

// HostAllowed reports whether host is the name of an existing preview. It
// answers the reverse proxy's question "may I obtain a certificate for this
// name", so that nobody can make the proxy request certificates for
// arbitrary names under the preview domain.
func (s *Service) HostAllowed(host string) bool {
	id, ok := s.hostID(host)
	if !ok {
		return false
	}
	_, ok = s.lookup(id)
	return ok
}

// Route returns a handler that sends requests for preview hosts to Handler,
// answers the clusters (clustergate.go), and sends everything else to main. cmd/galactusd puts it on the HTTP listener.
func (s *Service) Route(main http.Handler) http.Handler {
	previews := s.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Hosts(r.Host) {
			previews.ServeHTTP(w, r)
			return
		}
		if s.apps != nil && (r.URL.Path == core.ClusterGatePath || strings.HasPrefix(r.URL.Path, core.ClusterGatePath+"/")) {
			s.serveClusterGate(w, r)
			return
		}
		main.ServeHTTP(w, r)
	})
}

func (s *Service) lookup(id string) (core.Preview, bool) {
	s.mu.RLock()
	p, ok := s.previews[id]
	s.mu.RUnlock()
	if !ok {
		return s.appNamed(id)
	}
	return p, true
}

func (s *Service) appNamed(name string) (core.Preview, bool) {
	if s.apps == nil {
		return core.Preview{}, false
	}
	a, ok := s.apps.App(name)
	if !ok {
		return core.Preview{}, false
	}
	return core.Preview{ID: name, ProjectID: a.ProjectID, URL: cmp.Or(a.Origin, s.origin(name))}, true
}

// isApp tells a deployed project from a preview, which is on a node.
func isApp(p core.Preview) bool { return p.NodeID == "" }

// isPublic: everyone may open p. Only the user opens a deployed project;
// previews always need the login.
func (s *Service) isPublic(p core.Preview) bool {
	if s.apps == nil || !isApp(p) {
		return false
	}
	a, ok := s.apps.App(p.ID)
	return ok && a.Public && a.ProjectID == p.ProjectID
}

// ---------------------------------------------------------------- registry

func newID() (string, error) {
	const letters = "abcdefghijklmnopqrstuvwxyz"
	const alnum = letters + "0123456789"
	out := make([]byte, 0, idLen)
	buf := make([]byte, 64)
	for len(out) < idLen {
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		for _, b := range buf {
			set := alnum
			if len(out) == 0 {
				set = letters
			}
			// Rejection sampling keeps every character equally likely.
			if limit := 256 - 256%len(set); int(b) >= limit {
				continue
			}
			out = append(out, set[int(b)%len(set)])
			if len(out) == idLen {
				break
			}
		}
	}
	return string(out), nil
}

func jobEnded(st core.JobState) bool {
	return st == core.JobDone || st == core.JobFailed || st == core.JobCanceled
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{core.ErrInvalid}, args...)...)
}

// Create registers a preview, or returns the one that already exists for the
// same node, job and port.
func (s *Service) Create(ctx context.Context, p core.Preview) (core.Preview, error) {
	if s.domain == "" {
		return core.Preview{}, invalid("previews are disabled: preview_domain is not configured")
	}
	if p.NodeID == "" {
		return core.Preview{}, invalid("node_id is required")
	}
	if p.Port < 1 || p.Port > 65535 {
		return core.Preview{}, invalid("port must be between 1 and 65535")
	}
	node, err := s.nodes.Get(ctx, p.NodeID)
	if err != nil {
		return core.Preview{}, fmt.Errorf("node %q: %w", p.NodeID, err)
	}
	// Nodes.Get takes a name too; the registry is keyed on the ID so that
	// "same node" does not depend on how the caller spelled it.
	if node.ID != "" {
		p.NodeID = node.ID
	}
	if p.JobID != "" {
		job, err := s.nodes.GetJob(ctx, p.JobID)
		if err != nil {
			return core.Preview{}, fmt.Errorf("job %q: %w", p.JobID, err)
		}
		if jobEnded(job.State) {
			return core.Preview{}, invalid("job %s has ended", p.JobID)
		}
		if job.NodeID != "" && job.NodeID != p.NodeID {
			return core.Preview{}, invalid("job %s does not run on node %s", p.JobID, p.NodeID)
		}
		if p.ProjectID == "" {
			p.ProjectID = job.ProjectID
		}
		if p.SessionID == "" {
			p.SessionID = job.SessionID
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for _, old := range s.previews {
		if old.NodeID == p.NodeID && old.JobID == p.JobID && old.Port == p.Port {
			return old, nil
		}
	}
	// A dev server that is restarted is a new job each time. Giving every
	// one of them a new host name would cost a TLS certificate per restart,
	// and certificates are rationed (see internal/api, tls-check). The name
	// is therefore kept per session and port: when the earlier preview is
	// gone, the next one for the same session and port takes its ID.
	// The ID is never the caller's to choose.
	//
	// Not so for the real screen of a machine: fewer people may see it than
	// the display of a job, and it must not appear under an address that
	// they have open.
	p.ID = ""
	rkey := reservationKey(p.SessionID, p.Port)
	keeps := p.SessionID != "" && (p.JobID != "" || p.Port != proto.ScreenPort)
	if r, ok := s.reserved[rkey]; ok && keeps {
		if _, inUse := s.previews[r.ID]; !inUse {
			p.ID = r.ID
		}
	}
	for p.ID == "" {
		id, err := newID()
		if err != nil {
			return core.Preview{}, err
		}
		if _, taken := s.previews[id]; !taken && !s.isReserved(id) {
			p.ID = id
		}
	}
	if keeps {
		if r, ok := s.reserved[rkey]; !ok || r.ID == p.ID {
			if err := s.reserve(ctx, rkey, reservation{ID: p.ID, SessionID: p.SessionID, Port: p.Port, UsedAt: s.now().UTC()}); err != nil {
				return core.Preview{}, err
			}
		}
	}
	p.URL = s.origin(p.ID)
	p.CreatedAt = s.now().UTC()
	raw, err := json.Marshal(p)
	if err != nil {
		return core.Preview{}, err
	}
	// Stored while the lock is held: two concurrent Creates for the same
	// target must not both come back with a new preview.
	if err := s.store.KVPut(ctx, nsPreviews, p.ID, raw); err != nil {
		return core.Preview{}, err
	}
	s.previews[p.ID] = p
	s.bus.Publish(core.TopicPreview, p)
	return p, nil
}

func (s *Service) Get(_ context.Context, id string) (core.Preview, error) {
	p, ok := s.lookup(id)
	if !ok {
		return core.Preview{}, fmt.Errorf("preview %q: %w", id, core.ErrNotFound)
	}
	return p, nil
}

// List returns the previews of a session ("" = all), newest first.
func (s *Service) List(_ context.Context, sessionID string) ([]core.Preview, error) {
	s.mu.RLock()
	out := make([]core.Preview, 0, len(s.previews))
	for _, p := range s.previews {
		if sessionID == "" || p.SessionID == sessionID {
			out = append(out, p)
		}
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (s *Service) Delete(ctx context.Context, id string) error {
	if p, ok := s.lookup(id); !ok || isApp(p) {
		return fmt.Errorf("preview %q: %w", id, core.ErrNotFound)
	}
	// The store first: a preview that is gone from memory but still in the
	// store would come back after a restart.
	if err := s.store.KVDelete(ctx, nsPreviews, id); err != nil && !errors.Is(err, core.ErrNotFound) {
		return err
	}
	s.mu.Lock()
	_, existed := s.previews[id]
	// The reservation's clock starts when the name falls out of use.
	for k, r := range s.reserved {
		if r.ID == id {
			r.UsedAt = s.now().UTC()
			s.reserved[k] = r
			if raw, err := json.Marshal(r); err == nil {
				_ = s.store.KVPut(ctx, nsReserved, k, raw)
			}
		}
	}
	delete(s.previews, id)
	for k, g := range s.grants {
		if g.preview == id {
			delete(s.grants, k)
		}
	}
	for k, t := range s.tokens {
		if t.preview == id {
			delete(s.tokens, k)
		}
	}
	var cancels []context.CancelFunc
	for k, c := range s.live {
		if c.preview == id {
			cancels = append(cancels, c.cancel)
			delete(s.live, k)
		}
	}
	s.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	if existed {
		s.bus.Publish(TopicRemoved, id)
	}
	return nil
}

// ----------------------------------------------------------------- pruning

func (s *Service) start() {
	ch, unsubscribe := s.bus.Subscribe(core.TopicJob, core.TopicNodeRemoved, core.TopicClusters)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer unsubscribe()
		// The bus is best effort and says nothing about what happened while
		// galactusd was down, so the registry is also compared with the
		// nodes at start and at intervals.
		s.reconcile()
		t := time.NewTicker(reconcileInterval)
		defer t.Stop()
		for {
			select {
			case <-s.ctx.Done():
				s.revokeAll()
				return
			case <-t.C:
				s.reconcile()
				s.sweep()
				s.cutClosed()
				s.expireReservations()
			case m, ok := <-ch:
				if !ok {
					return
				}
				s.onMessage(m)
			}
		}
	}()
}

func (s *Service) onMessage(m core.Message) {
	if m.Topic == core.TopicClusters {
		s.cutClosed()
		return
	}
	switch v := m.Payload.(type) {
	case core.Job:
		if jobEnded(v.State) {
			s.prune(func(p core.Preview) bool { return p.JobID != "" && p.JobID == v.ID }, "job ended")
		}
	case *core.Job:
		if v != nil && jobEnded(v.State) {
			s.prune(func(p core.Preview) bool { return p.JobID != "" && p.JobID == v.ID }, "job ended")
		}
	case string:
		if m.Topic == core.TopicNodeRemoved && v != "" {
			s.prune(func(p core.Preview) bool { return p.NodeID == v }, "node removed")
		}
	}
}

func (s *Service) prune(match func(core.Preview) bool, why string) {
	s.mu.RLock()
	var ids []string
	for id, p := range s.previews {
		if match(p) {
			ids = append(ids, id)
		}
	}
	s.mu.RUnlock()
	for _, id := range ids {
		ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
		err := s.Delete(ctx, id)
		cancel()
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			s.log.Warn("preview: pruning failed", "preview", id, "reason", why, "err", err)
			continue
		}
		s.log.Info("preview: pruned", "preview", id, "reason", why)
	}
}

// reconcile removes previews whose node is gone or whose job has ended. Only
// a definite answer prunes; an error other than "not found" keeps the
// preview, so a database hiccup does not wipe the registry.
func (s *Service) reconcile() {
	s.mu.RLock()
	all := make([]core.Preview, 0, len(s.previews))
	for _, p := range s.previews {
		all = append(all, p)
	}
	s.mu.RUnlock()
	gone := map[string]string{}
	for _, p := range all {
		if s.ctx.Err() != nil {
			return
		}
		ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
		if _, err := s.nodes.Get(ctx, p.NodeID); errors.Is(err, core.ErrNotFound) {
			gone[p.ID] = "node removed"
		} else if p.JobID != "" {
			if job, err := s.nodes.GetJob(ctx, p.JobID); errors.Is(err, core.ErrNotFound) || (err == nil && jobEnded(job.State)) {
				gone[p.ID] = "job ended"
			}
		}
		cancel()
	}
	for id, why := range gone {
		s.prune(func(p core.Preview) bool { return p.ID == id }, why)
	}
}

// ------------------------------------------------------------ reservations

const (
	nsReserved = "preview.reserved"
	// reservationTTL is how long an unused ID stays with its session and
	// port. Longer than a certificate lives, so a renewed certificate is
	// never for a name that was handed to something else in between.
	reservationTTL  = 100 * 24 * time.Hour
	maxReservations = 4096
)

type reservation struct {
	ID        string    `json:"id"`
	SessionID string    `json:"session_id"`
	Port      int       `json:"port"`
	UsedAt    time.Time `json:"used_at"`
}

// reservationKey is also the store key, so it must not contain what a
// session ID might (the store's key space is not ours to assume).
func reservationKey(sessionID string, port int) string {
	sum := sha256.Sum256([]byte(sessionID + "\x00" + strconv.Itoa(port)))
	return hex.EncodeToString(sum[:])
}

func (s *Service) loadReservations(ctx context.Context) error {
	all, err := s.store.KVList(ctx, nsReserved)
	if err != nil {
		return err
	}
	for key, raw := range all {
		var r reservation
		if json.Unmarshal(raw, &r) != nil || !idRe.MatchString(r.ID) || key != reservationKey(r.SessionID, r.Port) {
			continue
		}
		s.reserved[key] = r
	}
	return nil
}

// isReserved is called with mu held.
func (s *Service) isReserved(id string) bool {
	for _, r := range s.reserved {
		if r.ID == id {
			return true
		}
	}
	return false
}

// reserve is called with mu held.
func (s *Service) reserve(ctx context.Context, key string, r reservation) error {
	if _, exists := s.reserved[key]; !exists && len(s.reserved) >= maxReservations {
		var oldestKey string
		var oldest time.Time
		for k, old := range s.reserved {
			if _, inUse := s.previews[old.ID]; inUse {
				continue
			}
			if oldestKey == "" || old.UsedAt.Before(oldest) {
				oldestKey, oldest = k, old.UsedAt
			}
		}
		if oldestKey != "" {
			_ = s.store.KVDelete(ctx, nsReserved, oldestKey)
			delete(s.reserved, oldestKey)
		}
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := s.store.KVPut(ctx, nsReserved, key, raw); err != nil {
		return err
	}
	s.reserved[key] = r
	return nil
}

func (s *Service) expireReservations() {
	now := s.now()
	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	defer cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, r := range s.reserved {
		if _, inUse := s.previews[r.ID]; inUse || now.Sub(r.UsedAt) < reservationTTL {
			continue
		}
		if err := s.store.KVDelete(ctx, nsReserved, key); err != nil && !errors.Is(err, core.ErrNotFound) {
			continue
		}
		delete(s.reserved, key)
	}
}
