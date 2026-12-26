package main

import (
	"cmp"
	"crypto/sha1"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// The two project settings of docs/API.md, Revision 4: AI traces and the
// audience profile, with canned profiles and their instruction texts.

const (
	tracesHidden  = "hidden"
	tracesVisible = "visible"

	defaultAudience = "balanced"
)

var traceModes = []string{tracesHidden, tracesVisible}

// audienceProfiles is the built-in list in display order.
var audienceProfiles = []core.AudienceProfile{
	{ID: "balanced", Name: "Balanced", Description: "The default: sensible tests and comments, no special emphasis."},
	{ID: "agents", Name: "For AI agents", Description: "Agents will maintain it. Tests are the specification, types and invariants are explicit, and every decision is written down."},
	{ID: "developers", Name: "For developers", Description: "People will maintain it. Readable, idiomatic code with a conventional layout and a clean history; nothing clever."},
	{ID: "prototype", Name: "Prototype", Description: "Speed first. The happy path with minimal tests; shortcuts are allowed and listed as debt."},
	{ID: "production", Name: "Production", Description: "It runs for real users. Failure modes, observability, migrations and security are part of every change."},
	{ID: "library", Name: "Library", Description: "Others depend on it. A stable public API, semantic versioning, documentation with examples and a changelog."},
}

// audienceInstructions is what agents of a project are given per profile.
var audienceInstructions = map[string]string{
	"balanced": `# Audience: balanced

Write this project the way a careful engineer would with no special brief.

## How to work

- Cover new behaviour with tests at the level where it is cheapest to check; do not chase coverage numbers.
- Comment the *why* where the code cannot say it. Leave obvious code uncommented.
- Follow the layout and naming the repository already has.
- Keep commits small and their messages plain: what changed and why.

## Done means

1. The build and the tests pass.
2. ` + "`docs/STATUS.md`" + ` says where the work stands.
3. Decisions with a lasting effect are in ` + "`docs/DECISIONS.md`" + `.
`,
	"agents": `# Audience: AI agents

Other agents will maintain this code, usually without the conversation that produced it. Everything they need has to be in the repository and checkable by a machine.

## How to work

- **Tests are the specification.** Every requirement has a test named after it; a behaviour without a test does not exist.
- Make types and invariants explicit. Prefer a type that cannot hold an invalid state over a comment that asks for care.
- Write intent comments at the top of every file and exported symbol: what it is for, what it must never do.
- Keep modules small enough to read in one go (about 300 lines) with one responsibility each.
- Record every decision in ` + "`docs/DECISIONS.md`" + ` with the alternatives that were rejected.
- Whatever can be checked by a command (format, lint, types, tests) is checked by one, and the command is in the README.

## Done means

1. ` + "`make check`" + ` (or the project's equivalent) passes from a clean checkout.
2. A new agent could continue from ` + "`docs/STATUS.md`" + ` alone.
`,
	"developers": `# Audience: developers

People will read, review and maintain this code. Optimise for the reader who opens a file six months from now.

## How to work

- Readability and the idiom of the language come first. Nothing clever: no reflection tricks, no dense one-liners.
- Few comments, but good ones: explain reasons and surprises, never restate the code.
- Use the conventional project layout and the standard tooling of the ecosystem.
- Keep the history clean: one logical change per commit, imperative subject lines, no "fix typo" trails.
- Pull requests are small, say what and why, and name what was *not* done.

## Done means

1. A reviewer can follow the change without running it.
2. Tests cover the behaviour a maintainer is likely to break.
3. Public names and the README still tell the truth.
`,
	"prototype": `# Audience: prototype

The goal is to find out whether the idea works. Speed matters more than polish, and the code may be thrown away.

## How to work

- Build the happy path end to end first. Skip edge cases unless they block the demo.
- Minimal tests: one smoke test that proves the main flow runs.
- Shortcuts are allowed: hard-coded values, a single file, in-memory storage.
- **List every shortcut** under "Debt" in ` + "`docs/STATUS.md`" + ` as you take it, so that it can be paid back or dropped knowingly.
- Do not add abstractions for a future that may not come.

## Done means

1. The main flow can be shown working.
2. The debt list is complete and honest.
`,
	"production": `# Audience: production

This runs for real users. A change is not finished until it is safe to deploy, observable while it runs and possible to roll back.

## How to work

- Think through failure modes first: timeouts, retries, partial writes, restarts in the middle.
- Every new code path logs what an operator needs and exposes a metric; errors carry context.
- Schema and data changes are migrations that run forwards and can be reverted. Stay backwards compatible for one release.
- Go through the security checklist: input validation, authorisation, secrets, dependencies.
- Keep the health check and the deploy declaration (services, ports, persistent data) current.

## Done means

1. Tests cover the failure paths, not only the happy one.
2. The change can be deployed and rolled back without manual steps.
3. ` + "`docs/STATUS.md`" + ` names any risk that remains.
`,
	"library": `# Audience: library

Other projects depend on this code. Its public API is a promise.

## How to work

- Keep the public surface small and stable. Everything exported is documented, with an example that compiles.
- Follow semantic versioning: a breaking change needs a major version and a migration note.
- Update ` + "`CHANGELOG.md`" + ` with every user-visible change, written for the user of the library.
- Test against every supported platform and language version, and test the documented examples.
- No surprising dependencies; each new one is justified in ` + "`docs/DECISIONS.md`" + `.

## Done means

1. The API documentation and the examples match the code.
2. The changelog entry is written.
3. No public symbol changed its meaning silently.
`,
}

func audienceProfile(id string) (core.AudienceProfile, bool) {
	for _, p := range audienceProfiles {
		if p.ID == id {
			return p, true
		}
	}
	return core.AudienceProfile{}, false
}

// audienceView is the body of the two audience routes.
func audienceView(p core.AudienceProfile) obj {
	return obj{"profile": p, "instructions": audienceInstructions[p.ID]}
}

// normTraces and normAudience apply the defaults ("" means the default) and
// refuse values /meta does not list.
func normTraces(v string) (string, error) {
	switch v {
	case "":
		return tracesHidden, nil
	case tracesHidden, tracesVisible:
		return v, nil
	}
	return "", invalid("ai_traces must be %q or %q", tracesHidden, tracesVisible)
}

func normDelivery(v string) (string, error) {
	switch v {
	case "":
		return core.DeliveryPush, nil
	case core.DeliveryPush, core.DeliveryPullRequest:
		return v, nil
	}
	return "", invalid("delivery must be %q or %q", core.DeliveryPush, core.DeliveryPullRequest)
}

func normAudience(v string) (string, error) {
	if v == "" {
		return defaultAudience, nil
	}
	if _, ok := audienceProfile(v); !ok {
		return "", invalid("there is no audience profile %q", v)
	}
	return v, nil
}

func knownProvider(a core.AgentKind) bool {
	return a == core.AgentClaude || a == core.AgentCodex || a == core.AgentAntigravity || a == core.AgentGemini
}

// updateProject applies an UpdateProject. Nothing is changed when any field
// is refused. Locked.
func (s *server) updateProject(p *core.Project, in core.UpdateProject) error {
	next := *p
	if in.Name != nil {
		if next.Name = strings.TrimSpace(*in.Name); next.Name == "" {
			return invalid("the project needs a name")
		}
	}
	if in.DefaultAgent != nil {
		if !knownProvider(*in.DefaultAgent) {
			return invalid("%q is not a known agent", *in.DefaultAgent)
		}
		next.DefaultAgent = *in.DefaultAgent
	}
	if in.AccountID != nil {
		next.AccountID = *in.AccountID
	}
	if in.AITraces != nil {
		v, err := normTraces(*in.AITraces)
		if err != nil {
			return err
		}
		next.AITraces = v
	}
	if in.AutoPush != nil {
		if *in.AutoPush != core.AutoPushOn && *in.AutoPush != core.AutoPushOff && *in.AutoPush != "" {
			return invalid("auto_push must be on or off")
		}
		next.AutoPush = *in.AutoPush
	}
	if in.StandIn != nil {
		if !slices.Contains([]string{"", core.StandInAuto, core.StandInOff, "claude", "codex"}, *in.StandIn) {
			return invalid("stand_in must be auto, claude, codex or off")
		}
		next.StandIn = cmp.Or(*in.StandIn, core.StandInAuto)
	}
	if in.Audience != nil {
		v, err := normAudience(*in.Audience)
		if err != nil {
			return err
		}
		next.Audience = v
	}
	if in.Delivery != nil {
		v, err := normDelivery(*in.Delivery)
		if err != nil {
			return err
		}
		next.Delivery = v
	}
	// The pin is checked against the agent the project ends up with.
	if next.AccountID != "" && (in.AccountID != nil || in.DefaultAgent != nil) {
		a := s.accounts[next.AccountID]
		switch {
		case a == nil:
			return invalid("there is no account %q", next.AccountID)
		case a.Provider != next.DefaultAgent:
			return invalid("the account %q belongs to another agent than the project's default agent", a.Label)
		}
	}
	if in.Isolated != nil {
		next.Isolated = *in.Isolated
	}
	if in.Accounts != nil {
		next.Accounts = *in.Accounts
	}
	if err := s.checkIsolation(&next); err != nil {
		return err
	}
	*p = next
	return nil
}

// checkIsolation: locked.
func (s *server) checkIsolation(p *core.Project) error {
	if !p.Isolated {
		p.Accounts = []string{}
		return nil
	}
	works := false
	for _, id := range p.Accounts {
		a := s.accounts[id]
		if a == nil {
			return invalid("account %q does not exist", id)
		}
		works = works || a.Provider == p.DefaultAgent
	}
	switch {
	case len(p.Accounts) == 0:
		return invalid("an isolated project needs at least one account")
	case !works:
		return invalid("none of the project's accounts is a %s account, which is its default agent", p.DefaultAgent)
	case p.AccountID != "" && !p.AllowsAccount(p.AccountID):
		return invalid("the project is pinned to an account that is not one of its accounts")
	}
	for _, x := range s.sess {
		if x.ProjectID == p.ID && x.State != core.SessionClosed && !p.AllowsAccount(x.AccountID) {
			return conflict("the session %q still works with another account; close it or switch it to one of the project's accounts first", x.Title)
		}
	}
	return nil
}

func (s *server) audienceRoutes(api apiFunc) {
	api("PATCH /projects/{id}", func(r *http.Request) (any, error) {
		var in core.UpdateProject
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		p := s.projects[r.PathValue("id")]
		if p == nil {
			return nil, notFound("project")
		}
		if in.AccountID != nil && *in.AccountID != "" && s.accounts[*in.AccountID] != nil {
			if err := s.allow(s.userL(r), kindAccount, *in.AccountID, levelUse); err != nil {
				return nil, err
			}
		}
		if err := s.updateProject(p, in); err != nil {
			return nil, err
		}
		s.publish(core.TopicProject, p)
		return p, nil
	})
	api("GET /projects/{id}/states", func(r *http.Request) (any, error) {
		p := s.projects[r.PathValue("id")]
		if p == nil {
			return nil, notFound("project")
		}
		out, before := []core.CodeState{}, r.URL.Query().Get("before")
		for _, st := range s.codeStates(p) {
			if before == "" {
				out = append(out, st)
			}
			if st.Commit == before {
				before = ""
			}
		}
		if n, _ := strconv.Atoi(r.URL.Query().Get("limit")); n > 0 && len(out) > n {
			out = out[:n]
		}
		return out, nil
	})
	look := func(p *core.Project, commit string) (core.GoingBack, error) {
		if p == nil {
			return core.GoingBack{}, notFound("project")
		}
		all := s.codeStates(p)
		for i, st := range all {
			if st.Commit == commit {
				return core.GoingBack{To: st, Tip: all[0], Undone: all[:i], Count: i, Files: 3 * i, PullRequest: p.Delivery == core.DeliveryPullRequest}, nil
			}
		}
		return core.GoingBack{}, invalid("%s was never a state of %s", commit, p.DefaultBranch)
	}
	api("GET /projects/{id}/states/{commit}", func(r *http.Request) (any, error) {
		return look(s.projects[r.PathValue("id")], r.PathValue("commit"))
	})
	api("POST /projects/{id}/go-back", func(r *http.Request) (any, error) {
		var in struct{ Commit, Tip string }
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		p := s.projects[r.PathValue("id")]
		l, err := look(p, in.Commit)
		if err != nil {
			return nil, err
		}
		if l.Tip.Commit != in.Tip {
			return nil, conflict("%s has moved since you looked, its newest commit is %q. Nothing was changed; look again", p.DefaultBranch, l.Tip.Subject)
		}
		sha := fmt.Sprintf("%x", sha1.Sum([]byte(in.Commit+in.Tip)))
		if l.PullRequest {
			return core.Delivery{Mode: core.DeliveryPullRequest, Commit: sha, Branch: "galactus/back-to-" + in.Commit[:10], PR: &core.PullRequest{Number: 99, Title: "revert: go back"}}, nil
		}
		if s.wentBack == nil {
			s.wentBack = map[string][]core.CodeState{}
		}
		s.wentBack[p.ID] = append([]core.CodeState{{Commit: sha, Subject: "revert: go back to " + in.Commit[:10], Author: "Nova", At: time.Now().UTC()}}, s.wentBack[p.ID]...)
		return core.Delivery{Mode: core.DeliveryPush, Commit: sha, Branch: p.DefaultBranch}, nil
	})
	api("PUT /projects/{id}/repository", func(r *http.Request) (any, error) {
		if err := s.fresh(r); err != nil {
			return nil, err
		}
		var in struct {
			GitHubRepo string `json:"github_repo"`
			Create     bool   `json:"create"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		p := s.projects[r.PathValue("id")]
		repo := strings.TrimSpace(in.GitHubRepo)
		owner, name, _ := strings.Cut(repo, "/")
		switch {
		case p == nil:
			return nil, notFound("project")
		case owner == "" || name == "" || strings.Contains(name, "/"):
			return nil, invalid("github_repo %q is not owner/name", repo)
		case strings.EqualFold(repo, p.GitHubRepo):
			return nil, invalid("the project is linked to %s already", repo)
		case strings.HasPrefix(name, "other") && !in.Create:
			// Stands for a repository with a history of its own.
			return nil, conflict("%s has another history than this project, and 2 session(s) still have a working tree of the old one. Close them first; what they committed is then kept", repo)
		}
		p.GitHubRepo = repo
		s.publish(core.TopicProject, p)
		return withIcon(p), nil
	})
	api("GET /projects/{id}/audience", func(r *http.Request) (any, error) {
		p := s.projects[r.PathValue("id")]
		if p == nil {
			return nil, notFound("project")
		}
		prof, ok := audienceProfile(p.Audience)
		if !ok {
			// A profile that no longer exists works as the default one.
			prof, _ = audienceProfile(defaultAudience)
		}
		return audienceView(prof), nil
	})
	api("GET /audiences/{id}", func(r *http.Request) (any, error) {
		prof, ok := audienceProfile(r.PathValue("id"))
		if !ok {
			return nil, notFound("audience profile")
		}
		return audienceView(prof), nil
	})
}

// codeStates are the made-up states of the project's default branch.
func (s *server) codeStates(p *core.Project) []core.CodeState {
	out := append([]core.CodeState{}, s.wentBack[p.ID]...)
	for i, t := range []string{"feat(sync): keep notes in step between devices", "fix: the list jumped while typing", "feat: dark theme", "refactor: one place for dates",
		"feat(search): find words inside attachments", "fix: crash without a network", "docs: how to run it", "feat: first version", "chore: start"} {
		out = append(out, core.CodeState{Commit: fmt.Sprintf("%x", sha1.Sum([]byte(t))), Subject: t, Author: "Nova", At: demoStart.Add(-time.Duration(i*i+1) * 7 * time.Hour), Delivered: i%3 != 1})
	}
	return out
}
