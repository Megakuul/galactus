# Spike: the agent CLIs in headless mode

Researched 2026-12-21 for `internal/agent`. None of the CLIs is installed on
the development machine; they were run from nixpkgs (`nix run nixpkgs#…`),
never logged in. So **no turn against a real model with a real subscription
was observed for any CLI.** What "verified" means is stated per fact:

- **[RUN]** observed by running the nixpkgs binary. Claude Code turns ran
  against a local mock of the Messages API with a fake OAuth token, inside a
  bubblewrap sandbox without network; Codex and Gemini were run logged out
  (their error paths are real, their success paths are not).
- **[CODE]** read in the shipped bundle or the upstream source at the
  matching tag.
- **[DOCS]** official documentation only.
- **UNVERIFIED** could not be confirmed; the adapter may be wrong here.

Versions: Claude Code 2.1.318, Codex CLI 0.166.0, Gemini CLI 0.47.0 (the
versions in nixpkgs on that day; upstream Gemini CLI was at 0.74.1, and the
vendors' docs describe newer versions than these in places).

The second wave re-ran the Claude Code work against the versions the dev
shell has now (Claude Code 2.1.347, Codex CLI 0.177.4, Gemini CLI 0.47.0) and
added streaming, background work, sub-agents, compaction, model selection
and per-session instructions. That is the section "Second wave" below; where
it contradicts an older paragraph, the older paragraph says so.

The parser samples in `internal/agent/testdata/` are built from the lines
captured or documented below. The fake CLI in `internal/agent/fakecli`
speaks the same formats; it proves the process handling, not the CLIs.

## Summary

| | Claude Code | Codex CLI | Gemini CLI |
|---|---|---|---|
| Headless command | `claude -p --input-format stream-json --output-format stream-json --verbose` | `codex exec --json … -` | `gemini --output-format stream-json --prompt …` |
| Process model | one process, many turns, messages on stdin | one process per turn | one process per turn |
| Resume | `--resume <uuid>`; first start `--session-id <uuid>` (ours) | `codex exec … resume <thread-id> -` (ID from `thread.started`) | `--resume <uuid>`; first start `--session-id <uuid>` (ours) |
| Interrupt | `control_request` `interrupt` on stdin, process stays | SIGINT, process exits 1 | SIGINT, process exits 0 |
| No permission prompts | `--permission-mode bypassPermissions` | `--dangerously-bypass-approvals-and-sandbox` | `--approval-mode yolo --skip-trust` |
| Config home | `CLAUDE_CONFIG_DIR` | `CODEX_HOME` | `GEMINI_CLI_HOME` (config in `$GEMINI_CLI_HOME/.gemini`) |
| End-of-turn hook | `Stop` hook via `--settings <file>` | `Stop` hook via `-c hooks.Stop=…` | `AfterAgent` hook via `GEMINI_CLI_SYSTEM_SETTINGS_PATH` |
| Usage limit | `result` with `api_error_status: 429`; reset time in `rate_limit_event` | text "hit your usage limit … try again at …" in `turn.failed` | text "exhausted your daily quota …" in `result` |
| Usage numbers | `rate_limit_event` (5 h and 7 day utilization) | rollout file `token_count.rate_limits` | none in headless mode |
| Login | `claude auth login --claudeai` | `codex login --device-auth` | interactive UI with `NO_BROWSER=true` |

The biggest caveats, before the details:

1. **Gemini CLI no longer serves consumer Google logins.** Google's
   deprecation page says that from 2026-06-18 requests for Gemini Code Assist
   for individuals, Google AI Pro and Google AI Ultra are no longer served,
   that this "also applies to usage of Gemini CLI", and that "you can no
   longer use the Login with Google option to access … Gemini CLI"
   [DOCS, <https://developers.google.com/gemini-code-assist/docs/deprecations/code-assist-individuals>].
   The Google Developers Blog (2026-05-19) names Antigravity CLI (`agy`) as
   the successor and says Gemini CLI "will remain accessible via paid Gemini
   and Gemini Enterprise Agent Platform API keys"
   [DOCS, <https://developers.googleblog.com/an-important-update-transitioning-gemini-cli-to-antigravity-cli>].
   Requirement R2.1 (subscription, not API key) can therefore not be met with
   Gemini CLI for a personal subscription. The adapter is complete against
   the CLI's formats and works for whatever login Google still serves
   (Code Assist Standard/Enterprise were stated as unchanged, with a separate
   deprecation schedule that was not read). `agy` was researched afterwards
   and has its own adapter; see "Antigravity CLI 1.5.29" below, which is not
   part of the table above.
2. **Subscription terms for unattended, pooled use were not researched here**
   (STATUS.md lists it as open; it is the basis of D2).
3. Everything about real usage limits is reconstructed: Claude's from header
   names in the bundle fed through a mock, Codex's and Gemini's from source.

## Claude Code 2.1.318

Sources: `claude --help` and runs of the nixpkgs binary; strings of its
bundle; <https://code.claude.com/docs/en/headless>,
`/agent-sdk/typescript`, `/cli-reference`, `/sessions`, `/permission-modes`,
`/authentication`, `/hooks`, `/sandboxing`, `/errors`, `/settings-reference`.

### Headless protocol

- `-p/--print` with `--output-format stream-json` **requires `--verbose`**;
  without it: exit 1, "When using --print, --output-format=stream-json
  requires --verbose" [RUN].
- `--input-format stream-json` keeps the process alive across turns until
  stdin reaches EOF [RUN]. A user message is one line [RUN]:
  `{"type":"user","message":{"role":"user","content":"hello"}}`
- Every turn ends with exactly one `{"type":"result",…}` line; `system/init`
  (carrying `session_id`) is emitted at the start of every turn [RUN].
- Output line types seen [RUN]: `system` (`init`, `status`, `notification`,
  `permission_denied`, hook events with `--include-hook-events`),
  `assistant` (complete message, content blocks `text`, `thinking`,
  `tool_use`), `user` (`tool_result` blocks; synthetic text such as stop-hook
  feedback and `[Request interrupted by user]`), `rate_limit_event`,
  `control_response`, `result`. `stream_event` only with
  `--include-partial-messages` (requested since the second wave; the lines
  are shown live and not stored). `system/api_retry` is [DOCS].
- **`result.subtype` is not the verdict**: login and API failures arrive as
  `subtype:"success"` with `is_error:true` [RUN]. The parser keys on
  `is_error`, `api_error_status`, `api_error` and `terminal_reason`.
- Interrupt [RUN]: writing
  `{"type":"control_request","request_id":"…","request":{"subtype":"interrupt"}}`
  yields a `control_response`, then a `result` with
  `subtype:"error_during_execution"`, `terminal_reason:"aborted_streaming"`;
  the process stays alive and the next message runs normally. SIGINT instead
  ends the process about a second later (exit 0); SIGTERM gives exit 143 and
  no result.
- Claude Code starts turns on its own when a background task ends, each
  with its own `result` [RUN in the second wave, see there]. The first wave
  discarded such a result while idle and could end a user turn early on one;
  both are fixed.

### Resume

- `--session-id <uuid>` starts a conversation under a chosen ID; `--resume
  <id>` continues and keeps the ID; an ID that exists is refused for
  `--session-id` ("Session ID … is already in use."), an unknown one for
  `--resume` ("No conversation found with session ID: …") [RUN].
- Transcripts: `<CLAUDE_CONFIG_DIR>/projects/<cwd with non-alphanumerics as
  ->/<session-id>.jsonl` [RUN]. `-p --resume <id>` from another directory
  worked [RUN]; the sandbox keeps the path identical anyway.
- Interactive `claude --resume <id>` on a session created with `-p`: [DOCS],
  not run (needs a TTY and a login). **UNVERIFIED**: that an interactive
  resume keeps the session ID, which `Attach` relies on.
- Two processes on one conversation corrupt it [DOCS]; the manager stops the
  headless process before starting the interactive one.

### Permissions

- `--permission-mode bypassPermissions` (same as
  `--dangerously-skip-permissions`) ran a writing Bash command with no
  prompt on a new config directory in `-p` mode [RUN].
- Interactive mode shows a one-time acceptance dialog, skipped when
  `skipDangerousModePermissionPrompt: true` is in user, local, `--settings`
  or managed settings [CODE, DOCS]. The adapter sets it in the `--settings`
  file. Not run interactively.
- As root the mode is refused unless `IS_SANDBOX=1` (or
  `CLAUDE_CODE_BUBBLEWRAP`) is set [CODE; undocumented; not executed]. The
  manager sets `IS_SANDBOX=1` only when the sandbox is enabled.

### Config home and login

- `CLAUDE_CONFIG_DIR` relocates `.claude.json`, `projects/`, `sessions/`,
  `plugins/` [RUN], `settings.json` [DOCS] and `.credentials.json` on Linux
  [CODE, DOCS; not exercised without a login].
- The CLI still creates empty directories under `$HOME` (`~/.claude/…`,
  `~/.config/anthropic`, `~/.cache`) [RUN]; every session has its own home.
- `ANTHROPIC_API_KEY` in the environment wins over the subscription login in
  `-p` mode [RUN]. The session environment is built from nothing, so no such
  variable can reach the CLI.
- Login: `claude auth login --claudeai` [RUN, help]; it prints a URL and
  takes a pasted code when no browser opens [CODE string, DOCS]. Not run.
  `claude setup-token` tokens have only the inference scope [DOCS] and are
  not used.

### Stop hook

- Settings passed with `--settings <file>` are an extra layer; hooks defined
  there run in `-p` mode [RUN]:
  `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"…","timeout":30}]}]}}`
- The hook receives JSON on stdin including `stop_hook_active` [RUN].
  Printing `{"decision":"block","reason":"…"}` with exit 0 makes the CLI add
  a synthetic user message "Stop hook feedback:\n<reason>" and continue the
  **same** turn; the second Stop has `stop_hook_active:true`; one `result`
  at the end [RUN].
- Stop does not fire on API errors or user interrupts [DOCS; RUN for the
  not-logged-in case].
- This is reliable enough to be the primary memory enforcement for Claude.
  The manager still checks: the hook leaves a marker, and if the marker is
  missing after a turn the manager runs the same check itself.

### Own sandbox

Off by default [RUN, DOCS]. Enabled inside an outer bubblewrap it nested
without error [RUN, with a permissive outer sandbox; a strict one was not
tried]. Galactus leaves it as the project's settings have it.

### Usage limits

- `rate_limit_event` lines carry `rate_limit_info` with `status`
  (`allowed|allowed_warning|rejected`), `resetsAt` (epoch seconds),
  `rateLimitType`, and `unifiedWindows.{five_hour,seven_day}.{utilization
  (0–1), resetsAt}` [RUN against the mock; schema from CODE;
  `unifiedWindows` is marked internal]. Mapped to `core.Usage`.
- A hit limit [RUN against the mock's 429]: `rate_limit_event` with
  `status:"rejected"`, a synthetic assistant message, then
  `result` with `is_error:true, api_error_status:429,
  api_error:"usage_limit_reached"`, exit 1. The text ("You've hit your 5-hour
  limit · resets 9:32pm (Europe/Paris)") is not parsed; docs for newer
  versions word it differently.
- **UNVERIFIED**: the real server's header set and therefore the exact
  content of these lines for a real subscription.

### Refusals by the provider's safety filter (all CLIs)

Run on 2026-12-24 against a mock API that refuses; no real refusal was seen.

- Claude Code 2.1.354 [RUN]: tries the same model once more, then an older one
  if there is a fallback (`system/model_refusal_fallback`, `trigger:"refusal"`;
  Sonnet 5.6 to Sonnet 5, none for Haiku 5.5). If that ends it:
  `system/model_refusal_no_fallback` with `api_refusal_category` (`cyber`, others,
  or null), a synthetic assistant message with `stop_reason:"refusal"`, and a
  `result` with `is_error:true, stop_reason:"refusal"`, exit 1.
- Codex 0.179.0 [RUN]: only the server's text, in `error` and `turn.failed`; the
  code (`cyber_policy`, `bio_policy`, `invalid_prompt`) is not printed. The texts
  matched are from the binary [CODE] and OpenAI's API.
- Antigravity 1.6.2 [RUN]: five requests, then `result` with `status:"ERROR"` and
  "… blocked by content safety filters: PROHIBITED_CONTENT", exit 3.
- Gemini CLI 0.47.0 [RUN]: cannot be told. A blocked prompt and a `SAFETY` finish
  both end as "Invalid stream: The model returned an empty response or malformed
  tool call.", which it also says about a broken answer. Not a refusal for us.

## Codex CLI 0.166.0

Sources: `codex --help` and subcommands, runs of the nixpkgs binary logged
out, source at tag `rust-v0.166.0` (`codex-rs/exec/src/exec_events.rs`,
`event_processor_with_jsonl_output.rs`, `protocol/src/error.rs`,
`hooks/src/events/stop.rs`, `linux-sandbox/README.md`,
`rollout/src/policy.rs`, `login/src/auth/manager.rs`), and
<https://learn.chatgpt.com/docs/> (`hooks`, `non-interactive-mode`, `auth`,
`app-server`; `developers.openai.com/codex` redirects there).

Gone in this version, contrary to older descriptions [RUN]: `--full-auto`,
`-a/--ask-for-approval` on `exec`, `codex mcp-server`, `codex proto`.

### Headless protocol

- `codex exec --json [PROMPT]`; with `-` the prompt is read from stdin
  [RUN]. With a prompt argument and a piped stdin codex waits for EOF, so
  stdin is always closed.
- One turn per process [RUN]. Events (schema from CODE; the failure
  sequence was captured [RUN], the success items were not):
  `thread.started {thread_id}`, `turn.started`, `turn.completed {usage}`,
  `turn.failed {error:{message}}`, `error {message}`,
  `item.started|updated|completed {item:{id,type,…}}` with item types
  `agent_message`, `reasoning`, `command_execution`, `file_change`,
  `mcp_tool_call`, `collab_tool_call`, `web_search`, `todo_list`, `error`.
- Top-level `error` is also used for retry notices and `error` items for
  warnings [RUN]; only `turn.failed` or the exit status is terminal.
- `codex app-server` (JSON-RPC over stdio, long-lived, with `turn/interrupt`
  and rate-limit notifications) exists and is what `exec` uses internally,
  but its help calls it experimental and the client must answer approval
  requests. Not used. It would be the way to get one process for many turns
  and live usage numbers.

### Resume

- `codex exec [options] resume <thread-id> -`; `-C` and `-s` are rejected
  after `resume` and must come before it [RUN]. Unknown ID: exit 1,
  "no rollout found for thread id …" [RUN].
- Rollouts: `$CODEX_HOME/sessions/YYYY/MM/DD/rollout-<ts>-<thread-id>.jsonl`
  [RUN]. Resume by ID worked from another directory [RUN].
- **UNVERIFIED**: resuming a thread after a successful turn (no login), that
  the options given before `resume` take effect for the resumed turn, and
  interactive `codex resume <id>` on a thread created by `exec`.

### Interrupt

SIGINT: codex interrupts the turn, records `turn_aborted` in the rollout and
exits 1 with no terminal JSON event [RUN, CODE]. SIGTERM kills it at once
(exit 143) [RUN]. **UNVERIFIED**: resuming after an interrupt.

### Permissions and own sandbox

- `exec` never asks (approval policy `never`) and defaults to a read-only
  sandbox [RUN, CODE].
- `--dangerously-bypass-approvals-and-sandbox` is accepted by `exec`,
  `exec resume` and `resume`; help text: "Intended solely for running in
  environments that are externally sandboxed" [RUN]. This is what the
  adapter uses.
- Codex's own sandbox is bubblewrap plus seccomp. Nested in an outer
  bubblewrap it worked when user namespaces were allowed and `/tmp` was
  writable, and failed with `--disable-userns` on the outer one [RUN].
  `workspace-write` would cut off the network and the agent socket.

### Config home and login

- `CODEX_HOME` holds `auth.json`, `config.toml`, `sessions/`, several SQLite
  files [RUN]. It must be writable and not under `/tmp` (codex warns) [RUN].
- `codex login --device-auth` for servers [RUN, help]. Device-code login is
  beta and has to be enabled in the ChatGPT security settings [DOCS]. The
  default browser flow needs a callback on `localhost:1455`.
- `CODEX_API_KEY` in the environment takes precedence over the ChatGPT login
  [CODE]; the session environment contains neither it nor `OPENAI_API_KEY`.
- Credential store defaults to a file [CODE].

### Stop hook

- The hooks feature is on by default (`codex features list`) [RUN]. Hooks
  can be given on the command line:
  `-c 'hooks.Stop=[{hooks=[{type="command",command="…"}]}]'` [RUN for
  `SessionStart`].
- Hooks that are not trusted are **skipped silently** unless
  `--dangerously-bypass-hook-trust` is given [RUN].
- Stop hook protocol: stdin has `stop_hook_active`; stdout JSON
  `{"decision":"block","reason":"…"}` continues the turn with the reason as
  prompt [CODE, DOCS].
- **UNVERIFIED**: that Stop fires at the end of a successful `exec` turn
  (it did not fire on the failed turn that could be run). Because of this
  the manager-level memory check is what actually guarantees R3.3 for Codex;
  the hook takes over on its own if it runs.

### Usage limits

- Text only, in `error` and `turn.failed`, exit 1: "You’ve hit your usage
  limit. … try again at {time}." with a typographic apostrophe; variants for
  credits and spend caps; time is local, `3:04 PM` today or
  `Dec 22nd, 2026 3:04 PM` otherwise [CODE; not observed]. The parser matches
  the phrase and reads the time when it parses; otherwise the manager assumes
  one hour and says so.
- Rate-limit snapshots are not in `exec --json` [CODE]. They are stored in
  the rollout as `token_count` events with
  `rate_limits.{primary,secondary}.{used_percent,window_minutes,resets_at}`
  [CODE]; the adapter reads the last one after each turn. **UNVERIFIED**
  live: no such line appears logged out.

## Gemini CLI 0.47.0

Sources: `gemini --help` and runs of the nixpkgs binary, its unminified
bundle (`nonInteractiveCli.ts`, `googleQuotaErrors.ts`, policies), bundled
docs (`docs/cli/headless.md`, `session-management.md`, `trusted-folders.md`,
`acp-mode.md`, `docs/hooks/reference.md`), and the two Google pages cited in
the summary.

### Headless protocol

- `-p/--prompt`, `-o/--output-format text|json|stream-json` [RUN]. There is
  no stdin streaming mode; one prompt per process [RUN, CODE]. Piped stdin
  is read to EOF and prepended to the prompt, so it is closed empty (or
  carries a prompt too long for an argument).
- stream-json events [RUN for `init`, user `message`, error `result`; CODE
  for the rest]: `init {session_id, model}`, `message {role, content,
  delta}`, `tool_use {tool_name, tool_id, parameters}`, `tool_result
  {tool_id, status, output|error}`, `error {severity, message}` (not fatal),
  `result {status, stats, error?}`. Assistant text arrives only as deltas
  (the parser joins them); thoughts are not emitted.
- stderr is noisy and is never parsed as conversation.
- ACP (`--acp`) is the only long-lived mode: a different JSON-RPC protocol
  where the client serves files and permission requests. Not used.

### Resume

- `--session-id <uuid>` starts under a chosen ID, `--resume <uuid>`
  continues; both worked with `-p` and showed the ID in `init` [RUN]. Bad
  ID: exit 42.
- Sessions: `$GEMINI_CLI_HOME/.gemini/tmp/<project slug>/chats/…jsonl`,
  keyed by absolute working directory [RUN].
- **UNVERIFIED**: resuming a session that has real model replies (sessions
  whose only turn failed behaved oddly on resume), and interactive resume of
  a headless session [CODE only].

### Interrupt

`bin/gemini` re-spawns itself and the parent swallows signals; with
`GEMINI_CLI_NO_RELAUNCH=true` it runs single-process [CODE; the variable
was seen in a child's environment]. On SIGINT the CLI cleans up and exits
**0** without a `result` line [CODE, not run]. The parser treats "ended
without a result after we asked it to stop" as interrupted.

### Permissions and trust

- `--approval-mode yolo` allows all tools [CODE]. Without it, a tool that
  needs confirmation fails in headless mode [CODE].
- Folder trust is on by default in this build: headless in an untrusted
  folder exits 55; `--skip-trust` or `GEMINI_CLI_TRUST_WORKSPACE=true`
  overrides [RUN]. The adapter sets both.

### Config home and login

- `GEMINI_CLI_HOME` replaces the home directory; configuration, sessions and
  `oauth_creds.json` (plaintext, 0600) are in `$GEMINI_CLI_HOME/.gemini`
  [RUN for the directory, CODE for the credentials].
- Login is only possible in the interactive UI; with `NO_BROWSER` it prints
  a URL and asks for the code [CODE]. See the summary for which accounts can
  still log in. With no credentials headless exits 41 with a message on
  stderr only [RUN].
- `GEMINI_API_KEY` selects API-key auth unless settings select
  `oauth-personal` [RUN]; the session environment does not contain it.

### AfterAgent hook

- Hooks are enabled by default and run in headless mode; a settings file
  named by `GEMINI_CLI_SYSTEM_SETTINGS_PATH` is loaded with highest
  precedence [RUN for `SessionStart` and `BeforeAgent`].
- `AfterAgent` gets `stop_hook_active`; `{"decision":"deny","reason":"…"}`
  sends the reason to the model as a new prompt [DOCS, CODE; **not run**,
  it needs a model reply].
- **UNVERIFIED**: whether hooks from the system settings file are merged
  with or replace hooks in the user's settings. As with Codex, the manager's
  own check is the guarantee.

### Own sandbox

Off unless `--sandbox`, `GEMINI_SANDBOX` or `tools.sandbox` enable it; a
second mechanism `security.toolSandboxing` (default off) wraps tools in
bubblewrap [CODE]. The adapter sets `GEMINI_SANDBOX=false` and both settings
to false in its settings file.

### Quota

- Text only: "You have exhausted your daily quota on this model.",
  "Suggested retry after <delay>.", reasons `QUOTA_EXHAUSTED`,
  `RATE_LIMIT_EXCEEDED` [CODE; not observed]. The exit status is the HTTP
  status modulo 256 (a 400 gave 144 [RUN]), so only the text is used.
- 429 and 5xx are retried with backoff first (10 attempts) [CODE]; a turn
  can stall for minutes before it fails.
- Remaining quota is not available in headless mode.

## Antigravity CLI 1.5.29

Researched 2026-12-21 for `internal/agent/antigravity.go`, after the three
sections above. `agy` is closed source: there is no repository to read, so
"the CLI's repository and release notes" means Google's documentation, its
changelog, and the binary itself.

Sources, all fetched on 2026-12-21:

- The binary from nixpkgs (`antigravity-cli` 1.5.29, released 2026-12-11;
  upstream was at 1.5.30 of 2026-12-12): `--help`, `agy help <subcommand>`,
  runs, the documentation it unpacks into `~/.gemini/antigravity-cli/builtin`
  (`skills/agy-customizations/docs/hooks.md` and others), its strings.
- <https://antigravity.google/docs/> (every page has a Markdown mirror at
  the same URL plus `.md`): `cli/headless`, `cli/reference`, `install`,
  `hooks`, `settings`, `permissions`, `cli/troubleshooting`,
  `cli/commands/usage`, `customization-discovery`, `rules`, `plugins`,
  `business/networking`, `faq`, `changelog`.
- <https://antigravity.google/terms>.
- The two Google pages about Gemini CLI named in the summary.

What the tags mean here, in addition to the list at the top:

- **[RUN]** observed with the real binary. Logged out for everything about
  accounts. Turns were run in the CLI's documented API-key mode
  (`modelProvider: "gemini"`, `GEMINI_API_KEY`, `GOOGLE_GEMINI_BASE_URL`)
  against a local stand-in for the Gemini API: the whole CLI ran (agent
  loop, tools, hooks, conversation store, output stream), only the model
  was scripted. **No turn was run with a Google account**, so everything
  that depends on the account backend is not [RUN].
- **[CODE]** here means a string found in the binary, nothing more.

### Is the claim about Gemini CLI true?

Yes, from Google's own pages:

- Deprecation page, last updated 2026-12-05: "Starting June 18, 2026,
  Gemini Code Assist IDE extensions stopped serving requests for the Gemini
  Code Assist for individuals, Google AI Pro, and Google AI Ultra tiers.
  This also applies to usage of Gemini CLI. As part of the deprecation, you
  can no longer use the Login with Google option to access the IDE
  extensions or Gemini CLI." [DOCS,
  <https://developers.google.com/gemini-code-assist/docs/deprecations/code-assist-individuals>]
- Google Developers Blog, published 2026-05-19: "Starting today,
  Antigravity CLI is available to everyone. On June 18, 2026, Gemini CLI and
  Gemini Code Assist IDE extensions will stop serving requests for Google AI
  Pro and Ultra, as well as those using it free of charge using Gemini Code
  Assist for individuals." [DOCS,
  <https://developers.googleblog.com/an-important-update-transitioning-gemini-cli-to-antigravity-cli>]
- The Antigravity documentation lists personal Google Accounts (free, AI
  Pro, AI Ultra) as what the CLI signs in with [DOCS, `install`, `plans`].

### Are headless use and a personal subscription allowed together?

The Terms of Service (<https://antigravity.google/terms>, no date on the
page) forbid "(a) using entitlements or credentials (such as OAuth tokens)
provided by the Antigravity service directly within third-party software,
tools, or services outside the official Antigravity runtime; (b) modifying
or bypassing the Antigravity runtime, or repurposing the Antigravity harness
to act as a raw model proxy for an external agent loop or inference backend;
or (c) sharing, pooling, or reselling individual entitlements across
multiple users." and continue: "However, running the unmodified Antigravity
harness through its supported interfaces—such as wrapping it with a
third-party user interface (e.g., via agent client protocol), calling it as
a tool or subagent from another harness, using the Antigravity CLI in
headless mode, or configuring it through supported customization and
extension mechanisms (such as custom agents, MCP servers, skills, rules,
hooks, plugins, or supported prompt extensions)—is permitted."

The FAQ repeats it: "Yes, running the unmodified Antigravity CLI in headless
mode (`agy -p`)—including calling it as a tool or subagent from another
harness—is permitted under our Terms of Service. However, repurposing the
Antigravity harness as a raw model proxy for an external agent loop or
sharing, pooling, or reselling individual entitlements across multiple users
is not permitted." [DOCS, `faq`]

What Galactus does is the permitted case: the unmodified binary, headless
mode, hooks and settings through the documented mechanisms, the CLI's own
login. Two things follow for Galactus and are not for this spike to decide:
(c) is about several *users*; several accounts of one owner used by that
owner is not what the sentence describes, but an account pool shared between
people would be. And nothing in the terms speaks about running on a server
or unattended; the documentation describes CI use of `agy -p` and an SSH
login flow.

### Installation and NixOS

- Upstream: `curl -fsSL https://antigravity.google/cli/install.sh | bash`;
  the CLI updates itself from then on [DOCS]. A prebuilt Go binary per
  platform, no runtime needed [RUN: one 330 MB ELF].
- nixpkgs: `antigravity-cli`, binary `agy` (`meta.mainProgram`), license
  `unfree`, `sourceProvenance = binaryNativeCode`, platforms
  `x86_64-linux`, `aarch64-linux`, `aarch64-darwin`; it downloads Google's
  tarball and patches the ELF interpreter [RUN: evaluated and built]. The
  flake's locked nixpkgs (`23bf3288`) has 1.5.29; the `nixpkgs` of the
  machine's flake registry had 1.4.8, which is older than several things
  below (`agy login` is 1.5.28, `agy usage` 1.5.22).
- So the flake has to allow the unfree package by name
  (`unfreeAgents = [ "claude-code" "antigravity-cli" ]`, the same in
  `deploy/configuration.nix`) and map the agent kind `antigravity` to
  `${pkgs.antigravity-cli}/bin/agy`.
- `AGY_CLI_DISABLE_AUTO_UPDATE=true` turns the self-update off [DOCS,
  `cli/troubleshooting`]; the adapter sets it, the store path is read-only
  anyway.

### Headless protocol

- `agy -p <prompt>` (`--print`, `--prompt`), `--output-format
  text|json|stream-json` [RUN, DOCS]. `-p` takes the next argument as the
  prompt whatever it looks like; print mode does not read a prompt from
  stdin (piped text was not sent to the model) [RUN].
- stream-json is one JSON object per line with an `event` field [RUN]:
  - `init {conversation_id, init:{cwd, tools[], permission_mode}}`, once.
  - `step_update {step_update:{conversation_id, step_index, state,
    step_type, …}}`. `step_type` seen: `user_input`, `agent_response`
    (`text_delta`; `ACTIVE` while streaming, the closing `DONE` carries
    `"\n"` and `usage`), `tool` (`tool_name`, `tool_info:{name, parameters,
    output | error:{type,message}}`), `system_message`, `error_message`;
    `checkpoint` and `subagent_info` are [DOCS]. `state` seen: `ACTIVE`,
    `DONE`, and `ERROR` on a failed tool step (the documentation names only
    the first two).
  - `result {result:{conversation_id, status, response, error?,
    finished_reason?, duration_seconds, num_turns, usage, denied_actions?}}`
    ends the turn. `usage` and `num_turns` count the whole conversation,
    also across processes [RUN].
  - `command_result {command:{name, data}}` for a slash command the CLI
    answers itself (`-p /model`), followed by a `result` with the text in
    `response` and an empty `conversation_id` [RUN].
- The model's thinking is not in the stream: a thought part sent by the
  stand-in appeared nowhere [RUN]. Only `thinking_tokens` are counted.
- Exit status [RUN]: 0 success; 1 for an unknown conversation, an unknown
  model, an interrupt, or no login; 3 when the turn ended on a model or
  agent error, with `AGY_ERROR: {"short_error", "status", "error_code",
  "code_kind", "retryable", "error_id"}` as one line on stderr; 2 when the
  CLI refuses a command (`-p /context`).
- A run waits for the agent's background commands before it prints its
  `result` and exits ("root agent idle; waiting for 1 background task(s) to
  finish" on stderr) [RUN, with a 12 s command]. `--print-timeout` is unset,
  so nothing is cut off [DOCS]. **UNVERIFIED**: commands the agent declares
  as daemons (`IsDaemon`).
- A second mode keeps one process for many turns: `--input-format
  stream-json` with `{"event":"user","message":{"content":"…"}}` lines on
  stdin, one `result` per turn, exit at end of input [RUN, DOCS]. It is not
  what the adapter uses for turns: there is no interrupt over stdin (a
  `control_request` ends the session with status 2 [DOCS]), SIGINT ends the
  process, and so does a failed turn (exit 3, the next prompt on stdin was
  never run) [RUN]. A process that goes away right behind its result line is
  what the session manager's long-lived path cannot handle without a race,
  and a new process per turn costs about half a second [RUN: 0.85 s wall
  for a whole resumed turn in API-key mode; with an account the start also
  talks to the backend, **UNVERIFIED** how long]. The adapter uses this mode
  for exactly one case: a prompt too long for an argument is sent as one
  line on stdin, then stdin is closed [RUN].
- `agy acp` (Agent Client Protocol over stdio) also exists; the client then
  has to serve permission requests. Not used.

### Resume

- The CLI assigns the conversation ID (a UUID, in `init`); there is no flag
  to choose one [RUN, help].
- `--conversation <id>` (`-r`, `--resume`) continues it in a new process and
  keeps the ID; an unknown ID gives a `result` with `status:"ERROR"`,
  `error:"conversation \"…\" not found"` and exit 1 [RUN]. `--continue`
  takes the most recent one and is not used (two sessions share an account).
- Conversations live in `~/.gemini/antigravity-cli/conversations/<id>.db`,
  transcripts in `…/brain/<id>/.system_generated/logs/` [RUN].
- **UNVERIFIED**: interactive `agy --conversation <id>` on a conversation
  made by `-p` (the flag is the same one [help]; on a new home the terminal
  UI starts with its first-run setup, which is as far as it was driven).

### Interrupt

SIGINT: the turn ends with a `result` (`status:"ERROR"`,
`error:"interrupted"`, `finished_reason:"interrupted"`), "error:
interrupted" on stderr, exit 1 [RUN, in both input modes]. The documented
status `INTERRUPTED` was not what came out. **UNVERIFIED**: resuming a
conversation after an interrupt in the middle of a tool call.

### Permissions and own sandbox

- `--dangerously-skip-permissions` makes `permission_mode` in `init`
  `always-proceed`, and a shell command that writes a file ran without a
  question [RUN]. Without it the same command was denied, the turn still
  ended `SUCCESS` with exit 0 and `denied_actions:[{action, display_name}]`
  in the result [RUN]; the parser turns that into a warning.
- The CLI's own terminal sandbox is off unless `--sandbox` or
  `enableTerminalSandbox` turn it on [DOCS]. Since 1.5.7 `agy -p` runs in
  `auto` mode "where available", a mode that "requires the terminal sandbox"
  and is offered to personal accounts [DOCS]. The adapter pins
  `"agentMode": ""` and `"enableTerminalSandbox": false` in its `--settings`
  file so that the outer sandbox is the only one. **UNVERIFIED** with an
  account: that these two keys win over `auto`, and how `auto` and
  `--dangerously-skip-permissions` combine if they do not (in API-key mode
  the pinned settings and the flag ran every tool [RUN]).
- `--settings <json or file>` overrides `settings.json` keys "for this
  session only (never saved to disk)" [DOCS; RUN for the file form].
- Inside bubblewrap (`--unshare-all --share-net`, read-only store, no D-Bus,
  the account directory, working tree and state directory bound) the exact
  command the adapter builds ran a tool turn with its hook [RUN].
- Interactive start in a folder the CLI has not seen asks whether to trust
  it [DOCS: "its own separate startup trust prompt"]; `trustedWorkspaces`
  is the settings key behind it and the adapter passes the working tree
  there. **UNVERIFIED** that this suppresses the prompt.

### Config home and login

- Everything is under `$HOME/.gemini`: `antigravity-cli/` (settings.json,
  conversations, logs, caches), `config/` (hooks.json, plugins, MCP)
  [RUN, DOCS]. **There is no variable or flag that moves it.** Tried with
  runs that write state: `ANTIGRAVITY_GEMINI_DIR`, `GEMINI_HOME`,
  `ANTIGRAVITY_APP_DATA_DIR`, `ANTIGRAVITY_CONFIG_REL_DIR`,
  `ANTIGRAVITY_EXECUTABLE_DATA_DIR`, `GEMINI_CLI_HOME` and the `XDG_*`
  variables all left the files in `$HOME/.gemini`; only `HOME` moves them
  [RUN]. (`agy acp` has `--gemini-dir` and `--app-data-dir`; the main
  command does not [help].)
- So "one config directory per account" means the account directory has to
  be the CLI's `HOME`. The sandbox sets `HOME` itself (to the session's
  home), after the adapter's environment, so the adapter starts the CLI as
  `/bin/sh -c 'HOME=$1; export HOME; shift; exec "$@"' galactus-agy
  <account dir> <agy> …` [RUN in bubblewrap]. The consequence: for this
  agent the home of everything the agent runs was the account directory.
  **Replaced in the second wave**: the adapter declares `$HOME/.gemini` as
  a link into the account directory (`agent.HomeLinks`), the session
  manager creates it in the session's own home, and the CLI is started
  directly. agy 1.5.29 was seen to follow the link: logged out,
  `agy login --status` and a `--print` run created `antigravity-cli/` and
  `config/` in the account directory through it [RUN]. Not run: a whole
  turn through the link (the stand-in for the Gemini API that
  `TestAntigravityRealCLI` needs is not in the repository).
- Credentials go to the operating system's keyring (Secret Service over
  D-Bus on Linux) [DOCS]. Without a D-Bus session bus the CLI "bypasses the
  keyring … (headless hosts and containers)" (changelog 1.1.3) and uses
  "file-backed OAuth credential storage (used when the OS keyring is
  unavailable, over SSH, or in background `agy remote-control` daemons)"
  (changelog 1.5.27) [DOCS]. The session environment has no
  `DBUS_SESSION_BUS_ADDRESS`. **UNVERIFIED**: where that file is (expected
  under `$HOME/.gemini`; it cannot be seen without logging in), and that a
  token written by the login process is found by a later headless process.
  The binary contains `AGY_CLI_FORCE_FILE_TOKEN_STORAGE` [CODE]; it is not
  documented and not set.
- Login for a server: `agy login --no-browser` prints "Open this URL in a
  browser to sign in with Google:", the URL, then "Paste the authorization
  code (or full callback URL) and press Enter:" and reads the code from the
  terminal; with nothing entered it exits 1 [RUN]. This is a paste-the-code
  flow over a plain terminal (the URL redirects to
  `antigravity.google/oauth-callback`, which shows the code), not a device
  code flow. `agy login --status` exits 0 or 1 [RUN for 1]. **UNVERIFIED**:
  the flow to its end.
- `agy -p` without credentials does not fail at once: it prints the URL on
  stderr, waits 60 s for a code on stdin, then prints a `result` with
  `error:"authentication failed or timed out"` and exits 1 [RUN, 61 s; the
  documentation says such a run "exits with an authentication required
  error instead of hanging"]. Run with the desktop's environment it
  apparently also opens a browser: sign-in pages reached the owner during
  the spike's first logged-out runs, which were not started with an empty
  environment. Not looked at further; the session environment has no
  display.
- A Gemini API key is only used when `modelProvider` is set to `gemini` in
  the settings; `GEMINI_API_KEY` alone "has no effect" [DOCS]. The session
  environment contains neither.

### Stop hook

- Hooks are read from `<workspace>/.agents/hooks.json`,
  `~/.gemini/config/hooks.json` and installed plugins, and from nowhere
  else: "Hooks in `~/.gemini/antigravity-cli/settings.json` aren't loaded"
  [DOCS], so `--settings` cannot carry them, and no flag or variable names a
  hooks file.
- The one way that touches neither the project nor the account directory:
  `--add-dir <dir>` makes `<dir>` a workspace folder, and
  `<dir>/.agents/hooks.json` is loaded [RUN]. The adapter writes
  `<install dir>/antigravity-hooks/.agents/hooks.json`.
- **This has a side effect that decides whether it can be used.** The agent's
  commands run in the workspace folder whose path sorts first (byte order
  of the whole path; seven combinations of names tried, all consistent)
  [RUN]: with a hook folder that sorts before the working tree, a relative
  `echo > file` landed in the hook folder. The adapter therefore adds the
  folder only when it sorts after the working tree (also with symlinks
  resolved) and otherwise leaves the CLI hook out; then the session
  manager's own check runs, as it does for every CLI whose hook did not.
  With galactusd's own layout the hook folder always sorts after the
  working tree: checkouts are under `<data>/projects/`, the session's
  install directory under `<data>/sessions/`, and `config.ProjectsDir()` <
  `config.SessionsDir()` (asserted in `internal/session`'s tests). Only a
  project store that puts checkouts elsewhere can produce the other case,
  and then the hook is left out as described. The ordering rule is inferred
  from behaviour, not documented.
- Format and protocol [RUN, DOCS]: `{"<name>":{"Stop":[{"type":"command",
  "command":"…","timeout":<seconds>}]}}`. The command runs through `sh -c`
  **in the folder of hooks.json**, not in the working tree (the adapter's
  command starts with `cd <working tree> &&`). stdin is a JSON object with
  `hookEventName`, `conversationId`, `terminationReason`, `executionNum`,
  `continuationActive`, `workspacePaths`, `transcriptPath` and more.
  Printing `{"decision":"continue","reason":"…"}` gives the reason to the
  agent as a system message and continues the **same** turn (a
  `system_message` step, then more `agent_response`); the hook runs again
  with `continuationActive:true`; one `result` at the end. `{}` lets the
  agent stop. Output is parsed strictly; unknown keys make the hook fail
  open [DOCS].
- **UNVERIFIED**: whether Stop runs when a turn ends on an error or an
  interrupt (`terminationReason` has values for both [DOCS]; the shared
  script only acts on a changed tree either way).

### Usage limits

- What a used-up subscription quota looks like was **not observed**. From
  the documentation: model groups share "a weekly limit and a five-hour
  limit"; per-minute rate limits are retried by the CLI for up to four
  minutes, "spend-cap, prepaid-balance, and weekly quota errors now stop the
  turn right away" (changelog). From the binary's strings [CODE]: "You've
  reached your quota limit.", "You've reached your quota limit. Resets %s.",
  "You have exhausted your quota on this model.", "Your AI credits balance
  is too low to continue.", "Your organization's prepaid balance is
  insufficient. …", and the status names `RESOURCE_EXHAUSTED`,
  `NON_RETRYABLE_QUOTA_EXCEEDED`.
- Observed with the stand-in answering 429 `RESOURCE_EXHAUSTED` with a
  `RetryInfo` [RUN, API-key mode]: no retry, `result` with `status:"ERROR"`
  and `error:"agent executor error: generating and executing: Error 429,
  Message: …, Status: RESOURCE_EXHAUSTED, Details: [… retryDelay:7200s]]"`,
  exit 3, and `AGY_ERROR` with `"status":"RESOURCE_EXHAUSTED",
  "error_code":429` on stderr.
- The parser treats any of those texts or statuses as the account's limit
  and reads the time from `retryDelay:<n>s`, from "Resets in 3d 3h 59m"
  (the countdown format `/usage` is documented to print) or from an RFC 3339
  time; with anything else the time stays unknown and the manager assumes
  an hour. That `%s` in "Resets %s" has one of these forms is a guess.
- Numbers: `agy usage --json` (1.5.22+) prints one row per quota limit with
  `remaining_fraction` / `remaining_amount` and the reset time [DOCS for
  the command, changelog for the fields]; logged out it exits 1 with
  "Please sign in to view account usage." [RUN]. It is a command of its own
  and leaves nothing on disk, so `Adapter.Usage` (which may only read
  files) reports nothing. **UNVERIFIED**: the JSON's exact shape.

### What the adapter does with it

- Memories: the directories for conversations and the like are the session's
  own, mounted over those of the account (`internal/agent/privatedirs.go`).
  Seen with agy against a mock API. Not checked: the prompt history of the
  interactive mode (`history.jsonl`).
- Headless turn: `agy --print <prompt> --output-format stream-json
  --dangerously-skip-permissions --settings <install dir>/antigravity-settings.json
  [--add-dir <install dir>/antigravity-hooks] [--model <slug>]
  [--effort <level>] [--conversation <id>]`, stdin closed, started directly
  with `$HOME/.gemini` linked into the account directory (see "Config
  home"). Slash commands stay enabled, as in the raw CLI.
- Attach: the same options without `--print` and `--output-format`. It needs
  a conversation: one started on the terminal would get an ID Galactus is
  never told. Login: `agy login --no-browser`.
- Parser samples in `internal/agent/testdata/antigravity/`: `docs_turn` and
  `docs_tool_step` are the examples from the `cli/headless` page; all
  others are captured output of the real binary (stand-in model, or logged
  out for `not_logged_in`), with only the paths of the development machine
  replaced. The subscription's limit wording is tested separately
  (`TestAntigravityLimitWording`) and marked as taken from the binary.
- `TestAntigravityRealCLI` runs the adapter against the real binary and a
  stand-in for the Gemini API when `GALACTUS_AGY_BIN` and
  `GALACTUS_AGY_GEMINI_URL` are set (it passed with 1.5.29: tool turn, Stop
  hook through the shared script, conversation in the account directory,
  resume with a prompt over the argument limit, 429 as a limit, SIGINT). It
  is the way to re-check this section on an upgrade.

### Still to verify with a real login

1. `agy login --no-browser` to its end through the session terminal, and
   that a headless turn in a new process then finds the token (no keyring).
2. One real turn through `internal/session`: tool call, interrupt, resume,
   attach (interactive resume of a headless conversation; the trust prompt;
   the first-run setup of the terminal UI, which a new account directory
   shows once).
3. What mode a personal account's `-p` run is in with the adapter's
   settings, and that no command is run in the CLI's own sandbox.
4. A real quota limit: the text, whether it carries a reset time, the exit
   status; and the shape of `agy usage --json`.
5. How long a process start takes with an account (it decides whether the
   per-turn model costs anything noticeable).

## Second wave: streaming, background work, depth

Done 2026-12-21 with Claude Code 2.1.347, Codex CLI 0.177.4 and Gemini CLI
0.47.0 from the dev shell. Still no real login. How things were run:

- **Claude Code [RUN]**: the real binary against a scripted stand-in for the
  Messages API with a made-up OAuth token in `.credentials.json`
  (`claudeAiOauth.accessToken`, far-future `expiresAt`) and
  `ANTHROPIC_BASE_URL`. Twice: by hand inside `bwrap --unshare-all` (the
  captures are `internal/agent/testdata/claude/real_*.jsonl`, with the
  machine's paths replaced and the long lists of the `init` line cut), and
  through the whole session manager in the real sandbox with egress
  filtering on (`internal/session/realcli_test.go`, build tag `realcli`;
  `nix develop -c go test -tags realcli -run TestRealClaude -v
  ./internal/session/`; it passed). The stand-in decides what the "model"
  says; everything else is the CLI.
- **Codex and Gemini [RUN]** means: the real binary, logged out or with a
  made-up API key and no reachable server. Their command lines and error
  paths are real; **no successful turn of either was seen**, now as before.

### Claude Code

- **Partial messages** [RUN]: with `--include-partial-messages` every
  Messages API streaming event comes as
  `{"type":"stream_event","event":{…},"parent_tool_use_id":…}`:
  `content_block_start` (a `tool_use` block carries `id` and `name` here,
  before its input), `content_block_delta` with `text_delta`,
  `thinking_delta` or `input_json_delta`, `content_block_stop`. Next to them
  `system/thinking_tokens` (a counter per thinking token) and
  `system/status` `requesting`. The complete `assistant` line for a block
  still follows, **before** the tool runs. The adapter turns the deltas into
  `core.EventDelta` on `core.TopicSessionDelta` (text, thinking flagged, a
  tool call announced by name with its input as it is written) and does not
  store those lines.
- **Background work** [RUN: `Bash` with `run_in_background`, and the
  `Agent` tool]: `system/background_tasks_changed` carries the complete list
  of tasks in flight (`task_id`, `task_type` `local_bash` or `local_agent`,
  `description`) each time it changes, `system/task_started`,
  `task_progress`, `task_updated` and `task_notification` (`status`,
  `summary`) describe one task. The user's turn ends with its `result` while
  the task runs. When the task ends the CLI starts a turn of its own
  (`system/init`, messages, `result`), and that result carries
  `"origin":{"kind":"task-notification",…}`. A result that answers a user
  message has no `origin`, with one exception [RUN, 2.1.347 and 2.1.354]: a
  message that arrives while the CLI's own turn uses a tool is handed to the
  model with the tool's result and answered in that turn. No result of its own
  follows. The one there is names it in `user_message_uuid`, if the input line
  had a `uuid`; Galactus gives every message one. The session manager keeps the session `running`
  while the task list is not empty or such a turn is open, records the turn,
  takes an `origin` result for the end of a user turn only if it carries
  `user_message_uuid`, and acts on a
  usage limit hit in one.
  **UNVERIFIED**: other origins (scheduled prompts from `CronCreate`, hooks);
  a result without `origin` that is not the user's would still end the
  user's turn early.
- **Sub-agents** [RUN]: in 2.1.347 the `Agent` tool answered "Async agent
  launched successfully" at once in every run, with or without
  `run_in_background`; the sub-agent's messages come as `assistant`/`user`
  lines with `parent_tool_use_id` (the `Agent` tool call) and `agent_id`,
  possibly after the user's turn has ended. Events carry both fields so a UI
  can nest them. `--forward-subagent-text` is passed (accepted [RUN]); what
  it adds beyond what came without it was not isolated.
- **Model and effort** [RUN]: `--model sonnet --effort low` reached the API
  as `model: claude-sonnet-5-5` and `output_config.effort: "low"`.
- **Compaction** [RUN, manual]: `/compact` sent as a user message in
  stream-json mode works: `system/status` `compacting`, then
  `status:null, compact_result:"success"`, `system/init`,
  `system/compact_boundary` with `compact_metadata` (`trigger`,
  `pre_tokens`, `post_tokens`), a synthetic user message with the summary,
  and a `result` with `num_turns: 0`. `--resume` of that conversation in a
  new process worked. So slash commands are usable from the web UI.
  **UNVERIFIED**: automatic compaction (it needs a real context window to
  fill; the lines are expected to be the same with `trigger:"auto"`).
- **Context usage** [RUN]: the `usage` of the last main-conversation
  `assistant` message (input plus cache tokens) is what the context holds;
  `result.modelUsage.<model>.contextWindow` is the window. Emitted as
  `context_tokens` / `context_window` in the usage event of each result.
- **Instructions** [RUN]: `--append-system-prompt-file <file>` puts the text
  into the system prompt. `--add-dir <dir>` with
  `CLAUDE_CODE_ADDITIONAL_DIRECTORIES_CLAUDE_MD=1` did **not** load a
  `CLAUDE.md` from that directory in this version, so it is not used. The
  CLI records the system prompt per conversation (`--system-prompt-snapshot`,
  default on) and re-renders it only after a compaction [help text]: changed
  instructions reach a running conversation then.
- **Interrupt, usage limit** [RUN, again]: as in the first wave.
- **Behind a proxy** [RUN]: with `HTTP_PROXY`/`HTTPS_PROXY` pointing at the
  session's filtering proxy and no other network, all of the above worked.
- The request also showed that nothing in the adapter's command line turns
  off user or project customisation: no `--bare`, `--safe-mode`,
  `--setting-sources`, `--strict-mcp-config`, `--disable-slash-commands`,
  `--tools`.

### Codex CLI 0.177.4

- `-m <model>` is accepted by `exec` and `exec resume` [RUN]. There is no
  effort flag; the CLI's help names `-c model_reasoning_effort` for it. With
  a made-up API key and no network the rollout recorded `"model":"gpt-5.5"`
  and `"effort":"high"` for `-m gpt-5.5 -c model_reasoning_effort=high`
  [RUN]. The value is not validated (`bogus` was recorded too).
- `-c` now rejects keys it does not know and its help calls it deprecated
  [RUN]; `hooks.Stop`, `check_for_update_on_startup`,
  `model_reasoning_effort` and `developer_instructions` were accepted.
- `-c developer_instructions="…"` arrives as a `developer` message at the
  start of the rollout [RUN, offline]; that is where the session's
  instructions go.
- Logged out, 0.177.4 prints `Error: Not logged in. Run `codex login`…` as
  plain text and exits before any JSON event [RUN] (0.166 printed events).
- **No streaming pieces**: `exec --json` has item events only [CODE at
  0.166, not re-read]; `item.started` already shows a tool call when it
  begins. Token streaming would need `codex app-server`.
- Behind the proxy [RUN, made-up key]: both the WebSocket and the HTTPS
  transport went through `HTTPS_PROXY`; hosts asked for: `chatgpt.com`,
  `api.openai.com`, `github.com`, `api.github.com`.
- **UNVERIFIED**, unchanged: everything about a successful turn (events,
  Stop hook, resume, rate-limit snapshots), compaction notices.

### Gemini CLI 0.47.0

- `-m/--model` is accepted [RUN]; there is no effort knob, `Effort` is
  ignored.
- The reply already arrives in pieces (`message` with `delta:true`); they
  are now published as deltas and still joined into one stored message.
- Instructions stay in the working tree (`GEMINI.md`, written by the
  project store). `context.includeDirectories` with
  `context.loadMemoryFromIncludeDirectories` in the per-session settings
  would be the place outside the tree [DOCS]; it could not be run without a
  model, so it is not used.
- Behind the proxy [RUN, made-up key]: requests went through `HTTPS_PROXY`
  to `generativelanguage.googleapis.com` and `play.googleapis.com`.

### What Galactus turns off, and why

Nothing that takes a feature of the CLI away from the agent:

| CLI | What | Why |
|---|---|---|
| Claude Code | `DISABLE_AUTOUPDATER=1` | the binary is in the read-only store |
| Claude Code | permission prompts (`--permission-mode bypassPermissions`, `skipDangerousModePermissionPrompt`) | unattended; the session sandbox is the boundary |
| Codex | approvals and its own sandbox (`--dangerously-bypass-approvals-and-sandbox`), hook trust (`--dangerously-bypass-hook-trust`), `check_for_update_on_startup=false` | as above; its sandbox would cut off the agent socket; the Stop hook comes from the command line |
| Gemini CLI | `tools.sandbox`, `security.toolSandboxing`, `GEMINI_SANDBOX=false`, folder trust, the relaunch | as above. These come from a system settings file, the highest layer: a user's own setting for the same keys is overridden. Whether that layer merges or replaces a user's `hooks` is UNVERIFIED |
| Antigravity | `enableTerminalSandbox`, `agentMode`, auto-update | see its section |

Settings, skills, plugins, MCP servers, slash commands and output styles of
the account are copied into each session's own config directory when the
session is created (since the security review; see "After the security
review" below and `docs/spikes/sandbox.md`); those of the project are in the
working tree. Neither is filtered. What is not carried over is what a
session itself adds to its copy (a plugin the agent installs, an MCP server
it registers): that stays in the session, by design. The session's `$HOME`
is per session as well.

## After the security review: private network, private config

Done 2026-12-21 for findings H1 and H2 of the security review of 2026-12-21. The
design and the residual risks are in `docs/spikes/sandbox.md`; this is what
was learned about the CLIs.

- **Config home per session.** `CLAUDE_CONFIG_DIR`, `CODEX_HOME` and
  `GEMINI_CLI_HOME` now point at `<data>/sessions/<id>/config`. Claude Code
  2.1.347 ran its turns there with only a copied `.credentials.json`
  [RUN, stand-in API]: the transcript was in
  `<session>/config/projects/<cwd>/<id>.jsonl` and the account directory
  held nothing but the credential file afterwards; `--resume` after a
  process stop worked from that directory.
- **Codex replaces `auth.json` by rename** [RUN, 0.177.4, stand-in token
  endpoint through `CODEX_REFRESH_TOKEN_URL_OVERRIDE`, a login made up with
  an expired `id_token` and an old `last_refresh`]: with `auth.json` bound
  into the sandbox as a single file the refresh failed with "Failed to
  refresh token: Device or resource busy (os error 16)" and the same refresh
  token was sent dozens of times; in a plain directory it refreshed and
  wrote the new tokens, next to `auth.json.lock` and `auth.lock`. Hence
  credential files are copied, not bound. Sessions no longer
  refresh at all; see "A login that is gone".
- **Claude Code and Gemini CLI**: how they rewrite their credential file
  was **not observed**. Gemini CLI no longer serves the logins that would
  refresh. Claude Code: see "A login that is gone".
- **Antigravity**: no known credential file, so no private directory; see
  the sandbox spike.
- **Behind the proxy in the default (`open`) mode** [RUN]: Claude Code as
  in the second wave, in `open` and `allowlist`; Codex, Gemini CLI and agy
  sent their requests to the proxy (agy, logged out: `play.googleapis.com`).
- **Login terminals in `open` mode** [RUN, real binaries, nobody signed
  in]: `claude auth login --claudeai` printed "Opening browser to sign in…
  If the browser didn't open, visit: https://claude.ai/oauth/authorize?…
  Paste code here if prompted >" and asked the proxy for
  `api.anthropic.com`; `codex login --device-auth` asked for
  `auth.openai.com` (the device code request) and stopped when the test
  refused it; Gemini CLI's UI showed "Waiting for authentication…" and
  asked for `play.googleapis.com`; `agy login --no-browser` printed its
  Google URL and "Paste the authorization code …". **UNVERIFIED for all
  four**: the flow to its end, and the first turn with the token it leaves.

## A login that is gone: what the CLIs say

Done 2026-12-24 [RUN] with made-up tokens against a local stand-in for the
providers' servers: Claude Code 2.1.354, Codex 0.179.0, Antigravity 1.6.2
(signed out only). The captures are in `internal/agent/testdata` and
`internal/usageprobe/testdata`. What the real servers answer is
**UNVERIFIED**.

- **Claude Code** marks the assistant line of such a turn with
  `"error":"authentication_failed"`, and the result with
  `api_error_status` 401 when the server refused the token. Texts seen: "Not
  logged in · Please run /login", "Failed to authenticate. API Error: 401
  OAuth token has expired…", "Failed to authenticate: OAuth session expired
  and could not be refreshed".
- **Claude Code wipes its login when a renewal is refused**: it writes
  `{"accessToken":"","refreshToken":"","expiresAt":0}` into its credential
  file. `/usage` then ends with status 0 and a cost summary ("Estimated
  cost:") instead of the plan's usage. This is what happened on the server.
- **Codex** ends the turn with "Your access token could not be refreshed
  because your refresh token was already used. Please log out and sign in
  again." It leaves `auth.json` as it is. `account/read` then answers
  `account: null`.
- **Antigravity** says "Error: Please sign in to view available models".
  Where it keeps its credentials is still not known.
- **When they renew.** Claude Code: when less than five minutes remain (four
  yes, ten no). Codex: by the expiry inside the access token, not by
  `last_refresh`; `account/read` with `{"refreshToken":true}` forces it.
- **Without a refresh token** both work until the access token expires, and
  leave the file alone. A running Claude Code process uses a replaced
  credential file for its next message.
- **When nobody answers a renewal** (Claude Code 2.1.354, Codex 0.179.0; a
  closed port and a server that says 500), both leave the file as it is.
  Claude Code's `/usage` ends with status 0 without the plan's usage; Codex
  answers `account/read` with an error ("workspace routing discovery
  failed") rather than `account: null`. So a refusal and an outage can be
  told apart: by the wiped file, and by the null account.
- An expired Codex login is renewed twice when `account/read` asks for it:
  once as the app-server starts and once because it was asked. That is one
  process and each refresh token is used once.

## How the adapters use this

- **Permission mode**: all three run without prompts, because the session
  sandbox is the boundary (D3). None of the CLIs' own sandboxes is enabled
  by Galactus.
- **Nothing is written to the project or the account directory** to
  configure hooks: Claude gets `--settings <session file>`, Codex
  `-c hooks.Stop=…`, Gemini `GEMINI_CLI_SYSTEM_SETTINGS_PATH=<session
  file>`. The files live in `<data>/sessions/<id>/ro`, read-only inside the
  sandbox.
- **The end-of-turn hook** is one POSIX shell script for all three
  (`internal/agent/hook.sh`). It compares the working tree at turn start and
  at the end (committed, uncommitted and untracked files, through a private
  git index) and blocks the stop once per user turn if files changed and
  none of `docs/STATUS.md`, `docs/DECISIONS.md`, `docs/IDEA.md`,
  `docs/REQUIREMENTS.md` did. The session manager runs the same script
  itself when the CLI did not.
- **Every line of CLI output is stored as an `EventRaw`**, except the
  per-token streaming lines; unknown line and item types are kept and
  otherwise ignored.
- **Instructions** (Galactus rules and the user's global defaults) go to a
  per-session place outside the working tree where that was seen to work:
  Claude `--append-system-prompt-file <session file>`, Codex
  `-c developer_instructions=…`. Gemini and Antigravity get them written
  into the working tree by the project store, as before.
- **Model and effort**: Claude `--model`/`--effort`, Codex `-m` and
  `-c model_reasoning_effort=…`, Gemini `--model`, Antigravity
  `--model`/`--effort`.

## Still to verify with real logins

1. One real turn per CLI through `internal/session`, including a tool call,
   an interrupt, a resume in a new process, and an attach.
2. That each CLI's Stop/AfterAgent hook fires and blocks as documented
   (Claude: seen against a mock; Codex and Gemini: not seen at all).
3. What a real usage limit looks like for each CLI, and whether the reset
   times parse.
4. Codex: `token_count.rate_limits` in rollouts; options before `resume`.
5. Claude Code: that `IS_SANDBOX=1` has no other effect than lifting the
   root check. Turns the CLI starts for other reasons than a finished
   background task, and whether their `result` carries an `origin`.
   Automatic compaction in a long session.
6. The login flows on a terminal, through the sandbox.
7. Version drift: the formats above are those of the versions named at the
   top. Pin the CLI versions in the flake and re-run this spike on upgrade
   (`go test -tags realcli ./internal/session/` for Claude Code).
8. Each CLI behind the session proxy with a real login, including the
   login flow itself. The private network is the default now, so this is
   the first thing to do on a deployment; `GALACTUS_SANDBOX_EGRESS=shared`
   is the way back if a login cannot get through.
10. A token refresh with a real login, per CLI, with two sessions on one
    account: that the refreshed token reaches the account and the other
    session, and what the provider does when both refresh at once.
9. Antigravity: `agy usage --json` (the session manager can now run such a
   command after a turn through `agent.UsageCommand`; the adapter does not
   implement it because the JSON's shape was never seen).

## Codex and Antigravity compared with Claude Code (2026-12-26)

Run with real accounts (ChatGPT Plus, Google), Codex 0.179.0 and Antigravity 1.6.2:

- **Codex branches** [RUN]: `codex exec … fork <thread> -` answers from the thread's history
  under a new thread ID, `exec resume` goes on with the branch, and the thread's own rollout
  file stays the same byte for byte. An unknown thread: `thread/fork failed: no rollout found`.
- **Codex and pictures** [RUN]: a small model does not open a picture named by its path;
  `--image FILE` works with `exec`, `resume` and `fork`. The CLI also **makes** pictures with
  its `image_generation` tool and puts them in `$CODEX_HOME/generated_images/<thread>/`. On
  2026-12-24 it had said that it has none, and the plan is why it may: on ChatGPT's **free**
  plan the CLI has no `image_gen` tool, on Plus it has (same prompt, model and version on
  both). The `imagegen` skill is listed on both, so asking the model whether it can is no
  test. The event is `{"type":"tool_call","tool":"image_generation"}`, without a path.
- **Antigravity does not branch** [RUN]: `/fork` and `/btw` are "not available in print mode". Its
  ACP mode (`agy acp`) has `session/fork`. A picture is read by its path.
- **Hooks before an edit** [RUN]: Codex, `hooks.PreToolUse` with the matcher
  `^apply_patch$` and Claude's answer format; Antigravity, `PreToolUse` in `hooks.json` with
  `write_file|edit_file` and `{"decision":"deny","reason":"…"}`, `{}` to let it pass. Both gave
  the model the reason, edited nothing, and edited once the brief was filed.
- **Skills of a session** [RUN]: Antigravity used one in `$HOME/.agents/skills`, which is not
  below the account's `.gemini`.
- **Antigravity's login** is one plain file, `~/.gemini/antigravity-cli/antigravity-oauth-token`;
  its settings are in `~/.gemini/config`.
- **Terms**, read again: Google's and its forum replies are unchanged. OpenAI's (effective
  2026-01-01) still forbid getting around rate limits; its documentation describes `codex exec`
  for scheduled jobs, with an API key as the recommendation and a ChatGPT login allowed on a
  private machine.
