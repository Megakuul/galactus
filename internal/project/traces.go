package project

// AI traces (core.Project.AITraces): whether the repository and GitHub may
// show that agents did the work.
//
// Hidden is enforced in three places, because agents forget instructions:
//
//  1. the CLI's own attribution switch, where it has one. The session
//     package applies it; AgentPolicy says what the project wants.
//  2. the instruction text (templates/rules.md.tmpl).
//  3. checkTraces, at push time: the commits about to reach GitHub are
//     scanned and the push is refused with a message that names commit and
//     finding. Nothing is rewritten or stripped here; the agent amends.
//
// Additionally a hidden project's checkouts list the agent tool paths in
// .git/info/exclude, so `git add -A` does not pick them up. Excluding has
// no effect on files the project already tracks, and those are also exempt
// from the check: what a project tracks is the project's business.
//
// The memory files under docs/ are documentation, not traces.

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/megakuul/galactus/internal/core"
)

// NeutralBranchPrefix starts session branches of projects whose AI traces
// are hidden; BranchPrefix ("galactus/") would itself be a trace.
const NeutralBranchPrefix = "work/"

// traceDirs and traceFiles are what agent tools leave in a repository:
// directories by name at any depth, files by base name at any depth.
var (
	traceDirs  = []string{".claude", ".codex", ".gemini", ".agents", ".agent", ".antigravity", ".cursor", ".windsurf", ".aider.tags.cache.v3"}
	traceFiles = []string{
		"CLAUDE.md", "CLAUDE.local.md", "AGENTS.md", "AGENTS.override.md", "GEMINI.md",
		".mcp.json", ".cursorrules", ".cursorignore", ".windsurfrules", ".aider.conf.yml",
		".aider.chat.history.md", ".aider.input.history", ".claudeignore", ".geminiignore", ".codexignore",
	}
	// tracePaths are full paths.
	tracePaths = []string{".github/copilot-instructions.md"}
)

// effectiveTraces reads an empty or unknown stored value as hidden.
func effectiveTraces(v string) string {
	if v == core.AITracesVisible {
		return core.AITracesVisible
	}
	return core.AITracesHidden
}

func tracesHidden(p core.Project) bool { return effectiveTraces(p.AITraces) == core.AITracesHidden }

func checkTracesValue(v string) (string, error) {
	switch v {
	case "", core.AITracesHidden:
		return core.AITracesHidden, nil
	case core.AITracesVisible:
		return core.AITracesVisible, nil
	}
	return "", invalid("ai_traces must be %q or %q, not %q", core.AITracesHidden, core.AITracesVisible, v)
}

// traceRoot returns the agent tool directory or file that p is or lies in
// ("sub/.claude" for "sub/.claude/settings.json"), "" when p is no trace.
func traceRoot(p string) string {
	for _, full := range tracePaths {
		if p == full {
			return p
		}
	}
	parts := strings.Split(p, "/")
	for i, part := range parts[:len(parts)-1] {
		for _, d := range traceDirs {
			if part == d {
				return strings.Join(parts[:i+1], "/")
			}
		}
	}
	base := parts[len(parts)-1]
	for _, f := range traceFiles {
		if base == f {
			return p
		}
	}
	return ""
}

// traceExcludes is what a hidden project's checkout gets in
// .git/info/exclude. tracked are the paths of the commit the session starts
// from: a name the project already tracks somewhere is left out, so new
// files next to tracked ones (a tracked .claude/ directory) stay visible to
// git. The check at push time decides by path and catches the rest.
func traceExcludes(tracked []string) []string {
	have := map[string]bool{}
	for _, p := range tracked {
		if r := traceRoot(p); r != "" {
			have[path.Base(r)] = true
			if r == tracePaths[0] {
				have[r] = true
			}
		}
	}
	var out []string
	for _, d := range traceDirs {
		if !have[d] {
			out = append(out, d+"/")
		}
	}
	for _, f := range traceFiles {
		if !have[f] {
			out = append(out, f)
		}
	}
	for _, f := range tracePaths {
		if !have[f] {
			out = append(out, "/"+f)
		}
	}
	return out
}

var (
	// agentName matches the name part of a Co-Authored-By trailer. It is
	// anchored so that a person called Claude Dupont is not an agent.
	agentName = regexp.MustCompile(`(?i)^(claude( code)?( (opus|sonnet|haiku|fable|\d)[^<]*)?|(openai )?codex( cli)?|chatgpt|gpt-[\w.-]+|gemini( cli)?( [\d.]+[^<]*)?|antigravity( cli)?|(github )?copilot|cursor( agent)?|aider[^<]*|devin( ai)?|jules|google-labs-jules\[bot\]|windsurf|galactus)$`)
	// agentEmail matches addresses agent tools sign with.
	agentEmail = regexp.MustCompile(`(?i)@(anthropic\.com|openai\.com|cursor\.com|aider\.chat|devin\.ai)>?$|^<?(copilot|cursoragent|google-labs-jules\[bot\])@`)
	coAuthor   = regexp.MustCompile(`(?im)^[ \t]*co-authored-by:[ \t]*(.*?)[ \t]*$`)
	// generatedLine matches "Generated with [Claude Code](...)" and its
	// relatives, and the links those lines carry.
	generatedLine = regexp.MustCompile(`(?im)^.*(\bgenerated (with|by) |🤖)[^\n]*\b(claude|codex|chatgpt|openai|gemini|antigravity|copilot|cursor|aider|devin|galactus)\b.*$|^.*(claude\.com/claude-code|claude\.ai/code|openai\.com/codex|chatgpt\.com/codex)\b.*$`)
)

// attributionIn returns the first line of text that attributes the work to
// an agent, "" if there is none.
func attributionIn(text string) string {
	for _, m := range coAuthor.FindAllStringSubmatch(text, -1) {
		name, email, _ := strings.Cut(m[1], "<")
		if agentName.MatchString(strings.TrimSpace(name)) || agentEmail.MatchString("<"+strings.TrimSpace(email)) {
			return strings.TrimSpace(m[0])
		}
	}
	if m := generatedLine.FindString(text); m != "" {
		return strings.TrimSpace(m)
	}
	return ""
}

// checkTraces refuses, for a project with hidden traces, a push of tip when
// a commit that is not published yet (on GitHub, or for a project without
// GitHub on its default branch) carries agent attribution or adds an
// agent tool path the default branch does not track. repo is repo.git with
// refs/remotes/origin/* current.
func (s *Service) checkTraces(ctx context.Context, p core.Project, repo, tip string) error {
	if !tracesHidden(p) {
		return nil
	}
	const sep, rec = "\x1f", "\x1e"
	// What is published already: GitHub's branches, or for a project without
	// GitHub the default branch of repo.git (which only ever holds what was
	// delivered).
	published := []string{tip, "--not", "--remotes=origin"}
	base := "refs/remotes/origin/" + p.DefaultBranch
	if p.GitHubRepo == "" {
		base = "refs/heads/" + p.DefaultBranch
		if sha, _ := s.revParse(ctx, repo, base); sha != "" {
			published = append(published, sha)
		}
	}
	out, err := s.git(ctx, repo, append([]string{"log", "--format=%H" + sep + "%an <%ae>" + sep + "%cn <%ce>" + sep + "%s" + sep + "%B" + rec}, published...)...)
	if err != nil {
		return err
	}
	// The commit identity may itself look like an agent's ("galactus" is the
	// default). The configured one stays exempt next to the current one:
	// commits made before the owner changed it may still be unpushed.
	_, ownName, _ := s.identity()
	subjects := map[string]string{}
	var problems []string
	found := func(sha, what string) {
		problems = append(problems, fmt.Sprintf("commit %s (%q) %s", shortSHA(sha), subjects[sha], what))
	}
	for _, r := range strings.Split(out, rec) {
		f := strings.SplitN(strings.TrimLeft(r, "\n"), sep, 5)
		if len(f) != 5 {
			continue
		}
		sha := f[0]
		subjects[sha] = f[3]
		if line := attributionIn(f[4]); line != "" {
			found(sha, fmt.Sprintf("has the line %q in its message", line))
		}
		for i, who := range []string{"author", "committer"} {
			name, email, _ := strings.Cut(f[1+i], " <")
			if agentEmail.MatchString("<"+email) || (agentName.MatchString(name) && !strings.EqualFold(name, ownName) && !strings.EqualFold(name, s.cfg.GitName)) {
				found(sha, fmt.Sprintf("names %q as its %s", f[1+i], who))
			}
		}
	}

	// Added paths. A merge is compared with its first parent, so merging
	// the default branch shows what that brought in; those paths are
	// tracked by the project and pass below.
	out, err = s.git(ctx, repo, append([]string{"log", "--format=" + rec + "%H", "--name-only", "--diff-filter=A", "--no-renames",
		"--diff-merges=first-parent", "-z"}, published...)...)
	if err != nil {
		return err
	}
	type added struct{ sha, path, root string }
	var adds []added
	roots := map[string]bool{}
	for _, r := range strings.Split(out, rec) {
		f := strings.Split(r, "\x00")
		sha := strings.TrimSpace(f[0])
		for _, name := range f[1:] {
			name = strings.TrimLeft(name, "\n")
			if root := traceRoot(name); root != "" {
				adds = append(adds, added{sha, name, root})
				roots[root] = true
			}
		}
	}
	if len(adds) > 0 {
		tracked := map[string]bool{}
		if sha, _ := s.revParse(ctx, repo, base); sha != "" {
			args := []string{"ls-tree", "-r", "-z", "--name-only", base, "--"}
			for r := range roots {
				args = append(args, r)
			}
			// Literal: a path may contain pathspec magic characters.
			ls, err := s.gitWith(ctx, repo, gitOpts{env: []string{"GIT_LITERAL_PATHSPECS=1"}}, args...)
			if err != nil {
				return err
			}
			for _, name := range strings.Split(ls, "\x00") {
				if r := traceRoot(name); r != "" {
					tracked[r] = true
				}
			}
		}
		seen := map[string]bool{}
		for _, a := range adds {
			if tracked[a.root] || seen[a.sha+"\x00"+a.root] {
				continue
			}
			seen[a.sha+"\x00"+a.root] = true
			found(a.sha, fmt.Sprintf("adds the agent tool path %q", a.path))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	if len(problems) > 8 {
		problems = append(problems[:8], fmt.Sprintf("and %d more", len(problems)-8))
	}
	return invalid("nothing was pushed: this project hides AI traces, and %s. Rewrite the commit so that it carries no agent attribution "+
		"and does not add agent tool files (the last commit with `git commit --amend`, an earlier one with `git rebase -i`; "+
		"`git rm --cached <path>` takes a file out of a commit and keeps it on disk), then run `galactus ship` again. "+
		"Files the project already tracked are not affected", strings.Join(problems, "; "))
}

// agentDisplayName is how an agent is named in pull request notes.
func agentDisplayName(agent core.AgentKind) string {
	switch agent {
	case core.AgentClaude:
		return "Claude Code"
	case core.AgentCodex:
		return "Codex"
	case core.AgentGemini:
		return "Gemini CLI"
	case core.AgentAntigravity:
		return "Antigravity"
	}
	return "an AI agent"
}

// AssistedByTrailer names Galactus as the helper on commits whose author is
// the owner. It is not a co-author: GitHub would look for an account.
const AssistedByTrailer = "Assisted-by: Galactus"

// writeAssistedByHook makes every commit in the clone at dir end with
// AssistedByTrailer, once. The line is a courtesy, so the hook never stops a
// commit; a project that sets core.hooksPath runs its own hooks instead.
func writeAssistedByHook(dir string) error {
	hooks := filepath.Join(dir, ".git", "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		return err
	}
	script := "#!/bin/sh\n# Galactus: Settings > Integrations > Commit identity.\n" +
		"git interpret-trailers --in-place --if-exists addIfDifferent --trailer '" + AssistedByTrailer + "' \"$1\" || true\n"
	return os.WriteFile(filepath.Join(hooks, "prepare-commit-msg"), []byte(script), 0o755)
}

// CoAuthorTrailer is the commit trailer for an agent in a project with
// visible traces. Claude Code and Codex write these themselves; the address
// for Google's CLIs is Galactus's choice, as they define none
// (docs/audiences.md).
func CoAuthorTrailer(agent core.AgentKind) string {
	switch agent {
	case core.AgentClaude:
		return "Co-Authored-By: Claude <noreply@anthropic.com>"
	case core.AgentCodex:
		return "Co-authored-by: Codex <noreply@openai.com>"
	case core.AgentGemini:
		return "Co-Authored-By: Gemini <noreply@google.com>"
	case core.AgentAntigravity:
		return "Co-Authored-By: Antigravity <noreply@google.com>"
	}
	return ""
}

// prBody applies the project's setting to a pull request text: hidden
// refuses attribution in it, visible ends the body with one line naming the
// agent and Galactus.
func prBody(p core.Project, agent core.AgentKind, title, body string) (string, error) {
	if tracesHidden(p) {
		if line := attributionIn(title + "\n" + body); line != "" {
			return "", invalid("this project hides AI traces, and the pull request text has the line %q. Remove it and run `galactus ship` again", line)
		}
		return body, nil
	}
	note := "Written by " + agentDisplayName(agent) + " with Galactus."
	if strings.HasSuffix(strings.TrimSpace(body), note) {
		return body, nil
	}
	if strings.TrimSpace(body) == "" {
		return note, nil
	}
	return strings.TrimRight(body, "\n") + "\n\n---\n" + note, nil
}

// AgentPolicy is what the session package must apply when it launches an
// agent CLI for a project. It is data: this package does not configure CLIs.
type AgentPolicy struct {
	// AITraces is core.AITracesHidden or core.AITracesVisible.
	AITraces string `json:"ai_traces"`
	// Attribution says whether the CLI's own commit and pull request
	// attribution stays on. False: switch it off where the CLI has a switch
	// (Claude Code: settings {"attribution": {"commit": "", "pr": ""}}).
	Attribution bool `json:"attribution"`
	// BranchPrefix is the prefix of new session branches of the project.
	BranchPrefix string `json:"branch_prefix"`
	// Audience is the project's profile.
	Audience core.AudienceProfile `json:"audience"`
	// Skills are the profile's procedures as Agent Skills, to be written
	// into the CLI's user-level skills directory of the session (never into
	// the checkout): <dir>/<RelPath>. Empty for profiles without skills.
	Skills []SkillFile `json:"skills"`
}

// AgentPolicy returns the project's current settings for a new session.
func (s *Service) AgentPolicy(ctx context.Context, projectID string) (AgentPolicy, error) {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return AgentPolicy{}, err
	}
	a := s.audienceFor(ctx, p.Audience)
	pol := AgentPolicy{
		AITraces:     effectiveTraces(p.AITraces),
		Attribution:  !tracesHidden(p),
		BranchPrefix: branchPrefix(p),
		Audience:     a.AudienceProfile,
		Skills:       append([]SkillFile{}, a.skills...),
	}
	return pol, nil
}
