package nodes

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

const (
	enrolAttemptsPerWindow = 10
	enrolWindow            = time.Minute
	enrolMaxBody           = 64 << 10
	// rateLimiterMaxKeys bounds the limiter's memory. When it is full of
	// live entries, unknown clients are refused until entries expire.
	rateLimiterMaxKeys = 4096
)

type enrolToken struct {
	Expires time.Time `json:"expires"`
	// Owner is the user who asked for the token (core.Actor), "" for none.
	// The node enrolled with it becomes theirs.
	Owner string `json:"owner,omitempty"`
}

func tokenKey(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// NewEnrolToken returns a random single-use token of the form proto.EnrolRequest
// documents, "<secret>.<fp>": fp lets the helper check that it talks to this
// control plane before it sends the secret. Only the hash of the secret is
// stored.
func (s *Service) NewEnrolToken(ctx context.Context, ttl time.Duration) (string, error) {
	if ttl <= 0 {
		return "", invalidf("enrol token ttl must be positive")
	}
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	secret := base64.RawURLEncoding.EncodeToString(b[:])
	val, err := json.Marshal(enrolToken{Expires: s.now().Add(ttl), Owner: core.Actor(ctx)})
	if err != nil {
		return "", err
	}
	s.enrolMu.Lock()
	defer s.enrolMu.Unlock()
	s.pruneTokens(ctx)
	if err := s.store.KVPut(ctx, nsEnrol, tokenKey(secret), val); err != nil {
		return "", fmt.Errorf("nodes: store enrol token: %w", err)
	}
	return secret + "." + s.ca.fingerprint(), nil
}

// pruneTokens deletes expired tokens so unused ones do not pile up.
func (s *Service) pruneTokens(ctx context.Context) {
	all, err := s.store.KVList(ctx, nsEnrol)
	if err != nil {
		return
	}
	now := s.now()
	for k, v := range all {
		var t enrolToken
		if json.Unmarshal(v, &t) != nil || !now.Before(t.Expires) {
			_ = s.store.KVDelete(ctx, nsEnrol, k)
		}
	}
}

const nodeNameRule = "node name must be 1-63 characters of letters, digits, '.', '_' or '-' and start with a letter or digit"

var nodeNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

func (s *Service) handleEnrol(w http.ResponseWriter, r *http.Request) {
	// Every attempt counts, successful or not: the limit exists to make
	// guessing and flooding expensive, and legitimate enrolment is rare.
	if !s.limiter.allow(clientKey(r.RemoteAddr), s.now()) {
		w.Header().Set("Retry-After", strconv.Itoa(int(enrolWindow/time.Second)))
		http.Error(w, "too many enrolment attempts, try again later", http.StatusTooManyRequests)
		return
	}
	var req proto.EnrolRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, enrolMaxBody)).Decode(&req); err != nil {
		http.Error(w, "invalid enrolment request: "+err.Error(), http.StatusBadRequest)
		return
	}
	resp, status, err := s.enrol(r.Context(), req)
	if err != nil {
		if status >= 500 {
			s.log.Error("enrolment failed", "err", err)
		}
		http.Error(w, err.Error(), status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *Service) enrol(ctx context.Context, req proto.EnrolRequest) (proto.EnrolResponse, int, error) {
	var none proto.EnrolResponse
	s.enrolMu.Lock()
	defer s.enrolMu.Unlock()

	// The token is checked first so that nothing else about the system can be
	// probed without one. It is only consumed once the rest of the request is
	// known to be valid, so a typo in the name does not burn it.
	const badToken = "enrolment token is invalid, expired or already used"
	if req.Token == "" {
		return none, http.StatusUnauthorized, errors.New(badToken)
	}
	// The secret never contains a dot, so the first one separates the parts.
	// Both answers below depend on the token's form and on the public CA
	// only; neither says whether the secret is a valid one.
	secret, fp, whole := strings.Cut(req.Token, ".")
	if !whole || secret == "" || fp == "" {
		return none, http.StatusUnauthorized, errors.New("enrolment token is incomplete: it must be sent whole, in the form <secret>.<fingerprint>, exactly as the control plane issued it")
	}
	if fp != s.ca.fingerprint() {
		return none, http.StatusUnauthorized, errors.New("enrolment token was not issued by this control plane: its CA fingerprint does not match")
	}
	key := tokenKey(secret)
	val, err := s.store.KVGet(ctx, nsEnrol, key)
	if errors.Is(err, core.ErrNotFound) {
		return none, http.StatusUnauthorized, errors.New(badToken)
	}
	if err != nil {
		return none, http.StatusInternalServerError, errors.New("internal error")
	}
	var tok enrolToken
	if json.Unmarshal(val, &tok) != nil || !s.now().Before(tok.Expires) {
		_ = s.store.KVDelete(ctx, nsEnrol, key)
		return none, http.StatusUnauthorized, errors.New(badToken)
	}

	if !nodeNameRE.MatchString(req.Name) {
		return none, http.StatusBadRequest, errors.New(nodeNameRule)
	}
	s.mu.Lock()
	taken := s.findLocked(req.Name) != nil
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return none, http.StatusServiceUnavailable, errors.New("control plane is shutting down")
	}
	if taken {
		return none, http.StatusConflict, fmt.Errorf("a node named %q is already enrolled; remove it first or choose another name", req.Name)
	}

	nodeID := core.NewID()
	certPEM, serial, err := s.ca.signNode(req.CSR, nodeID)
	if err != nil {
		return none, http.StatusBadRequest, err
	}

	if err := s.store.KVDelete(ctx, nsEnrol, key); err != nil {
		return none, http.StatusInternalServerError, errors.New("internal error")
	}
	node := core.Node{ID: nodeID, Name: req.Name, EnrolledAt: s.now()}
	if err := s.store.KVPut(ctx, nsSerial, nodeID, []byte(serial)); err != nil {
		return none, http.StatusInternalServerError, errors.New("internal error")
	}
	if err := s.store.PutNode(ctx, node); err != nil {
		_ = s.store.KVDelete(ctx, nsSerial, nodeID)
		return none, http.StatusInternalServerError, errors.New("internal error")
	}
	if s.Access != nil && tok.Owner != "" {
		// Before the node can be seen or used: a node without an owner
		// would be the administrators' alone, which is the safe failure.
		if err := s.Access.Own(ctx, core.KindNode, nodeID, tok.Owner); err != nil {
			s.log.Error("enrolled node has no owner recorded; only administrators can use it", "node", node.Name, "err", err)
		}
	}
	s.mu.Lock()
	ns := newNodeState(node, serial)
	ns.lastPersist = s.now()
	s.nodes[nodeID] = ns
	s.mu.Unlock()
	s.bus.Publish(core.TopicNode, node)
	s.log.Info("node enrolled", "node", node.Name, "id", nodeID)
	return proto.EnrolResponse{NodeID: nodeID, Cert: string(certPEM), CA: string(s.ca.certPEM)}, http.StatusOK, nil
}

// clientKey groups requests by client address: the IPv4 address or the IPv6
// /64, since one host usually controls a whole /64.
func clientKey(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	if i := strings.IndexByte(host, '%'); i >= 0 {
		host = host[:i]
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	addr = addr.Unmap()
	if addr.Is6() {
		if p, err := addr.Prefix(64); err == nil {
			return p.String()
		}
	}
	return addr.String()
}

// rateLimiter is a fixed-window counter per key.
type rateLimiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string]*rateWindow
}

type rateWindow struct {
	start time.Time
	n     int
}

func newRateLimiter(max int, window time.Duration) *rateLimiter {
	return &rateLimiter{max: max, window: window, hits: map[string]*rateWindow{}}
}

func (l *rateLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.hits[key]
	if w != nil && now.Sub(w.start) >= l.window {
		delete(l.hits, key)
		w = nil
	}
	if w == nil {
		if len(l.hits) >= rateLimiterMaxKeys {
			for k, v := range l.hits {
				if now.Sub(v.start) >= l.window {
					delete(l.hits, k)
				}
			}
			if len(l.hits) >= rateLimiterMaxKeys {
				return false
			}
		}
		w = &rateWindow{start: now}
		l.hits[key] = w
	}
	w.n++
	return w.n <= l.max
}
