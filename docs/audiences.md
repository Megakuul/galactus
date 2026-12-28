# Audience profiles and AI traces

Two per-project settings (API: `docs/API.md`, Revision 4). This file records
what they do, why the profiles say what they say, and what was verified
about the three agent CLIs. Research was done on 2026-12-22; every web
source below was accessed that day. Tags as in `docs/spikes/agent-clis.md`:
[RUN] observed by running a command, [CODE] read in the installed binary or
upstream source, [DOCS] read in official documentation, [UNVERIFIED] not
confirmed.

## Audience: who the project is written for

A profile is three things:

- an entry for the UI (`id`, name, one or two sentences);
- an instruction document of about 40 lines, given to every agent between
  the Galactus rules and the owner's defaults. It is the whole mechanism for
  a CLI that loads nothing else, and it is the same text for all of them;
- the same procedures as two Agent Skills, `galactus-finish-task` (the
  checklist before a pull request) and `galactus-write-tests` (the
  profile's testing policy), for CLIs that load skills.

| ID | For | What changes |
|---|---|---|
| `balanced` | default | nothing is added to the instructions; no skills |
| `agents` | code that agents maintain | one short check command; tests for what is not obvious; explicit types and invariants; intent comments; files under about 400 lines; one name per concept; decisions and runnable examples kept current |
| `developers` | code that people maintain | idiom and the surrounding style first; no abstraction before the third use; comments only for a non-obvious why; tests a team would keep; one logical change per commit with a 50-character imperative subject; pull requests written for reviewers |
| `prototype` | answering a question fast | happy path; one smoke test; shortcuts allowed, each marked `SHORTCUT:` and listed under "Debt" in `docs/STATUS.md`; never: secrets in the repository, destructive actions on real data, unasked paid services |
| `production` | real users and data | timeouts, bounded retries and a tested failure path per dependency; structured logs; health check and deploy declaration mandatory; expand/migrate/contract migrations; backwards compatibility; a security checklist per change; rollback stated in the pull request |
| `library` | other people's code depends on it | minimal public surface; semantic versioning with deprecation before removal; every public item documented with a tested example; `CHANGELOG.md`; tests through the public API, on every supported platform before a release (`galactus matrix`) |

How much is tested follows the profile everywhere (D189): with `testing: full` in
its front matter, as `production` has it, a project tests thoroughly; without it
agents run the short check and the tests their change could break.

The texts are `internal/project/audiences/<id>/profile.md` and
`.../skills/<name>/SKILL.md`. A `teaching` profile was considered and left
out to keep the list at six; it is the example of an owner-defined profile
below.

### Changing and overriding

- A project's audience can be changed at any time and applies to sessions
  started afterwards. Every profile document ends with the instruction to
  bring older code in line gradually, in files a task touches anyway, and
  not to rewrite the project unasked.
- The owner's defaults repository may contain `audiences/<id>.md`. For a
  built-in ID it replaces the document (name and description too, when the
  front matter gives them; the built-in skills stay as they are, so replace
  a document in the same spirit or accept that the skills say something
  else). Any other ID matching `[a-z0-9][a-z0-9-]{0,31}` adds a profile,
  listed after the built-in ones, without skills:

  ```markdown
  ---
  name: Teaching
  description: Explanatory code for someone who is learning the language.
  ---
  Explain each non-trivial step in a comment a beginner can follow. ...
  ```

- A project whose profile was removed from the defaults repository works
  as `balanced` until it is given another one.

### Why these rules: established practice and opinion

Marked [established] where the rule is long-standing, broadly agreed or
backed by official documentation or a study, [opinion] where it rests on
individual reports. Keys refer to the source list.

`agents`
- Exact check, lint and single-test commands in a place the agent reads
  [established as vendor documentation: CC, OAI-AM, AMD].
- Keep instruction files short and limited to what cannot be read from the
  code [vendor documentation: CC; HE]. The one controlled study found (ETH)
  reports that repository context files generally did not raise task
  success and added cost. That is why `balanced` adds no text at all, the
  profile documents are capped at about 40 lines, and `agents` pushes rules
  into linters and tests instead of prose.
- Must-never-break rules belong in hooks, CI or linters [established: CC;
  HE as opinion].
- Write a failing test first and see it fail [opinion: SW; CC as example].
- Static types help agents repair code [one study: KF; an older study on
  completion models, VD, found annotations did not help, so the evidence is
  mixed]. The profile asks for explicit types at module boundaries, which
  is also ordinary practice for people.
- Decisions kept in the repository, mechanical limits on file size and
  layering [opinion: HE, one team's report]. The 400-line figure in the
  profile is a rule of thumb of ours, not a number from a source.
- Small modules with a little repetition over deep abstraction: argued by
  one public skill pack (ARC) without evidence we could check [opinion].

`developers`
- Comments explain why; if code needs explaining, simplify it; no
  speculative generality [established: GER].
- Doc comments on exported names, formatter output mandatory, failure
  messages with input, actual and expected [established: GoCR].
- Commit subject of at most 50 characters, imperative, body says why
  [established: CB, TP].
- Many fast unit tests, few end-to-end tests [established: TPY].
- "No abstraction until the third use" is the common rule of three; no
  source was opened for it [opinion].

`production`
- Configuration from the environment, logs to stdout, graceful shutdown
  [established: 12F].
- Review of dependencies, monitoring and change management before launch
  [established: SRE].
- Breaking schema or interface changes as expand, migrate, contract
  [established: PC].
- The security checklist is a short selection in the spirit of OWASP ASVS
  (ASVS); it is not a substitute for a review against ASVS. The OWASP Top
  10 (T10) is an awareness document, not a checklist.

`library`
- Semantic versioning, deprecation before removal [established: SV].
- Changelog layout [established: KAC].
- Add instead of change [established: GoMC].
- Runnable documentation examples for public items [established: RAG].
- `!` for breaking commits [established convention, optional: CC1].

`prototype`
- A prototype answers a question and is thrown away; code that will be
  kept should be thin but production quality [established: TB, SPK].
- Recording shortcuts as deliberate debt [established: TDQ]; the "Debt"
  list in `docs/STATUS.md` and the `SHORTCUT:` marker are our format.

Existing skill packs: none with audience- or stage-based profiles was
found. `anthropics/skills` and `obra/superpowers` hold process skills (TDD,
debugging, planning); `mikkelkrogsholm/dev-skills` has one skill about
agent-readable code (ARC above). The skills here were therefore written for
this purpose and follow the profile documents line by line.

### What each CLI loads

Versions in the dev shell: Claude Code 2.1.347, Codex 0.177.4, Antigravity
`agy` 1.5.29 [RUN `--version`]. No session was started for this research,
so that a skill placed as described is actually listed by the CLI is
**not observed** for any of the three.

| | Claude Code | Codex | Antigravity |
|---|---|---|---|
| Instruction document | reaches it today through the instruction layers (`project.Service.Instructions` / `WriteInstructions`) | same | same |
| Skills supported | yes, on by default [DOCS] | yes, on by default; `codex features list` shows no switch [DOCS, RUN] | yes, on by default [DOCS, CODE] |
| User-level skill directory in a Galactus session | `$CLAUDE_CONFIG_DIR/skills/` [UNVERIFIED in the docs, which name only `~/.claude/skills/`; Galactus already copies the account's `skills` there]. Alternative for one session: `--plugin-dir <dir>` with `<dir>/skills/` [RUN help, DOCS] | `$CODEX_HOME/skills/` [CODE; the docs name `$HOME/.agents/skills`] | `$HOME/.gemini/antigravity-cli/skills/` or `$HOME/.gemini/skills/` [DOCS]; the session has its own `$HOME` |
| Skill front matter | all optional [DOCS] | `name`, `description` required [DOCS] | `description` required; `name` required according to the binary's embedded documentation, optional according to the web documentation |
| Invocation | by description, or `/name` | by description, or `$name` | by description, or `/name` |

The embedded skills use the common denominator, which is also the Agent
Skills specification (AS): `name` equal to the directory name, lower case
with hyphens, and a `description` under 1024 characters
(`TestBuiltinAudiences`). Skills are placed in the session's private
configuration directory, never in the working tree, so they cannot be
committed.

## AI traces

`hidden` (default) or `visible`, per project.

Hidden is enforced three times, because an agent may forget an instruction:

1. **The CLI's own attribution switch**, applied by the session package
   from `project.Service.AgentPolicy`:

   | CLI | Default | Switch |
   |---|---|---|
   | Claude Code | `Co-Authored-By: <model> <noreply@anthropic.com>` on commits and a "Generated with" line in pull requests [DOCS] | settings `{"attribution": {"commit": "", "pr": ""}}` in any settings layer, including `--settings` [DOCS, CODE]. `includeCoAuthoredBy: false` is the deprecated form |
   | Codex | none locally; for ChatGPT logins the backend account setting `commit_attribution_enabled` makes the CLI instruct the model to add `Co-authored-by: Codex <noreply@openai.com>` and a "Generated with" line [CODE] | no local key in 0.177.4 (`codex_git_commit` is listed as removed [RUN]); a `commit_attribution` config key mentioned on the web is [UNVERIFIED]. The owner can turn it off in the account settings |
   | Antigravity | none found [DOCS, CODE negative] | none needed |

2. **The rules** tell the agent not to attribute, not to commit agent tool
   files, and to leave alone what the project already tracks.
3. **The check at push time** (`galactus ship`, the API's ship route; in both delivery modes):
   commits that are not on GitHub yet are scanned for attribution in the
   message (`Co-Authored-By` naming an agent, "Generated with ..." lines,
   agent session links), for an agent as author or committer, and for added
   agent tool paths that the default branch does not track. The push is
   refused with the commit and the finding; nothing is stripped. Pull
   request title and body are checked the same way before anything is
   pushed.

Also when hidden: session branches are `work/<short id>`, and a new
checkout lists the agent tool paths in `.git/info/exclude`, except names
the project already tracks. The memory files under `docs/` are project
documentation in both modes.

Limits, stated plainly:

- The check looks at commits, pull request text and branch names. It does
  not read file contents: a code comment that says "written by an AI" is
  the agent's (and the rules') business.
- The author of session commits is the person who asked, with the name and
  address from **Profile** (D80); without one, Galactus's own identity from
  galactusd's configuration, which says where the commits came from.
- Recognising attribution is pattern matching. A human co-author whose
  trailer reads exactly like an agent's (`Claude <...>`) is refused; a
  full name (`Claude Dupont <...>`) is not.
- History is never rewritten. Switching a project to `hidden` leaves
  earlier attributed commits, tracked agent files and open pull requests
  as they are, and a running session keeps its `galactus/` branch.

When visible: every commit names Galactus and no agent (D187). Claude Code's own
attribution is off here too. git in a session runs a hook on each message
(`project.CommitHook`), named in the session's git configuration, so it runs
beside the project's own hooks, also with `core.hooksPath` (husky). It takes
out co-author lines with an agent's name or no-reply address and ends the
message with `Co-Authored-By: Galactus <address>`, or with
`Assisted-by: Galactus` while no address is set under Settings > Integrations.
Human co-authors stay. The rules tell the agent to add no line of its own. The
hook needs git 2.54 or later, which sessions have; an older git from a project's
own toolchain skips it, and so do commands that write commits without hooks
(`git commit-tree`, `git am`). Pull request bodies end with a line that names
the agent and Galactus. Agent folders may be committed.

## Sources

Collected by web research on 2026-12-22. "partly read" means the page was
not read in full; statements resting on such a page are worth re-checking
before they are relied on further.

- CC: Anthropic, "Best practices for Claude Code", undated, partly read.
  <https://code.claude.com/docs/en/best-practices>
- Anthropic, Claude Code skills, settings and settings reference
  (`attribution`, `includeCoAuthoredBy`), plugins CLI reference, undated.
  <https://code.claude.com/docs/en/skills.md>,
  <https://code.claude.com/docs/en/settings.md>,
  <https://code.claude.com/docs/en/settings-reference>,
  <https://code.claude.com/docs/en/plugins/cli-reference.md>
- AS: Agent Skills specification, undated.
  <https://agentskills.io/specification>
- AMD: AGENTS.md, Agentic AI Foundation, undated. <https://agents.md/>
- OAI-AM: OpenAI, Codex AGENTS.md guide, undated.
  <https://learn.chatgpt.com/docs/agent-configuration/agents-md>
- OpenAI, Codex skills (refers to CLI 0.175/0.176) and config reference.
  <https://learn.chatgpt.com/docs/build-skills>,
  <https://learn.chatgpt.com/docs/config-file/config-reference>
- OpenAI, `codex-rs/ext/git-attribution/src/policy.rs`, default branch.
  <https://github.com/openai/codex>
- Google, Antigravity skills, customization discovery, settings, undated.
  <https://antigravity.google/docs/skills.md>,
  <https://antigravity.google/docs/customization-discovery.md>,
  <https://antigravity.google/docs/settings.md>
- Gemini CLI skills, page updated 2026-04-30.
  <https://geminicli.com/docs/cli/skills/>
- HE: R. Lopopolo (OpenAI), "Harness engineering", 2026-02-11.
  <https://openai.com/index/harness-engineering/>
- ETH: Gloaguen et al., 2026-02-12 (v3 2026-09-29), abstract only.
  <https://arxiv.org/abs/2602.11988>
- KF: Krishnamurthi and Flatt, 2026-06-01, abstract only.
  <https://arxiv.org/abs/2606.01522>
- VD: van Dam et al., MSR 2023, abstract only.
  <https://arxiv.org/abs/2304.12269>
- SW: S. Willison, red/green TDD with agents, about 2026-02.
  <https://simonwillison.net/guides/agentic-engineering-patterns/red-green-tdd/>
- ARC: mikkelkrogsholm/dev-skills, `agent-readable-code`, first seen
  2026-04-20. <https://skills.sh/mikkelkrogsholm/dev-skills/agent-readable-code>
- Skill collections looked at: <https://github.com/anthropics/skills>,
  <https://github.com/obra/superpowers>
- GER: Google engineering practices, "What to look for in a code review",
  undated. <https://google.github.io/eng-practices/review/reviewer/looking-for.html>
- GoCR: Go wiki, Code Review Comments, undated.
  <https://go.dev/wiki/CodeReviewComments>
- CB: C. Beams, "How to Write a Git Commit Message", 2014-08-31.
  <https://cbea.ms/git-commit/>
- TP: T. Pope, "A Note About Git Commit Messages", 2008-04-19.
  <https://tbaggery.com/2008/04/19/a-note-about-git-commit-messages.html>
- CC1: Conventional Commits 1.0.0. <https://www.conventionalcommits.org/en/v1.0.0/>
- TPY: H. Vocke, "The Practical Test Pyramid", 2018-02-26.
  <https://martinfowler.com/articles/practical-test-pyramid.html>
- SRE: Google SRE book, "The Evolving SRE Engagement Model", 2017.
  <https://sre.google/sre-book/evolving-sre-engagement-model/>
- 12F: A. Wiggins, The Twelve-Factor App, updated 2017. <https://12factor.net/>
- ASVS: OWASP ASVS 5.0.0, 2025-05-30. <https://asvs.owasp.org/>
- T10: OWASP Top 10 2025. <https://owasp.org/www-project-top-ten/>
- PC: D. Sato, "ParallelChange", 2014-05-13.
  <https://martinfowler.com/bliki/ParallelChange.html>
- SV: Semantic Versioning 2.0.0. <https://semver.org/spec/v2.0.0.html>
- KAC: Keep a Changelog 1.1.0. <https://keepachangelog.com/en/1.1.0/>
- GoMC: Go blog, "Keeping Your Modules Compatible", 2020-07-07.
  <https://go.dev/blog/module-compatibility>
- RAG: Rust API Guidelines checklist, undated.
  <https://rust-lang.github.io/api-guidelines/checklist.html>
- TB: B. Venners with A. Hunt and D. Thomas, "Tracer Bullets and
  Prototypes", 2003-04-21. <https://www.artima.com/articles/tracer-bullets-and-prototypes>
- SPK: Wikipedia, "Spike (software development)", undated.
  <https://en.wikipedia.org/wiki/Spike_(software_development)>
- TDQ: M. Fowler, "TechnicalDebtQuadrant", 2009-10-14.
  <https://martinfowler.com/bliki/TechnicalDebtQuadrant.html>

Not opened: Ousterhout, "A Philosophy of Software Design" (deep modules
are not cited above for that reason); "The Pragmatic Programmer" (the TB
interview stands in); extremeprogramming.org on spikes (certificate
error).
