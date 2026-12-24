package api

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

type pushRequest struct {
	header http.Header
	body   []byte
}

// browser is the receiving end of Web Push: a subscription with its private
// key, and the push service endpoint the server posts to.
type browser struct {
	t      *testing.T
	priv   *ecdh.PrivateKey
	auth   []byte
	ts     *httptest.Server
	got    chan pushRequest
	status atomic.Int32
}

func newBrowser(t *testing.T) *browser {
	t.Helper()
	b := &browser{t: t, auth: make([]byte, 16), got: make(chan pushRequest, 16)}
	b.status.Store(http.StatusCreated)
	var err error
	if b.priv, err = ecdh.P256().GenerateKey(rand.Reader); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(b.auth); err != nil {
		t.Fatal(err)
	}
	b.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		b.got <- pushRequest{header: r.Header.Clone(), body: body}
		w.WriteHeader(int(b.status.Load()))
	}))
	t.Cleanup(b.ts.Close)
	return b
}

func (b *browser) subscription() string {
	enc := base64.RawURLEncoding.EncodeToString
	s, _ := json.Marshal(map[string]any{
		"endpoint":       b.ts.URL + "/push/device1",
		"expirationTime": nil,
		"keys":           map[string]string{"p256dh": enc(b.priv.PublicKey().Bytes()), "auth": enc(b.auth)},
	})
	return string(s)
}

// decrypt is the browser side of RFC 8291 (aes128gcm), so the test sees the
// payload exactly as a service worker would.
func (b *browser) decrypt(body []byte) []byte {
	b.t.Helper()
	fail := func(err error) {
		if err != nil {
			b.t.Fatalf("decrypting push message: %v", err)
		}
	}
	if len(body) < 21 {
		b.t.Fatalf("push body too short: %d bytes", len(body))
	}
	salt, idLen := body[:16], int(body[20])
	serverPub := body[21 : 21+idLen]
	ciphertext := body[21+idLen:]
	pub, err := ecdh.P256().NewPublicKey(serverPub)
	fail(err)
	shared, err := b.priv.ECDH(pub)
	fail(err)
	info := append([]byte("WebPush: info\x00"), b.priv.PublicKey().Bytes()...)
	info = append(info, serverPub...)
	ikm, err := hkdf.Key(sha256.New, shared, b.auth, string(info), 32)
	fail(err)
	key, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	fail(err)
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	fail(err)
	block, err := aes.NewCipher(key)
	fail(err)
	gcm, err := cipher.NewGCM(block)
	fail(err)
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	fail(err)
	plain = []byte(strings.TrimRight(string(plain), "\x00"))
	if len(plain) == 0 || plain[len(plain)-1] != 2 {
		b.t.Fatalf("push record has no final-record delimiter")
	}
	return plain[:len(plain)-1]
}

func (b *browser) next(what string) (pushPayload, pushRequest) {
	b.t.Helper()
	select {
	case req := <-b.got:
		var p pushPayload
		if err := json.Unmarshal(b.decrypt(req.body), &p); err != nil {
			b.t.Fatal(err)
		}
		return p, req
	case <-time.After(5 * time.Second):
		b.t.Fatalf("no push for %s", what)
	}
	panic("unreachable")
}

func (b *browser) none(what string) {
	b.t.Helper()
	select {
	case req := <-b.got:
		b.t.Fatalf("unexpected push for %s: %s", what, b.decrypt(req.body))
	case <-time.After(150 * time.Millisecond):
	}
}

func pushEnv(t *testing.T) (*env, *browser) {
	e := newEnv(t).login()
	b := newBrowser(t)
	// The real client refuses loopback addresses and plain http; the fake
	// push service is both.
	e.srv.push.client = b.ts.Client()
	e.srv.push.allowInsecureEndpoint = true
	wantStatus(t, e.do("POST", "/api/v1/push/subscribe", b.subscription()), 200)
	return e, b
}

func TestPushKeyIsStable(t *testing.T) {
	e := newEnv(t).login()
	var k1, k2 struct {
		PublicKey string `json:"public_key"`
	}
	_ = json.Unmarshal([]byte(wantStatus(t, e.do("GET", "/api/v1/push/key", ""), 200)), &k1)
	// An uncompressed P-256 point, base64url: what pushManager.subscribe takes.
	raw, err := base64.RawURLEncoding.DecodeString(k1.PublicKey)
	if err != nil || len(raw) != 65 || raw[0] != 4 {
		t.Fatalf("public key %q", k1.PublicKey)
	}
	// A restart on the same store keeps the key pair.
	e2 := newEnv(t, func(s *envSetup) { s.deps.Store = e.store }).login()
	_ = json.Unmarshal([]byte(wantStatus(t, e2.do("GET", "/api/v1/push/key", ""), 200)), &k2)
	if k1.PublicKey != k2.PublicKey {
		t.Fatal("VAPID key changed across restarts")
	}
	if strings.Contains(wantStatus(t, e.do("GET", "/api/v1/push/key", ""), 200), "private") {
		t.Fatal("private key exposed")
	}
}

func TestPushNotifications(t *testing.T) {
	e, b := pushEnv(t)

	// A new question.
	q := core.Question{ID: "q1", ProjectID: "p1", SessionID: "s1", Text: "Which database?\n" + strings.Repeat("x", 1000)}
	e.bus.Publish(core.TopicQuestion, q)
	p, req := b.next("question")
	if p.Title != "Proj p1: Question" || !strings.HasPrefix(p.Body, "Which database?") || p.URL != "/" || p.Tag != "question-q1" ||
		p.Kind != "question" || p.QuestionID != "q1" || p.SessionID != "s1" || p.ProjectID != "p1" {
		t.Errorf("question payload %+v", p)
	}
	if n := len([]rune(p.Body)); n > maxPushBody {
		t.Errorf("body not truncated: %d runes", n)
	}
	// The request is a VAPID-signed, encrypted Web Push message.
	h := req.header
	if h.Get("Content-Encoding") != "aes128gcm" || h.Get("TTL") == "" || h.Get("Urgency") != "high" || h.Get("Topic") == "" || len(h.Get("Topic")) > 32 {
		t.Errorf("push headers %v", h)
	}
	if a := h.Get("Authorization"); !strings.HasPrefix(a, "vapid t=") || !strings.Contains(a, ", k="+e.srv.push.keys.Public) {
		t.Errorf("Authorization %q", a)
	}
	if len(req.body) > 4096 {
		t.Errorf("push message is %d bytes, over the 4096 a push service must accept", len(req.body))
	}
	if strings.Contains(string(req.body), "Which database") {
		t.Error("payload sent in clear text")
	}

	// The same question again, or its answer, is not news.
	again := q
	e.bus.Publish(core.TopicQuestion, &again)
	q.Answered = true
	e.bus.Publish(core.TopicQuestion, q)
	b.none("repeated and answered question")

	// Sessions: only turning idle, failed or limited notifies.
	sess := core.Session{ID: "s1", ProjectID: "p1", Title: "Add login", State: core.SessionIdle}
	e.bus.Publish(core.TopicSessionState, sess) // first sight, was never seen working
	b.none("session that starts out idle")
	sess.State = core.SessionRunning
	e.bus.Publish(core.TopicSessionState, sess)
	sess.State = core.SessionWaiting
	e.bus.Publish(core.TopicSessionState, sess)
	b.none("running and waiting")
	sess.State = core.SessionIdle
	e.bus.Publish(core.TopicSessionState, sess)
	p, req = b.next("idle")
	if p.Title != "Proj p1: Session is waiting for you" || p.Body != "Add login" || p.URL != "/sessions/s1" || p.Tag != "session-s1" || p.Kind != "session" || p.SessionID != "s1" {
		t.Errorf("idle payload %+v", p)
	}
	if req.header.Get("Urgency") != "normal" {
		t.Errorf("idle urgency %q", req.header.Get("Urgency"))
	}
	sess.Title = "Add login (renamed)"
	renamed := sess
	e.bus.Publish(core.TopicSessionState, &renamed) // same state, other change
	b.none("unchanged state")
	sess.State = core.SessionLimited
	e.bus.Publish(core.TopicSessionState, sess)
	if p, _ = b.next("limited"); p.Title != "Proj p1: Usage limit reached" || p.Tag != "session-s1" {
		t.Errorf("limited payload %+v", p)
	}
	// A failure is reported even for a session never heard of before.
	e.bus.Publish(core.TopicSessionState, core.Session{ID: "s2", State: core.SessionFailed})
	if p, _ = b.next("failed"); p.Title != "Session failed" || p.URL != "/sessions/s2" || p.Body == "" {
		t.Errorf("failed payload %+v", p)
	}
	e.bus.Publish(core.TopicSessionState, core.Session{ID: "s2", State: core.SessionClosed})
	b.none("closed")

	// Pull requests open on GitHub.
	e.bus.Publish(core.TopicPullRequest, core.PullRequestOpened{ProjectID: "p1", SessionID: "s1",
		PR: core.PullRequest{Number: 12, URL: "https://github.com/o/r/pull/12", Title: "Add login"}})
	if p, _ = b.next("pull request"); p.Title != "Proj p1: Pull request #12" || p.Body != "Add login" || p.URL != "/sessions/s1" || p.PRURL != "https://github.com/o/r/pull/12" || p.Tag != "pr-p1-12" || p.Kind != "pull_request" {
		t.Errorf("pull request payload %+v", p)
	}
	// A link that is not https is not handed to the notification click.
	e.bus.Publish(core.TopicPullRequest, core.PullRequestOpened{ProjectID: "p1", SessionID: "s1",
		PR: core.PullRequest{Number: 13, URL: "javascript:alert(1)", Title: "x"}})
	if p, _ = b.next("pull request with odd url"); p.URL != "/sessions/s1" || p.PRURL != "" {
		t.Errorf("odd PR url passed on: %+v", p)
	}

	// Other topics never notify.
	e.bus.Publish(core.TopicIdea, core.Idea{ID: "i1"})
	e.bus.Publish(core.TopicSessionEvent, core.Event{SessionID: "s1"})
	b.none("other topics")
}

func TestPushDeadSubscriptionsAreRemoved(t *testing.T) {
	for _, status := range []int{http.StatusGone, http.StatusNotFound} {
		e, b := pushEnv(t)
		if n := e.store.count(nsPushSubs); n != 1 {
			t.Fatalf("%d subscriptions stored", n)
		}
		// A failing push service is not a dead subscription.
		b.status.Store(http.StatusInternalServerError)
		e.bus.Publish(core.TopicQuestion, core.Question{ID: "q1", Text: "?"})
		b.next("question")
		time.Sleep(50 * time.Millisecond)
		if n := e.store.count(nsPushSubs); n != 1 {
			t.Fatalf("subscription dropped on a 500")
		}
		b.status.Store(int32(status))
		e.bus.Publish(core.TopicQuestion, core.Question{ID: "q2", Text: "?"})
		b.next("question")
		eventually(t, "removal of the dead subscription", func() bool { return e.store.count(nsPushSubs) == 0 })
		e.bus.Publish(core.TopicQuestion, core.Question{ID: "q3", Text: "?"})
		b.none("removed subscription")
	}
}

func TestPushUnsubscribe(t *testing.T) {
	e, b := pushEnv(t)
	// Subscribing the same endpoint twice keeps one entry.
	wantStatus(t, e.do("POST", "/api/v1/push/subscribe", b.subscription()), 200)
	if n := e.store.count(nsPushSubs); n != 1 {
		t.Fatalf("%d subscriptions stored", n)
	}
	body, _ := json.Marshal(map[string]string{"endpoint": b.ts.URL + "/push/device1"})
	wantStatus(t, e.do("POST", "/api/v1/push/unsubscribe", string(body)), 200)
	wantStatus(t, e.do("POST", "/api/v1/push/unsubscribe", string(body)), 200)
	e.bus.Publish(core.TopicQuestion, core.Question{ID: "q1", Text: "?"})
	b.none("unsubscribed device")
}

func TestPushClientRefusesInternalAddresses(t *testing.T) {
	// The production client must not be usable to reach services on the
	// machine or its network through a made-up subscription endpoint.
	hit := make(chan struct{}, 1)
	ts := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit <- struct{}{} }))
	defer ts.Close()
	client := newPushClient()
	for _, u := range []string{ts.URL, "https://10.0.0.1/", "https://169.254.169.254/latest/meta-data/", "https://[::1]/", "https://localhost/"} {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		req, _ := http.NewRequestWithContext(ctx, "POST", u, nil)
		res, err := client.Do(req)
		cancel()
		if err == nil {
			res.Body.Close()
			t.Errorf("request to %s went through", u)
		} else if !strings.Contains(err.Error(), "non-public address") {
			t.Errorf("request to %s failed for another reason: %v", u, err)
		}
	}
	select {
	case <-hit:
		t.Fatal("loopback server was reached")
	default:
	}
}

func TestPushDeployments(t *testing.T) {
	e, b := pushEnv(t)
	dep := core.Deployment{ID: "d1", ProjectID: "p1", ClusterID: "c1", SessionID: "s1", Commit: "0123456789abcdef", State: core.DeployBuilding}

	// The steps on the way are not news.
	for _, st := range []core.DeploymentState{core.DeployPending, core.DeployBackingUp, core.DeployBuilding, core.DeployActivating} {
		dep.State = st
		e.bus.Publish(core.TopicDeployment, dep)
	}
	b.none("deployment in progress")

	dep.State = core.DeployLive
	e.bus.Publish(core.TopicDeployment, dep)
	p, _ := b.next("live deployment")
	if p.Kind != "deployment" || p.DeploymentID != "d1" || p.ProjectID != "p1" || p.URL != "/deployments/d1" || p.Tag != "deployment-d1" {
		t.Fatalf("payload %+v", p)
	}
	if p.Title != "Proj p1: Deployment is live" || p.Body != "main at 0123456789" {
		t.Fatalf("texts %q / %q", p.Title, p.Body)
	}
	// Published again unchanged: no second notification.
	again := dep
	e.bus.Publish(core.TopicDeployment, &again)
	b.none("repeated state")

	// A rollback of the same deployment is news again, and so is a failure.
	rolled := dep
	rolled.State = core.DeployRolledBack
	e.bus.Publish(core.TopicDeployment, &rolled)
	if p, _ := b.next("rollback"); p.Title != "Proj p1: Deployment rolled back" {
		t.Fatalf("payload %+v", p)
	}
	e.bus.Publish(core.TopicDeployment, core.Deployment{ID: "d2", ProjectID: "p1", ClusterID: "gone", State: core.DeployFailed, Error: "activation failed: unit nginx.service\n" + strings.Repeat("x", 1000)})
	p, req := b.next("failed deployment")
	if p.Title != "Proj p1: Deployment failed" || !strings.HasPrefix(p.Body, "cluster gone: activation failed") || len([]rune(p.Body)) > maxPushBody {
		t.Fatalf("payload %+v", p)
	}
	if req.header.Get("Urgency") != "high" {
		t.Fatalf("urgency %q", req.header.Get("Urgency"))
	}
	e.bus.Publish(core.TopicDeployment, core.Deployment{State: core.DeployLive})
	b.none("deployment without an ID")
}

func TestPushLostLogin(t *testing.T) {
	e, b := pushEnv(t)
	a := core.Account{ID: "a1", Provider: core.AgentClaude, Label: "work", NeedsLogin: true}
	// Only the announcement is news, not every change of the account.
	e.bus.Publish(core.TopicAccount, a)
	b.none("changed account")
	e.bus.Publish(core.TopicAccountLogin, a)
	p, req := b.next("lost login")
	if p.Kind != "account" || p.URL != "/accounts/a1/login" || p.Tag != "login-a1" || !strings.Contains(p.Body, `"work"`) {
		t.Fatalf("payload %+v", p)
	}
	if req.header.Get("Urgency") != "high" {
		t.Fatalf("urgency %q", req.header.Get("Urgency"))
	}
}
