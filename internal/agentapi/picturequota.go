package agentapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agent"
	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
)

// Pictures have a quota of their own, which no CLI reports: it is known only
// from refusals. One is remembered on the account until its reset. Another
// account is never taken because of a refusal: Google's staff call that
// rotating accounts to get past limits, and the owner wants to be asked
// (D149). So the refusal goes back with the accounts that are left, `galactus
// imagine` asks the user, and only their answer opens the next one. The answer
// holds for the session as long as the refusal.

// myAccounts are the accounts of a kind that the session's user and its
// project may use and that are switched on.
func (ss *session) myAccounts(ctx context.Context, kind core.AgentKind) ([]core.Account, error) {
	if ss.srv.deps.Accounts == nil {
		return nil, nil
	}
	all, err := ss.srv.deps.Accounts.List(ctx)
	if err != nil {
		return nil, err
	}
	project, err := ss.srv.deps.Projects.Get(ctx, ss.s.ProjectID)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(all), func(a core.Account) bool {
		return a.Provider != kind || a.Disabled || !project.AllowsAccount(a.ID) || !ss.mayUse(ctx, core.KindAccount, a.ID)
	}), nil
}

// pictureAccounts are those pictures can be made on, Google's first.
func (ss *session) pictureAccounts(ctx context.Context) ([]core.Account, error) {
	google, err := ss.myAccounts(ctx, core.AgentAntigravity)
	if err != nil {
		return nil, err
	}
	openai, err := ss.myAccounts(ctx, core.AgentCodex)
	return slices.DeleteFunc(append(google, openai...), func(a core.Account) bool { return !a.MakesPictures() }), err
}

// pictureAgent makes the pictures when nobody chose: Antigravity, or Codex
// where no Google account could. A Google account that is refused or at its
// limit is no reason to change by itself: the user is asked, or it is waited.
func pictureAgent(as []core.Account) core.AgentKind {
	can := func(kind core.AgentKind) bool {
		return slices.ContainsFunc(as, func(a core.Account) bool { return a.Provider == kind && !a.NeedsLogin })
	}
	if !can(core.AgentAntigravity) && can(core.AgentCodex) {
		return core.AgentCodex
	}
	return core.AgentAntigravity
}

// accountLabel is what pictureChoices calls the account id.
func accountLabel(as []core.Account, id string) string {
	if i := slices.IndexFunc(as, func(a core.Account) bool { return a.ID == id }); i >= 0 {
		return pictureChoices(as)[i]
	}
	return id
}

// pictureChoices names the accounts for people: labels, with a number where
// two are the same, in the order of as.
func pictureChoices(as []core.Account) []string {
	out := make([]string, len(as))
	for i, a := range as {
		name := strings.Join(strings.Fields(a.Label), " ")
		if name == "" {
			name = a.ID
		}
		if r := []rune(name); len(r) > wire.MaxOptionLabel-15 {
			name = string(r[:wire.MaxOptionLabel-15])
		}
		if a.Provider == core.AgentCodex {
			name += " (Codex)"
		}
		out[i] = name
		for n := 2; slices.Contains(out[:i], out[i]); n++ {
			out[i] = fmt.Sprintf("%s (%d)", name, n)
		}
	}
	return out
}

// chosenAccount is the account the user picked in the answer to a question of
// this session. The answer is the only way to another account.
func (ss *session) chosenAccount(ctx context.Context, questionID string, as []core.Account) (string, error) {
	q, err := ss.srv.deps.Inbox.Get(ctx, questionID)
	if err != nil || !ss.lineage[q.SessionID] {
		return "", fmt.Errorf("%w: no question %s from this session (see galactus questions)", core.ErrNotFound, questionID)
	}
	if !q.Answered {
		return "", fmt.Errorf("%w: the user has not answered question %s yet", core.ErrConflict, questionID)
	}
	ss.answerRead(ctx, q)
	if id, _ := readPictureAnswer(q, as); id != "" {
		return id, nil
	}
	return "", fmt.Errorf("%w: the user picked no account in question %s but answered: %s", core.ErrForbidden, questionID, strings.TrimSpace(q.Answer))
}

// Words of an answer typed instead of tapped, in the languages it is most
// likely in.
var (
	yesWords    = strings.Fields("yes y yep yeah ja jo ok okay sure please bitte go ahead on do it")
	takeWords   = append(strings.Fields("take use pick choose try with the account nimm nehme verwende benutze benutz mit dem das den konto weiter mach"), yesWords...)
	noWords     = strings.Fields("no n nope nah nein nö thanks danke stop without ohne")
	answerWords = regexp.MustCompile(`[\p{L}\p{N}']+`)
)

// readPictureAnswer finds out what an answer means: an offered account, a no,
// or neither. An account is opened only for a clear yes to it.
func readPictureAnswer(q core.Question, as []core.Account) (accountID string, no bool) {
	answer := strings.TrimSpace(q.Answer)
	if !q.Answered {
		return "", false
	}
	if strings.EqualFold(answer, wire.PicturesWithout) {
		return "", true
	}
	offered := map[string]string{} // label: ID
	for i, name := range pictureChoices(as) {
		if !slices.Contains(q.Options, name) {
			continue
		}
		if answer == name {
			return as[i].ID, false
		}
		offered[name] = as[i].ID
	}
	words := func(s string) []string {
		return answerWords.FindAllString(strings.ToLower(strings.ReplaceAll(s, "’", "'")), -1)
	}
	said := words(answer)
	only := func(ws, of []string) bool {
		return !slices.ContainsFunc(ws, func(w string) bool { return !slices.Contains(of, w) })
	}
	if len(said) > 0 && only(said, noWords) {
		return "", true
	}
	// Longer names first, so that "Main (2)" is not taken for "Main".
	names := slices.SortedFunc(maps.Keys(offered), func(a, b string) int {
		return cmp.Or(len(b)-len(a), strings.Compare(a, b))
	})
	rest, found := " "+strings.Join(said, " ")+" ", ""
	for _, name := range names {
		w := " " + strings.Join(words(name), " ") + " "
		if strings.TrimSpace(w) == "" || !strings.Contains(rest, w) {
			continue
		}
		if found != "" {
			return "", false
		}
		found, rest = name, strings.ReplaceAll(rest, w, " | ")
	}
	if strings.Contains(answer, "?") {
		return "", false
	}
	// "leave Work alone" names Work too: every other word must be consent.
	if found != "" {
		if only(strings.Fields(strings.ReplaceAll(rest, "|", " ")), takeWords) {
			return offered[found], false
		}
		return "", false
	}
	// A yes is clear when one account was offered, whether or not it is
	// still there.
	if len(q.Options) == 2 && len(names) == 1 && len(said) > 0 && only(said, yesWords) {
		return offered[names[0]], false
	}
	return "", false
}

// askAgain is added to the question when the first answer was not clear.
const askAgain = " Your answer was not clear to Galactus: please tap one."

// pictureStop is until when the account makes no pictures, and whether that is
// only a guess, or its usage limit instead of a refusal of pictures.
func pictureStop(a core.Account, now time.Time) (until time.Time, guess, limited bool) {
	if a.Usage.PicturesUntil.After(now) {
		return a.Usage.PicturesUntil, a.Usage.PicturesGuess, false
	}
	if blocked, until := a.Spendable(now).Blocked(now); blocked {
		return until, false, true
	}
	return time.Time{}, false, false
}

// pictureQuestion is what the user is asked about an account that makes none.
// It is the same as long as that lasts, and another for the next time.
func pictureQuestion(a core.Account, label string, now time.Time) string {
	maker := wire.PictureMaker(string(a.Provider))
	at := func(t time.Time) string { return t.UTC().Format("2 Jan 15:04 MST") }
	until, guess, limited := pictureStop(a, now)
	text := fmt.Sprintf("%s makes no more pictures on %q until %s.", maker, label, at(until))
	switch {
	case limited && until.IsZero():
		text = fmt.Sprintf("The %s account %q is at its usage limit, so it makes no pictures now.", maker, label)
	case limited: // read anew all the time, and not to the second
		text = fmt.Sprintf("The %s account %q is at its usage limit until about %s and makes no pictures before.", maker, label, at(until.Round(10*time.Minute)))
	case guess:
		text = fmt.Sprintf("%s refused more pictures on %q (%s) and did not say when it makes some again.", maker, label, at(until.Add(-wire.PictureGuess)))
	}
	return text + " Go on with another account?"
}

// allLimited is the account of the kind that can work first, if every one that
// is signed in is at its usage limit and another kind has one for pictures.
func allLimited(as []core.Account, kind core.AgentKind, now time.Time) (first core.Account, ok bool) {
	var from time.Time
	other := false
	for _, a := range as {
		if a.NeedsLogin {
			continue
		}
		blocked, until := a.Spendable(now).Blocked(now)
		if a.Provider != kind {
			other = other || !blocked && !a.Usage.PicturesUntil.After(now)
			continue
		}
		if !blocked {
			return core.Account{}, false
		}
		if first.ID == "" || !until.IsZero() && (from.IsZero() || until.Before(from)) {
			first, from = a, until
		}
	}
	return first, first.ID != "" && other
}

// picturesLimited is what goes back when every account of the kind turns out to
// be at its usage limit and another kind could make the pictures. It reads the
// accounts anew: a start and a run find out about limits.
func (ss *session) picturesLimited(ctx context.Context, kind core.AgentKind) (wire.DelegateResult, bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	as, err := ss.pictureAccounts(ctx)
	if err != nil {
		slog.Warn("agentapi: listing the accounts for pictures", "err", err)
		return wire.DelegateResult{}, false
	}
	a, ok := allLimited(as, kind, time.Now())
	if !ok {
		return wire.DelegateResult{}, false
	}
	return wire.DelegateResult{Agent: string(kind), Account: accountLabel(as, a.ID), Refused: ss.pictureRefusal(ctx, a, "")}, true
}

// askedPictures is the last question of this session about one of the
// accounts that make no pictures now, and that account.
func (ss *session) askedPictures(ctx context.Context, refused []core.Account, as []core.Account) (last core.Question, about core.Account, err error) {
	now := time.Now()
	texts := map[string]core.Account{}
	for _, a := range refused {
		stopped := a.Usage.PicturesUntil.After(now)
		if !stopped { // one at its limit counts when no other of its kind can work
			first, ok := allLimited(as, a.Provider, now)
			stopped = ok && first.ID == a.ID
		}
		if stopped {
			text := pictureQuestion(a, accountLabel(as, a.ID), now)
			texts[text], texts[text+askAgain] = a, a
		}
	}
	if len(texts) == 0 {
		return last, about, nil
	}
	all, err := ss.srv.deps.Inbox.Asked(ctx, ss.s.ProjectID)
	if err != nil {
		return last, about, err
	}
	for _, q := range all {
		if a, ok := texts[q.Text]; ok && ss.lineage[q.SessionID] && (last.ID == "" || q.AskedAt.After(last.AskedAt)) {
			last, about = q, a
		}
	}
	if last.Answered {
		ss.answerRead(ctx, last)
	}
	return last, about, nil
}

// pictureRefusal is what goes back when the account has no pictures left or is
// at its usage limit.
func (ss *session) pictureRefusal(ctx context.Context, refused core.Account, message string) *wire.PictureRefusal {
	// The run may have ended because its time was up.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	now := time.Now()
	out := &wire.PictureRefusal{Message: message}
	out.Until, out.Guess, out.Limited = pictureStop(refused, now)
	as, err := ss.pictureAccounts(ctx)
	if err != nil {
		slog.Warn("agentapi: listing the accounts for pictures", "err", err)
		return out
	}
	out.Question = pictureQuestion(refused, accountLabel(as, refused.ID), now)
	if q, _, err := ss.askedPictures(ctx, []core.Account{refused}, as); err != nil {
		slog.Warn("agentapi: looking for a question about pictures", "err", err)
	} else if id, no := readPictureAnswer(q, as); q.Answered && id == "" && !no && !strings.HasSuffix(q.Text, askAgain) {
		out.Question += askAgain
	} else {
		out.QuestionID, out.Answer = q.ID, strings.TrimSpace(q.Answer)
		if id != "" {
			out.Picked = accountLabel(as, id)
		}
	}
	for i, name := range pictureChoices(as) {
		a := as[i]
		p := wire.PictureAccount{Account: name, Plan: a.Info.Plan}
		blocked, until := a.Spendable(now).Blocked(now)
		switch {
		case a.ID == refused.ID:
			p.State, p.Until, p.Guess = wire.PicturesRefused, out.Until, out.Guess
			if out.Limited {
				p.State = wire.PicturesLimited
			}
		case a.NeedsLogin:
			p.State = wire.PicturesNeedLogin
		case a.Usage.PicturesUntil.After(now):
			p.State, p.Until, p.Guess = wire.PicturesRefused, a.Usage.PicturesUntil, a.Usage.PicturesGuess
		case blocked:
			p.State, p.Until = wire.PicturesLimited, until
		default:
			p.State = wire.PicturesOpen
		}
		out.Accounts = append(out.Accounts, p)
	}
	return out
}

// recordPictures keeps what a run for pictures showed about the account's
// quota: a refusal, or that it makes pictures again.
func (ss *session) recordPictures(ctx context.Context, a core.Account, limit *agent.Limit, made bool) core.Account {
	now := time.Now()
	u := core.Usage{WindowPercent: -1, WeeklyPercent: -1, UpdatedAt: a.Usage.UpdatedAt}
	switch {
	case limit != nil && limit.Until.After(now):
		u.PicturesUntil = limit.Until
	case limit != nil:
		u.PicturesUntil, u.PicturesGuess = now.Add(wire.PictureGuess), true
	case made && a.Usage.PicturesUntil.After(now):
		u.PicturesUntil = now
	default:
		return a
	}
	if err := ss.srv.deps.Accounts.ReportUsage(context.WithoutCancel(ctx), a.ID, u); err != nil {
		slog.Warn("agentapi: recording an account's quota for pictures", "account", a.ID, "err", err)
	}
	a.Usage.PicturesUntil, a.Usage.PicturesGuess = u.PicturesUntil, u.PicturesGuess
	return a
}

// picturesFrom is when the first of the accounts can make pictures again, zero
// if one can now or nobody knows.
func (ss *session) picturesFrom(ctx context.Context, kind core.AgentKind) time.Time {
	// The run may have ended because its time was up.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	as, err := ss.pictureAccounts(ctx)
	as = slices.DeleteFunc(as, func(a core.Account) bool { return a.Provider != kind })
	if err != nil {
		slog.Warn("agentapi: listing the accounts for pictures", "err", err)
		return time.Time{}
	}
	now := time.Now()
	var first time.Time
	for _, a := range as {
		if a.NeedsLogin {
			continue
		}
		from := a.Usage.PicturesUntil
		if blocked, until := a.Spendable(now).Blocked(now); blocked && until.After(from) {
			from = until
		}
		if !from.After(now) {
			return time.Time{}
		}
		if first.IsZero() || from.Before(first) {
			first = from
		}
	}
	return first
}

// pictureWatch collects from a delegate's events whether its image tool was
// refused and whether it made a picture. Only what the image tool said counts,
// itself or repeated by the agent behind wire.PictureErrorMark.
type pictureWatch struct {
	limit *agent.Limit
	made  bool
	count int             // pictures made
	image map[string]bool // running calls of the image tool
}

func (p *pictureWatch) see(e core.Event) {
	var d struct {
		ID      string          `json:"id"`
		Name    string          `json:"name"`
		Text    string          `json:"text"`
		Output  json.RawMessage `json:"output"`
		IsError bool            `json:"is_error"`
	}
	if json.Unmarshal(e.Data, &d) != nil {
		return
	}
	text := ""
	switch e.Kind {
	case core.EventToolUse:
		if strings.Contains(strings.ToLower(d.Name), "image") {
			if p.image == nil {
				p.image = map[string]bool{}
			}
			p.image[d.ID] = true
		}
		return
	case core.EventToolResult:
		if !p.image[d.ID] {
			return
		}
		if !d.IsError {
			p.count++
			p.made, p.limit = true, nil // whatever was refused before works again
			return
		}
		if json.Unmarshal(d.Output, &text) != nil {
			text = string(d.Output)
		}
	case core.EventAssistant:
		_, said, ok := strings.Cut(d.Text, wire.PictureErrorMark)
		if !ok {
			return
		}
		text, _, _ = strings.Cut(strings.TrimSpace(said), "\n\n")
	default:
		return
	}
	if l := agent.PictureLimit(text, time.Now()); l != nil && (p.limit == nil || p.limit.Until.IsZero()) {
		p.limit = l
	}
}

// refusedAccount is the account of a PicturesRefusedError.
func refusedAccount(err error) (core.Account, bool) {
	var refused *core.PicturesRefusedError
	if errors.As(err, &refused) {
		return refused.Account, true
	}
	return core.Account{}, false
}
