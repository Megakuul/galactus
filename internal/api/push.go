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
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/megakuul/galactus/internal/core"
)

const (
	nsPush     = "api.push"
	nsPushSubs = "api.push.subs"
	keyVAPID   = "vapid"

	maxPushSubscriptions = 64
	pushSendTimeout      = 15 * time.Second
	pushTTL              = 24 * 60 * 60 // seconds a push service keeps an undelivered message
	// Push services accept about 4 KiB of ciphertext; the texts are cut so
	// the JSON stays far below that.
	maxPushBody = 300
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
}

// pushPayload is what the UI's service worker receives in a push event.
// title, body and tag are for showNotification; url is a path inside the UI
// to open on click; kind and the IDs are there for a UI that wants to
// decide the target itself.
type pushPayload struct {
	Title      string `json:"title"`
	Body       string `json:"body"`
	URL        string `json:"url"`
	Tag        string `json:"tag"`
	Kind       string `json:"kind"`
	ProjectID  string `json:"project_id,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
	QuestionID string `json:"question_id,omitempty"`
	// PRURL is the pull request on GitHub. It is separate from URL, which
	// always stays inside the UI.
	PRURL        string `json:"pr_url,omitempty"`
	DeploymentID string `json:"deployment_id,omitempty"`

	urgency webpush.Urgency
}

type pusher struct {
	s          *Server
	keys       vapidKeys
	subscriber string
	client     webpush.HTTPClient
	// allowInsecureEndpoint lets tests use an httptest server.
	allowInsecureEndpoint bool

	mu        sync.Mutex
	lastState map[string]core.SessionState
	seenQ     map[string]struct{}
	seenOrder []string
	// seenDeploy remembers which end of a deployment was already announced;
	// the topic is published for every step and may repeat the last one.
	seenDeploy      map[string]core.DeploymentState
	seenDeployOrder []string

	sem chan struct{}
}

func newPusher(s *Server) (*pusher, error) {
	p := &pusher{
		s:          s,
		client:     newPushClient(),
		lastState:  map[string]core.SessionState{},
		seenQ:      map[string]struct{}{},
		seenDeploy: map[string]core.DeploymentState{},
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
			a := ap.Addr().Unmap()
			if !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() {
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
	all, err := p.s.deps.Store.KVList(r.Context(), nsPushSubs)
	if err != nil {
		p.s.writeErr(w, r, err)
		return
	}
	if _, exists := all[key]; !exists && len(all) >= maxPushSubscriptions {
		httpError(w, http.StatusConflict, "too many push subscriptions; unsubscribe a device first")
		return
	}
	sub.CreatedAt = p.s.now()
	sub.User = currentUser(r).ID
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

// ----------------------------------------------------------------- notifier

func (p *pusher) start() {
	ch, cancel := p.s.deps.Bus.Subscribe(core.TopicQuestion, core.TopicSessionState, core.TopicPullRequest, core.TopicDeployment, core.TopicAccountLogin, core.TopicGuard)
	p.s.wg.Add(1)
	go func() {
		defer p.s.wg.Done()
		defer cancel()
		for {
			select {
			case <-p.s.ctx.Done():
				return
			case m, ok := <-ch:
				if !ok {
					return
				}
				n := p.notification(m)
				if n == nil {
					continue
				}
				// The bus drops messages for slow subscribers, so the loop
				// never waits for a push service. If sends pile up the
				// notification is dropped, which is the bus's own policy.
				select {
				case p.sem <- struct{}{}:
					p.s.wg.Add(1)
					go func() {
						defer p.s.wg.Done()
						defer func() { <-p.sem }()
						p.send(n, m)
					}()
				default:
					p.s.log.Warn("api: push notification dropped, sends are backed up", "tag", n.Tag)
				}
			}
		}
	}()
}

// notification turns a bus message into a push payload, or nil when the
// message is not one the user is told about.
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
	case *core.PullRequestOpened:
		if v != nil {
			return p.forPR(*v)
		}
	case core.PullRequestOpened:
		return p.forPR(v)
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

func (p *pusher) forQuestion(q core.Question) *pushPayload {
	// The topic carries answers too; only a new question is news.
	if q.Answered || q.ID == "" {
		return nil
	}
	p.mu.Lock()
	_, seen := p.seenQ[q.ID]
	if !seen {
		p.seenQ[q.ID] = struct{}{}
		p.seenOrder = append(p.seenOrder, q.ID)
		if len(p.seenOrder) > 1024 {
			delete(p.seenQ, p.seenOrder[0])
			p.seenOrder = p.seenOrder[1:]
		}
	}
	p.mu.Unlock()
	if seen {
		return nil
	}
	return &pushPayload{
		Title:      p.title("Question", q.ProjectID),
		Body:       truncate(strings.TrimSpace(q.Text), maxPushBody),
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
	switch sess.State {
	case core.SessionIdle:
		// A session nobody has seen working (created without a prompt, or
		// first heard of after a restart) did not finish anything.
		if !known || sess.Quiet {
			return nil
		}
		n.Title = p.title("Session is waiting for you", sess.ProjectID)
	case core.SessionFailed:
		n.Title = p.title("Session failed", sess.ProjectID)
		n.urgency = webpush.UrgencyHigh
	case core.SessionLimited:
		n.Title = p.title("Usage limit reached", sess.ProjectID)
	default:
		return nil
	}
	if n.Body == "" {
		n.Body = "Session " + sess.ID
	}
	return n
}

func (p *pusher) forPR(o core.PullRequestOpened) *pushPayload {
	n := &pushPayload{
		Title:     p.title(fmt.Sprintf("Pull request #%d", o.PR.Number), o.ProjectID),
		Body:      truncate(strings.TrimSpace(o.PR.Title), maxPushBody),
		URL:       "/sessions/" + url.PathEscape(o.SessionID),
		Tag:       "pr-" + o.ProjectID + "-" + fmt.Sprint(o.PR.Number),
		Kind:      "pull_request",
		ProjectID: o.ProjectID,
		SessionID: o.SessionID,
		urgency:   webpush.UrgencyNormal,
	}
	if o.SessionID == "" {
		n.URL = "/"
	}
	// Only a real https link is passed on as something to open.
	if u, err := url.Parse(o.PR.URL); err == nil && u.Scheme == "https" && u.Host != "" {
		n.PRURL = o.PR.URL
	}
	return n
}

// forDeployment announces the end of a deployment: live, failed or rolled
// back. The steps before that are for whoever watches the UI.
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
	case core.DeployLive:
		what = "Deployment is live"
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

// send delivers one notification to every subscription and forgets the
// subscriptions the push service reports as gone.
func (p *pusher) send(n *pushPayload, m core.Message) {
	ctx, cancel := context.WithTimeout(p.s.ctx, 2*pushSendTimeout)
	defer cancel()
	all, err := p.s.deps.Store.KVList(ctx, nsPushSubs)
	if err != nil {
		p.s.log.Warn("api: listing push subscriptions failed", "err", err)
		return
	}
	if len(all) == 0 {
		return
	}
	msg, err := json.Marshal(n)
	if err != nil {
		return
	}
	// The Topic header lets the push service replace an undelivered message
	// with a newer one for the same thing. At most 32 base64url characters.
	sum := sha256.Sum256([]byte(n.Tag))
	topic := base64.RawURLEncoding.EncodeToString(sum[:18])

	var wg sync.WaitGroup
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
		wg.Add(1)
		go func() {
			defer wg.Done()
			sctx, scancel := context.WithTimeout(ctx, pushSendTimeout)
			defer scancel()
			res, err := webpush.SendNotificationWithContext(sctx, msg, &webpush.Subscription{
				Endpoint: sub.Endpoint,
				Keys:     webpush.Keys{Auth: sub.Keys.Auth, P256dh: sub.Keys.P256dh},
			}, &webpush.Options{
				HTTPClient:      p.client,
				Subscriber:      p.subscriber,
				VAPIDPublicKey:  p.keys.Public,
				VAPIDPrivateKey: p.keys.Private,
				TTL:             pushTTL,
				Urgency:         n.urgency,
				Topic:           topic,
			})
			if err != nil {
				p.s.log.Warn("api: push failed", "host", endpointHost(sub.Endpoint), "err", err)
				return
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
			}
		}()
	}
	wg.Wait()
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
