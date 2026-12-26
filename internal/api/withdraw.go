package api

import (
	"context"
	"net/http"
	"sync"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

// Access is checked when something is opened, and some of it stays open: a
// preview for hours, a terminal or a followed log for as long as somebody
// looks. So when sharing changes, all of that is asked about again and ended
// for those who may not have it any more, and only for them.
//
// A lower role, and being disabled or blocked, end the user's logins instead
// (endUserSessions), which takes everything with it. The event stream needs
// neither: it asks for every message.

// openReads are the GET requests being answered with the rule that let them
// in. Other methods are not cut off in the middle of what they do.
type openReads struct {
	mu   sync.Mutex
	seq  uint64
	open map[uint64]openRead
}

type openRead struct {
	r      *http.Request
	may    rule
	cancel context.CancelFunc
}

// add has to come before the rule is asked the first time, or a change in
// between is missed by both.
func (o *openReads) add(r *http.Request, may rule) (*http.Request, func()) {
	ctx, cancel := context.WithCancel(r.Context())
	r = r.WithContext(ctx)
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.open == nil {
		o.open = map[uint64]openRead{}
	}
	o.seq++
	id := o.seq
	o.open[id] = openRead{r, may, cancel}
	return r, func() {
		o.mu.Lock()
		delete(o.open, id)
		o.mu.Unlock()
		cancel()
	}
}

func (o *openReads) all() []openRead {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := make([]openRead, 0, len(o.open))
	for _, x := range o.open {
		out = append(out, x)
	}
	return out
}

// withdraw ends what is open to users who lost the access to it.
func (s *Server) withdraw() {
	if s.gate != nil {
		s.gate.Withdraw(func(userID string, p core.Preview) bool { return s.maySeePreview(s.ctx, userID, p) })
	}
	for _, x := range s.reads.all() {
		// Sharing is nothing to those who reach everything.
		u, err := s.access.User(s.ctx, currentUser(x.r).ID)
		if err == nil && (u.Everything() || x.may(s, x.r, u) == nil) {
			continue
		}
		x.cancel()
	}
}

// maySeePreview asks about the user as they are now.
func (s *Server) maySeePreview(ctx context.Context, userID string, p core.Preview) bool {
	u, err := s.access.User(ctx, userID)
	return err == nil && s.previewLevel(ctx, u, p) >= access.Read
}
