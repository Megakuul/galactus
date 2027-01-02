// Package approval is the lock in front of what a project delivers: work that
// anybody but the project's owner had a part in goes onto the default branch,
// into a pull request or into a cluster only after the owner approved exactly
// those commits (docs/DECISIONS.md, D213).
//
// Nothing here reads what a text says. What counts is who it is from, which
// Galactus records outside the sandbox (session.Manager.AskedBy). What cannot
// be told counts as somebody else, and so does every failure: an error is a
// no. Agents reach this package only through what they deliver, and nobody but
// the owner can decide.
package approval

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/access"
	"github.com/megakuul/galactus/internal/core"
)

const (
	ns = "approval"
	// maxKept is how many decided ones are kept per project.
	maxKept    = 300
	maxCommits = 100
	maxFiles   = 300
	maxWords   = 40
	maxText    = 4000 // characters of one text
)

type KV interface {
	KVPut(ctx context.Context, ns, key string, value []byte) error
	KVDelete(ctx context.Context, ns, key string) error
	KVList(ctx context.Context, ns string) (map[string][]byte, error)
}

// Sessions is what the lock asks the session manager and the store.
type Sessions interface {
	// AskedBy returns every part somebody had in what the sessions of a working
	// tree work on. An error when that cannot be read.
	AskedBy(ctx context.Context, projectID, checkoutID string) ([]core.Asked, error)
	// AskedOnBranch is AskedBy for the working trees that had a branch.
	AskedOnBranch(ctx context.Context, projectID, branch string) ([]core.Asked, error)
	List(ctx context.Context, projectID string) ([]core.Session, error)
	// Decided tells the session what the owner decided.
	Decided(ctx context.Context, a core.Approval) error
}

type Service struct {
	kv     KV
	access *access.Service
	bus    core.Bus
	log    *slog.Logger
	now    func() time.Time

	// Sessions is set before use; without it nothing of a session goes out.
	Sessions Sessions

	mu sync.Mutex // one change of the approvals at a time
}

var _ core.Gate = (*Service)(nil)

func New(kv KV, acc *access.Service, bus core.Bus, log *slog.Logger) *Service {
	return &Service{kv: kv, access: acc, bus: bus, log: log, now: time.Now}
}

// foreign returns the parts that need the owner's approval.
func (s *Service) foreign(ctx context.Context, projectID string, asked []core.Asked) (out []core.Asked, owner string, err error) {
	if owner, err = s.access.Keeper(ctx, projectID); err != nil || owner == "" {
		return nil, owner, err // without users there is nobody else
	}
	trusted, err := s.access.Trusted(ctx, projectID)
	if err != nil {
		return nil, owner, err
	}
	others, err := s.access.Others(ctx, projectID, owner)
	if err != nil {
		return nil, owner, err
	}
	for _, a := range asked {
		switch {
		case a.UserID == owner, a.UserID != "" && slices.Contains(trusted, a.UserID):
		case a.UserID == "" && !others: // it can only have been the owner
		default:
			out = append(out, a)
		}
	}
	return out, owner, nil
}

// Foreign reports whether what a user asks for in a project needs the owner's
// approval.
func (s *Service) Foreign(ctx context.Context, projectID, userID string) (bool, error) {
	out, _, err := s.foreign(ctx, projectID, []core.Asked{{UserID: userID}})
	return len(out) > 0, err
}

// parts collects who had a part in the work: in its own sessions, in those its
// commits come from, and whoever presses the button now.
func (s *Service) parts(ctx context.Context, l core.Leaving) ([]core.Asked, error) {
	if s.Sessions == nil {
		return nil, errors.New("who asked for the work is not known yet")
	}
	var asked []core.Asked
	if l.CheckoutID != "" {
		var err error
		if asked, err = s.Sessions.AskedBy(ctx, l.ProjectID, l.CheckoutID); err != nil {
			return nil, err
		}
	}
	for _, user := range core.Askers(ctx) {
		asked = append(asked, core.Asked{UserID: user, How: core.AskedShip, At: s.now().UTC()})
	}
	with, err := l.Work.With(ctx)
	if err != nil {
		return nil, err
	}
	for _, branch := range with {
		more, err := s.Sessions.AskedOnBranch(ctx, l.ProjectID, branch)
		if err != nil {
			return nil, err
		}
		asked = append(asked, more...)
	}
	return asked, nil
}

// Look implements core.Gate.
func (s *Service) Look(ctx context.Context, l core.Leaving) error {
	_, err := s.look(ctx, l)
	return err
}

// held is work that may not go.
type held struct {
	asked []core.Asked
	owner string
	past  []core.Approval
}

// look returns what holds the work, nil with a nil error when it may go.
func (s *Service) look(ctx context.Context, l core.Leaving) (*held, error) {
	fail := func(err error) (*held, error) {
		s.log.Error("approval: held back because something cannot be told", "project", l.ProjectID, "session", l.SessionID, "err", err)
		return nil, fmt.Errorf("%w: whether the project's owner has to approve it cannot be told now, so it waits: %v. Try again later", core.ErrApproval, err)
	}
	if l.Work == nil || l.Commit == "" {
		return fail(errors.New("its commits are not known"))
	}
	asked, err := s.parts(ctx, l)
	if err != nil {
		return fail(err)
	}
	h := &held{}
	if h.asked, h.owner, err = s.foreign(ctx, l.ProjectID, asked); err != nil {
		return fail(err)
	}
	if h.past, err = s.List(ctx, l.ProjectID); err != nil {
		return fail(err)
	}
	h.past = slices.DeleteFunc(h.past, func(a core.Approval) bool { return a.Action != l.Action || a.TargetID != l.TargetID })
	if slices.ContainsFunc(h.past, func(a core.Approval) bool { return a.Decision == core.ApprovalRefused && a.Commit == l.Commit }) {
		return h, fmt.Errorf("%w: %w: %s refused commit %.12s, and it is never delivered. Do not deliver it in another form either. Another change is asked about anew", core.ErrApproval, core.ErrApprovalRefused, s.name(ctx, h.owner), l.Commit)
	}
	if len(h.asked) == 0 {
		// What was refused does not come in with work of the owner's own.
		refused, err := s.within(ctx, l, h.past)
		if err != nil {
			return fail(err)
		}
		if refused == nil {
			return nil, nil
		}
		h.asked = refused.Asked
	}
	for _, a := range h.past {
		if a.Decision != core.ApprovalApproved || !a.Used.IsZero() || a.CheckoutID != l.CheckoutID && a.Commit != l.Commit {
			continue
		}
		same, err := l.Work.SameAs(ctx, a.Commit)
		if err != nil {
			return fail(err)
		}
		if same {
			return nil, nil
		}
	}
	return h, fmt.Errorf("%w: %s has to approve it first, because %s had a part in what this session works on", core.ErrApproval, s.name(ctx, h.owner), s.names(ctx, h.asked))
}

// within returns the refused work some of whose commits are in l and were not
// approved since.
func (s *Service) within(ctx context.Context, l core.Leaving, past []core.Approval) (*core.Approval, error) {
	refused := slices.DeleteFunc(slices.Clone(past), func(a core.Approval) bool { return a.Decision != core.ApprovalRefused })
	if len(refused) == 0 {
		return nil, nil
	}
	commits, err := l.Work.Commits(ctx)
	if err != nil {
		return nil, err
	}
	for i, a := range refused {
		if slices.ContainsFunc(commits, func(c core.LeftCommit) bool { return c.Commit == a.Commit }) {
			return &refused[i], nil
		}
	}
	return nil, nil
}

// Leave implements core.Gate.
func (s *Service) Leave(ctx context.Context, l core.Leaving) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, err := s.look(ctx, l)
	if err == nil {
		return s.passed(ctx, l)
	}
	if h == nil || errors.Is(err, core.ErrApprovalRefused) {
		return err
	}
	a, ferr := s.ask(ctx, l, h)
	if ferr != nil {
		return ferr
	}
	what := "deliver"
	if l.Action != core.LeaveDelivery {
		what = l.Action
	}
	return fmt.Errorf("%w. The owner has the request now (%s, commit %.12s). Nothing gets around this, also not --despite: do not run the command again until you get a message that it is approved, then %s exactly this commit. If the default branch moves meanwhile, a clean merge of it is covered; any other change is asked about anew. Do what does not depend on it, then end your turn", err, a.ID, a.Commit, what)
}

// passed closes what is open about work that may go, and uses up an approval
// that holds for one time.
func (s *Service) passed(ctx context.Context, l core.Leaving) error {
	all, err := s.List(ctx, l.ProjectID)
	if err != nil {
		return fmt.Errorf("%w: the approvals cannot be read: %v", core.ErrApproval, err)
	}
	for _, a := range all {
		switch {
		case a.Action != l.Action || a.TargetID != l.TargetID:
			continue
		case a.Open() && a.CheckoutID == l.CheckoutID:
			a.Decision, a.DecidedAt = core.ApprovalReplaced, s.now().UTC()
		case l.Action != core.LeaveDelivery && a.Decision == core.ApprovalApproved && a.Used.IsZero() && a.Commit == l.Commit:
			a.Used = s.now().UTC()
		default:
			continue
		}
		if err := s.put(ctx, a); err != nil {
			return fmt.Errorf("%w: %v", core.ErrApproval, err)
		}
	}
	return nil
}

// ask files the request, or returns the one that is open about this commit.
func (s *Service) ask(ctx context.Context, l core.Leaving, h *held) (core.Approval, error) {
	var old []core.Approval
	for _, a := range h.past {
		if !a.Open() || a.CheckoutID != l.CheckoutID {
			continue
		}
		if a.Commit == l.Commit {
			return a, nil
		}
		old = append(old, a)
	}
	none := core.Approval{}
	commits, err := l.Work.Commits(ctx)
	if err != nil {
		return none, fmt.Errorf("%w: what changed cannot be told: %v", core.ErrApproval, err)
	}
	files, err := l.Work.Files(ctx)
	if err != nil {
		return none, fmt.Errorf("%w: what changed cannot be told: %v", core.ErrApproval, err)
	}
	pics := core.PicturesOf(ctx)
	if core.Actor(ctx) != "" {
		pics.None = "It was delivered by hand in the console."
	}
	if l.Action == core.LeaveDelivery && len(pics.Images) == 0 && strings.TrimSpace(pics.None) == "" {
		if i := slices.IndexFunc(files, func(f core.ChangedFile) bool { return Visible(f.Path) }); i >= 0 {
			return none, fmt.Errorf("%w: %w: %s has to approve it first, and it changes how something looks (%s). Show that: run it again with --image PICTURE for each view that changed (a screenshot of the result, --image is repeatable), or --no-image \"why\" when nobody can see a difference", core.ErrInvalid, core.ErrApproval, s.name(ctx, h.owner), files[i].Path)
		}
	}
	a := core.Approval{
		ID: cmp.Or(pics.ID, core.NewID()), At: s.now().UTC(), ProjectID: l.ProjectID, SessionID: l.SessionID, CheckoutID: l.CheckoutID,
		Action: l.Action, Target: l.Target, TargetID: l.TargetID, Commit: l.Commit, Base: l.Base,
		Asked: s.words(ctx, h.asked), Images: pics.Images, NoImages: cut(pics.None, 500), For: h.owner,
		Commits: commits, Files: files,
	}
	if n := len(commits) - maxCommits; n > 0 {
		a.Commits, a.MoreCommits = commits[:maxCommits], n
	}
	if n := len(files) - maxFiles; n > 0 {
		a.Files, a.MoreFiles = files[:maxFiles], n
	}
	if all, err := s.Sessions.List(ctx, l.ProjectID); err == nil {
		for _, x := range all {
			if x.ID == l.SessionID {
				a.Title = x.Title
			}
		}
	}
	for _, o := range old {
		o.Decision, o.DecidedAt = core.ApprovalReplaced, s.now().UTC()
		if err := s.put(ctx, o); err != nil {
			return none, fmt.Errorf("%w: %v", core.ErrApproval, err)
		}
	}
	if err := s.put(ctx, a); err != nil {
		return none, fmt.Errorf("%w: the owner could not be asked: %v", core.ErrApproval, err)
	}
	s.log.Info("approval: work waits for the owner", "project", a.ProjectID, "session", a.SessionID, "action", a.Action, "commit", a.Commit, "request", a.ID)
	s.prune(ctx, l.ProjectID)
	return a, nil
}

// words is what is shown of who asked, the newest when there is too much.
func (s *Service) words(ctx context.Context, asked []core.Asked) []core.Asked {
	out := []core.Asked{}
	for _, a := range asked {
		a.Name, a.Text = s.name(ctx, a.UserID), cut(strings.TrimSpace(a.Text), maxText)
		if !slices.ContainsFunc(out, func(o core.Asked) bool { return o.UserID == a.UserID && o.How == a.How && o.Text == a.Text }) {
			out = append(out, a)
		}
	}
	if n := len(out) - maxWords; n > 0 {
		out = out[n:]
	}
	return out
}

func (s *Service) name(ctx context.Context, userID string) string {
	if userID == "" {
		return "somebody who is not known"
	}
	u, err := s.access.User(ctx, userID)
	if err != nil {
		return "somebody who was removed"
	}
	return u.Name
}

func (s *Service) names(ctx context.Context, asked []core.Asked) string {
	var out []string
	for _, a := range asked {
		if n := s.name(ctx, a.UserID); !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return strings.Join(out, ", ")
}

// ByHand implements core.Gate.
func (s *Service) ByHand(ctx context.Context, projectID string) error {
	user := core.Actor(ctx)
	if user == "" {
		// The person of the Discord bot, where it names one.
		if ids := core.Askers(ctx); len(ids) == 1 {
			user = ids[0]
		}
	}
	foreign, owner, err := s.foreign(ctx, projectID, []core.Asked{{UserID: user}})
	if err != nil {
		return fmt.Errorf("%w: whether you may do this cannot be told now: %v", core.ErrApproval, err)
	}
	if len(foreign) > 0 {
		return fmt.Errorf("%w: %w: only %s, who owns the project, and people they trust can do this", core.ErrForbidden, core.ErrApproval, s.name(ctx, owner))
	}
	return nil
}

// Decide records what the owner decided and tells the session. Nobody else can.
func (s *Service) Decide(ctx context.Context, id, userID string, approve bool) (core.Approval, error) {
	ctx = context.WithoutCancel(ctx)
	a, err := s.decide(ctx, id, userID, approve)
	if err != nil {
		return a, err
	}
	s.log.Info("approval: decided", "request", a.ID, "project", a.ProjectID, "decision", a.Decision, "by", userID)
	if s.Sessions != nil {
		if err := s.Sessions.Decided(ctx, a); err != nil {
			// The decision holds; the session learns of it when it tries again.
			s.log.Warn("approval: the session could not be told", "request", a.ID, "session", a.SessionID, "err", err)
		}
	}
	return a, nil
}

func (s *Service) decide(ctx context.Context, id, userID string, approve bool) (core.Approval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.Get(ctx, id)
	if err != nil {
		return a, err
	}
	owner, err := s.access.Keeper(ctx, a.ProjectID)
	if err != nil {
		return a, err
	}
	u, err := s.access.User(ctx, userID)
	if err != nil || !u.Active() || userID != owner {
		return a, fmt.Errorf("%w: only the owner of the project can approve or refuse this", core.ErrForbidden)
	}
	want := core.ApprovalRefused
	if approve {
		want = core.ApprovalApproved
	}
	switch {
	case a.Decision == want:
		return a, nil
	case a.Decision == core.ApprovalReplaced:
		return a, fmt.Errorf("%w: the work has changed since, look at the newer request", core.ErrConflict)
	case !a.Open():
		return a, fmt.Errorf("%w: this was decided already (%s)", core.ErrConflict, a.Decision)
	}
	a.Decision, a.DecidedAt, a.DecidedBy, a.For = want, s.now().UTC(), userID, owner
	return a, s.put(ctx, a)
}

// Get returns one request.
func (s *Service) Get(ctx context.Context, id string) (core.Approval, error) {
	all, err := s.List(ctx, "")
	if err != nil {
		return core.Approval{}, err
	}
	for _, a := range all {
		if a.ID == id {
			return s.WithFor(ctx, a), nil
		}
	}
	return core.Approval{}, fmt.Errorf("request %q: %w", id, core.ErrNotFound)
}

// WithFor fills in who decides now.
func (s *Service) WithFor(ctx context.Context, a core.Approval) core.Approval {
	if owner, err := s.access.Keeper(ctx, a.ProjectID); err == nil && a.Open() {
		a.For = owner
	}
	return a
}

// List returns the requests of a project, of all with "", newest first. One
// that cannot be read is an error: it may be a refusal.
func (s *Service) List(ctx context.Context, projectID string) ([]core.Approval, error) {
	raw, err := s.kv.KVList(ctx, ns)
	if err != nil {
		return nil, err
	}
	out := make([]core.Approval, 0, len(raw))
	for k, v := range raw {
		var a core.Approval
		if err := json.Unmarshal(v, &a); err != nil {
			return nil, fmt.Errorf("approval %s: %w", k, err)
		}
		if projectID == "" || a.ProjectID == projectID {
			out = append(out, a)
		}
	}
	slices.SortFunc(out, func(a, b core.Approval) int {
		return cmp.Or(b.At.Compare(a.At), strings.Compare(b.ID, a.ID))
	})
	return out, nil
}

// Waiting returns the working trees whose work the owner has yet to decide on.
func (s *Service) Waiting(ctx context.Context) (map[string]bool, error) {
	all, err := s.List(ctx, "")
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, a := range all {
		if a.Open() {
			out[a.CheckoutID] = true
		}
	}
	return out, nil
}

// Tidy closes the open requests of working trees nobody works in any more:
// there is nothing left to deliver. A session that was closed just now may be
// on its way to another account.
func (s *Service) Tidy(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.List(ctx, "")
	if err != nil {
		return err
	}
	for _, a := range all {
		if !a.Open() {
			continue
		}
		sessions, err := s.Sessions.List(ctx, a.ProjectID)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(sessions, func(x core.Session) bool {
			return x.Checkout() == a.CheckoutID && (x.State != core.SessionClosed || s.now().Sub(x.UpdatedAt) < 5*time.Minute)
		}) {
			continue
		}
		a.Decision, a.DecidedAt = core.ApprovalReplaced, s.now().UTC()
		if err := s.put(ctx, a); err != nil {
			return err
		}
	}
	return nil
}

// DropProject forgets a deleted project.
func (s *Service) DropProject(ctx context.Context, projectID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.List(ctx, projectID)
	for _, a := range all {
		if a.Open() {
			a.Decision = core.ApprovalReplaced
			s.bus.Publish(core.TopicApproval, a)
		}
		err = errors.Join(err, s.kv.KVDelete(ctx, ns, a.ID))
	}
	return err
}

func (s *Service) put(ctx context.Context, a core.Approval) error {
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	if err := s.kv.KVPut(ctx, ns, a.ID, b); err != nil {
		return err
	}
	s.bus.Publish(core.TopicApproval, a)
	return nil
}

// prune forgets the oldest requests that were replaced. Decisions stay: a
// refusal holds for good.
func (s *Service) prune(ctx context.Context, projectID string) {
	all, err := s.List(ctx, projectID)
	if err != nil {
		return
	}
	all = slices.DeleteFunc(all, func(a core.Approval) bool { return a.Decision != core.ApprovalReplaced })
	for _, a := range all[min(len(all), maxKept):] {
		if err := s.kv.KVDelete(ctx, ns, a.ID); err != nil {
			s.log.Warn("approval: an old request could not be deleted", "request", a.ID, "err", err)
		}
	}
}

// Visible reports whether a changed file is likely to change how something
// looks, so that the owner gets pictures with the request.
func Visible(file string) bool {
	switch strings.ToLower(path.Ext(file)) {
	case ".css", ".scss", ".sass", ".less", ".html", ".htm", ".svg", ".png", ".jpg", ".jpeg", ".webp", ".gif", ".ico", ".avif", ".woff", ".woff2", ".ttf",
		".vue", ".svelte", ".tsx", ".jsx", ".astro", ".templ", ".gohtml", ".tmpl", ".xaml", ".qml", ".glsl", ".wgsl", ".glb", ".gltf":
		return !strings.Contains(file, "testdata/")
	}
	return false
}

func cut(text string, n int) string {
	if r := []rune(text); len(r) > n {
		return string(r[:n]) + "…"
	}
	return text
}
