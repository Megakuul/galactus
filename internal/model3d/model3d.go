// Package model3d has a paid service turn pictures into textured 3D models,
// for `galactus make3d`. The key stays here: sessions hand over pictures and
// get a file back. What a month may cost is limited, and a model is paid for
// once: the same order again, after a restart or a cut-off call, finds the one
// under way.
package model3d

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// The sides a picture can show. Front is required; a single picture may show
// the object at an angle.
var Sides = []string{"front", "left", "back", "right"}

// Qualities, the cheapest first.
var Qualities = []string{"standard", "high", "max"}

const wentDown = "Galactus went down while it was ordered"

const (
	MinFaces, MaxFaces, DefaultFaces = 1000, 2_000_000, 150_000
	// DefaultLimitCents is what a month may cost until the user says otherwise.
	DefaultLimitCents = 1000
	MaxLimitCents     = 100_000

	kvModels = "models3d"
	// reuseFor is how long the service keeps a finished model, a day less to
	// be safe.
	reuseFor  = 6 * 24 * time.Hour
	forgetAll = 100 * 24 * time.Hour
)

type Picture struct {
	Side string
	Data []byte
	Ext  string // .jpg, .png or .webp
}

type Order struct {
	Pictures []Picture // in the order of Sides
	Quality  string
	Faces    int
}

// The states of a Model.
const (
	Starting = "starting"
	Running  = "running"
	Done     = "done"
	Failed   = "failed"
	// Lost: it was or may have been paid for, but cannot be had: the answer
	// to the order never came, or the service has deleted the file.
	Lost = "lost"
)

type Model struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"project_id"`
	SessionID string    `json:"session_id"`
	Order     string    `json:"order"` // fingerprint of what was asked for
	Task      string    `json:"task,omitempty"`
	State     string    `json:"state"`
	Percent   int       `json:"percent,omitempty"`
	Cents     int       `json:"cents"` // expected until it is done
	Message   string    `json:"message,omitempty"`
	CreatedAt time.Time `json:"created_at"`

	// Reused: this order was there already and cost nothing more.
	Reused bool `json:"-"`
}

// Progress is what the service says about a task.
type Progress struct {
	State      string // Running, Done, Failed (not charged) or Lost
	Percent    int
	Cents      int // what it cost, -1 when the service does not say
	Message    string
	URL        string // the GLB
	PreviewURL string // a picture of it, may be empty
}

// Maker is one service.
type Maker interface {
	Name() string
	Cents(o Order) int
	// Start orders a model. An error that wraps ErrUnsure means that the
	// order may have been taken.
	Start(ctx context.Context, key string, o Order) (task string, err error)
	Task(ctx context.Context, key, task string) (Progress, error)
	// Balance is the credit left in cents.
	Balance(ctx context.Context, key string) (int, error)
	Fetch(ctx context.Context, url string) (io.ReadCloser, error)
}

var (
	// ErrUnavailable: no model can be made now, for a reason its text gives.
	ErrUnavailable = errors.New("no 3D model can be made")
	ErrUnsure      = errors.New("the service did not answer, so the order may have been taken")
	// ErrMaybePaid: the same order was placed and its fate is not known.
	ErrMaybePaid = fmt.Errorf("%w: not ordered again", core.ErrConflict)
	// ErrRefused: the service answered and does not want this.
	ErrRefused = errors.New("it refused")
	// ErrBadKey is an ErrRefused because of the key.
	ErrBadKey = fmt.Errorf("%w: the key is not valid", ErrRefused)
)

// Settings is where the key and the limit are kept (*settings.Store).
type Settings interface {
	Model3DKey() (string, error)
	SetModel3DKey(key string) error
	Model3DLimitCents() int // 0: never set
	SetModel3DLimitCents(cents int) error
}

type KV interface {
	KVGet(ctx context.Context, ns, key string) ([]byte, error)
	KVPut(ctx context.Context, ns, key string, value []byte) error
	KVDelete(ctx context.Context, ns, key string) error
	KVList(ctx context.Context, ns string) (map[string][]byte, error)
}

type Service struct {
	Maker    Maker
	Settings Settings
	KV       KV
	// Poll is how often a task is asked about (default 3 seconds).
	Poll time.Duration
	Now  func() time.Time // nil: time.Now

	mu       sync.Mutex
	starting map[string]bool // orders this process is placing

	balanceMu sync.Mutex
	balance   struct {
		at    time.Time
		cents int
		err   error
	}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) limit() int {
	if n := s.Settings.Model3DLimitCents(); n > 0 {
		return n
	}
	return DefaultLimitCents
}

func (s *Service) key() (string, error) {
	key, err := s.Settings.Model3DKey()
	if err == nil && key == "" {
		err = fmt.Errorf("%w: no key for an image-to-3D service is set (an administrator enters it under Settings > Integrations > 3D models)", ErrUnavailable)
	}
	return key, err
}

func (o Order) fingerprint(project string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%s\n%d\n", project, o.Quality, o.Faces)
	for _, p := range o.Pictures {
		fmt.Fprintf(h, "%s %d\n", p.Side, len(p.Data))
		h.Write(p.Data)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (o Order) check() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", core.ErrInvalid, fmt.Sprintf(format, args...))
	}
	if !slices.Contains(Qualities, o.Quality) {
		return bad("quality must be one of %s", strings.Join(Qualities, ", "))
	}
	if o.Faces < MinFaces || o.Faces > MaxFaces {
		return bad("faces must be between %d and %d", MinFaces, MaxFaces)
	}
	if len(o.Pictures) == 0 || o.Pictures[0].Side != "front" {
		return bad("the front (or only) picture is missing")
	}
	last := -1
	for _, p := range o.Pictures {
		i := slices.Index(Sides, p.Side)
		if i <= last {
			return bad("give each side once: %s", strings.Join(Sides, ", "))
		}
		last = i
		if !slices.Contains([]string{".jpg", ".png", ".webp"}, p.Ext) {
			return bad("the %s picture is not a JPEG, PNG or WebP file", p.Side)
		}
	}
	return nil
}

func (s *Service) models(ctx context.Context) ([]Model, error) {
	all, err := s.KV.KVList(ctx, kvModels)
	if err != nil {
		return nil, err
	}
	out := make([]Model, 0, len(all))
	for id, b := range all {
		var m Model
		if err := json.Unmarshal(b, &m); err != nil {
			slog.Warn("model3d: a record cannot be read", "id", id, "err", err)
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

func (s *Service) put(ctx context.Context, m Model) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	// Money was or will be spent: that is noted also when the caller is gone.
	return s.KV.KVPut(context.WithoutCancel(ctx), kvModels, m.ID, b)
}

// spent is what the models of this month cost or are expected to.
func spent(all []Model, now time.Time) int {
	n := 0
	for _, m := range all {
		at := m.CreatedAt.UTC()
		if m.State != Failed && at.Year() == now.Year() && at.Month() == now.Month() {
			n += m.Cents
		}
	}
	return n
}

func dollars(cents int) string { return fmt.Sprintf("%d.%02d USD", cents/100, cents%100) }

// Start orders a model for a project, or returns the one of the same order
// that is under way or done. Again pays for another one instead of a finished
// one, and is needed after an order that may have been paid for in vain.
func (s *Service) Start(ctx context.Context, projectID, sessionID string, o Order, again bool) (Model, error) {
	if err := o.check(); err != nil {
		return Model{}, err
	}
	key, err := s.key()
	if err != nil {
		return Model{}, err
	}
	m, err := s.reserve(ctx, projectID, sessionID, o, again)
	if err != nil || m.Reused {
		return m, err
	}
	defer func() {
		s.mu.Lock()
		delete(s.starting, m.ID)
		s.mu.Unlock()
	}()
	// An agent that is cut off here must not leave an order nobody knows of.
	octx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
	defer cancel()
	m.Task, err = s.Maker.Start(octx, key, o)
	switch {
	case err == nil:
		m.State = Running
	case errors.Is(err, ErrUnsure):
		m.State, m.Message = Lost, err.Error()
	default:
		m.State, m.Message = Failed, err.Error()
	}
	if perr := s.put(ctx, m); perr != nil {
		slog.Error("model3d: an order could not be noted", "task", m.Task, "err", perr)
		if err == nil {
			return Model{}, perr
		}
	}
	if err != nil {
		return Model{}, fmt.Errorf("%w: %s: %w", ErrUnavailable, s.Maker.Name(), err)
	}
	slog.Info("model3d: ordered", "project", projectID, "session", sessionID, "task", m.Task, "cents", m.Cents)
	s.forgetBalance()
	return m, nil
}

// reserve looks for the same order and the room in the limit, and notes the
// new order before it is placed.
func (s *Service) reserve(ctx context.Context, projectID, sessionID string, o Order, again bool) (Model, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.models(ctx)
	if err != nil {
		return Model{}, err
	}
	now, order := s.now(), o.fingerprint(projectID)
	var same *Model
	for i, m := range all {
		switch {
		case now.Sub(m.CreatedAt) > forgetAll:
			_ = s.KV.KVDelete(ctx, kvModels, m.ID)
		case m.Order == order && now.Sub(m.CreatedAt) < reuseFor && m.State != Failed:
			if same == nil || m.CreatedAt.After(same.CreatedAt) {
				same = &all[i]
			}
		}
	}
	if same != nil && same.State == Starting && !s.starting[same.ID] {
		same.State, same.Message = Lost, wentDown
		if err := s.put(ctx, *same); err != nil {
			return Model{}, err
		}
	}
	switch {
	case same == nil, again && (same.State == Done || same.State == Lost):
	case same.State == Lost:
		// Only whoever ordered it can say that paying twice is all right.
		return Model{}, fmt.Errorf("%w: this was ordered at %s and may have been paid for (%s), but the model cannot be had: %s. Ordering it anew costs %s more", ErrMaybePaid,
			same.CreatedAt.UTC().Format("2006-01-02 15:04 MST"), dollars(same.Cents), same.Message, dollars(s.Maker.Cents(o)))
	default:
		same.Reused = true
		return *same, nil
	}
	cents, used, limit := s.Maker.Cents(o), spent(all, now), s.limit()
	if used+cents > limit {
		return Model{}, fmt.Errorf("%w: this model costs %s, and %s of the %s for this month are spent (an administrator can raise that under Settings > Integrations > 3D models)", ErrUnavailable, dollars(cents), dollars(used), dollars(limit))
	}
	m := Model{ID: core.NewID(), ProjectID: projectID, SessionID: sessionID, Order: order, State: Starting, Cents: cents, CreatedAt: now}
	if err := s.put(ctx, m); err != nil {
		return Model{}, err
	}
	if s.starting == nil {
		s.starting = map[string]bool{}
	}
	s.starting[m.ID] = true
	return m, nil
}

func (s *Service) get(ctx context.Context, projectID, id string) (Model, error) {
	b, err := s.KV.KVGet(ctx, kvModels, id)
	var m Model
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	if err != nil || m.ProjectID != projectID {
		if err == nil || errors.Is(err, core.ErrNotFound) {
			err = fmt.Errorf("%w: no 3D model %s in this project", core.ErrNotFound, id)
		}
		return Model{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.State == Starting && !s.starting[id] {
		m.State, m.Message = Lost, wentDown
		// Read again: Start may have just finished.
		if b, err := s.KV.KVGet(ctx, kvModels, id); err == nil {
			var cur Model
			if json.Unmarshal(b, &cur) == nil && cur.State != Starting {
				return cur, nil
			}
		}
		return m, s.put(ctx, m)
	}
	return m, nil
}

// Wait returns the model once it is done or failed, or as it stands when wait
// is over. A service that does not answer is asked again.
func (s *Service) Wait(ctx context.Context, projectID, id string, wait time.Duration) (Model, error) {
	poll := s.Poll
	if poll <= 0 {
		poll = 3 * time.Second
	}
	end := time.Now().Add(wait)
	for {
		m, err := s.get(ctx, projectID, id)
		if err != nil {
			return m, err
		}
		if m.State == Running {
			if m, _, err = s.refresh(ctx, m); err != nil {
				if ctx.Err() != nil {
					return m, ctx.Err()
				}
				if errors.Is(err, ErrUnavailable) {
					return m, err // the key was taken away meanwhile
				}
				m.Message = err.Error()
			}
		}
		if m.State != Running && m.State != Starting || time.Now().Add(poll).After(end) {
			return m, nil
		}
		select {
		case <-ctx.Done():
			return m, ctx.Err()
		case <-time.After(poll):
		}
	}
}

// refresh asks the service about a task and keeps what changed.
func (s *Service) refresh(ctx context.Context, m Model) (Model, Progress, error) {
	key, err := s.key()
	if err != nil {
		return m, Progress{}, err
	}
	tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	p, err := s.Maker.Task(tctx, key, m.Task)
	if err != nil {
		return m, p, err
	}
	was := m
	m.State, m.Percent, m.Message = p.State, p.Percent, p.Message
	if p.State == Done && p.Cents >= 0 {
		m.Cents = p.Cents
	}
	if m.State != was.State || m.Cents != was.Cents {
		s.forgetBalance()
		if err := s.put(ctx, m); err != nil {
			return m, p, err
		}
	}
	return m, p, nil
}

// Open returns the finished GLB, or a picture of it.
func (s *Service) Open(ctx context.Context, projectID, id string, preview bool) (io.ReadCloser, error) {
	m, err := s.get(ctx, projectID, id)
	if err != nil {
		return nil, err
	}
	if m.State != Running && m.State != Done {
		return nil, fmt.Errorf("%w: the 3D model %s is not there (%s)", core.ErrConflict, id, m.State)
	}
	// Its addresses are only valid for a while, so they are asked for anew.
	m, p, err := s.refresh(ctx, m)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrUnavailable, s.Maker.Name(), err)
	}
	url := p.URL
	if preview {
		url = p.PreviewURL
	}
	if m.State != Done || url == "" {
		return nil, fmt.Errorf("%w: %s has no such file of the 3D model %s", core.ErrNotFound, s.Maker.Name(), id)
	}
	rc, err := s.Maker.Fetch(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrUnavailable, s.Maker.Name(), err)
	}
	return rc, nil
}

func (s *Service) forgetBalance() {
	s.balanceMu.Lock()
	s.balance.at = time.Time{}
	s.balanceMu.Unlock()
}

// Status is for the console. The service is asked for the balance once a
// minute at most.
func (s *Service) Status(ctx context.Context) (core.Models3DStatus, error) {
	st := core.Models3DStatus{Service: s.Maker.Name(), LimitCents: s.limit(), PriceCents: s.Maker.Cents(Order{Quality: Qualities[0]})}
	all, err := s.models(ctx)
	if err != nil {
		return st, err
	}
	st.SpentCents = spent(all, s.now())
	key, err := s.Settings.Model3DKey()
	if err != nil || key == "" {
		return st, err
	}
	st.KeySet = true
	s.balanceMu.Lock()
	defer s.balanceMu.Unlock()
	if s.balance.at.IsZero() || s.now().Sub(s.balance.at) > time.Minute {
		bctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		s.balance.cents, s.balance.err = s.Maker.Balance(bctx, key)
		s.balance.at = s.now()
	}
	if s.balance.err != nil {
		msg := s.balance.err.Error()
		st.Error = &msg
	} else {
		cents := s.balance.cents
		st.BalanceCents = &cents
	}
	return st, nil
}

// SetKey stores a key the service accepts; "" removes it.
func (s *Service) SetKey(ctx context.Context, key string) error {
	key = strings.TrimSpace(key)
	if key != "" {
		if len(key) > 512 || strings.ContainsFunc(key, func(r rune) bool { return r <= ' ' || r > '~' }) {
			return fmt.Errorf("%w: that does not look like a key: it is one line of letters and digits", core.ErrInvalid)
		}
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		_, err := s.Maker.Balance(cctx, key)
		if errors.Is(err, ErrRefused) {
			return fmt.Errorf("%w: %s: %s", core.ErrInvalid, s.Maker.Name(), err)
		} else if err != nil {
			return fmt.Errorf("the key was not stored because %s could not be asked about it: %w", s.Maker.Name(), err)
		}
	}
	defer s.forgetBalance()
	return s.Settings.SetModel3DKey(key)
}

func (s *Service) SetLimitCents(cents int) error {
	if cents < 1 || cents > MaxLimitCents {
		return fmt.Errorf("%w: the limit must be between 0.01 and %d USD a month; remove the key to spend nothing", core.ErrInvalid, MaxLimitCents/100)
	}
	return s.Settings.SetModel3DLimitCents(cents)
}
