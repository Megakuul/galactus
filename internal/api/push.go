package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/megakuul/galactus/internal/core"
)

const (
	nsPush     = "api.push"
	nsPushSubs = "api.push.subs"
	keyVAPID   = "vapid"
	keyServers = "lost-servers" // JSON list of machine IDs, see pusher.lostServers
	keyTaken   = "taken-over"   // JSON, see pusher.taken

	// maxPushSubscriptions is for each user, so that nobody can take the
	// notifications from the others.
	maxPushSubscriptions = 10
	pushSendTimeout      = 15 * time.Second
	pushTTL              = 24 * 60 * 60 // seconds a push service keeps an undelivered message
	// Push services accept about 4 KiB of ciphertext; the texts are cut so
	// the JSON stays far below that.
	maxPushBody = 300

	// A push that only takes notifications off the screen shows nothing.
	// Browsers allow few of those: Chrome and Firefox count them, Apple ends
	// the subscription. So they are collected for a moment, kept below a
	// number per day and never sent to Apple; what is held back goes along
	// with the next notification, which closes it for free.
	pushCloseDelay  = 30 * time.Second
	maxClosesPerDay = 6
	maxOwedCloses   = 40
	applePushDomain = "push.apple.com"
)

type vapidKeys struct {
	Private string `json:"private"`
	Public  string `json:"public"`
}

type pushSubscription struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
	CreatedAt time.Time `json:"created_at"`
	// User is whose device this is: it is told about what that user may
	// see. Empty for a subscription from before there were users, which was
	// the owner's.
	User string `json:"user,omitempty"`
	// Login is the login session that sent it last, hashed: which browser
	// this is (dropOthers).
	Login string `json:"login,omitempty"`
	// Close says that the service worker there knows pushPayload.Close. An
	// older one would show such a push as an empty notification.
	Close bool `json:"close,omitempty"`
}

// pushPayload is what the UI's service worker receives in a push event.
// title, body and tag are for showNotification; url is a path inside the UI
// to open on click; kind and the IDs are there for a UI that wants to
// decide the target itself. close lists the tags of notifications whose
// matter is settled; without a title there is nothing to show besides.
type pushPayload struct {
	Title        string `json:"title,omitempty"`
	Body         string `json:"body,omitempty"`
	URL          string `json:"url,omitempty"`
	Tag          string `json:"tag,omitempty"`
	Kind         string `json:"kind,omitempty"`
	ProjectID    string `json:"project_id,omitempty"`
	SessionID    string `json:"session_id,omitempty"`
	QuestionID   string `json:"question_id,omitempty"`
	DeploymentID string `json:"deployment_id,omitempty"`

	Close []string `json:"close,omitempty"`

	urgency webpush.Urgency
	state   string // toldRecord.State, where the message does not tell it
}

type pusher struct {
	s          *Server
	keys       vapidKeys
	subscriber string
	client     webpush.HTTPClient
	// allowInsecureEndpoint lets tests use an httptest server.
	allowInsecureEndpoint bool

	// subMu makes counting the subscriptions and adding one a single step.
	subMu sync.Mutex

	mu        sync.Mutex
	lastState map[string]core.SessionState
	seenQ     map[string]string // question ID -> whom it was for when told
	seenOrder []string
	// seenDeploy remembers which end of a deployment was already announced;
	// the topic is published for every step and may repeat the last one.
	seenDeploy      map[string]core.DeploymentState
	seenDeployOrder []string

	// What was announced and is not settled. Only the bus loop uses them.
	lostLogins map[string]bool     // account ID
	failedOnto map[string][]string // project and cluster -> tags of failed deployments
	closed     map[string]bool     // session ID
	// lostServers are the cluster machines announced as gone. Stored: a server
	// may be gone for days, and Galactus restarts with every update.
	lostServers []string
	// taken is when a service that a server went on with by itself did so, of
	// those announced.
	taken      map[string]time.Time
	fullDisks  map[string]*diskNotice // node ID
	closeDelay time.Duration
	closing    bool                   // closes are being collected (mu)
	owed       map[string][]string    // subscription key -> tags to close there (mu)
	closesSent map[string][]time.Time // subscription key -> pushes that only closed (mu)

	// news is what the devices were told, or are about to be, and is not
	// settled, by tag (mu). See push_told.go.
	news map[string]toldRecord

	sem     chan struct{}
	waiting atomic.Int32 // sends that wait for sem
}

func newPusher(s *Server) (*pusher, error) {
	p := &pusher{
		s:          s,
		client:     newPushClient(),
		lastState:  map[string]core.SessionState{},
		seenQ:      map[string]string{},
		seenDeploy: map[string]core.DeploymentState{},
		lostLogins: map[string]bool{},
		failedOnto: map[string][]string{},
		closed:     map[string]bool{},
		fullDisks:  map[string]*diskNotice{},
		closeDelay: pushCloseDelay,
		owed:       map[string][]string{},
		closesSent: map[string][]time.Time{},
		news:       map[string]toldRecord{},
		sem:        make(chan struct{}, 8),
	}
	// The VAPID "sub" claim tells the push service whom to contact; it must
	// be an https URL or a mail address.
	if s.secure {
		p.subscriber = s.origin
	} else {
		p.subscriber = "galactus@" + s.originURL.Hostname()
	}

	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	defer cancel()
	raw, err := s.deps.Store.KVGet(ctx, nsPush, keyVAPID)
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &p.keys); err != nil || p.keys.Private == "" || p.keys.Public == "" {
			// Replacing the key pair would silently invalidate every
			// subscription, so a damaged record stops the start instead.
			return nil, fmt.Errorf("api: stored VAPID keys are unreadable: %v", err)
		}
	case errors.Is(err, core.ErrNotFound):
		priv, pub, err := webpush.GenerateVAPIDKeys()
		if err != nil {
			return nil, fmt.Errorf("api: generating VAPID keys: %w", err)
		}
		p.keys = vapidKeys{Private: priv, Public: pub}
		b, _ := json.Marshal(p.keys)
		if err := s.deps.Store.KVPut(ctx, nsPush, keyVAPID, b); err != nil {
			return nil, fmt.Errorf("api: storing VAPID keys: %w", err)
		}
	default:
		return nil, fmt.Errorf("api: loading VAPID keys: %w", err)
	}
	if raw, err := s.deps.Store.KVGet(ctx, nsPush, keyServers); err == nil {
		_ = json.Unmarshal(raw, &p.lostServers) // at worst it is told again
	}
	p.taken = map[string]time.Time{}
	if raw, err := s.deps.Store.KVGet(ctx, nsPush, keyTaken); err == nil {
		_ = json.Unmarshal(raw, &p.taken)
	}
	if err := p.loadTold(ctx); err != nil {
		return nil, fmt.Errorf("api: loading what was announced: %w", err)
	}
	return p, nil
}

// newPushClient is the HTTP client for push services. A subscription
// endpoint is a URL handed to us by a browser, and this server then makes
// requests to it from inside the network: the dialler refuses every address
// that is not public (checked on the resolved address, so DNS tricks do not
// help) and redirects are not followed.
func newPushClient() *http.Client {
	d := &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return err
			}
			if a := ap.Addr(); !publicAddr(a) {
				return fmt.Errorf("push endpoint resolves to non-public address %s", a)
			}
			return nil
		},
	}
	return &http.Client{
		Timeout: pushSendTimeout,
		Transport: &http.Transport{
			// No environment proxy: it would do the resolving and connecting
			// and so bypass the address check above.
			Proxy:                 nil,
			DialContext:           d.DialContext,
			ForceAttemptHTTP2:     true,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 10 * time.Second,
			IdleConnTimeout:       60 * time.Second,
			MaxIdleConnsPerHost:   2,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

var (
	// nat64 addresses stand for the IPv4 address in their last four bytes.
	nat64 = netip.MustParsePrefix("64:ff9b::/96")
	// notPublic is what netip counts as ordinary addresses.
	notPublic = []netip.Prefix{
		netip.MustParsePrefix("100.64.0.0/10"),  // carriers' NAT, and the machines of a Tailscale network
		netip.MustParsePrefix("0.0.0.0/8"),      // this machine, on some systems
		netip.MustParsePrefix("192.0.0.0/24"),   // protocol assignments
		netip.MustParsePrefix("198.18.0.0/15"),  // test networks
		netip.MustParsePrefix("240.0.0.0/4"),    // reserved
		netip.MustParsePrefix("64:ff9b:1::/48"), // a network's own NAT64
		netip.MustParsePrefix("2002::/16"),      // 6to4, which holds any IPv4 address
		netip.MustParsePrefix("2001::/32"),      // Teredo, the same
		netip.MustParsePrefix("fec0::/10"),      // site-local, from before fc00::/7
	}
)

func publicAddr(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	if nat64.Contains(a) {
		// Not refused as such: on a network with IPv6 only, the push services
		// themselves are reached like this.
		b := a.As16()
		a = netip.AddrFrom4([4]byte(b[12:]))
	}
	if !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() {
		return false
	}
	return !slices.ContainsFunc(notPublic, func(p netip.Prefix) bool { return p.Contains(a) })
}

// ----------------------------------------------------------------- handlers

func (p *pusher) handleKey(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"public_key": p.keys.Public})
}

func subKey(endpoint string) string {
	sum := sha256.Sum256([]byte(endpoint))
	return hex.EncodeToString(sum[:])
}

func decodeB64(s string) ([]byte, error) {
	s = strings.TrimRight(s, "=")
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}

func (p *pusher) validEndpoint(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.User != nil {
		return errors.New("endpoint is not a URL")
	}
	if u.Scheme != "https" && !(p.allowInsecureEndpoint && u.Scheme == "http") {
		return errors.New("endpoint must be https")
	}
	if len(endpoint) > 2048 {
		return errors.New("endpoint is too long")
	}
	return nil
}

func (p *pusher) handleSubscribe(w http.ResponseWriter, r *http.Request) {
	var sub pushSubscription
	if !readJSON(w, r, &sub, false) {
		return
	}
	if err := p.validEndpoint(sub.Endpoint); err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	// The key lengths are fixed by RFC 8291; checking them here means a bad
	// subscription is refused now instead of failing on every notification.
	if k, err := decodeB64(sub.Keys.P256dh); err != nil || len(k) != 65 || k[0] != 4 {
		httpError(w, http.StatusBadRequest, "keys.p256dh is not an uncompressed P-256 point")
		return
	}
	if k, err := decodeB64(sub.Keys.Auth); err != nil || len(k) != 16 {
		httpError(w, http.StatusBadRequest, "keys.auth is not 16 bytes")
		return
	}
	key := subKey(sub.Endpoint)
	sess := loginSession(r)
	p.subMu.Lock()
	defer p.subMu.Unlock()
	// Under the lock that dropOthers takes after ending the logins, so that a
	// request that was let in before cannot put the subscription back.
	if !p.s.auth.lives(r.Context(), sess) {
		httpError(w, http.StatusUnauthorized, "login required")
		return
	}
	all, err := p.s.deps.Store.KVList(r.Context(), nsPushSubs)
	if err != nil {
		p.s.writeErr(w, r, err)
		return
	}
	sub.CreatedAt = p.s.now()
	sub.User, sub.Login = sess.user.ID, sess.hash
	mine, known := 0, false
	for k, raw := range all {
		var old pushSubscription
		if json.Unmarshal(raw, &old) != nil || old.User != sub.User {
			continue
		}
		mine++
		// The console repeats its subscription at every start.
		if k == key {
			known = true
			if !old.CreatedAt.IsZero() {
				sub.CreatedAt = old.CreatedAt
			}
		}
	}
	if !known && mine >= maxPushSubscriptions {
		httpError(w, http.StatusConflict, "too many push subscriptions; unsubscribe a device first")
		return
	}
	b, _ := json.Marshal(sub)
	if err := p.s.deps.Store.KVPut(r.Context(), nsPushSubs, key, b); err != nil {
		p.s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

func (p *pusher) handleUnsubscribe(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Endpoint string `json:"endpoint"`
	}
	if !readJSON(w, r, &in, false) {
		return
	}
	if in.Endpoint == "" {
		httpError(w, http.StatusBadRequest, "endpoint is required")
		return
	}
	if err := p.s.deps.Store.KVDelete(r.Context(), nsPushSubs, subKey(in.Endpoint)); err != nil && !errors.Is(err, core.ErrNotFound) {
		p.s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, empty)
}

// dropOthers ends the notifications to a user's browsers, except the one with
// the login session keep. One whose record is older than its login is dropped
// too, and is back as soon as its console says so again.
func (p *pusher) dropOthers(ctx context.Context, userID, keep string) error {
	p.subMu.Lock()
	defer p.subMu.Unlock()
	all, err := p.s.deps.Store.KVList(ctx, nsPushSubs)
	if err != nil {
		return err
	}
	var errs []error
	for key, raw := range all {
		var sub pushSubscription
		if json.Unmarshal(raw, &sub) != nil || sub.User != userID || sub.Login == keep {
			continue
		}
		if err := p.s.deps.Store.KVDelete(ctx, nsPushSubs, key); err != nil && !errors.Is(err, core.ErrNotFound) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// ----------------------------------------------------------------- notifier

func (p *pusher) start() {
	ch, cancel := p.s.deps.Bus.Subscribe(core.TopicQuestion, core.TopicSessionState, core.TopicDeployment, core.TopicAccount, core.TopicAccountLogin, core.TopicGuard, core.TopicApproval, core.TopicClusters, core.TopicNode, core.TopicTrouble)
	p.s.wg.Add(1)
	go func() {
		defer p.s.wg.Done()
		defer cancel()
		p.catchUp()
		for {
			select {
			case <-p.s.ctx.Done():
				return
			case m, ok := <-ch:
				if !ok {
					return
				}
				p.handle(m)
			}
		}
	}()
}

// handle tells the devices what a message means for them. Only the goroutine
// of start calls it.
func (p *pusher) handle(m core.Message) {
	tags := p.settled(m)
	closed := p.justClosed(m)
	whose := p.whose(tags)
	p.forget(tags)
	if tag, was := p.passedOn(m); tag != "" {
		whose[tag] = was
		tags = append(tags, tag)
	}
	if len(tags) > 0 || closed != nil {
		p.s.wg.Add(1)
		go func() {
			defer p.s.wg.Done()
			if closed != nil {
				more := p.unreadable(*closed)
				maps.Copy(whose, p.whose(more))
				p.forget(more)
				tags = append(tags, more...)
			}
			if len(tags) > 0 {
				p.owe(tags, whose, m)
			}
		}()
	}
	// Every change of an account comes by here; a lost login is announced on
	// its own topic.
	if m.Topic == core.TopicAccount {
		return
	}
	if v, ok := m.Payload.([]core.ClusterView); ok {
		for _, n := range p.forServers(v) {
			p.sendSoon(n, m)
		}
	} else if v, ok := m.Payload.([]core.Trouble); ok {
		for _, n := range p.forTrouble(v) {
			p.sendSoon(n, m)
		}
	} else if n := p.notification(m); n != nil {
		p.sendSoon(n, m)
	}
}

// maxWaitingSends bounds the notifications that wait for others to be sent.
const maxWaitingSends = 256

// sendSoon sends in the background, and again to the devices whose push
// service did not take it, as long as it is news. The bus drops messages for
// slow subscribers, so its loop never waits for a push service.
func (p *pusher) sendSoon(n *pushPayload, m core.Message) {
	rec := p.record(m)
	if n.state != "" {
		rec.State = n.state
	}
	p.mu.Lock()
	p.news[n.Tag] = rec
	p.mu.Unlock()
	if p.waiting.Add(1) > maxWaitingSends {
		p.waiting.Add(-1)
		p.s.log.Warn("api: push notification left for the next start, sends are backed up", "tag", n.Tag)
		return
	}
	p.s.wg.Add(1)
	go func() {
		defer p.s.wg.Done()
		var only []string // the subscriptions to try again, nil for all
		for i := 0; ; i++ {
			select {
			case p.sem <- struct{}{}:
			case <-p.s.ctx.Done():
				p.waiting.Add(-1)
				return
			}
			p.waiting.Add(-1)
			left, err := p.send(n, m, only)
			<-p.sem
			if p.s.ctx.Err() != nil {
				return // the next galactusd tells them
			}
			if err == nil && len(left) == 0 {
				break
			}
			if err == nil {
				only = left
			}
			if i == len(pushRetries) {
				break
			}
			select {
			case <-p.s.ctx.Done():
				return
			case <-time.After(pushRetries[i]):
			}
			if !p.stillNews(n.Tag, rec) {
				return
			}
			p.waiting.Add(1)
		}
		p.keep(n.Tag, rec)
	}()
}

// notification turns a bus message into a push payload, or nil when the
// message is not one the user is told about. What worked is never pushed: a
// finished turn, a pull request, a deployment that went live. A browser shows
// every push it gets, so this cannot be left to the device.
func (p *pusher) notification(m core.Message) *pushPayload {
	switch v := m.Payload.(type) {
	case *core.Question:
		if v != nil {
			return p.forQuestion(*v)
		}
	case core.Question:
		return p.forQuestion(v)
	case *core.Session:
		if v != nil {
			return p.forSession(*v)
		}
	case core.Session:
		return p.forSession(v)
	case *core.Deployment:
		if v != nil {
			return p.forDeployment(*v)
		}
	case core.Deployment:
		return p.forDeployment(v)
	case *core.Account:
		if v != nil {
			return p.forLogin(*v)
		}
	case core.Account:
		return p.forLogin(v)
	case core.Node:
		return p.forNode(v)
	case core.Approval:
		n := p.forApproval(v)
		if n != nil {
			n.urgency = webpush.UrgencyHigh
		}
		return n
	case core.GuardReport:
		n := p.forGuard(v)
		if n != nil {
			n.urgency = webpush.UrgencyHigh
		}
		return n
	}
	return nil
}

// forLogin tells that an account has lost its login. The pool publishes the
// topic once per loss, so there is nothing to compare with.
func (p *pusher) forLogin(a core.Account) *pushPayload {
	if a.ID == "" || !a.NeedsLogin {
		return nil
	}
	label := a.Label
	if label == "" {
		label = a.ID
	}
	return &pushPayload{
		Title:   "Account needs a login",
		Body:    truncate(fmt.Sprintf("The %s account %q has lost its login. It gets no work until you log in again.", a.Provider, label), maxPushBody),
		URL:     "/accounts/" + url.PathEscape(a.ID) + "/login",
		Tag:     "login-" + a.ID,
		Kind:    "account",
		urgency: webpush.UrgencyHigh,
	}
}

// forServers tells once of every cluster machine that is gone while services
// on it wait for a decision. Services that move by themselves are no news.
func (p *pusher) forServers(all []core.ClusterView) []*pushPayload {
	var out []*pushPayload
	tell := func(id, cluster, title, body string) {
		out = append(out, &pushPayload{Title: title, Body: truncate(body, maxPushBody), URL: "/deploy?cluster=" + url.QueryEscape(cluster),
			Tag: "server-" + id, Kind: "deployment", urgency: webpush.UrgencyHigh})
	}
	for _, l := range core.LostServers(all) {
		// Told again when what was to happen by itself failed.
		key := l.Machine.ID
		if slices.ContainsFunc(l.Services, failoverFailed) {
			key += failedSuffix
		}
		if slices.Contains(p.lostServers, key) {
			continue
		}
		p.lostServers = append(p.lostServers, key)
		if key != l.Machine.ID && !slices.Contains(p.lostServers, l.Machine.ID) {
			p.lostServers = append(p.lostServers, l.Machine.ID)
		}
		what := make([]string, len(l.Services))
		for i, v := range l.Services {
			what[i] = p.title(v.Name, v.ProjectID) + " " + v.Outlook(time.Now())
		}
		tell(l.Machine.ID, l.Cluster.ID, "Server "+l.Machine.Name+" is gone", fmt.Sprintf("It does not answer (cluster %s). %s.", l.Cluster.Name, strings.Join(what, "; ")))
	}
	taken := map[string][]core.ClusterService{} // by the lost server
	for _, v := range core.TookOver(all, time.Now()) {
		if p.taken[v.ID].Equal(v.Restored.At) {
			continue
		}
		p.taken[v.ID] = v.Restored.At
		if id := v.Restored.MachineID; !slices.Contains(p.lostServers, id) { // else below
			taken[id] = append(taken[id], v)
		}
	}
	for id, vs := range taken {
		what := make([]string, len(vs))
		for i, v := range vs {
			what[i] = p.title(v.Name, v.ProjectID) + " went on elsewhere with " + v.Restored.Data(v.Restored.Backup.UTC().Format("2 Jan 15:04 UTC"))
		}
		tell(id, vs[0].ClusterID, "Server "+vs[0].Restored.Machine+" was lost", strings.Join(what, "; ")+". What was written after that is lost.")
	}
	if len(taken) > 0 {
		p.store(keyTaken, p.taken)
	}
	p.lostServers = slices.DeleteFunc(p.lostServers, func(id string) bool {
		moved := core.FailedOver(all, id)
		if len(moved) == 0 || !core.ServerSettled(all, id) {
			return false
		}
		what := make([]string, len(moved))
		for i, v := range moved {
			what[i] = p.title(v.Name, v.ProjectID) + " runs elsewhere with " + v.Restored.Data(v.Restored.Backup.UTC().Format("2 Jan 15:04 UTC"))
		}
		tell(id, moved[0].ClusterID, "Server "+moved[0].Restored.Machine+" was replaced", strings.Join(what, "; ")+". What was written there since is lost.")
		return true
	})
	if len(out) > 0 {
		p.storeServers()
	}
	return out
}

// failedSuffix marks the machines in pusher.lostServers whose services could
// not start elsewhere as chosen.
const failedSuffix = "/failed"

func failoverFailed(v core.ClusterService) bool {
	return v.FailoverMinutes > 0 && v.FailoverAt.IsZero() && v.MoveError != "" || v.CopyProblem != ""
}

func (p *pusher) storeServers() { p.store(keyServers, p.lostServers) }

func (p *pusher) store(key string, v any) {
	ctx, cancel := context.WithTimeout(p.s.ctx, 3*time.Second)
	defer cancel()
	b, _ := json.Marshal(v)
	if err := p.s.deps.Store.KVPut(ctx, nsPush, key, b); err != nil {
		p.s.log.Warn("api: storing what was announced about servers", "err", err)
	}
}

func (p *pusher) forQuestion(q core.Question) *pushPayload {
	// The topic carries answers too; only a new question is news.
	if q.Answered || q.ID == "" {
		return nil
	}
	who := p.s.concerns(p.s.ctx, q)
	p.mu.Lock()
	told, seen := p.seenQ[q.ID]
	p.seenQ[q.ID] = who
	if !seen {
		p.seenOrder = append(p.seenOrder, q.ID)
		if len(p.seenOrder) > 1024 {
			delete(p.seenQ, p.seenOrder[0])
			p.seenOrder = p.seenOrder[1:]
		}
	}
	p.mu.Unlock()
	// It is news again for whoever gets it from somebody else.
	if seen && (told == "" || told == who) {
		return nil
	}
	what, body := "Question", strings.TrimSpace(q.Text)
	if by := p.userName(q.PassedBy); by != "" {
		what = "Question from " + by
		if q.PassNote != "" {
			body = "“" + truncate(q.PassNote, maxPushBody/2) + "” " + body
		}
	}
	return &pushPayload{
		Title:      p.title(what, q.ProjectID),
		Body:       truncate(body, maxPushBody),
		URL:        "/", // the inbox
		Tag:        "question-" + q.ID,
		Kind:       "question",
		ProjectID:  q.ProjectID,
		SessionID:  q.SessionID,
		QuestionID: q.ID,
		urgency:    webpush.UrgencyHigh,
	}
}

func (p *pusher) forSession(sess core.Session) *pushPayload {
	if sess.ID == "" {
		return nil
	}
	p.mu.Lock()
	prev, known := p.lastState[sess.ID]
	if sess.State == core.SessionClosed {
		delete(p.lastState, sess.ID)
	} else {
		p.lastState[sess.ID] = sess.State
	}
	p.mu.Unlock()

	// The topic is published for any change of the session, so only a
	// change of state counts as "turning".
	if known && prev == sess.State {
		return nil
	}
	n := &pushPayload{
		URL:       "/sessions/" + url.PathEscape(sess.ID),
		Tag:       "session-" + sess.ID,
		Kind:      "session",
		ProjectID: sess.ProjectID,
		SessionID: sess.ID,
		Body:      truncate(strings.TrimSpace(sess.Title), maxPushBody),
		urgency:   webpush.UrgencyNormal,
	}
	if !told(sess.State) {
		return nil
	}
	// One that is tried again, or goes on when its limit lifts, is no news.
	ctx, cancel := context.WithTimeout(p.s.ctx, 3*time.Second)
	defer cancel()
	why, needs := p.s.stuck(ctx, sess)
	if !needs {
		return nil
	}
	switch sess.State {
	case core.SessionFailed:
		n.Title = p.title("Session failed", sess.ProjectID)
		n.urgency = webpush.UrgencyHigh
	case core.SessionLimited:
		n.Title = p.title("Usage limit reached", sess.ProjectID)
	}
	if n.Body == "" {
		n.Body = "Session " + sess.ID
	}
	if why != "" {
		n.Body = truncate(n.Body+": "+why, maxPushBody)
	}
	return n
}

// forDeployment announces a deployment that failed or was rolled back. The
// steps before that, and success, are for whoever watches the UI.
func (p *pusher) forDeployment(d core.Deployment) *pushPayload {
	if d.ID == "" {
		return nil
	}
	n := &pushPayload{
		URL:          "/deployments/" + url.PathEscape(d.ID),
		Tag:          "deployment-" + d.ID,
		Kind:         "deployment",
		ProjectID:    d.ProjectID,
		SessionID:    d.SessionID,
		DeploymentID: d.ID,
		urgency:      webpush.UrgencyNormal,
	}
	what := ""
	switch d.State {
	case core.DeployFailed:
		what = "Deployment failed"
		n.urgency = webpush.UrgencyHigh
	case core.DeployRolledBack:
		what = "Deployment rolled back"
	default:
		return nil
	}
	p.mu.Lock()
	prev, seen := p.seenDeploy[d.ID]
	if !seen {
		p.seenDeployOrder = append(p.seenDeployOrder, d.ID)
		if len(p.seenDeployOrder) > 1024 {
			delete(p.seenDeploy, p.seenDeployOrder[0])
			p.seenDeployOrder = p.seenDeployOrder[1:]
		}
	}
	p.seenDeploy[d.ID] = d.State
	p.mu.Unlock()
	if seen && prev == d.State {
		return nil
	}
	n.Title = p.title(what, d.ProjectID)
	n.Body = p.clusterName(d.ClusterID)
	if short := d.Commit; short != "" {
		if len(short) > 10 {
			short = short[:10]
		}
		n.Body += " at " + short
	}
	if d.State == core.DeployFailed && strings.TrimSpace(d.Error) != "" {
		n.Body += ": " + strings.TrimSpace(d.Error)
	}
	n.Body = truncate(n.Body, maxPushBody)
	return n
}

// clusterName is the name of a cluster for a notification text.
func (p *pusher) clusterName(id string) string {
	if p.s.deps.Deployments == nil || id == "" {
		return "cluster " + id
	}
	ctx, cancel := context.WithTimeout(p.s.ctx, 3*time.Second)
	defer cancel()
	c, err := p.s.deps.Deployments.Cluster(ctx, id)
	if err != nil || c.Name == "" {
		return "cluster " + id
	}
	return c.Name
}

func (p *pusher) title(what, projectID string) string {
	if projectID == "" {
		return what
	}
	ctx, cancel := context.WithTimeout(p.s.ctx, 3*time.Second)
	defer cancel()
	proj, err := p.s.deps.Projects.Get(ctx, projectID)
	if err != nil || proj.Name == "" {
		return what
	}
	return proj.Name + ": " + what
}

// userName is a user's name for a notification text, "" when unknown.
func (p *pusher) userName(id string) string {
	if id == "" {
		return ""
	}
	u, err := p.s.access.User(p.s.ctx, id)
	if err != nil {
		return ""
	}
	return u.Name
}

// whose says who was told under each tag.
func (p *pusher) whose(tags []string) map[string]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[string]string, len(tags))
	for _, t := range tags {
		out[t] = p.news[t].For
	}
	return out
}

// passedOn returns the tag of an open question that is for somebody else than
// was told, and who that was.
func (p *pusher) passedOn(m core.Message) (tag, was string) {
	q, ok := deref(m.Payload).(core.Question)
	if !ok || q.Answered || q.ID == "" {
		return "", ""
	}
	who := p.s.concerns(p.s.ctx, q)
	p.mu.Lock()
	defer p.mu.Unlock()
	rec, told := p.news["question-"+q.ID]
	if !told || rec.For == "" || rec.For == who {
		return "", ""
	}
	return "question-" + q.ID, rec.For
}

// settled returns the tags of the notifications that a bus message makes
// pointless: the question was answered, the session works again, somebody
// logged in, the report was closed, a later deployment got through, the server
// is back or given up. It must
// see a message before notification does, which records the new state.
func (p *pusher) settled(m core.Message) []string {
	switch v := deref(m.Payload).(type) {
	case core.Question:
		if v.Answered && v.ID != "" {
			return []string{"question-" + v.ID}
		}
	case core.Session:
		p.mu.Lock()
		_, was := p.news["session-"+v.ID]
		p.mu.Unlock()
		if was && !told(v.State) {
			return []string{"session-" + v.ID}
		}
	case core.Account:
		if v.NeedsLogin {
			if m.Topic == core.TopicAccountLogin {
				p.lostLogins[v.ID] = true
			}
		} else if p.lostLogins[v.ID] {
			delete(p.lostLogins, v.ID)
			return []string{"login-" + v.ID}
		}
	case []core.ClusterView:
		var tags []string
		p.lostServers = slices.DeleteFunc(p.lostServers, func(id string) bool {
			id, failed := strings.CutSuffix(id, failedSuffix)
			over := core.ServerSettled(v, id)
			if !failed && over && len(core.FailedOver(v, id)) > 0 {
				return false // forServers replaces the notice
			}
			if over && !failed {
				tags = append(tags, "server-"+id)
			}
			return over
		})
		if len(tags) > 0 {
			p.storeServers()
		}
		return tags
	case core.Node:
		return p.diskSettled(v)
	case []core.Trouble:
		return p.troubleSettled(v)
	case core.Approval:
		if !v.Open() {
			return []string{"approval-" + v.ID}
		}
	case core.GuardReport:
		if v.ID != "" && !v.Closed.IsZero() {
			return []string{"guard-" + v.ID}
		}
	case core.Deployment:
		onto, tag := v.ProjectID+"/"+v.ClusterID, "deployment-"+v.ID
		var tags []string
		if v.State == core.DeployLive || v.State == core.DeployRolledBack {
			for _, t := range p.failedOnto[onto] {
				if t != tag {
					tags = append(tags, t)
				}
			}
			delete(p.failedOnto, onto)
		}
		if (v.State == core.DeployFailed || v.State == core.DeployRolledBack) && v.ID != "" && !slices.Contains(p.failedOnto[onto], tag) {
			p.failedOnto[onto] = newest(append(p.failedOnto[onto], tag))
		}
		return tags
	}
	return nil
}

// justClosed is the session a bus message closes, nil for any other message
// and when that was heard before.
func (p *pusher) justClosed(m core.Message) *core.Session {
	s, ok := deref(m.Payload).(core.Session)
	if !ok || s.ID == "" {
		return nil
	}
	if s.State != core.SessionClosed {
		delete(p.closed, s.ID)
		return nil
	}
	if p.closed[s.ID] {
		return nil
	}
	p.closed[s.ID] = true
	return &s
}

// unreadable returns the tags of the questions nobody waits for any more now
// that a session is closed: its own and those of the sessions it continued.
// The inbox decides which are still open; a handoff keeps them.
func (p *pusher) unreadable(sess core.Session) []string {
	ctx, cancel := context.WithTimeout(p.s.ctx, pushSendTimeout)
	defer cancel()
	unanswered, err := p.s.deps.Store.ListQuestions(ctx, sess.ProjectID, true)
	if err != nil || len(unanswered) == 0 {
		return nil
	}
	open, err := p.s.deps.Inbox.Open(ctx, sess.ProjectID)
	if err != nil {
		return nil
	}
	line := map[string]bool{sess.ID: true}
	for id := sess.HandoffFrom; id != "" && !line[id]; {
		line[id] = true
		s, err := p.s.deps.Store.GetSession(ctx, id)
		if err != nil {
			break
		}
		id = s.HandoffFrom
	}
	var tags []string
	for _, q := range unanswered {
		if line[q.SessionID] && !slices.ContainsFunc(open, func(o core.Question) bool { return o.ID == q.ID }) {
			tags = append(tags, "question-"+q.ID)
		}
	}
	return tags
}

// told reports whether a session in this state can be worth a notification.
func told(st core.SessionState) bool {
	return st == core.SessionFailed || st == core.SessionLimited
}

// deref is the payload of a bus message by value; publishers send either.
func deref(payload any) any {
	switch v := payload.(type) {
	case *core.Question:
		if v != nil {
			return *v
		}
	case *core.Session:
		if v != nil {
			return *v
		}
	case *core.Deployment:
		if v != nil {
			return *v
		}
	case *core.Account:
		if v != nil {
			return *v
		}
	}
	return payload
}

func newest(tags []string) []string {
	return tags[max(0, len(tags)-maxOwedCloses):]
}

// owe notes the notifications to take off the screens of everybody who got
// them, and has them closed after a moment. whose is who was told, by tag.
func (p *pusher) owe(tags []string, whose map[string]string, m core.Message) {
	ctx, cancel := context.WithTimeout(p.s.ctx, pushSendTimeout)
	defer cancel()
	subs, err := p.recipients(ctx, m)
	if err != nil {
		p.s.log.Warn("api: listing push subscriptions failed", "err", err)
		return
	}
	q, isQuestion := deref(m.Payload).(core.Question)
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, sub := range subs {
		// A device that joined after the question was never told of it.
		if !sub.Close || isQuestion && q.AskedAt.Before(sub.CreatedAt) && !q.AskedAt.IsZero() {
			continue
		}
		for _, tag := range tags {
			if !isFor(whose[tag], sub) {
				continue // never told of it
			}
			if isQuestion && !q.Answered && p.isNews(q, sub) {
				continue // it gets a new one under the same tag
			}
			p.owed[key] = newest(append(p.owed[key], tag))
		}
	}
	if len(p.owed) == 0 || p.closing {
		return
	}
	p.closing = true
	p.s.wg.Add(1)
	go func() {
		defer p.s.wg.Done()
		select {
		case <-p.s.ctx.Done():
		case <-time.After(p.closeDelay):
			p.sendCloses()
		}
	}()
}

// isFor reports whether what concerns a user is for a device. One nobody is
// known for was the only user's.
func isFor(userID string, sub pushSubscription) bool {
	return userID == "" || userID == core.Everyone || sub.User == "" || sub.User == userID
}

// isNews reports whether a device is told of an open question: whoever passed
// it on, or took it over, knows.
func (p *pusher) isNews(q core.Question, sub pushSubscription) bool {
	return isFor(q.For, sub) && (q.PassedBy == "" || sub.User != q.PassedBy)
}

// takeOwed hands over what is to be closed at a subscription.
func (p *pusher) takeOwed(key string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	tags := p.owed[key]
	delete(p.owed, key)
	return tags
}

// giveBack keeps for later what did not arrive.
func (p *pusher) giveBack(key string, tags []string) {
	if len(tags) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.owed[key] = newest(append(slices.Clone(tags), p.owed[key]...))
}

// mayClose reports whether a subscription can take a push that shows nothing,
// and counts it.
func (p *pusher) mayClose(key string, sub pushSubscription) bool {
	host := endpointHost(sub.Endpoint)
	if host == applePushDomain || strings.HasSuffix(host, "."+applePushDomain) {
		return false
	}
	now := p.s.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	sent := slices.DeleteFunc(p.closesSent[key], func(t time.Time) bool { return now.Sub(t) >= 24*time.Hour })
	ok := len(sent) < maxClosesPerDay
	if ok {
		sent = append(sent, now)
	}
	p.closesSent[key] = sent
	return ok
}

// sendCloses closes what is owed, where a push that shows nothing is allowed.
func (p *pusher) sendCloses() {
	ctx, cancel := context.WithTimeout(p.s.ctx, 2*pushSendTimeout)
	defer cancel()
	p.mu.Lock()
	p.closing = false
	p.mu.Unlock()
	all, err := p.s.deps.Store.KVList(ctx, nsPushSubs)
	if err != nil {
		p.s.log.Warn("api: listing push subscriptions failed", "err", err)
		return
	}
	p.mu.Lock()
	keys := slices.Collect(maps.Keys(p.owed))
	for key := range p.closesSent {
		if _, ok := all[key]; !ok {
			delete(p.closesSent, key)
		}
	}
	p.mu.Unlock()
	var wg sync.WaitGroup
	for _, key := range keys {
		var sub pushSubscription
		raw, ok := all[key]
		if !ok || json.Unmarshal(raw, &sub) != nil {
			p.takeOwed(key) // the device is gone
			continue
		}
		if !p.mayClose(key, sub) {
			continue
		}
		tags := p.takeOwed(key)
		if len(tags) == 0 {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Under the topic of the last one, a notification that still waits
			// at the push service is replaced and never shown.
			if !p.deliver(ctx, key, sub, pushPayload{Close: tags, urgency: webpush.UrgencyNormal}, tags[len(tags)-1]) {
				p.giveBack(key, tags)
			}
		}()
	}
	wg.Wait()
}

// send delivers one notification along with what is to be closed there, to
// every subscription or to those in only. It returns the ones whose push
// service did not take it.
func (p *pusher) send(n *pushPayload, m core.Message, only []string) (left []string, err error) {
	ctx, cancel := context.WithTimeout(p.s.ctx, 2*pushSendTimeout)
	defer cancel()
	subs, err := p.recipients(ctx, m)
	if err != nil {
		p.s.log.Warn("api: listing push subscriptions failed", "err", err)
		return nil, err
	}
	who := p.s.concerns(ctx, m.Payload)
	q, isQuestion := deref(m.Payload).(core.Question)
	var wg sync.WaitGroup
	var mu sync.Mutex
	for key, sub := range subs {
		if only != nil && !slices.Contains(only, key) {
			continue
		}
		if !isFor(who, sub) || isQuestion && !p.isNews(q, sub) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			out := *n
			out.Close = slices.DeleteFunc(p.takeOwed(key), func(t string) bool { return t == n.Tag })
			if !p.deliver(ctx, key, sub, out, n.Tag) {
				p.giveBack(key, out.Close)
				mu.Lock()
				left = append(left, key)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return left, nil
}

// recipients are the subscriptions of the users who may see a bus message, by
// their key in the store. Unusable ones are removed.
func (p *pusher) recipients(ctx context.Context, m core.Message) (map[string]pushSubscription, error) {
	all, err := p.s.deps.Store.KVList(ctx, nsPushSubs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]pushSubscription, len(all))
	for key, raw := range all {
		var sub pushSubscription
		if json.Unmarshal(raw, &sub) != nil || p.validEndpoint(sub.Endpoint) != nil {
			_ = p.s.deps.Store.KVDelete(ctx, nsPushSubs, key)
			continue
		}
		if sub.User != "" {
			u, err := p.s.access.User(ctx, sub.User)
			if errors.Is(err, core.ErrNotFound) {
				_ = p.s.deps.Store.KVDelete(ctx, nsPushSubs, key)
				continue
			}
			if err != nil || !u.Active() || !p.s.visible(ctx, u, m.Topic, m.Payload) {
				continue
			}
		}
		out[key] = sub
	}
	return out, nil
}

// deliver sends one push and reports whether the push service took it. A
// subscription it reports as gone is forgotten.
func (p *pusher) deliver(ctx context.Context, key string, sub pushSubscription, n pushPayload, tag string) bool {
	msg, err := json.Marshal(n)
	if err != nil {
		return false
	}
	// The Topic header lets the push service replace an undelivered message
	// with a newer one for the same thing. At most 32 base64url characters.
	sum := sha256.Sum256([]byte(tag))
	ctx, cancel := context.WithTimeout(ctx, pushSendTimeout)
	defer cancel()
	res, err := webpush.SendNotificationWithContext(ctx, msg, &webpush.Subscription{
		Endpoint: sub.Endpoint,
		Keys:     webpush.Keys{Auth: sub.Keys.Auth, P256dh: sub.Keys.P256dh},
	}, &webpush.Options{
		HTTPClient:      p.client,
		Subscriber:      p.subscriber,
		VAPIDPublicKey:  p.keys.Public,
		VAPIDPrivateKey: p.keys.Private,
		TTL:             pushTTL,
		Urgency:         n.urgency,
		Topic:           base64.RawURLEncoding.EncodeToString(sum[:18]),
	})
	if err != nil {
		p.s.log.Warn("api: push failed", "host", endpointHost(sub.Endpoint), "err", err)
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4<<10))
	_ = res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusGone:
		// The browser unsubscribed or the subscription expired.
		if err := p.s.deps.Store.KVDelete(ctx, nsPushSubs, key); err != nil {
			p.s.log.Warn("api: removing dead push subscription failed", "err", err)
		}
	case res.StatusCode >= 300:
		p.s.log.Warn("api: push service refused notification", "host", endpointHost(sub.Endpoint), "status", res.StatusCode)
		return false
	}
	return true
}

// endpointHost is what is logged about a subscription: the full endpoint
// URL is a capability and stays out of the log.
func endpointHost(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "?"
	}
	return u.Host
}
