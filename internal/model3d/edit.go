package model3d

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// An edit takes any GLB, also one the service has never seen, and has it cut
// into parts, made light, or given a skeleton and movements, in this order. It
// is a chain of steps. What a step made stays usable at the service, so an edit
// that shares its first steps with an earlier one pays only for the rest: a
// second movement for a character does not pay for its skeleton again.

// PartSizes say into how many parts a model is cut, the fewest first.
var PartSizes = []string{"simple", "balanced", "detailed"}

// Bodies are the kinds of skeleton.
var Bodies = []string{"biped", "quadruped", "hexapod", "octopod", "avian", "serpentine", "aquatic"}

const (
	MinLowPoly, MaxLowPoly = 500, 20_000
	MaxMoves               = 10
	MinMoveSeconds         = 1
	MaxMoveSeconds         = 10
	maxMoveText            = 1000
)

// Move is a movement: a ready-made one by its name, or one described in words.
type Move struct {
	Name    string  `json:"name"`
	Text    string  `json:"text,omitempty"`
	Seconds float64 `json:"seconds,omitempty"`
}

type Edit struct {
	Parts   string `json:"parts,omitempty"` // one of PartSizes
	Fill    bool   `json:"fill,omitempty"`  // close the parts where they were cut
	LowPoly int    `json:"low_poly,omitempty"`
	Rig     string `json:"rig,omitempty"` // one of Bodies
	Moves   []Move `json:"moves,omitempty"`
}

// The kinds of Step.
const (
	StepImport  = "import"
	StepParts   = "parts"
	StepFill    = "fill"
	StepLowPoly = "low-poly"
	StepRig     = "rig"
	StepMotion  = "motion" // makes a movement from words
	StepMove    = "move"   // puts a movement on the skeleton
)

// Step is one thing the service does for an edit.
type Step struct {
	Kind string `json:"kind"`
	// Key is the same for the same step on the same model, Order for what was
	// ordered once: the service takes an order with the same name only once.
	Key   string    `json:"key"`
	Order string    `json:"order"`
	From  string    `json:"from,omitempty"` // the orders it builds on
	At    time.Time `json:"at"`

	Arg     string  `json:"arg,omitempty"`
	Number  float64 `json:"number,omitempty"`
	Credits int     `json:"credits,omitempty"`
	Task    string  `json:"task,omitempty"`   // at the service
	Result  string  `json:"result,omitempty"` // the ID of what came out
	Reused  bool    `json:"reused,omitempty"` // an earlier edit has paid for it
}

// Motion is a ready-made movement.
type Motion struct {
	ID    string `json:"id"`
	Title string `json:"title,omitempty"`
	Kind  string `json:"kind,omitempty"`
}

// Check says what is wrong with an edit, whoever is asked to do it.
func (e Edit) Check() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", core.ErrInvalid, fmt.Sprintf(format, args...))
	}
	switch {
	case e.Parts == "" && e.LowPoly == 0 && e.Rig == "":
		return bad("say what to do with the model: parts, low-poly or rig")
	case e.Parts != "" && !slices.Contains(PartSizes, e.Parts):
		return bad("parts must be one of %s", strings.Join(PartSizes, ", "))
	case e.Fill && e.Parts == "":
		return bad("only a model that is cut into parts can be filled")
	case e.LowPoly != 0 && (e.LowPoly < MinLowPoly || e.LowPoly > MaxLowPoly):
		return bad("low-poly must be between %d and %d triangles", MinLowPoly, MaxLowPoly)
	case e.Rig != "" && !slices.Contains(Bodies, e.Rig):
		return bad("rig must be one of %s", strings.Join(Bodies, ", "))
	case e.Rig != "" && e.Parts != "":
		return bad("a model gets either parts or a skeleton: the service gives a skeleton only to a whole one")
	case len(e.Moves) > 0 && e.Rig == "":
		return bad("a movement needs a skeleton (rig)")
	case len(e.Moves) > MaxMoves:
		return bad("at most %d movements at once", MaxMoves)
	}
	seen := map[string]bool{}
	for _, m := range e.Moves {
		switch {
		case m.Name == "" || len(m.Name) > 128:
			return bad("each movement needs a short name")
		case seen[m.Name]:
			return bad("the movement %s is there twice", m.Name)
		case m.Text == "":
		case e.Rig != "biped":
			return bad("movements in words are made for a biped only")
		case len([]rune(m.Text)) > maxMoveText:
			return bad("the words for %s are more than %d characters", m.Name, maxMoveText)
		case m.Seconds < MinMoveSeconds || m.Seconds > MaxMoveSeconds:
			return bad("%s must take %d to %d seconds", m.Name, MinMoveSeconds, MaxMoveSeconds)
		}
		seen[m.Name] = true
	}
	return nil
}

func hashed(parts ...any) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%q\n", fmt.Sprint(p))
	}
	return hex.EncodeToString(h.Sum(nil))[:40]
}

// steps are what an edit of the file with the hash sum takes. The names of
// ready-made movements are their IDs by now.
func (s *Service) steps(project, sum string, e Edit) []Step {
	at := hashed(project, sum)
	out := []Step{{Kind: StepImport, Key: at}}
	add := func(kind, arg string, n float64) {
		at = hashed(at, kind, arg, n)
		out = append(out, Step{Kind: kind, Key: at, Arg: arg, Number: n, Credits: s.Maker.StepCredits(kind)})
	}
	if e.Parts != "" {
		add(StepParts, e.Parts, 0)
	}
	if e.Fill {
		add(StepFill, "", 0)
	}
	if e.LowPoly != 0 {
		add(StepLowPoly, "", float64(e.LowPoly))
	}
	if e.Rig != "" {
		add(StepRig, e.Rig, 0)
	}
	body := at // no movement builds on another
	for _, m := range e.Moves {
		arg := m.Name
		if m.Text != "" {
			// The same words do for every character.
			key := hashed(project, StepMotion, m.Text, m.Seconds)
			out = append(out, Step{Kind: StepMotion, Key: key, Arg: m.Text, Number: m.Seconds, Credits: s.Maker.StepCredits(StepMotion)})
			arg = key
		}
		at = body
		add(StepMove, arg, 0)
	}
	return out
}

// known gives each step its order. What an earlier edit has paid for, or has
// under way, is used once more if it is not too old and was made from the very
// thing this edit has at that point: a movement belongs to one skeleton, not to
// any that was ever made for the same model. Everything else gets an order of
// its own, named after salt; fresh takes nothing from before. The upload counts
// for nothing here: it is free, and the key of every step tells the file.
func known(steps []Step, all []Model, now time.Time, salt string, fresh bool) {
	failed := map[string]bool{} // orders nothing will come of
	for _, m := range all {
		if i := slices.IndexFunc(m.Steps, func(st Step) bool { return st.Result == "" }); i >= 0 && m.State == Failed {
			failed[m.Steps[i].Order] = true
			// It may have failed because the upload is gone at the service.
			failed[m.Steps[0].Order] = true
		}
	}
	model, words := "", map[string]string{}
	for i := range steps {
		st := &steps[i]
		switch st.Kind {
		case StepImport, StepMotion:
		case StepMove:
			st.From = model + words[st.Arg]
		default:
			st.From = model
		}
		var best *Step
		for _, m := range all {
			for k, old := range m.Steps {
				if fresh || old.Key != st.Key || old.From != st.From || old.old(now) || failed[old.Order] ||
					old.Result == "" && m.State != Running && m.State != Starting {
					continue
				}
				if best == nil || old.At.After(best.At) || old.Order == best.Order && old.Result != "" {
					best = &m.Steps[k]
				}
			}
		}
		if best != nil {
			st.Order, st.At, st.Task, st.Result = best.Order, best.At, best.Task, best.Result
			st.Reused = best.Task != ""
		} else {
			st.Order, st.At = hashed(st.Key, salt), now
		}
		switch st.Kind {
		case StepMotion:
			words[st.Key] = st.Order
		case StepImport, StepMove:
		default:
			model = st.Order
		}
	}
}

// old: the service may have deleted what the step made.
func (st Step) old(now time.Time) bool { return now.Sub(st.At) > reuseFor }

// stepsPrice is what steps still cost, paid what was really made of them.
func stepsPrice(steps []Step) (n int) {
	for _, st := range steps {
		if !st.Reused {
			n += st.Credits
		}
	}
	return n
}

func paid(steps []Step) (n int) {
	for _, st := range steps {
		if !st.Reused && st.Result != "" {
			n += st.Credits
		}
	}
	return n
}

// Motions lists the ready-made movements for a kind of skeleton.
func (s *Service) Motions(ctx context.Context, body string) (out []Motion, err error) {
	if !slices.Contains(Bodies, body) {
		return nil, fmt.Errorf("%w: the skeleton must be one of %s", core.ErrInvalid, strings.Join(Bodies, ", "))
	}
	err = s.with(ctx, func(token string) (err error) {
		out, err = s.Maker.Motions(ctx, token, body)
		return err
	})
	if err != nil && !errors.Is(err, ErrUnavailable) {
		err = fmt.Errorf("%w: %s: %w", ErrUnavailable, s.Maker.Name(), err)
	}
	return out, err
}

// resolve puts the IDs of ready-made movements in place of their names, so
// that a wrong name costs nothing.
func (s *Service) resolve(ctx context.Context, e *Edit) error {
	e.Moves = slices.Clone(e.Moves)
	var all []Motion
	for i, m := range e.Moves {
		if m.Text != "" {
			continue
		}
		if all == nil {
			var err error
			if all, err = s.Motions(ctx, e.Rig); err != nil {
				return err
			}
		}
		id := ""
		var names []string
		for _, mo := range all {
			short := mo.ID[strings.LastIndex(mo.ID, ":")+1:]
			names = append(names, short)
			if m.Name == mo.ID || id == "" && (strings.EqualFold(m.Name, short) || strings.EqualFold(m.Name, mo.Title)) {
				id = mo.ID
			}
		}
		if id == "" {
			return fmt.Errorf("%w: there is no ready-made movement %q for a %s; there are: %s", core.ErrInvalid, m.Name, e.Rig, cmp.Or(clip(strings.Join(names, ", "), 1500), "none"))
		}
		if slices.ContainsFunc(e.Moves[:i], func(o Move) bool { return o.Name == id }) {
			return fmt.Errorf("%w: the movement %s is there twice", core.ErrInvalid, id)
		}
		e.Moves[i].Name = id
	}
	return nil
}

// StartEdit orders an edit of a GLB, or returns the one of the same order that
// is under way or done. Again pays for all of it anew.
func (s *Service) StartEdit(ctx context.Context, projectID, sessionID string, file io.ReadSeeker, e Edit, again bool) (Model, error) {
	if err := e.Check(); err != nil {
		return Model{}, err
	}
	h := sha256.New()
	size, err := io.Copy(h, file)
	if err != nil {
		return Model{}, err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if err := s.resolve(ctx, &e); err != nil {
		return Model{}, err // before anything is noted
	}
	w := want{order: hashed("edit", projectID, sum, fmt.Sprintf("%+v", e)), again: again, steps: s.steps(projectID, sum, e)}
	m, err := s.place(ctx, projectID, sessionID, w)
	if err != nil || m.Reused {
		return m, err
	}
	defer s.placed(m.ID)
	octx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Minute)
	defer cancel()
	// Only the upload happens here, which costs nothing. The steps are ordered
	// one after the other whenever somebody asks how it is going.
	err = s.with(octx, func(token string) (err error) {
		if _, err = file.Seek(0, io.SeekStart); err == nil {
			m.Task, err = s.Maker.StartEdit(octx, token, file, size, m.Steps)
		}
		return err
	})
	m.State = Running
	if err != nil {
		m.State, m.Message = Failed, err.Error()
	}
	if perr := s.put(ctx, m); perr != nil {
		return Model{}, perr
	}
	if errors.Is(err, ErrUnavailable) {
		return Model{}, err
	} else if err != nil {
		return Model{}, fmt.Errorf("%w: %s did not take the model, and nothing was paid: %w", ErrUnavailable, s.Maker.Name(), err)
	}
	slog.Info("model3d: edit ordered", "project", projectID, "session", sessionID, "id", m.ID, "credits", m.Credits)
	return m, nil
}
