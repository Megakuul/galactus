// Package model3d has a paid service turn pictures into textured 3D models,
// for `galactus make3d`. The login stays here: sessions hand over pictures and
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
	// DefaultLimit is how many credits a month may cost until the user says
	// otherwise: some ten models.
	DefaultLimit = 500
	MaxLimit     = 100_000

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
	Credits   int       `json:"credits"` // expected until it is done
	Message   string    `json:"message,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// Note: it is made otherwise than it was ordered.
	Note string `json:"note,omitempty"`
	// NoFile is why the service did not hand out the file of a model that was
	// done, until it does.
	NoFile string `json:"no_file,omitempty"`
	// When it was last refused, and first handed out
	// since then.
	NoFileAt time.Time `json:"no_file_at,omitzero"`
	FileAt   time.Time `json:"file_at,omitzero"`
	// Steps of an edit. Empty for a model from pictures.
	Steps []Step `json:"steps,omitempty"`

	// Reused: this order was there already and cost nothing more.
	Reused bool `json:"-"`
}

// Progress is what the service says about a task.
type Progress struct {
	State      string // Running, Done, Failed (not charged) or Lost
	Percent    int
	Credits    int // what it cost, -1 when the service does not say
	Message    string
	Task       string // what to ask with from now on
	URL        string // the GLB; none although it is Done: Message says why
	PreviewURL string // a picture of it, may be empty
	Steps      []Step // of an edit, as they stand
}

// Maker is one service. Token is the login of the user there.
type Maker interface {
	Name() string
	OAuth() OAuth
	Credits(o Order) int
	// Start orders a model; id is the same whenever this order is repeated.
	// The note says what is made otherwise than ordered. An error that wraps
	// ErrUnsure means that the order may have been taken.
	Start(ctx context.Context, token, id string, o Order) (task, note string, err error)
	Task(ctx context.Context, token, task string) (Progress, error)
	// StepCredits is what one step of an edit costs.
	StepCredits(kind string) int
	// StartEdit hands over the file unless steps know it already, and orders
	// nothing that costs. Task does the steps one after the other.
	StartEdit(ctx context.Context, token string, file io.ReadSeeker, size int64, steps []Step) (task string, err error)
	Motions(ctx context.Context, token, body string) ([]Motion, error)
	// Tools is the description of its tools, as the service gives it.
	Tools(ctx context.Context, token string) (json.RawMessage, error)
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
	// ErrBadToken is an ErrRefused because of the login.
	ErrBadToken = fmt.Errorf("%w: the login is not accepted", ErrRefused)
)

// Settings is where the login and the limit are kept (*settings.Store).
type Settings interface {
	Model3DLogin() ([]byte, error)
	SetModel3DLogin(b []byte) error // nil removes it
	Model3DLimit() int              // 0: never set
	SetModel3DLimit(credits int) error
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
	// Poll is how often a task is asked about (default 5 seconds).
	Poll time.Duration
	Now  func() time.Time // nil: time.Now
	// LoginLost is told once when the service ends the login. May be nil.
	LoginLost func(service string)

	mu       sync.Mutex
	starting map[string]bool // orders this process is placing

	loginMu sync.Mutex // held while a login is renewed, which works only once
	held    login      // a renewed one that could not be stored
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) limit() int {
	if n := s.Settings.Model3DLimit(); n > 0 {
		return n
	}
	return DefaultLimit
}

// with runs do with a login, and once more with a new one when the service
// does not take the first.
func (s *Service) with(ctx context.Context, do func(token string) error) error {
	token, err := s.token(ctx, "")
	if err != nil {
		return err
	}
	if err = do(token); !errors.Is(err, ErrBadToken) {
		return err
	}
	if token, err = s.token(ctx, token); err != nil {
		return err
	}
	return do(token)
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
		if at.Year() != now.Year() || at.Month() != now.Month() {
			continue
		}
		if m.State != Failed {
			n += m.Credits
		} else {
			n += paid(m.Steps) // an edit can fail after a step that was paid for
		}
	}
	return n
}

// Start orders a model for a project, or returns the one of the same order
// that is under way or done. Again pays for another one instead of a finished
// one, and is needed after an order that may have been paid for in vain.
func (s *Service) Start(ctx context.Context, projectID, sessionID string, o Order, again bool) (Model, error) {
	if err := o.check(); err != nil {
		return Model{}, err
	}
	if _, err := s.token(ctx, ""); err != nil {
		return Model{}, err // before anything is noted
	}
	m, err := s.place(ctx, projectID, sessionID, want{order: o.fingerprint(projectID), price: s.Maker.Credits(o), again: again})
	if err != nil || m.Reused {
		return m, err
	}
	defer s.placed(m.ID)
	// An agent that is cut off here must not leave an order nobody knows of.
	octx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Minute)
	defer cancel()
	err = s.with(octx, func(token string) (err error) {
		m.Task, m.Note, err = s.Maker.Start(octx, token, m.ID, o)
		return err
	})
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
	if errors.Is(err, ErrUnavailable) {
		return Model{}, err
	} else if err != nil {
		return Model{}, fmt.Errorf("%w: %s: %w", ErrUnavailable, s.Maker.Name(), err)
	}
	slog.Info("model3d: ordered", "project", projectID, "session", sessionID, "task", m.Task, "credits", m.Credits)
	return m, nil
}

// place reserves an order, and first tries whether what stops orders is over.
func (s *Service) place(ctx context.Context, projectID, sessionID string, w want) (Model, error) {
	m, err := s.reserve(ctx, projectID, sessionID, w)
	var no *noFile
	if errors.As(err, &no) {
		// That may have been settled at the service meanwhile.
		if s.fileAgain(ctx, no.m) {
			m, err = s.reserve(ctx, projectID, sessionID, w)
		}
	}
	return m, err
}

func (s *Service) placed(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.starting, id)
}

// noFile stops orders: what the service made last cannot be fetched, so the
// next would be paid for in vain as well.
type noFile struct{ m Model }

func (e *noFile) Error() string {
	return ErrUnavailable.Error() + ": nothing more is ordered. " + e.m.NoFile
}
func (e *noFile) Unwrap() error { return ErrUnavailable }

// withoutFile returns the last model whose file was refused, unless the service
// has handed out one since or would have deleted it by now anyway.
func withoutFile(all []Model, since, now time.Time) *Model {
	var last *Model
	var refused, handed time.Time
	for i, m := range all {
		if !m.CreatedAt.After(since) {
			continue
		}
		if m.FileAt.After(handed) {
			handed = m.FileAt
		}
		if m.NoFile == "" || now.Sub(m.CreatedAt) > reuseFor {
			continue
		}
		if m.NoFileAt.After(refused) {
			refused = m.NoFileAt
		}
		if last == nil || m.CreatedAt.After(last.CreatedAt) {
			last = &all[i]
		}
	}
	if !refused.After(handed) {
		return nil
	}
	return last
}

// fileAgain asks once more for a file that was refused, and waits for the
// answer: the user may have changed the plan.
func (s *Service) fileAgain(ctx context.Context, m Model) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for {
		m, _, err := s.refresh(ctx, m)
		if err == nil && m.State != Running {
			return m.NoFile == ""
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(s.poll()):
		}
		if cur, err := s.get(ctx, m.ProjectID, m.ID); err == nil {
			m = cur
		}
	}
}

func (s *Service) poll() time.Duration {
	if s.Poll > 0 {
		return s.Poll
	}
	return 5 * time.Second
}

// want is an order: its fingerprint, and what it costs or the steps that do.
type want struct {
	order string
	price int
	steps []Step
	again bool
}

// is reports whether a model with the same fingerprint is what is wanted. An
// edit is told by its steps: after one of them was made anew, an earlier result
// is another thing.
func (w want) is(m Model) bool {
	if len(w.steps) == 0 || w.again {
		return len(w.steps) == 0 || m.State == Running || m.State == Starting
	}
	return slices.EqualFunc(w.steps, m.Steps, func(a, b Step) bool { return a.Order == b.Order || a.Kind == StepImport && b.Kind == StepImport })
}

// down is what became of an order that was being placed when Galactus went
// down. An edit is placed without paying for anything.
func (m *Model) down() {
	m.State, m.Message = Lost, wentDown
	if len(m.Steps) > 0 {
		m.State = Failed
	}
}

// reserve looks for the same order and the room in the limit, and notes the
// new order before it is placed.
func (s *Service) reserve(ctx context.Context, projectID, sessionID string, w want) (Model, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.models(ctx)
	if err != nil {
		return Model{}, err
	}
	now, again := s.now(), w.again
	id, price := core.NewID(), w.price
	if len(w.steps) > 0 {
		known(w.steps, all, now, id, again)
		price = stepsPrice(w.steps)
	}
	var same *Model
	for i, m := range all {
		switch {
		case now.Sub(m.CreatedAt) > forgetAll:
			_ = s.KV.KVDelete(ctx, kvModels, m.ID)
		case m.Order == w.order && now.Sub(m.CreatedAt) < reuseFor && m.State != Failed && w.is(m):
			if same == nil || m.CreatedAt.After(same.CreatedAt) {
				same = &all[i]
			}
		}
	}
	if same != nil && same.State == Starting && !s.starting[same.ID] {
		same.down()
		if err := s.put(ctx, *same); err != nil {
			return Model{}, err
		}
		if same.State == Failed {
			same = nil
		}
	}
	switch {
	case same == nil, again && (same.State == Done || same.State == Lost):
	case same.State == Lost:
		// Only whoever ordered it can say that paying twice is all right.
		return Model{}, fmt.Errorf("%w: this was ordered at %s and may have been paid for (%d credits), but the model cannot be had: %s. Ordering it anew costs %d credits more", ErrMaybePaid,
			same.CreatedAt.UTC().Format("2006-01-02 15:04 MST"), same.Credits, same.Message, price)
	default:
		if same.State == Done && same.NoFile != "" {
			// Its file is asked for once more, which whoever ordered waits for.
			same.State, same.Percent = Running, 99
			if err := s.put(ctx, *same); err != nil {
				return Model{}, err
			}
		}
		same.Reused = true
		return *same, nil
	}
	if m := withoutFile(all, s.since(), now); m != nil {
		return Model{}, &noFile{*m}
	}
	used, limit := spent(all, now), s.limit()
	if used+price > limit {
		return Model{}, fmt.Errorf("%w: this costs %d credits, and %d of the %d for this month are spent (an administrator can raise that under Settings > Integrations > 3D models)", ErrUnavailable, price, used, limit)
	}
	m := Model{ID: id, ProjectID: projectID, SessionID: sessionID, Order: w.order, State: Starting, Credits: price, CreatedAt: now, Steps: w.steps}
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
		m.down()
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
	poll := s.poll()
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
					return m, err // somebody logged out meanwhile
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
	tctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var p Progress
	err := s.with(tctx, func(token string) (err error) {
		p, err = s.Maker.Task(tctx, token, m.Task)
		return err
	})
	if p.Task != "" && p.Task != m.Task { // it got on, even if not to the end
		m.Task = p.Task
		if p.Steps != nil {
			m.Steps = p.Steps
		}
		if err := s.put(ctx, m); err != nil {
			return m, p, err
		}
	}
	if err != nil {
		return m, p, err
	}
	was := m
	m.State, m.Percent, m.Message = p.State, p.Percent, p.Message
	if p.Credits >= 0 {
		m.Credits = p.Credits
	}
	switch { // another try that is under way settles nothing
	case p.URL != "":
		// A new address of what was handed out before proves nothing.
		if m.NoFile != "" || m.FileAt.IsZero() {
			m.NoFile, m.FileAt = "", s.now()
		}
	case p.State == Lost:
		m.NoFile = ""
	case p.State == Done:
		m.NoFile, m.NoFileAt = p.Message, s.now()
	}
	if m.State != was.State || m.NoFile != was.NoFile || !m.NoFileAt.Equal(was.NoFileAt) || !m.FileAt.Equal(was.FileAt) || m.Credits != was.Credits {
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
	if errors.Is(err, ErrUnavailable) {
		return nil, err
	} else if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrUnavailable, s.Maker.Name(), err)
	}
	url := p.URL
	if preview {
		url = p.PreviewURL
	}
	if m.State == Done && p.URL == "" && p.Message != "" {
		return nil, fmt.Errorf("%w: %s", ErrUnavailable, p.Message)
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

// Status is for the console.
func (s *Service) Status(ctx context.Context) (core.Models3DStatus, error) {
	st := core.Models3DStatus{Service: s.Maker.Name(), Limit: s.limit(), Price: s.Maker.Credits(Order{Quality: Qualities[0]})}
	all, err := s.models(ctx)
	if err != nil {
		return st, err
	}
	st.Spent = spent(all, s.now())
	say := func(msg string) { st.Error = &msg }
	_, err = s.token(ctx, "")
	s.loginMu.Lock()
	l, lerr := s.login()
	s.loginMu.Unlock()
	if lerr != nil {
		return st, lerr
	}
	st.LoggedIn, st.Ended = l.Refresh != "", l.Ended != ""
	if !st.LoggedIn {
		return st, nil
	}
	st.Partial = l.partial(s.Maker.OAuth().Scope)
	if err != nil {
		say(err.Error())
		return st, nil
	}
	// Used-up credits show when something is ordered, and the user should not
	// have to hear of them from an agent.
	since := l.Since
	if m := withoutFile(all, since, s.now()); m != nil {
		say("nothing more is ordered. " + m.NoFile)
		return st, nil
	}
	var last Model
	for _, m := range all {
		if d := m.CreatedAt.Compare(last.CreatedAt); d > 0 || d == 0 && m.ID > last.ID {
			last = m
		}
	}
	if last.State == Failed && last.Task == "" && last.CreatedAt.After(since) && s.now().Sub(last.CreatedAt) < 7*24*time.Hour {
		say("the last order, on " + last.CreatedAt.UTC().Format("2006-01-02") + ", was not taken: " + last.Message)
	}
	return st, nil
}

// Tools is what the service says about its tools.
func (s *Service) Tools(ctx context.Context) (out json.RawMessage, err error) {
	err = s.with(ctx, func(token string) (err error) {
		out, err = s.Maker.Tools(ctx, token)
		return err
	})
	if err != nil && !errors.Is(err, ErrUnavailable) {
		err = fmt.Errorf("%w: %s: %w", ErrUnavailable, s.Maker.Name(), err)
	}
	return out, err
}

func (s *Service) SetLimit(credits int) error {
	if credits < 1 || credits > MaxLimit {
		return fmt.Errorf("%w: the limit must be between 1 and %d credits a month; log out to spend nothing", core.ErrInvalid, MaxLimit)
	}
	return s.Settings.SetModel3DLimit(credits)
}
