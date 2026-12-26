package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// What a user has seen, for all their devices. The console names the things:
// a session by its ID, "d:ID" a failed deployment that was put aside, "n:ID" a
// notification, "visit" when Galactus was last in front of them. The server
// only keeps the latest time of each.

const (
	nsSeen = "seen" // user ID -> map of marks

	maxSeen     = 2000
	maxSeenName = 300
	seenNote    = "n:"
)

func (s *Server) seenBy(ctx context.Context, user string) (map[string]string, error) {
	marks := map[string]string{}
	raw, err := s.deps.Store.KVGet(ctx, nsSeen, user)
	if errors.Is(err, core.ErrNotFound) {
		return marks, nil
	}
	if err != nil {
		return nil, err
	}
	if json.Unmarshal(raw, &marks) != nil || marks == nil {
		return map[string]string{}, nil
	}
	return marks, nil
}

func (s *Server) getSeen(w http.ResponseWriter, r *http.Request) {
	marks, err := s.seenBy(r.Context(), currentUser(r).ID)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, core.Seen{Marks: marks})
}

// putSeen adds marks. An older one never replaces a newer, so devices may send
// theirs late and in any order.
func (s *Server) putSeen(w http.ResponseWriter, r *http.Request) {
	var body core.Seen
	if !readJSON(w, r, &body, false) {
		return
	}
	user := currentUser(r).ID
	s.seenEdits.Lock()
	defer s.seenEdits.Unlock()
	marks, err := s.seenBy(r.Context(), user)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	news := mergeSeen(marks, body.Marks, s.now())
	if len(news) > 0 {
		raw, err := json.Marshal(marks)
		if err == nil {
			err = s.deps.Store.KVPut(r.Context(), nsSeen, user, raw)
		}
		if err != nil {
			s.writeErr(w, r, err)
			return
		}
		s.deps.Bus.Publish(core.TopicSeen, core.Seen{UserID: user, Marks: news})
	}
	writeJSON(w, http.StatusOK, empty)
}

// mergeSeen takes what is newer into marks and returns it. What makes no sense
// is left out rather than refused: the device would send it again for ever.
func mergeSeen(marks, add map[string]string, now time.Time) map[string]string {
	news := map[string]string{}
	for k, v := range add {
		at, err := time.Parse(time.RFC3339Nano, v)
		if err != nil || k == "" || len(k) > maxSeenName {
			continue
		}
		// A clock that is fast must not hide what is still to come.
		if at.After(now) {
			at, v = now, now.UTC().Format(time.RFC3339Nano)
		}
		if at.After(seenAt(marks[k])) {
			marks[k], news[k] = v, v
		}
	}
	if len(marks) > maxSeen {
		// Notifications go first: a session that rests for long must not
		// become new again.
		names := make([]string, 0, len(marks))
		for k := range marks {
			names = append(names, k)
		}
		slices.SortFunc(names, func(a, b string) int {
			if na, nb := strings.HasPrefix(a, seenNote), strings.HasPrefix(b, seenNote); na != nb {
				if na {
					return -1
				}
				return 1
			}
			return cmp.Or(seenAt(marks[a]).Compare(seenAt(marks[b])), strings.Compare(a, b))
		})
		for _, k := range names[:len(names)-maxSeen] {
			delete(marks, k)
		}
	}
	return news
}

func seenAt(v string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, v)
	return t
}

// forgetSeen drops the marks of a user who was removed.
func (s *Server) forgetSeen(ctx context.Context, user string) error {
	s.seenEdits.Lock()
	defer s.seenEdits.Unlock()
	return s.deps.Store.KVDelete(ctx, nsSeen, user)
}
