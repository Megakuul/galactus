// Package core holds the domain types and the interfaces through which the
// packages of galactusd talk to each other. Packages import core, never each
// other; cmd/galactusd wires the implementations together.
//
// Owners:
//
//	Store          internal/store
//	Projects       internal/project
//	Accounts       internal/accounts
//	Sessions       internal/session
//	Nodes          internal/nodes
//	Inbox          internal/inbox
//	Bus            internal/bus (in this scaffold)
package core

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/megakuul/galactus/internal/proto"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("conflict")
	// ErrNoCapacity: no enrolled node can ever satisfy the job's needs. Nodes
	// that fit but are offline, paused or busy make the job wait instead.
	// Returned as *NoCapacityError.
	ErrNoCapacity = errors.New("no node with the required capabilities is available")
	// ErrRestarting: galactusd is going down. What was asked for was not
	// done, or goes on by itself once it is back; whoever asked asks again.
	ErrRestarting = errors.New("Galactus is restarting")
	// ErrNoAccount: no enabled account with usage left for the provider.
	ErrNoAccount = errors.New("no account available")
	// ErrForbidden: the caller is not allowed to do this (e.g. a session
	// skipping the backup before a deployment).
	ErrForbidden = errors.New("forbidden")
	// ErrInvalid: the request itself is wrong (bad name, missing field).
	// Wrap it with a message the user can act on.
	ErrInvalid = errors.New("invalid")
	// ErrHostKeyChanged: a cluster machine presented a different SSH host
	// key than the pinned one. Only the user can re-pin, by adding it again.
	ErrHostKeyChanged = errors.New("host key changed")
)

// AgentKind names a coding agent CLI and with it the model provider.
type AgentKind string

const (
	AgentClaude AgentKind = "claude"
	AgentCodex  AgentKind = "codex"
	AgentGemini AgentKind = "gemini"
	// AgentAntigravity is Google's Antigravity CLI (agy), the successor of
	// Gemini CLI for personal subscriptions.
	AgentAntigravity AgentKind = "antigravity"
)

// Name is the agent's name as people write it.
func (k AgentKind) Name() string {
	switch k {
	case AgentClaude:
		return "Claude"
	case AgentCodex:
		return "Codex"
	case AgentAntigravity:
		return "Antigravity"
	case AgentGemini:
		return "Gemini"
	}
	return string(k)
}

// ---------------------------------------------------------------- projects

type Project struct {
	ID   string `json:"id"`
	Slug string `json:"slug"` // directory name, [a-z0-9-]
	Name string `json:"name"`
	// GitHubRepo is "owner/name". Empty until the project is linked.
	GitHubRepo    string    `json:"github_repo"`
	DefaultBranch string    `json:"default_branch"`
	DefaultAgent  AgentKind `json:"default_agent"`
	// AccountID pins the project to a subscription. Empty means the pool picks.
	AccountID string    `json:"account_id"`
	CreatedAt time.Time `json:"created_at"`
	Archived  bool      `json:"archived"`
	// AITraces says whether the repository may show that agents worked on
	// it: "hidden" (default: no agent attribution in commits or pull
	// requests, agent tool folders and instruction files stay out of git) or
	// "visible" (commits name Galactus as co-author, pull requests say so,
	// and folders such as .claude or .codex may be committed).
	AITraces string `json:"ai_traces"`
	// Audience is the ID of the audience profile the code is written for
	// (see AudienceProfile), e.g. "developers" or "agents". Empty: "balanced".
	Audience string `json:"audience"`
	// Delivery says how a session's finished work reaches the repository:
	// DeliveryPush (default: a fast-forward of the default branch) or
	// DeliveryPullRequest (a pull request per session). Empty: push.
	Delivery string `json:"delivery"`
	// AutoPush: what a session commits goes to its branch on GitHub after
	// each turn. AutoPushOn (also when empty) or AutoPushOff.
	AutoPush string `json:"auto_push"`
	// StandIn: whose accounts do the work Galactus starts by itself (ideas,
	// the check of stopped sessions) where the provider of the project's
	// agent does not let its CLI work unattended. StandInAuto (also when
	// empty: whichever account has the most to spare), "claude", "codex" or
	// StandInOff.
	StandIn string `json:"stand_in"`
	// Isolated: only Accounts may work on the project, whoever starts the
	// work and however it is started. Otherwise Accounts means nothing.
	Isolated bool `json:"isolated"`
	// Accounts are the IDs of the accounts of an isolated project.
	Accounts []string `json:"accounts"`
}

// AllowsAccount reports whether the project may be worked on with the
// account.
func (p Project) AllowsAccount(id string) bool {
	return !p.Isolated || slices.Contains(p.Accounts, id)
}

// How finished work reaches a project's repository (Project.Delivery).
const (
	DeliveryPush        = "push"
	DeliveryPullRequest = "pull_request"
)

// Delivery is what delivering a session's work did (see Project.Delivery).
type Delivery struct {
	Mode string `json:"mode"`
	// Commit is the delivered commit: in push mode the new tip of the
	// default branch.
	Commit string `json:"commit,omitempty"`
	// Branch is where the work is now: the default branch in push mode, the
	// session branch in pull request mode.
	Branch string `json:"branch"`
	// PR is set in pull request mode.
	PR *PullRequest `json:"pr,omitempty"`
	// URL shows the result on GitHub (the commit or the pull request);
	// empty for a project without a GitHub repository.
	URL string `json:"url,omitempty"`
	// Unchanged is true when the default branch already contained the
	// session's work, so nothing was pushed.
	Unchanged bool `json:"unchanged,omitempty"`
}

// Delivered is the record and bus payload (TopicDelivery) of work that was
// pushed onto a project's default branch. Pull requests have their own
// (PullRequestOpened).
type Delivered struct {
	ProjectID   string    `json:"project_id"`
	SessionID   string    `json:"session_id"`
	Mode        string    `json:"mode"`
	Commit      string    `json:"commit"`
	Branch      string    `json:"branch"`
	Title       string    `json:"title"`
	URL         string    `json:"url,omitempty"`
	DeliveredAt time.Time `json:"delivered_at"`
}

// CodeState is a state the project's default branch was in.
type CodeState struct {
	Commit  string    `json:"commit"`
	Subject string    `json:"subject"`
	Author  string    `json:"author"`
	At      time.Time `json:"at"`
	// Delivered: Galactus delivered exactly this state. One without it may
	// be a step in between, which others' work of the time is missing from.
	Delivered bool `json:"delivered"`
}

// GoingBack is what going back to an earlier state would do. Nothing was
// done yet.
type GoingBack struct {
	To CodeState `json:"to"`
	// Tip is the default branch as it is now. GoBack wants it again, so that
	// nothing is undone that nobody has seen.
	Tip CodeState `json:"tip"`
	// Undone are the commits To does not have, newest first, at most 50 of Count.
	Undone []CodeState `json:"undone"`
	Count  int         `json:"count"`
	// Files is how many files change.
	Files int `json:"files"`
	// PullRequest: the project takes changes as pull requests, so this one
	// is one too.
	PullRequest bool `json:"pull_request"`
}

// Values of Project.AutoPush.
const (
	AutoPushOn  = "on"
	AutoPushOff = "off"
)

// Values of Project.StandIn besides the agents themselves.
const (
	StandInAuto = "auto"
	StandInOff  = "off"
)

// PushResult is what an automatic push did. All zero: there was nothing to
// push, or the project has it off.
type PushResult struct {
	Branch  string `json:"branch"`
	Commits int    `json:"commits"`
	// HeldBy is the open pull request that kept the commits from being
	// pushed, 0 if they were.
	HeldBy int `json:"held_by,omitempty"`
}

// Memory is the content of a project's memory files (docs/IDEA.md, ...).
type Memory struct {
	Idea         string `json:"idea"`
	Requirements string `json:"requirements"`
	Status       string `json:"status"`
	Decisions    string `json:"decisions"`
}

// MemoryFiles are the paths of Memory's fields, in their order.
var MemoryFiles = []string{"docs/IDEA.md", "docs/REQUIREMENTS.md", "docs/STATUS.md", "docs/DECISIONS.md"}

// Missing are the memory files the project does not have, or has empty.
func (m Memory) Missing() []string {
	var out []string
	for i, text := range []string{m.Idea, m.Requirements, m.Status, m.Decisions} {
		if strings.TrimSpace(text) == "" {
			out = append(out, MemoryFiles[i])
		}
	}
	return out
}

type memoryOnlyKey struct{}

// WithMemoryOnly has Projects.Deliver refuse, under ctx, work that does more
// than write memory files that were missing.
func WithMemoryOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, memoryOnlyKey{}, true)
}

// MemoryOnly reports whether ctx comes from WithMemoryOnly.
func MemoryOnly(ctx context.Context) bool { return ctx.Value(memoryOnlyKey{}) != nil }

type CreateProject struct {
	Name         string    `json:"name"`
	GitHubRepo   string    `json:"github_repo"`   // existing repo to clone, or empty
	CreateRemote bool      `json:"create_remote"` // create a private GitHub repo
	GitHubOwner  string    `json:"github_owner"`  // who gets the new repo; empty: the installation's owner
	DefaultAgent AgentKind `json:"default_agent"`
	AITraces     string    `json:"ai_traces"` // empty: hidden
	Audience     string    `json:"audience"`  // empty: balanced
	Delivery     string    `json:"delivery"`  // empty: push
	AutoPush     string    `json:"auto_push"` // empty: on
	StandIn      string    `json:"stand_in"`  // empty: auto
	Isolated     bool      `json:"isolated"`
	Accounts     []string  `json:"accounts"` // of an isolated project
}

// ProjectExport is what the file of an exported project has, and what it
// cannot have.
type ProjectExport struct {
	Ideas     int `json:"ideas"`     // those that are done included
	Questions int `json:"questions"` // unanswered ones
	// Sessions is how many there were. Their conversations stay behind.
	Sessions int `json:"sessions"`
	// Unsaved are open sessions with files nobody committed: these are not in
	// the file.
	Unsaved []UnsavedSession `json:"unsaved"`
	// Secrets are the names of those the user has to enter again, and Clusters
	// where the project runs. Neither moves.
	Secrets  []string `json:"secrets"`
	Clusters []string `json:"clusters"`
}

type UnsavedSession struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
	Files     int    `json:"files"`
	// Packed: its files are only in its archive, also what it committed.
	Packed bool `json:"packed,omitempty"`
}

// ImportProject says what a file cannot say about the new project.
type ImportProject struct {
	// Name replaces the one in the file.
	Name string
	// Link connects it to the GitHub repository it had.
	Link bool
	// Start lets the ideas start by themselves that could before. Otherwise
	// all are kept for later: the old Galactus may still work on them.
	Start bool
	// Accounts for a project only some may work on; those it had are unknown
	// here.
	Accounts []string
}

// ProjectImported is a project that was made from a file.
type ProjectImported struct {
	Project   Project `json:"project"`
	Ideas     int     `json:"ideas"`
	Questions int     `json:"questions"`
	// Notes are sentences about what is different here or left to do.
	Notes []string `json:"notes"`
}

// ProjectDeletion is what remains to be done after a project was deleted.
type ProjectDeletion struct {
	// OfflineNodes delete their copies when they connect again.
	OfflineNodes []string `json:"offline_nodes"`
}

type PullRequest struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	Branch string `json:"branch"`
	Title  string `json:"title"`
}

// Projects owns the project directories, git and GitHub. It is the only code
// that touches the GitHub credential.
type Projects interface {
	Create(ctx context.Context, in CreateProject) (Project, error)
	Get(ctx context.Context, id string) (Project, error)
	List(ctx context.Context) ([]Project, error)
	Archive(ctx context.Context, id string) error

	// Checkout returns the path of the working tree a session uses, creating
	// it (a standalone clone on its own branch, self-contained so that a
	// sandbox mounts only dir) if needed. sessionID is Session.Checkout(),
	// here and in the methods below. The branch is never
	// the default branch.
	Checkout(ctx context.Context, projectID, sessionID string) (dir, branch string, err error)
	// ReleaseCheckout removes a session's working tree after its branch is pushed.
	ReleaseCheckout(ctx context.Context, projectID, sessionID string) error

	// WriteInstructions composes the three instruction layers (Galactus
	// rules, global config, project) into the files the agent CLI reads
	// (CLAUDE.md / AGENTS.md / GEMINI.md) inside dir.
	WriteInstructions(ctx context.Context, projectID, dir string, agent AgentKind) error

	Memory(ctx context.Context, projectID string) (Memory, error)

	// Push pushes the session branch. It refuses the default branch.
	Push(ctx context.Context, projectID, sessionID string) error
	// OpenPR pushes and opens (or updates) a pull request for the session
	// branch, records it, and publishes TopicPullRequest. No other package
	// publishes that topic.
	OpenPR(ctx context.Context, projectID, sessionID, title, body string) (PullRequest, error)
	// PullRequests returns recorded pull requests, newest first. projectID ""
	// = all; limit <= 0 = 100.
	PullRequests(ctx context.Context, projectID string, limit int) ([]PullRequestOpened, error)
}

// ---------------------------------------------------------------- accounts

type Account struct {
	ID       string    `json:"id"`
	Provider AgentKind `json:"provider"`
	Label    string    `json:"label"`
	// ConfigDir is the CLI's config/credential home for this account
	// (e.g. used as CLAUDE_CONFIG_DIR / CODEX_HOME). One directory per account.
	ConfigDir string `json:"config_dir"`
	Disabled  bool   `json:"disabled"`
	// KeepWindow: start the next usage window as soon as the last one ended,
	// with one tiny request, so that its reset is not put off until somebody
	// needs the account. On at first where Galactus can do it (Claude, Codex).
	KeepWindow bool `json:"keep_window"`
	// Headroom is the part of every usage limit of the account, in percent,
	// that Galactus leaves to its owner: at 20 a limit counts as reached at
	// 80 % used. 0 to MaxHeadroom.
	Headroom int `json:"headroom"`
	// SizeSet is the size of the plan as the user set it, in multiples of the
	// provider's smallest paid plan; 0 takes it from Info.Plan.
	SizeSet float64 `json:"size_set"`
	// Size is KnownSize, 0 if unknown. It is filled in by the pool.
	Size float64 `json:"size"`
	// NeedsLogin: the CLI found no usable login. The account is given no work
	// until a login has succeeded, which is the only thing that clears it.
	NeedsLogin bool  `json:"needs_login"`
	Usage      Usage `json:"usage"`
	// Info is what the account's CLI said about itself when it was last
	// asked: the plan, the CLI's version and the models it offers.
	Info AgentInfo `json:"info"`
}

// AgentInfo is what an agent CLI reports about itself for one account. It is
// read from the CLI (never typed in), so it is as exact as the CLI is: the
// model names are the values its --model option takes.
type AgentInfo struct {
	// Plan is the subscription as the CLI names it ("Claude Max", "pro").
	Plan string `json:"plan,omitempty"`
	// CLIVersion is the version of the CLI that answered.
	CLIVersion string `json:"cli_version,omitempty"`
	// Models are the models this login can use, in the CLI's own order.
	Models []Model `json:"models,omitempty"`
	// LoggedIn says whether the CLI had a usable login at CheckedAt.
	LoggedIn bool `json:"logged_in"`
	// CheckedAt is when the CLI was last asked; zero if never.
	CheckedAt time.Time `json:"checked_at"`
	// Error is why the last check told nothing (not signed in, the CLI
	// failed); empty after a check that worked.
	Error string `json:"error,omitempty"`
}

// Model is one model an agent CLI offers.
type Model struct {
	// ID is what the CLI's model option takes ("opus", "claude-fable-5-2",
	// "gpt-6.3-astra").
	ID string `json:"id"`
	// Name is the CLI's display name ("Fable 5.2").
	Name string `json:"name,omitempty"`
	// Resolved is the exact model an alias stands for right now
	// ("claude-opus-5-5" for "opus"); empty when ID is exact already.
	Resolved    string `json:"resolved,omitempty"`
	Description string `json:"description,omitempty"`
	// Efforts are the reasoning efforts the model takes, weakest first;
	// empty when it has no such setting.
	Efforts       []string `json:"efforts,omitempty"`
	DefaultEffort string   `json:"default_effort,omitempty"`
	// Default marks the model the CLI uses when none is named.
	Default bool `json:"default,omitempty"`
	// Legacy marks models the CLI lists apart from its current ones.
	Legacy bool `json:"legacy,omitempty"`
	// Features are further things the CLI says the model can do, in its
	// words made lower case ("fast mode", "image input").
	Features []string `json:"features,omitempty"`
}

// AgentCatalog is what one provider offers across the accounts in the pool.
type AgentCatalog struct {
	Agent AgentKind `json:"agent"`
	// Models is the union over the provider's accounts that are logged in
	// and not disabled, in the order of the account checked last.
	Models     []Model   `json:"models"`
	Plans      []string  `json:"plans,omitempty"`
	CLIVersion string    `json:"cli_version,omitempty"`
	CheckedAt  time.Time `json:"checked_at"`
}

// Catalog merges the accounts' reports into one catalogue per provider.
// Providers without any report are left out.
func Catalog(accounts []Account) map[AgentKind]AgentCatalog {
	out := map[AgentKind]AgentCatalog{}
	seen := map[AgentKind]map[string]bool{}
	// Newest report first, so that its order and wording win.
	sorted := append([]Account(nil), accounts...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Info.CheckedAt.After(sorted[j].Info.CheckedAt) })
	for _, a := range sorted {
		if a.Info.CheckedAt.IsZero() || len(a.Info.Models) == 0 {
			continue
		}
		c := out[a.Provider]
		if seen[a.Provider] == nil {
			seen[a.Provider] = map[string]bool{}
			c = AgentCatalog{Agent: a.Provider, CLIVersion: a.Info.CLIVersion, CheckedAt: a.Info.CheckedAt}
		}
		if a.Disabled && len(c.Models) > 0 {
			continue
		}
		for _, m := range a.Info.Models {
			if !seen[a.Provider][m.ID] {
				seen[a.Provider][m.ID] = true
				c.Models = append(c.Models, m)
			}
		}
		if a.Info.Plan != "" && !slices.Contains(c.Plans, a.Info.Plan) {
			c.Plans = append(c.Plans, a.Info.Plan)
		}
		out[a.Provider] = c
	}
	return out
}

// Usage is the last known subscription usage of an account.
type Usage struct {
	// Percent of the current rate-limit window used, 0-100; -1 if unknown.
	WindowPercent float64 `json:"window_percent"`
	// Percent of the weekly allowance used, 0-100; -1 if unknown.
	WeeklyPercent float64   `json:"weekly_percent"`
	WindowResets  time.Time `json:"window_resets"`
	WeeklyResets  time.Time `json:"weekly_resets"`
	// NoWindow and NoWeekly say that the plan has no such limit: a full
	// report of the account's limits came without it. The percentage is then
	// -1. A later percentage for that limit takes the mark back.
	NoWindow bool `json:"no_window,omitempty"`
	NoWeekly bool `json:"no_weekly,omitempty"`
	// LimitedUntil is set when the provider reported a hard limit.
	LimitedUntil time.Time `json:"limited_until"`
	// PicturesUntil is when the account can make pictures again after the
	// provider refused one for lack of quota. That quota is apart from the
	// one for text, so it never keeps the account from other work.
	PicturesUntil time.Time `json:"pictures_until,omitzero"`
	// PicturesGuess says that the provider named no time and PicturesUntil
	// is only when it is worth another try.
	PicturesGuess bool `json:"pictures_guess,omitempty"`
	// WindowStarted is when Galactus last started a window of the account
	// (Account.KeepWindow) that the provider then reported as running.
	WindowStarted time.Time `json:"window_started,omitzero"`
	// WindowNext is when Galactus starts the next one, if it holds it back so
	// that the accounts' windows do not all reset at once. It counts while it
	// is ahead and no window runs.
	WindowNext time.Time `json:"window_next,omitzero"`
	// WindowProblem is why the last start did not work, "" if it did.
	WindowProblem string `json:"window_problem,omitempty"`
	// LimitedAt is when that report came in; the pool fills it in.
	LimitedAt time.Time `json:"limited_at,omitzero"`
	// WorkedSince, only in a report: a turn that began then got its answers,
	// so a limit reported before it is over.
	WorkedSince time.Time `json:"-"`
	UpdatedAt   time.Time `json:"updated_at"`
	// ActiveSessions is filled in by the pool.
	ActiveSessions int `json:"active_sessions"`
	// WorkingSessions are those of them that use the account now
	// (Session.Working). Filled in by the pool.
	WorkingSessions int `json:"working_sessions"`
	// Models are the limits of single models, apart from the numbers above.
	// Account.For counts them in for one model.
	Models []ModelLimit `json:"models,omitempty"`
	// ModelsKnown, only in a report: Models is all there is, so what is
	// missing there is a limit the plan does not have.
	ModelsKnown bool `json:"-"`
	// WorkedModel, with WorkedSince: the model that got the answers.
	WorkedModel string `json:"-"`
}

// Blocked reports whether an account with this usage cannot take work at now
// and, if so, when it can again: once every blocker has lifted, so the latest
// of them.
//
// A period at 100% blocks only while its reset time is known and ahead. With
// no reset time the block could never age out, and since no session would run
// on the account no new report would arrive to clear it; such an account
// stays usable as a last resort, and a real hard limit is what LimitedUntil
// is for.
func (u Usage) Blocked(now time.Time) (bool, time.Time) {
	var until time.Time
	block := func(t time.Time) {
		if t.After(now) && t.After(until) {
			until = t
		}
	}
	block(u.LimitedUntil)
	if u.WindowPercent >= 100 {
		block(u.WindowResets)
	}
	if u.WeeklyPercent >= 100 {
		block(u.WeeklyResets)
	}
	return !until.IsZero(), until
}

// MaxHeadroom is the most an account may keep free; with more there would be
// nothing left to work with.
const MaxHeadroom = 90

// UnknownPercent is what a limit nothing is known about counts as used where
// accounts are compared.
const UnknownPercent = 50

// Spendable is the account's usage as Galactus has to see it: the headroom
// its owner keeps counts as used, so Blocked says when Galactus must stop and
// what is left is what it may use. A limit nothing is known about never
// blocks, whatever the headroom.
func (a Account) Spendable(now time.Time) Usage {
	u := a.Usage
	if a.Headroom <= 0 {
		return u
	}
	keep := func(pct *float64, resets *time.Time, none bool) {
		switch {
		case none:
			return
		case !resets.IsZero() && !resets.After(now): // a fresh period
			*pct, *resets = float64(a.Headroom), time.Time{}
		case *pct < 0:
			*pct = min(UnknownPercent+float64(a.Headroom), 99)
		default:
			*pct = min(*pct+float64(a.Headroom), 100)
		}
	}
	keep(&u.WindowPercent, &u.WindowResets, u.NoWindow)
	keep(&u.WeeklyPercent, &u.WeeklyResets, u.NoWeekly)
	return u
}

// HeadroomResets returns when the limits reset of which only the headroom is
// left (or less); empty while Galactus may use the account. Like in Blocked a
// limit counts only while its reset is known and ahead.
func (a Account) HeadroomResets(now time.Time) []time.Time {
	if a.Headroom <= 0 {
		return nil
	}
	var out []time.Time
	u := a.Spendable(now)
	if u.WindowPercent >= 100 && u.WindowResets.After(now) {
		out = append(out, u.WindowResets)
	}
	if u.WeeklyPercent >= 100 && u.WeeklyResets.After(now) {
		out = append(out, u.WeeklyResets)
	}
	return out
}

type Accounts interface {
	List(ctx context.Context) ([]Account, error)
	Get(ctx context.Context, id string) (Account, error)
	// Add registers an account and creates its config directory. The login
	// itself happens through a terminal session (Sessions.Login).
	Add(ctx context.Context, provider AgentKind, label string) (Account, error)
	Remove(ctx context.Context, id string) error
	SetDisabled(ctx context.Context, id string, disabled bool) error
	// SetKeepWindow turns Account.KeepWindow on or off.
	SetKeepWindow(ctx context.Context, id string, on bool) error
	// SetHeadroom sets Account.Headroom, 0 to MaxHeadroom.
	SetHeadroom(ctx context.Context, id string, percent int) error
	// SetSize sets Account.SizeSet, MinPlanSize to MaxPlanSize, or 0.
	SetSize(ctx context.Context, id string, size float64) error
	// SetNeedsLogin sets or clears Account.NeedsLogin. With tell, an account
	// that turns out to need a login is announced on TopicAccountLogin, once
	// until it has been logged in again.
	SetNeedsLogin(ctx context.Context, id string, needs, tell bool) error
	// Pick chooses the account of the provider to work on next, by what is
	// really left (ChooseAccount). One that is disabled, limited or needs a
	// login is never chosen. WithModel makes the limits of that model count. prefer, if non-empty and usable, wins.
	Pick(ctx context.Context, provider AgentKind, prefer string) (Picked, error)
	// ReportUsage merges: percentages of -1 and zero times keep the stored
	// value, so a caller that only knows LimitedUntil can send just that.
	// NoWindow and NoWeekly drop the stored value of a limit the plan does
	// not have (any more).
	ReportUsage(ctx context.Context, id string, u Usage) error
	// ReportInfo stores what the account's CLI said about itself, replacing
	// the earlier report. A report without models (a failed check) keeps the
	// models of the last one that had some.
	ReportInfo(ctx context.Context, id string, info AgentInfo) error
}

// ---------------------------------------------------------------- sessions

type SessionState string

const (
	SessionIdle    SessionState = "idle"    // waiting for the user's next message
	SessionRunning SessionState = "running" // the agent is working
	SessionWaiting SessionState = "waiting" // blocked on an inbox question
	SessionLimited SessionState = "limited" // the account hit its usage limit
	SessionPaused  SessionState = "paused"  // stopped by the user until they resume it
	SessionFailed  SessionState = "failed"
	SessionClosed  SessionState = "closed"
)

type Session struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	AccountID string `json:"account_id"`
	// AccountWhy says why the session is on this account ("most left"), empty
	// for sessions from before it was recorded.
	AccountWhy string       `json:"account_why,omitempty"`
	Agent      AgentKind    `json:"agent"`
	Title      string       `json:"title"`
	State      SessionState `json:"state"`
	Branch     string       `json:"branch"`
	// AgentRef is the CLI's own session/thread ID, used to resume.
	AgentRef string `json:"agent_ref"`
	// HandoffFrom is the session this one continues after a subscription handoff.
	HandoffFrom string    `json:"handoff_from"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	// CheckoutID is the session whose working tree and branch this session
	// uses. It differs from ID after a handoff. Empty means ID; use Checkout().
	CheckoutID string `json:"checkout_id"`
	// LimitedUntil is when the usage limit lifts, while State is limited.
	LimitedUntil time.Time `json:"limited_until"`
	Model        string    `json:"model"`
	Effort       string    `json:"effort"`
	// QueuedMessages is the number of user messages waiting for the current
	// turn to end.
	QueuedMessages int `json:"queued_messages"`
	// Quiet: the turn that runs or just ended was a check of Galactus's own,
	// whose end is no news to the user. Only on the bus, never stored.
	Quiet bool `json:"-"`
	// WaitsForRoom: its message is in the queue until the server carries one
	// more session at work. State is running meanwhile. Never stored.
	WaitsForRoom bool `json:"waits_for_room,omitempty"`
	// WaitsForDisk: it waits for space on a disk of the server, not for
	// memory. Set together with WaitsForRoom.
	WaitsForDisk bool `json:"waits_for_disk,omitempty"`
	// Packed: its files are in an archive until it is resumed. Never stored.
	Packed bool `json:"packed,omitempty"`
	// Own is set when Galactus thought of the work itself (onward.go).
	Own OwnWork `json:"own,omitempty"`
}

// AtWork: an agent is working on it now.
func (s Session) AtWork() bool { return s.State == SessionRunning && !s.WaitsForRoom }

type EventKind string

const (
	EventUser       EventKind = "user"        // Data: {"text": "..."}
	EventAssistant  EventKind = "assistant"   // Data: {"text": "..."}; one complete message, never a streaming piece
	EventThinking   EventKind = "thinking"    // Data: {"text": "..."}
	EventToolUse    EventKind = "tool_use"    // Data: {"id","name","input"}
	EventToolResult EventKind = "tool_result" // Data: {"id","output","is_error"}
	EventState      EventKind = "state"       // Data: {"state": SessionState, "detail": "...", "until": RFC3339 when limited}
	EventUsage      EventKind = "usage"       // Data: Usage or token counts as reported
	EventError      EventKind = "error"       // Data: {"message": "..."}
	EventRaw        EventKind = "raw"         // Data: the CLI's own event, unmodified
	// EventDelta is a streaming piece of the assistant message being written:
	// Data {"text": "...", "thinking": bool}. Deltas are published on the bus
	// (TopicSessionDelta) for live display and are NOT persisted; the complete
	// message follows as EventAssistant. Seq is 0.
	EventDelta EventKind = "delta"
)

// Event is one entry of a session's stream. Events are persisted; Seq is
// strictly increasing per session.
type Event struct {
	SessionID string          `json:"session_id"`
	Seq       int64           `json:"seq"`
	Time      time.Time       `json:"time"`
	Kind      EventKind       `json:"kind"`
	Data      json.RawMessage `json:"data"`
}

type StartSession struct {
	ProjectID string    `json:"project_id"`
	Agent     AgentKind `json:"agent"`      // empty: project default
	AccountID string    `json:"account_id"` // empty: pool picks
	// AccountWhy is why AccountID was chosen when it was not by the user.
	AccountWhy string `json:"-"`
	Title      string `json:"title"`
	Prompt     string `json:"prompt"` // first user message, may be empty
	// Model is passed to the CLI as its model selection (e.g. "opus"); empty
	// means the CLI's default. Effort likewise, where the CLI has such a knob.
	Model  string `json:"model"`
	Effort string `json:"effort"`
	// Files are copied into the session and named at the end of Prompt.
	Files []InFile `json:"-"`
	// Pictures: the session is to make pictures. It fails with
	// PicturesRefusedError when the account it would get has none left, and
	// never gets another one than AccountID instead.
	Pictures bool `json:"-"`
	// PicturesRetry tries the account although its last try was refused.
	PicturesRetry bool `json:"-"`
	// IdeaID is the idea the session is started for, "" for none, and
	// IdeaAuto whether nobody started it. It is stored with the session, so
	// that an idea is started once although galactusd dies before the idea
	// knows its session.
	IdeaID   string `json:"-"`
	IdeaAuto bool   `json:"-"`
	// Own: Galactus thought of the work and wrote Prompt, so no user is
	// judged by it.
	Own OwnWork `json:"-"`
}

// InFile is a file on its way to an agent. Open may be called several times.
type InFile struct {
	Name string
	Open func() (io.ReadCloser, error)
}

// Attachment is a file a user attached to an idea or a chat message.
type Attachment struct {
	Name string `json:"name"` // unique in what it is attached to
	Size int64  `json:"size"`
}

// PicturesBy is who sees to it that missing pictures are made later; empty is
// the session itself.
type PicturesBy string

const (
	PicturesByAgent PicturesBy = "agent" // another one, which takes the session over
	PicturesByUser  PicturesBy = "user"
)

// HandoffTarget is where a session's work continues.
type HandoffTarget struct {
	// AccountID; empty means the account the session is on, which is only
	// useful with another Model or Effort.
	AccountID string `json:"account_id"`
	// Model and Effort of the new session. An empty Model keeps the current
	// one within a provider and means the default with another provider. An
	// empty Effort keeps the current one only if the model is kept too.
	Model  string `json:"model"`
	Effort string `json:"effort"`
	// Check is set when Galactus hands a session over by itself, because its
	// agent may not be told to go on: what is left to do. Not for the API.
	Check string `json:"check,omitempty"`
}

// Terminal is an interactive PTY attached to a process.
type Terminal interface {
	io.ReadWriteCloser
	Resize(cols, rows int) error
}

type Sessions interface {
	Start(ctx context.Context, in StartSession) (Session, error)
	Get(ctx context.Context, id string) (Session, error)
	List(ctx context.Context, projectID string) ([]Session, error) // "" = all
	// Send queues a user message. If the agent is mid-turn the message is
	// delivered when the turn ends.
	Send(ctx context.Context, sessionID, text string) error
	Interrupt(ctx context.Context, sessionID string) error
	Close(ctx context.Context, sessionID string) error
	// Events returns persisted events with Seq > after.
	Events(ctx context.Context, sessionID string, after int64, limit int) ([]Event, error)
	// Attach opens the agent CLI interactively on the session (resuming its
	// conversation) inside the same sandbox. The headless run is paused while
	// a terminal is attached.
	Attach(ctx context.Context, sessionID string, cols, rows int) (Terminal, error)
	// Login opens the CLI's interactive login for an account.
	Login(ctx context.Context, accountID string, cols, rows int) (Terminal, error)
	// Handoff moves the session's work to another account, provider or
	// model: the running turn is stopped, the current agent writes its
	// context to disk, and a new session continues from there with the
	// messages that were still queued (requirement R2.5).
	Handoff(ctx context.Context, sessionID string, to HandoffTarget) (Session, error)
	// Shutdown stops every agent process. galactusd calls it on exit.
	Shutdown(ctx context.Context) error
}

// ------------------------------------------------------------------- nodes

type Node struct {
	ID            string             `json:"id"`
	Name          string             `json:"name"`
	Online        bool               `json:"online"`
	LastSeen      time.Time          `json:"last_seen"`
	Capabilities  proto.Capabilities `json:"capabilities"`
	Limits        proto.Limits       `json:"limits"`
	Load          proto.Load         `json:"load"`
	EnrolledAt    time.Time          `json:"enrolled_at"`
	HelperVersion string             `json:"helper_version"`
}

// JobNeeds is matched against node capabilities by the scheduler.
type JobNeeds struct {
	Node        string   `json:"node,omitempty"` // name or ID; pins the job
	OS          string   `json:"os,omitempty"`
	Arch        string   `json:"arch,omitempty"`
	GPU         bool     `json:"gpu,omitempty"`
	GPUVendor   string   `json:"gpu_vendor,omitempty"`
	GPUAPIs     []string `json:"gpu_apis,omitempty"` // e.g. vulkan, cuda
	MinVRAM     uint64   `json:"min_vram,omitempty"`
	Display     bool     `json:"display,omitempty"`
	RealDisplay bool     `json:"real_display,omitempty"` // with Display: the machine's own
	KVM         bool     `json:"kvm,omitempty"`
	CPUFlags    []string `json:"cpu_flags,omitempty"`
	Cores       float64  `json:"cores,omitempty"`
	MemoryBytes uint64   `json:"memory_bytes,omitempty"`
}

type JobRequest struct {
	ProjectID string `json:"project_id"`
	SessionID string `json:"session_id"`
	// Dir is the working tree on the control plane to sync to the node.
	Dir       string            `json:"dir"`
	Subdir    string            `json:"subdir,omitempty"`
	Argv      []string          `json:"argv"`
	Env       map[string]string `json:"env,omitempty"`
	Needs     JobNeeds          `json:"needs"`
	Toolchain proto.Toolchain   `json:"toolchain"`
	// Unprepared lists platforms (GOOS/GOARCH) the project's toolchain is not
	// declared for. Nodes of these are taken last, not refused: the command
	// may not need the toolchain.
	Unprepared []string `json:"unprepared,omitempty"`
	TimeoutSec int      `json:"timeout_sec,omitempty"`
	TTY        bool     `json:"tty,omitempty"`
	Detach     bool     `json:"detach,omitempty"`
	TTYCols    int      `json:"tty_cols,omitempty"`
	TTYRows    int      `json:"tty_rows,omitempty"`
}

type JobState string

const (
	JobQueued    JobState = "queued"
	JobSyncing   JobState = "syncing"
	JobPreparing JobState = "preparing"
	JobRunning   JobState = "running"
	JobDone      JobState = "done"
	JobFailed    JobState = "failed" // could not run
	JobCanceled  JobState = "canceled"
)

// AsideEvent is one piece of the answer to a side question (a question put
// to a branch of a session's conversation, which the session never sees), in
// order: the branch's ID first, then text as it is written (Delta), what the
// agent looks at meanwhile (Step), each finished piece of the answer (Text),
// the ideas it wrote down (Idea, project chat only), and last either Done or Error.
type AsideEvent struct {
	Aside string    `json:"aside,omitempty"`
	Delta string    `json:"delta,omitempty"`
	Text  string    `json:"text,omitempty"`
	Step  string    `json:"step,omitempty"`
	Idea  *ChatIdea `json:"idea,omitempty"`
	Error string    `json:"error,omitempty"`
	Done  bool      `json:"done,omitempty"`
}

// StateRestart is set to true in the data of the state event of a session that
// stopped only because galactusd did.
const StateRestart = "restart"

// ChatMessage is one message of a project chat: a question of the user or
// the answer to it.
type ChatMessage struct {
	// ID is what the client called a question, "" if it did not.
	ID   string    `json:"id,omitempty"`
	Role string    `json:"role"` // "user" or "assistant"
	Text string    `json:"text"`
	Time time.Time `json:"time"`
	// Files are what the user attached to a question.
	Files []Attachment `json:"files,omitempty"`
	// Ideas are what the answer added to the project's ideas or changed there.
	Ideas []ChatIdea `json:"ideas,omitempty"`
	// Error is why an answer is missing or incomplete.
	Error string `json:"error,omitempty"`
	// Agent and Commit say who answered and which commit of the default
	// branch it looked at. Answers only.
	Agent  AgentKind `json:"agent,omitempty"`
	Commit string    `json:"commit,omitempty"`
}

// ChatIdea is an idea a project chat wrote down or changed for its user, as it
// was then.
type ChatIdea struct {
	ID       string   `json:"id"`
	Text     string   `json:"text"`
	Priority Priority `json:"priority"`
	// Change: the idea was there before. Note says what was done with it, or
	// with a new one besides writing it down.
	Change bool   `json:"change,omitempty"`
	Note   string `json:"note,omitempty"`
}

// Chat is a user's chat about a project: questions about its state, answered
// by an agent that sees a read-only copy of the default branch and a summary
// of what the project's sessions are doing.
type Chat struct {
	Messages []ChatMessage `json:"messages"`
	// Busy: the last question is being answered right now.
	Busy bool `json:"busy"`
}

// JobReasonNodeLost is the proto.JobExit.Reason of a job whose node went
// away while it ran and did not come back in time, or was removed.
const JobReasonNodeLost = "node_lost"

// JobReasonOOM is the proto.JobExit.Reason of a job the kernel killed at its
// memory limit.
const JobReasonOOM = "oom"

// JobReasonLowMemory is the proto.JobExit.Reason of a job the node ended
// because the machine itself was running out of memory. PeakMemoryBytes is
// then what the job held at that moment.
const JobReasonLowMemory = "low_memory"

// JobReasonShutdown is the proto.JobExit.Reason of a job that a restart of
// galactusd ended or kept from starting: nothing else will run it.
const JobReasonShutdown = "shutdown"

type Job struct {
	ID        string         `json:"id"`
	NodeID    string         `json:"node_id"`
	ProjectID string         `json:"project_id"`
	SessionID string         `json:"session_id"`
	Argv      []string       `json:"argv"`
	State     JobState       `json:"state"`
	Exit      *proto.JobExit `json:"exit,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
	EndedAt   time.Time      `json:"ended_at"`
	Detach    bool           `json:"detach"`
	// Detail is a human-readable remark on the current state, e.g. "node
	// lost, waiting for it to reconnect" or what the job is queued for.
	Detail string `json:"detail"`
}

// JobHandle is a running job. Output must be drained by the caller.
type JobHandle interface {
	Job() Job
	// Output delivers state changes and output chunks in order and is closed
	// after the exit message.
	Output() <-chan JobMessage
	Stdin(data []byte, eof bool) error
	Cancel() error
	// Wait blocks until the job ends.
	Wait(ctx context.Context) (proto.JobExit, error)
}

// JobMessage is exactly one of its fields.
type JobMessage struct {
	State  *proto.JobStateUpdate
	Output *proto.JobOutput
	Exit   *proto.JobExit
}

type Nodes interface {
	List(ctx context.Context) ([]Node, error)
	Get(ctx context.Context, idOrName string) (Node, error)
	Remove(ctx context.Context, id string) error
	SetLimits(ctx context.Context, id string, l proto.Limits) error
	// Rename gives a node another name. ErrInvalid for one it cannot have,
	// ErrConflict when another node has it.
	Rename(ctx context.Context, id, name string) error
	// NewEnrolToken returns a one-time token valid for ttl.
	NewEnrolToken(ctx context.Context, ttl time.Duration) (string, error)

	// Run places the job on a node (waiting in the queue if suitable nodes
	// exist but are busy) and starts it. It returns ErrNoCapacity when no
	// enrolled, online node can ever satisfy Needs.
	// ctx bounds only the wait for a node; once started, the job ends through
	// JobHandle.Cancel, CancelJob or its own exit.
	Run(ctx context.Context, req JobRequest) (JobHandle, error)
	Jobs(ctx context.Context, sessionID string) ([]Job, error)
	CancelJob(ctx context.Context, jobID string) error
	GetJob(ctx context.Context, jobID string) (Job, error)
	// Output replays the stored output of a job (kept on disk with a size cap,
	// so it survives restarts) and, with follow, continues until the job ends.
	Output(ctx context.Context, jobID string, follow bool) (<-chan JobMessage, error)

	// Dial opens a TCP connection to a port on a node (preview URLs).
	Dial(ctx context.Context, nodeID, jobID string, port int) (io.ReadWriteCloser, error)
	Screenshot(ctx context.Context, nodeID string) ([]byte, error)
}

// ------------------------------------------------------------------- inbox

type Question struct {
	ID         string    `json:"id"`
	ProjectID  string    `json:"project_id"`
	SessionID  string    `json:"session_id"`
	Text       string    `json:"text"`
	Options    []string  `json:"options,omitempty"`
	Answer     string    `json:"answer"`
	Answered   bool      `json:"answered"`
	AskedAt    time.Time `json:"asked_at"`
	AnsweredAt time.Time `json:"answered_at"`
	// AnsweredBy is the user who answered, "" for the installation (Discord).
	AnsweredBy string `json:"answered_by,omitempty"`
	// Images are pictures shown with the question (internal/attach). With
	// Options there is one for each, in the same order.
	Images []Attachment `json:"images,omitempty"`
	// OptionNotes says in a line what each option means, in the order of
	// Options ("" for none); empty when no option has one.
	OptionNotes []string `json:"option_notes,omitempty"`
	// Recommended is the option the agent would pick, "" for none.
	Recommended string `json:"recommended,omitempty"`
	// Details is background the user reads only if the question is not enough.
	Details string `json:"details,omitempty"`
}

// Idea is a note the user dropped (web UI or Discord) without a session.
type Idea struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"` // may be empty: unsorted
	Text      string `json:"text"`
	Source    string `json:"source"` // "web", "discord", "chat" (written down by the project chat), IdeaSourceOwn
	// Reason is why Galactus had the idea. It stays when one of its own is
	// moved to another installation; an idea somebody edited has none.
	Reason    string    `json:"reason,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// SessionID is set once the idea was handed to a session.
	SessionID string `json:"session_id"`
	// UserID is the user who wrote the idea down or edited it last, "" for the
	// installation (Discord). A session that starts by itself works for this user.
	UserID string `json:"user_id"`
	// Hold keeps the idea for later: it never starts by itself.
	Hold bool `json:"hold"`
	// Auto is set when the session was started by AutoIdeas.
	Auto bool `json:"auto"`
	// Priority orders the ideas that wait.
	Priority Priority `json:"priority"`
	// Files are what was attached in the console (internal/attach). A session
	// started from the idea gets copies.
	Files []Attachment `json:"files,omitempty"`
	// After are the IDs of the ideas that have to be done first. Until they
	// are, this one does not start by itself, and by hand only on purpose.
	After []string `json:"after,omitempty"`
	// Done says that nothing is left to do for an idea that was started,
	// whatever its sessions delivered.
	Done IdeaDone `json:"done"`
}

type IdeaDone string

const (
	// IdeaDoneUser: the user marked it as done.
	IdeaDoneUser IdeaDone = "user"
	// IdeaDonePast: its sessions had all ended before Galactus told ideas
	// that were delivered from those that only stopped.
	IdeaDonePast IdeaDone = "past"
	// IdeaDoneMerged: GitHub said that its pull request was merged. Only
	// ideas that others wait for are looked up there.
	IdeaDoneMerged IdeaDone = "merged"
)

// IdeaStage is how far the work on an idea is.
type IdeaStage string

const (
	IdeaNotStarted  IdeaStage = "not-started"
	IdeaWorking     IdeaStage = "working"      // a session has something left to do for it
	IdeaPullRequest IdeaStage = "pull-request" // its sessions ended; whether it was merged is not known
	IdeaStopped     IdeaStage = "stopped"      // its sessions ended without delivering
	IdeaFinished    IdeaStage = "finished"     // on the default branch with its sessions at rest, or marked as done
)

// IdeaAhead is an idea another one waits for.
type IdeaAhead struct {
	Idea  Idea
	Stage IdeaStage // never IdeaFinished
}

// AheadReason says for a reader in projectID what an idea waits for, as in
// "“the login page” comes first and is being worked on".
func AheadReason(projectID string, ahead []IdeaAhead) string {
	var out []string
	for _, a := range ahead {
		name := "an idea of another project"
		if a.Idea.ProjectID == projectID {
			name = "“" + a.Idea.Title() + "”"
		}
		how := "has not been started"
		switch {
		case a.Stage == IdeaWorking:
			how = "is being worked on"
		case a.Stage == IdeaPullRequest:
			how = "has a pull request that is not known to be merged"
		case a.Stage == IdeaStopped:
			how = "stopped without being finished: start it again or mark it as done"
		case a.Idea.Hold:
			how = "is kept for later"
		}
		out = append(out, name+" comes first and "+how)
	}
	return strings.Join(out, "; ")
}

// Title is the first line of the idea, shortened.
func (i Idea) Title() string {
	line, _, _ := strings.Cut(strings.TrimSpace(i.Text), "\n")
	r := []rune(strings.TrimSpace(line))
	if len(r) > 60 {
		return strings.TrimSpace(string(r[:59])) + "…"
	}
	return string(r)
}

type Inbox interface {
	// Ask files a question and returns immediately.
	// Ask assigns ID and AskedAt when they are empty.
	Ask(ctx context.Context, q Question) (Question, error)
	// Wait blocks until the question is answered or ctx ends.
	Wait(ctx context.Context, questionID string) (Question, error)
	Answer(ctx context.Context, questionID, answer string) error
	// Open lists the unanswered questions whose answer a session can still
	// read: not those of a closed session (unless another continues it) or of
	// one whose user is blocked. projectID "" = all.
	Open(ctx context.Context, projectID string) ([]Question, error)
	Get(ctx context.Context, questionID string) (Question, error)
	// Asked lists the questions of a project, answered ones too.
	Asked(ctx context.Context, projectID string) ([]Question, error)

	AddIdea(ctx context.Context, idea Idea) (Idea, error)
	// Ideas: highest priority first, then newest; projectID "" = all
	// projects and unsorted ideas.
	Ideas(ctx context.Context, projectID string, unassignedOnly bool) ([]Idea, error)
	GetIdea(ctx context.Context, ideaID string) (Idea, error)
	// MoveIdea sets the project of an idea and publishes TopicIdea.
	MoveIdea(ctx context.Context, ideaID, projectID string) error
	// AssignIdea hands an idea to a session. Once its sessions have all ended
	// it can be handed to another one, which starts it again.
	AssignIdea(ctx context.Context, ideaID, sessionID string) error
	// HoldIdea sets Idea.Hold and publishes TopicIdea.
	HoldIdea(ctx context.Context, ideaID string, hold bool) error
	// ClaimIdea reserves an idea while a session is started for it, so that
	// two callers never start one each, and returns it as it stands. It is
	// ErrConflict when the idea is claimed or has a session that is open. The
	// caller calls release once the idea is assigned or the start failed.
	ClaimIdea(ctx context.Context, ideaID string) (idea Idea, release func(), err error)
	// PrioritizeIdea sets the priority of an idea and publishes TopicIdea.
	PrioritizeIdea(ctx context.Context, ideaID string, p Priority) error
}

// --------------------------------------------------------------------- bus

// Topics published on the Bus. The payload type is given per topic.
const (
	TopicSessionEvent   = "session.event"   // Event
	TopicSessionState   = "session.state"   // Session
	TopicSessionDelta   = "session.delta"   // Event of kind EventDelta, not persisted
	TopicQuestion       = "question"        // Question (asked or answered)
	TopicIdea           = "idea"            // Idea
	TopicIdeaRemoved    = "idea.removed"    // string: idea ID
	TopicNode           = "node"            // Node (online, offline, load, limits)
	TopicJob            = "job"             // Job
	TopicAccount        = "account"         // Account
	TopicAccountLogin   = "account.login"   // Account that lost its login
	TopicModels3DLogin  = "models3d.login"  // string: the image-to-3D service that ended the login
	TopicPullRequest    = "pull_request"    // PullRequestOpened
	TopicProject        = "project"         // Project (created, updated, archived)
	TopicProjectRemoved = "project.removed" // string: project ID
	TopicNodeRemoved    = "node.removed"    // string: node ID
	TopicAccountRemoved = "account.removed" // string: account ID
	TopicPreview        = "preview"         // Preview (created); "preview.removed": string ID
	TopicDelivery       = "delivery"        // Delivered (work pushed onto a default branch)
)

type PullRequestOpened struct {
	ProjectID string      `json:"project_id"`
	SessionID string      `json:"session_id"`
	PR        PullRequest `json:"pr"`
	OpenedAt  time.Time   `json:"opened_at"`
}

type Message struct {
	Topic   string
	Payload any
}

// Bus is an in-process publish/subscribe used for live updates (web UI,
// Discord, notifications). Delivery is best effort; slow subscribers drop.
type Bus interface {
	Publish(topic string, payload any)
	// Subscribe returns a channel for the given topics (none = all) and a
	// cancel function.
	Subscribe(topics ...string) (<-chan Message, func())
}

// ------------------------------------------------------------------- store

// Store persists everything except file contents. Implemented on SQLite.
// Get methods return ErrNotFound.
type Store interface {
	PutProject(ctx context.Context, p Project) error
	GetProject(ctx context.Context, id string) (Project, error)
	GetProjectBySlug(ctx context.Context, slug string) (Project, error)
	ListProjects(ctx context.Context) ([]Project, error)

	PutAccount(ctx context.Context, a Account) error
	GetAccount(ctx context.Context, id string) (Account, error)
	ListAccounts(ctx context.Context) ([]Account, error)
	DeleteAccount(ctx context.Context, id string) error

	PutSession(ctx context.Context, s Session) error
	GetSession(ctx context.Context, id string) (Session, error)
	ListSessions(ctx context.Context, projectID string) ([]Session, error)
	// AppendEvent assigns and returns the next Seq for the session.
	AppendEvent(ctx context.Context, e Event) (Event, error)
	// ListEvents returns Seq > after ascending; limit <= 0 = a default cap.
	ListEvents(ctx context.Context, sessionID string, after int64, limit int) ([]Event, error)
	// TailEvents returns the last limit events with Seq < before (before <= 0
	// = from the end), ascending.
	TailEvents(ctx context.Context, sessionID string, before int64, limit int) ([]Event, error)
	// EventsOfKinds returns all events of the given kinds, ascending.
	EventsOfKinds(ctx context.Context, sessionID string, kinds ...EventKind) ([]Event, error)
	// DeleteSession removes a session and its events.
	DeleteSession(ctx context.Context, id string) error

	PutNode(ctx context.Context, n Node) error
	GetNode(ctx context.Context, id string) (Node, error)
	ListNodes(ctx context.Context) ([]Node, error)
	DeleteNode(ctx context.Context, id string) error

	PutJob(ctx context.Context, j Job) error
	GetJob(ctx context.Context, id string) (Job, error)
	// ListJobs: newest first; sessionID "" = all; limit <= 0 = no limit.
	ListJobs(ctx context.Context, sessionID string, limit int) ([]Job, error)
	// CountJobs: how many were started since then.
	CountJobs(ctx context.Context, since time.Time) (int, error)

	PutQuestion(ctx context.Context, q Question) error
	GetQuestion(ctx context.Context, id string) (Question, error)
	ListQuestions(ctx context.Context, projectID string, openOnly bool) ([]Question, error)

	PutIdea(ctx context.Context, i Idea) error
	GetIdea(ctx context.Context, id string) (Idea, error)
	DeleteIdea(ctx context.Context, id string) error
	// ListIdeas: highest priority first, then newest; projectID "" = all.
	ListIdeas(ctx context.Context, projectID string, unassignedOnly bool) ([]Idea, error)

	// KV is a small namespaced key-value space for package-private state
	// (CA keys, enrol tokens, web auth credentials, Discord channel maps).
	KVGet(ctx context.Context, ns, key string) ([]byte, error)
	KVPut(ctx context.Context, ns, key string, value []byte) error
	KVDelete(ctx context.Context, ns, key string) error
	KVList(ctx context.Context, ns string) (map[string][]byte, error)

	Close() error
}

// AgentSocket gives a session its private API endpoint: a unix socket that is
// mounted into the sandbox and that the `galactus` CLI inside talks to
// (nodes, run, ask, preview, pr). Implemented by internal/agentapi.
type AgentSocket interface {
	// Open starts serving for the session. dir is the session's working tree.
	Open(ctx context.Context, s Session, dir string) (socketPath string, closeFn func() error, err error)
}

// NewID returns a new random identifier: 26 characters of the base32 "hex"
// alphabet in lower case (0-9a-v), the millisecond timestamp first. That
// alphabet is in ASCII order, so IDs sort as strings by creation time (to the
// millisecond; within one the order is random). It is a variable so tests
// can make IDs deterministic.
var NewID = func() string {
	var b [16]byte
	ms := uint64(time.Now().UnixMilli())
	for i := 5; i >= 0; i-- {
		b[i] = byte(ms)
		ms >>= 8
	}
	if _, err := rand.Read(b[6:]); err != nil {
		panic(err)
	}
	return strings.ToLower(base32.HexEncoding.WithPadding(base32.NoPadding).EncodeToString(b[:]))
}

// Checkout returns the session ID under which this session's working tree is
// registered with Projects.
func (s Session) Checkout() string {
	if s.CheckoutID != "" {
		return s.CheckoutID
	}
	return s.ID
}

// NoAccountError is returned (wrapped or not) by Accounts.Pick.
type NoAccountError struct {
	Provider AgentKind
	// Until is the earliest moment an account of the provider frees up; zero
	// if unknown or if there is no enabled account at all.
	Until time.Time
	// NeedLogin names the enabled accounts that only lack a login.
	NeedLogin []string
}

func (e *NoAccountError) Error() string {
	if len(e.NeedLogin) > 0 {
		s := "no " + string(e.Provider) + " account available: " + LoginNeeded(e.NeedLogin)
		if !e.Until.IsZero() {
			s += "; the others are at their usage limit until " + e.Until.UTC().Format(time.RFC3339)
		}
		return s
	}
	if e.Until.IsZero() {
		return "no " + string(e.Provider) + " account available"
	}
	return "no " + string(e.Provider) + " account available until " + e.Until.UTC().Format(time.RFC3339)
}
func (e *NoAccountError) Unwrap() error { return ErrNoAccount }

// PicturesRefusedError: the account chosen for pictures was refused some
// before and its quota has not reset. Another account is the user's choice
// (D149), so none is taken instead.
type PicturesRefusedError struct{ Account Account }

func (e *PicturesRefusedError) Error() string {
	if e.Account.Usage.PicturesGuess {
		return fmt.Sprintf("the %s account %q was refused more pictures, without a time when it makes some again", e.Account.Provider, e.Account.Label)
	}
	return fmt.Sprintf("the %s account %q has no pictures left until %s", e.Account.Provider, e.Account.Label, e.Account.Usage.PicturesUntil.UTC().Format(time.RFC3339))
}
func (e *PicturesRefusedError) Unwrap() error { return ErrNoAccount }

// LoginNeeded says which accounts, by their labels, have to be logged in.
func LoginNeeded(labels []string) string {
	quoted := make([]string, len(labels))
	for i, l := range labels {
		quoted[i] = strconv.Quote(l)
	}
	if len(quoted) == 1 {
		return quoted[0] + " has lost its login; log it in again under Accounts"
	}
	return strings.Join(quoted, ", ") + " have lost their logins; log one of them in again under Accounts"
}

// NoCapacityError is returned by Nodes.Run. Its text is read by agents and
// must say which requirement excluded which node.
type NoCapacityError struct {
	// Needs is a short rendering of what the job asked for.
	Needs string
	// Excluded maps node name to the reasons it cannot run the job.
	Excluded map[string][]string
}

func (e *NoCapacityError) Error() string {
	var b strings.Builder
	b.WriteString(ErrNoCapacity.Error())
	if len(e.Excluded) == 0 {
		b.WriteString(": no nodes are enrolled")
		return b.String()
	}
	if e.Needs != "" {
		b.WriteString(": job needs " + e.Needs)
	}
	names := make([]string, 0, len(e.Excluded))
	for n := range e.Excluded {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		b.WriteString("\n- " + n + ": " + strings.Join(e.Excluded[n], "; "))
	}
	return b.String()
}
func (e *NoCapacityError) Unwrap() error { return ErrNoCapacity }

// ---------------------------------------------------------------- previews

// Preview exposes one TCP port of a node to the user's browser under its own
// hostname (<ID>.<config.PreviewDomain>), so previewed pages never share an
// origin with the Galactus UI. Owner: internal/preview.
type Preview struct {
	// ID is a random DNS label (lowercase letters and digits, starts with a
	// letter, 16 characters). It is unguessable but not a secret: access
	// still needs the user's login.
	ID        string    `json:"id"`
	ProjectID string    `json:"project_id"`
	SessionID string    `json:"session_id"`
	NodeID    string    `json:"node_id"`
	JobID     string    `json:"job_id"` // empty: the node's localhost
	Port      int       `json:"port"`
	URL       string    `json:"url"`
	CreatedAt time.Time `json:"created_at"`
}

type Previews interface {
	// Create registers a preview (ID, URL and CreatedAt are assigned) or
	// returns the existing one for the same node, job and port. It returns an
	// error wrapping ErrInvalid when config.PreviewDomain is not set.
	Create(ctx context.Context, p Preview) (Preview, error)
	Get(ctx context.Context, id string) (Preview, error)
	// List: sessionID "" = all, newest first.
	List(ctx context.Context, sessionID string) ([]Preview, error)
	Delete(ctx context.Context, id string) error
}

// SyncResult is returned by the optional SyncCheckout method of the Projects
// implementation, which makes the fresh default branch available inside a
// session's clone as refs/remotes/origin/<DefaultBranch>.
type SyncResult struct {
	DefaultBranch string `json:"default_branch"`
	Fetched       bool   `json:"fetched"` // false: GitHub was unreachable, local state used
	NewCommits    int    `json:"new_commits"`
	Message       string `json:"message"`
}

// CheckoutStatus is returned by the optional CheckoutStatus method of the
// Projects implementation.
type CheckoutStatus struct {
	Branch            string    `json:"branch"`
	DefaultBranch     string    `json:"default_branch"`
	Ahead             int       `json:"ahead"`
	Behind            int       `json:"behind"`
	Uncommitted       int       `json:"uncommitted"`
	Unpushed          int       `json:"unpushed"`
	LastCommitSubject string    `json:"last_commit_subject"`
	LastCommitTime    time.Time `json:"last_commit_time"`
}

// Brief is how a session understood a request, written down before it builds.
type Brief struct {
	// Goal is what the user wants to achieve; of a small change, what it is.
	Goal string `json:"goal"`
	// Expects is what they take for granted without saying it, Annoys what
	// would annoy them.
	Expects []string `json:"expects,omitempty"`
	Annoys  []string `json:"annoys,omitempty"`
	// Examples are cases from the user's real situation with the result a
	// reasonable person expects.
	Examples    []string `json:"examples,omitempty"`
	Assumptions []string `json:"assumptions,omitempty"`
	// Deviations are where the result falls short of what was asked for.
	Deviations []string `json:"deviations,omitempty"`
	// Small: a tiny change nobody has to interpret.
	Small bool `json:"small,omitempty"`
}

// WorkCheck is what a session is to have checked by an agent that did not
// build it.
type WorkCheck struct {
	Prompt  string
	Commit  string
	Started time.Time
	// Agent, Model and Effort are the session's own.
	Agent         AgentKind
	Model, Effort string
}

// WorkVerdict is how a check ended.
type WorkVerdict struct {
	Passed bool `json:"passed"`
	// Text is what the checker said, Failed why there was no verdict.
	Text   string `json:"text,omitempty"`
	Failed string `json:"failed,omitempty"`
}

// Advice is what the agent that built it is told about a verdict.
func (v WorkVerdict) Advice() string {
	switch {
	case v.Failed != "":
		return "The check did not take place: " + v.Failed + "\nRun `galactus check` again, later if an account is at its limit."
	case v.Passed:
		return v.Text + "\n\nPassed. Deliver it. Begin your final message with one or two sentences on how you understood the request, and name every deviation: what is off by default, works only in some cases, was not tried, or is left to the user."
	}
	return v.Text + "\n\nFix what is right about this, commit, and run `galactus check` again. Deal with the cause, not only with the case that is named, and test only what the fix can affect."
}

// WorkSize is what a session has committed and not delivered, in changed
// lines (added and removed). Lock files, tests and the project memory do not
// count: they follow from the rest.
type WorkSize struct {
	// Head is the commit the session's branch is on.
	Head string
	// Tree is git's name for the content of Head.
	Tree string
	// Files is how many files differ, of any kind.
	Files int
	Lines int
	// Since counts the lines that an earlier commit of the session, asked
	// for by its ID, did not have yet; all of them when it is unknown.
	Since int
	// Side counts like Since what Since leaves out, apart from lock files and
	// docs/STATUS.md: a request can be about nothing but tests or documents.
	Side int
	// Uncommitted is how many paths are not committed.
	Uncommitted int
}

const (
	AITracesHidden  = "hidden"
	AITracesVisible = "visible"
)

// AudienceProfile is a preconfigured way of writing a project, chosen by who
// will read and maintain the code. Profiles are implemented by
// internal/project as instruction text (and, where a CLI supports them,
// skills) that work with every agent.
type AudienceProfile struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"` // one or two sentences for the UI
	// FullTests: projects with it test thoroughly, because they are in
	// production. All others run a short check and what a change could break.
	FullTests bool `json:"full_tests,omitempty"`
}

// UpdateProject changes settings of a project. Nil fields are left alone.
type UpdateProject struct {
	Name         *string    `json:"name,omitempty"`
	DefaultAgent *AgentKind `json:"default_agent,omitempty"`
	AccountID    *string    `json:"account_id,omitempty"`
	AITraces     *string    `json:"ai_traces,omitempty"`
	Audience     *string    `json:"audience,omitempty"`
	Delivery     *string    `json:"delivery,omitempty"`
	AutoPush     *string    `json:"auto_push,omitempty"`
	StandIn      *string    `json:"stand_in,omitempty"`
	Isolated     *bool      `json:"isolated,omitempty"`
	Accounts     *[]string  `json:"accounts,omitempty"`
}
