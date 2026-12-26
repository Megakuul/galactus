package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// A page that does not hear the answer to a request sends it again under the
// same key. Where doing it twice would do harm, or be refused, the first
// answer is remembered, also over a restart.

const (
	nsAnswered = "api.answered" // request ID -> answered
	// answeredFor is long after the last repetition of a page.
	answeredFor = time.Hour
)

type answered struct {
	At   time.Time       `json:"at"`
	Code int             `json:"code"`
	Body json.RawMessage `json:"body,omitempty"`
}

// keyLocks lets one request at a time run under a key.
type keyLocks struct {
	mu sync.Mutex
	m  map[string]*keyLock
}

type keyLock struct {
	sync.Mutex
	users int
}

func (k *keyLocks) lock(id string) (unlock func()) {
	k.mu.Lock()
	if k.m == nil {
		k.m = map[string]*keyLock{}
	}
	l := k.m[id]
	if l == nil {
		l = &keyLock{}
		k.m[id] = l
	}
	l.users++
	k.mu.Unlock()
	l.Lock()
	return func() {
		l.Unlock()
		k.mu.Lock()
		if l.users--; l.users == 0 {
			delete(k.m, id)
		}
		k.mu.Unlock()
	}
}

// answerRecorder keeps a copy of the answer.
type answerRecorder struct {
	http.ResponseWriter
	code int
	body bytes.Buffer
}

func (r *answerRecorder) WriteHeader(code int) {
	if r.code == 0 {
		r.code = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *answerRecorder) Write(b []byte) (int, error) {
	if r.code == 0 {
		r.code = http.StatusOK
	}
	r.body.Write(b)
	return r.ResponseWriter.Write(b)
}

// guarded lets through who a rule allows.
func (s *Server) guarded(may rule, fn http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			var done func()
			r, done = s.reads.add(r, may)
			defer done()
		}
		if err := may(s, r, currentUser(r)); err != nil {
			s.writeErr(w, r, err)
			return
		}
		fn(w, r)
	}
}

// once does what a request asks for once, however often it arrives under the
// same Idempotency-Key. What failed is tried again. Not for answers with
// secrets in them, which would be stored. fn has the rule in it: who was let
// through gets the answer again, also where the request ended their right.
func (s *Server) once(fn http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := core.RequestID(r.Context(), "answer "+r.Method+" "+r.URL.Path)
		if id == "" {
			fn(w, r)
			return
		}
		defer s.answering.lock(id)()
		// Begun is done, also when the page went away.
		ctx := context.WithoutCancel(r.Context())
		if b, err := s.deps.Store.KVGet(ctx, nsAnswered, id); err == nil {
			var a answered
			if json.Unmarshal(b, &a) == nil {
				writeJSON(w, a.Code, a.Body)
				return
			}
		}
		if s.deletedBefore(ctx, id) {
			writeJSON(w, http.StatusOK, empty)
			return
		}
		rec := &answerRecorder{ResponseWriter: w}
		fn(rec, r.WithContext(ctx))
		if rec.code < 200 || rec.code > 299 || !json.Valid(rec.body.Bytes()) {
			return
		}
		now := s.now()
		b, err := json.Marshal(answered{At: now, Code: rec.code, Body: rec.body.Bytes()})
		if err == nil {
			err = s.deps.Store.KVPut(ctx, nsAnswered, id, b)
		}
		if err != nil {
			s.log.Warn("api: cannot remember an answer", "err", err)
		}
		all, _ := s.deps.Store.KVList(ctx, nsAnswered)
		for k, v := range all {
			var a answered
			if json.Unmarshal(v, &a) != nil || now.Sub(a.At) > answeredFor {
				_ = s.deps.Store.KVDelete(ctx, nsAnswered, k)
			}
		}
	}
}

// nsClosing: request ID -> the state of the session before it was closed.
const nsClosing = "api.closing"

// closeOnce closes a session. Closing a closed one discards its working tree,
// which a request that is sent again after a crash must not do.
func (s *Server) closeOnce(ctx context.Context, sessionID string) error {
	id := core.RequestID(ctx, "close "+sessionID)
	if id == "" {
		return s.deps.Sessions.Close(ctx, sessionID)
	}
	sess, err := s.deps.Sessions.Get(ctx, sessionID)
	if err != nil {
		return err
	}
	before, err := s.deps.Store.KVGet(ctx, nsClosing, id)
	if err != nil {
		if before = []byte("open"); sess.State == core.SessionClosed {
			before = []byte("closed")
		}
		if err := s.deps.Store.KVPut(ctx, nsClosing, id, before); err != nil {
			return err
		}
	}
	if string(before) != "open" || sess.State != core.SessionClosed {
		if err := s.deps.Sessions.Close(ctx, sessionID); err != nil {
			return err
		}
	}
	return nil
}

// nsDeletingAsked: request ID -> the project it was let through to delete.
const nsDeletingAsked = "api.deleting"

func (s *Server) noteDeleting(r *http.Request) {
	id := core.RequestID(r.Context(), "answer "+r.Method+" "+r.URL.Path)
	if id == "" {
		return
	}
	if err := s.deps.Store.KVPut(r.Context(), nsDeletingAsked, id, []byte(r.PathValue("id"))); err != nil {
		s.log.Warn("api: cannot note a deletion", "err", err)
	}
}

// deletedBefore reports whether a request was begun by an earlier galactusd,
// and the project it deletes is gone by now.
func (s *Server) deletedBefore(ctx context.Context, id string) bool {
	project, err := s.deps.Store.KVGet(ctx, nsDeletingAsked, id)
	if err != nil {
		return false
	}
	_, err = s.deps.Projects.Get(ctx, string(project))
	return errors.Is(err, core.ErrNotFound)
}
