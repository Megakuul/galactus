package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
// (D135). So the refusal goes back with the accounts that are left, `galactus
// imagine` asks the user, and only their answer opens the next one.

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
		if r := []rune(name); len(r) > wire.MaxOptionLabel-5 {
			name = string(r[:wire.MaxOptionLabel-5])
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
	answer := strings.TrimSpace(q.Answer)
	for i, name := range pictureChoices(as) {
		if answer == name && slices.Contains(q.Options, name) {
			return as[i].ID, nil
		}
	}
	return "", fmt.Errorf("%w: the user picked no account in question %s but answered: %s", core.ErrForbidden, questionID, answer)
}

// pictureRefusal is what goes back when the account has no pictures left.
func (ss *session) pictureRefusal(ctx context.Context, refused core.Account, message string) *wire.PictureRefusal {
	out := &wire.PictureRefusal{Until: refused.Usage.PicturesUntil, Guess: refused.Usage.PicturesGuess, Message: message}
	as, err := ss.myAccounts(ctx, refused.Provider)
	if err != nil {
		slog.Warn("agentapi: listing the accounts for pictures", "err", err)
		return out
	}
	now := time.Now()
	for i, name := range pictureChoices(as) {
		a := as[i]
		p := wire.PictureAccount{Account: name, Plan: a.Info.Plan}
		blocked, until := a.Spendable(now).Blocked(now)
		switch {
		case a.ID == refused.ID:
			p.State, p.Until, p.Guess = wire.PicturesRefused, refused.Usage.PicturesUntil, refused.Usage.PicturesGuess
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

// pictureWatch collects from a delegate's events whether its image tool was
// refused and whether it made a picture. Only what the image tool said counts,
// itself or repeated by the agent behind wire.PictureErrorMark.
type pictureWatch struct {
	limit *agent.Limit
	made  bool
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
