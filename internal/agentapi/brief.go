package agentapi

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/usageprobe"
)

// Checked (Delegates; *session.Manager has it) is what `galactus brief` and
// `galactus check` need: internal/session/work.go has the rules. Without it
// neither is asked for.
type Checked interface {
	FileBrief(ctx context.Context, sessionID string, b core.Brief, same bool) error
	CurrentBrief(ctx context.Context, sessionID string) (b *core.Brief, current bool, err error)
	// MayDeliver returns what to call once the work is delivered.
	MayDeliver(ctx context.Context, sessionID, despite string) (delivered func(context.Context), err error)
	PrepareCheck(ctx context.Context, sessionID string) (core.WorkCheck, error)
	CheckDone(ctx context.Context, sessionID string, c core.WorkCheck, answer string, failed error) (core.WorkVerdict, error)
}

const (
	checkTimeout   = 30 * time.Minute
	maxCheckWait   = 25 * time.Minute
	maxBriefText   = 600 // characters of one entry
	maxBriefOfKind = 6
)

func (ss *session) checked() Checked {
	ss.srv.mu.Lock()
	defer ss.srv.mu.Unlock()
	c, _ := ss.srv.delegates.(Checked)
	return c
}

// mayDeliver returns nil after it refused, else what to call once the work is
// delivered.
func (ss *session) mayDeliver(w http.ResponseWriter, r *http.Request, despite string) (delivered func()) {
	c := ss.checked()
	if c == nil {
		return func() {}
	}
	done, err := c.MayDeliver(r.Context(), ss.s.ID, despite)
	if err != nil {
		writeCoreErr(w, err)
		return nil
	}
	// It is delivered, whether the agent still waits for the answer or not.
	return func() { done(context.WithoutCancel(r.Context())) }
}

// briefProblem says what a brief lacks, "" if nothing.
func briefProblem(b core.Brief) string {
	lists := []struct {
		flag   string
		texts  []string
		needed bool
		why    string
	}{
		{"expects", b.Expects, true, "what the user takes for granted without saying it"},
		{"annoys", b.Annoys, true, "what would annoy them"},
		{"example", b.Examples, true, "a case from their real situation and the result a reasonable person expects, among them an awkward one"},
		{"assume", b.Assumptions, false, ""},
		{"deviation", b.Deviations, false, ""},
	}
	if strings.TrimSpace(b.Goal) == "" {
		return "a brief needs the goal: what the user wants to achieve"
	}
	if len([]rune(b.Goal)) > maxBriefText {
		return fmt.Sprintf("the goal is longer than %d characters: one or two sentences", maxBriefText)
	}
	for _, l := range lists {
		if l.needed && !b.Small && len(l.texts) == 0 {
			return fmt.Sprintf("--%s is missing: %s (a tiny change needs only --small)", l.flag, l.why)
		}
		if len(l.texts) > maxBriefOfKind {
			return fmt.Sprintf("at most %d times --%s: keep to what matters", maxBriefOfKind, l.flag)
		}
		for _, t := range l.texts {
			if strings.TrimSpace(t) == "" || len([]rune(t)) > maxBriefText {
				return fmt.Sprintf("every --%s has 1 to %d characters", l.flag, maxBriefText)
			}
		}
	}
	return ""
}

func (ss *session) handleBrief(w http.ResponseWriter, r *http.Request) {
	var req wire.BriefRequest
	if !decodeBody(w, r, &req) {
		return
	}
	c := ss.checked()
	if c == nil {
		writeUnavailable(w, "briefs are not available on this control plane; go on without")
		return
	}
	if !req.Same {
		if p := briefProblem(req.Brief); p != "" {
			writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, p)
			return
		}
	}
	if err := c.FileBrief(r.Context(), ss.s.ID, req.Brief, req.Same); err != nil {
		writeCoreErr(w, err)
		return
	}
	writeJSON(w, struct{}{})
}

// handleSituation answers what the user really has, for examples. Accounts go
// without their names, and only those the session's user may use.
func (ss *session) handleSituation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	out := wire.Situation{Accounts: []wire.AccountView{}, Machines: []wire.SituationNode{}, Clusters: map[string]int{}}
	if c := ss.checked(); c != nil {
		var err error
		if out.Brief, out.Current, err = c.CurrentBrief(ctx, ss.s.ID); err != nil {
			writeCoreErr(w, err)
			return
		}
	}
	project, err := ss.srv.deps.Projects.Get(ctx, ss.s.ProjectID)
	if err != nil {
		writeCoreErr(w, err)
		return
	}
	// What cannot be read is left out: examples can do without.
	if ss.srv.deps.Accounts != nil {
		accounts, _ := ss.srv.deps.Accounts.List(ctx)
		for _, a := range accounts {
			if project.AllowsAccount(a.ID) && ss.mayUse(ctx, core.KindAccount, a.ID) {
				out.Accounts = append(out.Accounts, accountView(a, time.Now()))
			}
		}
	}
	nodes, _ := ss.nodes().List(ctx)
	for _, n := range nodes {
		v := nodeView(n)
		s := wire.SituationNode{Name: n.Name, State: "online", Platform: n.Capabilities.OS + "/" + n.Capabilities.Arch,
			Cores: v.EffectiveLimits.Cores, Memory: v.EffectiveLimits.MemoryBytes}
		switch why, short := unavailable(n, time.Now()), n.Short(0); {
		case !n.Online:
			s.State = "offline"
		case why != "":
			s.State = why
		case short != "":
			s.State = "short of " + short + ", takes no jobs"
		}
		out.Machines = append(out.Machines, s)
	}
	if d := ss.srv.deps.Deployments; d != nil {
		clusters, _ := d.Clusters(ctx)
		for _, c := range clusters {
			out.Clusters[c.Name] = len(c.Machines)
		}
	}
	writeJSON(w, out)
}

func accountView(a core.Account, now time.Time) wire.AccountView {
	v := wire.AccountView{Agent: a.Provider, Plan: a.Info.Plan, KeptFree: a.Headroom, Sessions: a.Usage.ActiveSessions}
	used := func(percent float64, resets time.Time, none bool) *float64 {
		if none {
			return nil
		}
		if !resets.IsZero() && !resets.After(now) {
			percent = 0
		}
		percent = math.Round(percent)
		return &percent
	}
	v.WindowUsed = used(a.Usage.WindowPercent, a.Usage.WindowResets, a.Usage.NoWindow)
	v.WeeklyUsed = used(a.Usage.WeeklyPercent, a.Usage.WeeklyResets, a.Usage.NoWeekly)
	if usageprobe.WindowRunning(a.Usage, now) {
		v.WindowResets = a.Usage.WindowResets
	}
	v.WindowStarted = a.Usage.WindowStarted
	usedUp := a.UsedUpModels(now)
	for _, l := range a.Usage.Models {
		m := wire.ModelView{Name: l.Name, WindowUsed: used(l.WindowPercent, l.WindowResets, l.NoWindow), WeeklyUsed: used(l.WeeklyPercent, l.WeeklyResets, l.NoWeekly)}
		if i := slices.IndexFunc(usedUp, l.Same); i >= 0 {
			m.Until = usedUp[i].LimitedUntil
		}
		v.Models = append(v.Models, m)
	}
	limited, _ := a.Usage.Blocked(now)
	switch {
	case a.Disabled:
		v.Unusable = "switched off"
	case a.NeedsLogin:
		v.Unusable = "needs a login"
	case limited:
		v.Unusable = strings.TrimSpace(a.MainQuota() + " at its limit")
	}
	return v
}

// ------------------------------------------------------------------- check

// checkRun is one check. It goes on when the agent's call is cut off (their
// shells end commands after some minutes); the next call waits for the same.
type checkRun struct {
	done    chan struct{}
	commit  string
	fetched bool // its result was given out; guarded by session.mu
	res     wire.CheckResult
	err     error
}

func (ss *session) handleCheck(w http.ResponseWriter, r *http.Request) {
	c := ss.checked()
	if c == nil {
		writeUnavailable(w, "checks are not available on this control plane; deliver without")
		return
	}
	wait, err := time.ParseDuration(r.URL.Query().Get("wait"))
	if err != nil || wait <= 0 || wait > maxCheckWait {
		writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, fmt.Sprintf("wait must be a duration up to %s", maxCheckWait))
		return
	}
	defer ss.enter()()
	ss.mu.Lock()
	run := ss.check
	ss.mu.Unlock()
	if run == nil || run.over() {
		plan, err := c.PrepareCheck(r.Context(), ss.s.ID)
		if err != nil {
			writeCoreErr(w, err)
			return
		}
		ss.mu.Lock()
		// A result nobody got yet is given out if it is about this commit.
		if ss.check == run && (run == nil || run.fetched || run.commit != plan.Commit || run.err != nil) {
			ss.check = &checkRun{done: make(chan struct{}), commit: plan.Commit}
			go ss.runCheck(ss.check, c, plan)
		}
		run = ss.check
		ss.mu.Unlock()
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-run.done:
	case <-timer.C:
		writeJSON(w, wire.CheckResult{Running: true, Advice: "The check is still running. Run `galactus check` again to wait for it."})
		return
	case <-r.Context().Done():
		return
	}
	ss.mu.Lock()
	run.fetched = true
	ss.mu.Unlock()
	if run.err != nil {
		writeCoreErr(w, run.err)
		return
	}
	writeJSON(w, run.res)
}

func (c *checkRun) over() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (ss *session) runCheck(run *checkRun, c Checked, plan core.WorkCheck) {
	defer close(run.done)
	ctx, cancel := context.WithTimeout(ss.ctx, checkTimeout)
	defer cancel()
	text, err := ss.askChecker(ctx, plan)
	if ss.ctx.Err() != nil {
		run.err = ss.ctx.Err() // the session is closing: this says nothing about the work
		return
	}
	if errors.Is(err, core.ErrRestarting) {
		run.err = err // no word about the work either
		return
	}
	v, err := c.CheckDone(ss.ctx, ss.s.ID, plan, text, err)
	run.res, run.err = wire.CheckResult{Verdict: v, Advice: v.Advice()}, err
}

// askChecker has the work checked by a new session of the same agent, or of
// another one when that has no account free.
func (ss *session) askChecker(ctx context.Context, plan core.WorkCheck) (string, error) {
	ss.srv.mu.Lock()
	d := ss.srv.delegates
	ss.srv.mu.Unlock()
	kinds := []core.AgentKind{plan.Agent}
	for _, k := range []core.AgentKind{core.AgentClaude, core.AgentCodex} {
		if !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	var failed error
	for i, kind := range kinds {
		in := core.StartSession{ProjectID: ss.s.ProjectID, Agent: kind, Title: delegateTitlePrefix + " check of the work", Prompt: plan.Prompt}
		if i == 0 {
			in.Model, in.Effort = plan.Model, plan.Effort
		}
		child, err := d.StartDelegate(ctx, ss.s.ID, in)
		text := ""
		if err == nil {
			text, err = waitDelegate(ctx, d, child.ID, nil)
		}
		if child.ID != "" {
			cctx, done := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			_ = d.Close(cctx, child.ID)
			done()
		}
		if err == nil {
			return text, nil
		}
		failed = errors.Join(failed, fmt.Errorf("%s: %w", kind, err))
		if ctx.Err() != nil {
			break
		}
	}
	return "", failed
}
