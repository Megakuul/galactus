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
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/megakuul/galactus/internal/access"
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

	// Sessions: only turning failed or limited notifies.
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
	b.none("finished turn")
	sess.Title = "Add login (renamed)"
	renamed := sess
	e.bus.Publish(core.TopicSessionState, &renamed) // same state, other change
	b.none("unchanged state")
	sess.State = core.SessionLimited
	e.bus.Publish(core.TopicSessionState, sess)
	p, req = b.next("limited")
	if p.Title != "Proj p1: Usage limit reached" || p.Body != "Add login (renamed)" || p.URL != "/sessions/s1" || p.Tag != "session-s1" || p.Kind != "session" || p.SessionID != "s1" {
		t.Errorf("limited payload %+v", p)
	}
	if req.header.Get("Urgency") != "normal" {
		t.Errorf("limited urgency %q", req.header.Get("Urgency"))
	}
	// A failure is reported even for a session never heard of before.
	e.bus.Publish(core.TopicSessionState, core.Session{ID: "s2", State: core.SessionFailed})
	if p, _ = b.next("failed"); p.Title != "Session failed" || p.URL != "/sessions/s2" || p.Body == "" {
		t.Errorf("failed payload %+v", p)
	}
	e.bus.Publish(core.TopicSessionState, core.Session{ID: "s2", State: core.SessionClosed})
	b.none("closed")

	// An opened pull request is a success, not news.
	e.bus.Publish(core.TopicPullRequest, core.PullRequestOpened{ProjectID: "p1", SessionID: "s1",
		PR: core.PullRequest{Number: 12, URL: "https://github.com/o/r/pull/12", Title: "Add login"}})
	b.none("pull request")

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
	for _, u := range []string{ts.URL, "https://10.0.0.1/", "https://169.254.169.254/latest/meta-data/", "https://[::1]/", "https://localhost/",
		"https://100.64.0.1/", "https://[64:ff9b::a00:1]/", "https://[64:ff9b::7f00:1]/", "https://[2002:a00:1::1]/"} {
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

func TestPublicAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"8.8.8.8": true, "2606:4700::1111": true, "::ffff:8.8.8.8": true, "100.63.255.255": true, "100.128.0.1": true,
		// What a push service looks like from a network with IPv6 only.
		"64:ff9b::808:808": true,
		"100.64.0.1":       false, "100.127.255.254": false, "0.1.2.3": false, "192.0.0.8": false, "198.19.0.1": false, "255.255.255.255": false,
		"::ffff:100.64.0.1": false, "64:ff9b::6440:1": false, "64:ff9b::a9fe:a9fe": false, "64:ff9b:1::a00:1": false,
		"2002:7f00:1::": false, "2001::1": false, "fec0::1": false, "fd7a:115c:a1e0::1": false, "fe80::1%eth0": false, "::": false,
	} {
		if got := publicAddr(netip.MustParseAddr(addr)); got != want {
			t.Errorf("%s is public: %v, want %v", addr, got, want)
		}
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
	b.none("live deployment")

	rolled := dep
	rolled.State = core.DeployRolledBack
	e.bus.Publish(core.TopicDeployment, &rolled)
	p, _ := b.next("rollback")
	if p.Kind != "deployment" || p.DeploymentID != "d1" || p.ProjectID != "p1" || p.URL != "/deployments/d1" || p.Tag != "deployment-d1" {
		t.Fatalf("payload %+v", p)
	}
	if p.Title != "Proj p1: Deployment rolled back" || p.Body != "main at 0123456789" {
		t.Fatalf("texts %q / %q", p.Title, p.Body)
	}
	// Published again unchanged: no second notification.
	again := rolled
	e.bus.Publish(core.TopicDeployment, &again)
	b.none("repeated state")
	e.bus.Publish(core.TopicDeployment, core.Deployment{ID: "d2", ProjectID: "p1", ClusterID: "gone", State: core.DeployFailed, Error: "activation failed: unit nginx.service\n" + strings.Repeat("x", 1000)})
	p, req := b.next("failed deployment")
	if p.Title != "Proj p1: Deployment failed" || !strings.HasPrefix(p.Body, "cluster gone: activation failed") || len([]rune(p.Body)) > maxPushBody {
		t.Fatalf("payload %+v", p)
	}
	if req.header.Get("Urgency") != "high" {
		t.Fatalf("urgency %q", req.header.Get("Urgency"))
	}
	e.bus.Publish(core.TopicDeployment, core.Deployment{State: core.DeployFailed})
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

// closingEnv is pushEnv with a device whose service worker can take
// notifications off the screen, and without the wait before it is told to.
func closingEnv(t *testing.T) (*env, *browser) {
	e, b := pushEnv(t)
	e.srv.push.closeDelay = time.Millisecond
	wantStatus(t, e.do("POST", "/api/v1/push/subscribe", strings.Replace(b.subscription(), "{", `{"close":true,`, 1)), 200)
	return e, b
}

func (b *browser) closes(tags ...string) pushRequest {
	b.t.Helper()
	p, req := b.next("closing " + strings.Join(tags, ", "))
	if !slices.Equal(p.Close, tags) || p.Title != "" || p.Tag != "" {
		b.t.Fatalf("payload %+v, want only close %v", p, tags)
	}
	return req
}

func TestPushClosesWhatIsSettled(t *testing.T) {
	e, b := closingEnv(t)
	q := core.Question{ID: "q1", ProjectID: "p1", Text: "Which database?"}
	e.bus.Publish(core.TopicQuestion, q)
	_, asked := b.next("question")
	q.Answered = true
	e.bus.Publish(core.TopicQuestion, &q)
	// The same topic: a question still waiting at the push service is replaced.
	if req := b.closes("question-q1"); req.header.Get("Topic") != asked.header.Get("Topic") {
		t.Error("the answer does not replace the undelivered question")
	}

	s := core.Session{ID: "s1", ProjectID: "p1", State: core.SessionLimited}
	e.bus.Publish(core.TopicSessionState, s)
	b.next("limited")
	s.State = core.SessionRunning
	e.bus.Publish(core.TopicSessionState, s)
	b.closes("session-s1")
	s.State = core.SessionIdle
	e.bus.Publish(core.TopicSessionState, s)
	b.none("a session that was not announced again")

	a := core.Account{ID: "a1", NeedsLogin: true}
	e.bus.Publish(core.TopicAccountLogin, a)
	b.next("lost login")
	e.bus.Publish(core.TopicAccount, a)
	b.none("account still without a login")
	a.NeedsLogin = false
	e.bus.Publish(core.TopicAccount, a)
	b.closes("login-a1")
	e.bus.Publish(core.TopicAccount, a)
	b.none("account that works")

	d := core.Deployment{ID: "d1", ProjectID: "p1", ClusterID: "c1", State: core.DeployFailed}
	e.bus.Publish(core.TopicDeployment, d)
	b.next("failed deployment")
	e.bus.Publish(core.TopicDeployment, core.Deployment{ID: "d2", ProjectID: "p2", ClusterID: "c1", State: core.DeployLive})
	b.none("another project's deployment")
	e.bus.Publish(core.TopicDeployment, core.Deployment{ID: "d3", ProjectID: "p1", ClusterID: "c1", State: core.DeployLive})
	b.closes("deployment-d1")

	g := core.GuardReport{ID: "g1", Reason: "?"}
	e.bus.Publish(core.TopicGuard, g)
	b.next("guard report")
	g.Closed = time.Now()
	e.bus.Publish(core.TopicGuard, g)
	b.closes("guard-g1")
}

func TestPushClosesFewTimesADay(t *testing.T) {
	e, b := closingEnv(t)
	answer := func(id string) {
		e.bus.Publish(core.TopicQuestion, core.Question{ID: id, ProjectID: "p1", Text: "?", Answered: true})
	}
	for range maxClosesPerDay {
		answer("q")
		b.closes("question-q")
	}
	answer("late1")
	answer("late2")
	b.none("closing beyond the limit")
	// The next notification takes along what was held back.
	e.bus.Publish(core.TopicQuestion, core.Question{ID: "new", ProjectID: "p1", Text: "?"})
	p, _ := b.next("question")
	slices.Sort(p.Close)
	if p.Tag != "question-new" || !slices.Equal(p.Close, []string{"question-late1", "question-late2"}) {
		t.Fatalf("payload %+v", p)
	}
	if e.srv.push.mayClose("x", pushSubscription{Endpoint: "https://web.push.apple.com/abc"}) {
		t.Error("Apple ends subscriptions that get a push without a notification")
	}
}

func TestPushClosesNothingAtAnOldWorker(t *testing.T) {
	e, b := pushEnv(t)
	e.srv.push.closeDelay = time.Millisecond
	e.bus.Publish(core.TopicQuestion, core.Question{ID: "q1", Text: "?", Answered: true})
	b.none("a worker that would show an empty notification")
}

func TestPushSubscribeAgainKeepsItsAge(t *testing.T) {
	e, b := closingEnv(t)
	read := func() (sub pushSubscription) {
		raw, err := e.store.KVGet(context.Background(), nsPushSubs, subKey(b.ts.URL+"/push/device1"))
		if err != nil || json.Unmarshal(raw, &sub) != nil {
			t.Fatal(err)
		}
		return sub
	}
	first := read()
	e.bus.Publish(core.TopicQuestion, core.Question{ID: "old", Text: "?", Answered: true, AskedAt: first.CreatedAt.Add(-time.Hour)})
	b.none("a question from before the device joined")
	time.Sleep(5 * time.Millisecond)
	wantStatus(t, e.do("POST", "/api/v1/push/subscribe", b.subscription()), 200)
	if again := read(); !again.CreatedAt.Equal(first.CreatedAt) || again.Close {
		t.Fatalf("%+v, first %+v", again, first)
	}
}

func TestPushClosesQuestionsOfAClosedSession(t *testing.T) {
	e, b := closingEnv(t)
	s := core.Session{ID: "s1", ProjectID: "p1", HandoffFrom: "s0", State: core.SessionClosed}
	e.bus.Publish(core.TopicSessionState, s)
	// Not q1, which another session still reads, nor another session's q4.
	b.closes("question-q2", "question-q3")
	e.bus.Publish(core.TopicSessionState, s)
	b.none("a session that was closed already")
}

func TestPushLostServer(t *testing.T) {
	e, b := closingEnv(t)
	view := func(m core.ClusterMachine, waiting bool) []core.ClusterView {
		m.ID, m.Name = "m1", "node-3"
		return []core.ClusterView{{Cluster: core.Cluster{ID: "c1", Name: "main"}, Machines: []core.ClusterMachine{m, {ID: "m2", Name: "node-2", Reachable: true}},
			Services: []core.ClusterService{{ID: "v1", ProjectID: "p1", Name: "db", MachineID: "m1", Waiting: waiting}, {ID: "v2", ProjectID: "p1", Name: "web", MachineID: "m2"}}}}
	}
	silent, gone, back := core.ClusterMachine{}, core.ClusterMachine{Gone: true}, core.ClusterMachine{Reachable: true}
	e.bus.Publish(core.TopicClusters, view(silent, false))
	b.none("a short silence")
	e.bus.Publish(core.TopicClusters, view(gone, false))
	b.none("a server whose services move by themselves")
	e.bus.Publish(core.TopicClusters, view(gone, true))
	p, req := b.next("lost server")
	if p.Title != "Server node-3 is gone" || p.Body != "It does not answer (cluster main). Proj p1: db waits for your decision." || p.URL != "/deploy?cluster=c1" || p.Tag != "server-m1" {
		t.Errorf("payload %+v", p)
	}
	if req.header.Get("Urgency") != "high" {
		t.Errorf("urgency %q", req.header.Get("Urgency"))
	}
	// Galactus restarts: the silence counts anew, and nothing is told again.
	again, err := newPusher(e.srv)
	if err != nil || !slices.Equal(again.lostServers, []string{"m1"}) {
		t.Errorf("after a restart: %v %v", again, err)
	}
	e.bus.Publish(core.TopicClusters, view(silent, false))
	e.bus.Publish(core.TopicClusters, view(gone, true))
	b.none("a server that is still gone")
	e.bus.Publish(core.TopicClusters, view(back, false))
	b.closes("server-m1")
	e.bus.Publish(core.TopicClusters, view(gone, true))
	b.next("the server is lost again")
	e.bus.Publish(core.TopicClusters, []core.ClusterView{})
	b.closes("server-m1")
}

// A service that starts from its backup by itself: said before, when it fails,
// and when it happened.
func TestPushFailover(t *testing.T) {
	e, b := closingEnv(t)
	view := func(reachable bool, v core.ClusterService) []core.ClusterView {
		v.ID, v.ProjectID, v.Name, v.FailoverMinutes = "v1", "p1", "db", 15
		return []core.ClusterView{{Cluster: core.Cluster{ID: "c1", Name: "main"}, Machines: []core.ClusterMachine{{ID: "m1", Name: "node-3", Gone: !reachable, Reachable: reachable}, {ID: "m2", Name: "node-2", Reachable: true}},
			Services: []core.ClusterService{v}}}
	}
	lost := core.ClusterService{MachineID: "m1", Waiting: true}
	due, failed := lost, lost
	due.FailoverAt, failed.MoveError = time.Now().Add(12*time.Minute), "there is no backup of db\nand more"
	next := func(want string) {
		t.Helper()
		if p, _ := b.next(want); p.Tag != "server-m1" || !strings.Contains(p.Body, want) {
			t.Errorf("payload %+v", p)
		}
	}
	e.bus.Publish(core.TopicClusters, view(false, due))
	next("Proj p1: db starts from its latest backup in about 12 min unless the server answers.")
	e.bus.Publish(core.TopicClusters, view(false, failed))
	next("Proj p1: db could not start from its backup: there is no backup of db.")
	e.bus.Publish(core.TopicClusters, view(false, failed))
	b.none("the same failure")
	moved := core.ClusterService{MachineID: "m2", Restored: &core.ServiceRestored{MachineID: "m1", Machine: "node-3", Backup: time.Date(2026, 12, 25, 4, 30, 0, 0, time.UTC)}}
	e.bus.Publish(core.TopicClusters, view(false, moved))
	next("Proj p1: db runs elsewhere with its backup of 25 Dec 04:30 UTC. What was written there since is lost.")
	e.bus.Publish(core.TopicClusters, view(true, moved))
	b.none("the old server is back")
	copied := moved
	copied.Restored = &core.ServiceRestored{MachineID: "m2", Machine: "node-2", Backup: moved.Restored.Backup.Add(time.Hour), At: time.Now(), Copy: true}
	e.bus.Publish(core.TopicClusters, view(true, copied))
	if p, _ := b.next("a copy"); p.Tag != "server-m2" || !strings.Contains(p.Body, "db went on elsewhere with the copy of its data of 25 Dec 05:30 UTC") {
		t.Errorf("payload %+v", p)
	}
	e.bus.Publish(core.TopicClusters, view(true, copied))
	b.none("the same copy")
}

func TestPushLostServerOnlyToWhoSeesClusters(t *testing.T) {
	e, _ := pushEnv(t)
	for role, want := range map[access.Role]bool{access.RoleAdmin: true, access.RoleMaintainer: true, access.RoleMember: false} {
		if got := e.srv.visible(t.Context(), access.User{ID: "x", Role: role}, core.TopicClusters, []core.ClusterView{}); got != want {
			t.Errorf("%s: %v", role, got)
		}
	}
}
