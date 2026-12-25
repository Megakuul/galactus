# Spike: reading subscription usage per account, and what the terms say

Researched 2026-12-21 for `internal/usageprobe` and for the two open points
in `docs/STATUS.md` (how remaining usage can be read per account; whether
the providers' terms allow headless use and several accounts). CLI versions
are those of the dev shell: Claude Code 2.1.347, Codex CLI 0.177.4,
Antigravity CLI 1.5.29. **No CLI was logged in. No number below comes from
a real subscription.**

Tags, as in `agent-clis.md`:

- **[RUN]** seen by running the real, unmodified binary. For Claude Code and
  Codex "against the stand-in" means: with a made-up login, inside
  bubblewrap without network, talking to `internal/usageprobe/standin`
  instead of the provider. The CLI's requests, wording and JSON are real;
  the numbers and the *server's* answers are made up (from the sources
  named).
- **[CODE]** read in the shipped binary's strings, the JSON schema the
  binary generates, or the upstream source at the commit named.
- **[DOCS]** official documentation or terms, quoted; URL and the page's own
  date, or "no date" (fetched 2026-12-21).
- **[FORUM]** a post on the vendor's forum; who wrote it is stated.
- **UNVERIFIED** could not be confirmed.

## Summary

| | Claude Code | Codex CLI | Antigravity CLI |
|---|---|---|---|
| How usage is read | `claude -p /usage --output-format stream-json --verbose`: the CLI answers locally with the session and weekly rows | `codex app-server`, request `account/rateLimits/read`; or the last `token_count.rate_limits` in the account's rollout files | `agy usage --json` (same report as `agy -p "/usage"`) |
| Model call / allowance | none: no request to the Messages API [RUN]; one GET by the CLI to its plan-usage endpoint | none: one GET by the CLI to the backend [RUN]; rollout: no process at all | documented as "without … spending quota" [DOCS]; not seen |
| Time per probe | 0.2 to 4 s [RUN, stand-in] | 0.5 s [RUN, stand-in]; rollout: a file read | unknown; signed out it took 11.6 s to say so [RUN] |
| Freshness | the CLI reuses its answer for about 60 s; if its request fails it prints the last saved answer, up to 60 min old, **unmarked** in print mode [RUN, DOCS] | live: at the request. Rollout: the account's last turn | "refreshes … from the backend" [DOCS] |
| Verified? | command, wording, text rows, error cases [RUN, stand-in]. Structured `usage_report.rate_limits.limits` [DOCS only]. Real server's answer UNVERIFIED | request, response JSON, errors, rollout line [RUN, stand-in; backend shape from Codex's own tests]. Real server UNVERIFIED | command exists, signed-out error [RUN]. **JSON layout never seen** [field names DOCS] |
| Direct call with the stored token | not clearly allowed: not done | not addressed, automation of "generic OAuth clients outside Codex" excluded: not done | forbidden in words: not done |
| Headless use on own server | documented (`-p`, `setup-token` "for CI pipelines, scripts"); unmodified binary with own subscription is allowed also on a hosting platform | documented for "trusted private infrastructure", API key recommended; one `auth.json` per machine | permitted in the terms in words; support replies call unattended polling "not supported" |
| Several accounts of one person | **terms silent.** Limits "assume ordinary, individual usage" | **terms silent on the number of accounts**, but they forbid "circumventing any rate limits or restrictions", and OpenAI's own developer terms name "rotating accounts" as bypassing usage limits | **terms silent**, but a Google employee's forum reply calls "rotating accounts to bypass limits" prohibited, in a case like ours, after a suspension |

The short version for the owner's plan (R2.2, R2.3):

1. Usage can be read before a session starts, for Claude and Codex in a way
   that was run here, for Antigravity in a way that is documented but whose
   output nobody here has seen.
2. No provider's published terms forbid one person from holding several
   paid subscriptions. **None allows spreading work over them to get past a
   plan's limit either**, and for two of three there is text that points the
   other way: OpenAI's terms forbid circumventing rate limits, and Google
   staff have answered the exact case (an own server rotating between own
   accounts when limits are reached) with "prohibited", after the user was
   suspended. This is a risk to the accounts, not a detail. See "Several
   accounts" below; it should be decided (D2) before M5 builds on it.

## Method

- Help texts and runs of the three binaries, logged out.
- Strings of the Claude Code and `agy` binaries (both are compiled; there is
  no readable source in the package). `codex app-server
  generate-json-schema` for the app-server protocol of the shipped version.
  Codex source at `openai/codex` main `927d8ba` (2026-12-21) for the
  backend's answer and the header names.
- Runs against a stand-in (`internal/usageprobe/standin`): a small HTTP
  server that logs requests, answers model calls with one fixed reply and
  configurable rate-limit headers, and answers the usage requests from a
  file. Claude Code calls `api.anthropic.com` for plan usage whatever
  `ANTHROPIC_BASE_URL` says, so for it the stand-in also acts as an HTTPS
  proxy with its own certificate authority (`HTTPS_PROXY`,
  `NODE_EXTRA_CA_CERTS`); Codex is pointed at it with `chatgpt_base_url` and
  a `model_providers` entry. The made-up logins: `.credentials.json` with a
  fake token as in `agent-clis.md`; for Codex an `auth.json` like the one
  Codex's own tests write (`app-server/tests/common/auth_fixtures.rs`).
  Everything ran in `bwrap --unshare-all`, so nothing reached a provider.
- Terms and documentation were fetched on 2026-12-21 and quoted from the
  fetched text. Two limits: Anthropic's consumer terms and OpenAI's terms of
  use were served in their European versions (the non-EEA OpenAI terms were
  read as well; the US version of Anthropic's consumer terms was not). The
  terms were searched by keyword and their account, use-restriction and
  abuse sections read in full; they were not read cover to cover.

Reproducing a capture (from the repository root, in the dev shell):

```
go build -o /tmp/standin ./internal/usageprobe/standin
F=internal/usageprobe/standin/fixtures
/tmp/standin -ca /tmp/ca.pem -usage $F/claude-usage.json -headers $F/claude-headers.json &
HTTPS_PROXY=http://127.0.0.1:18080 NODE_EXTRA_CA_CERTS=/tmp/ca.pem TZ=UTC \
  CLAUDE_CONFIG_DIR=<dir with the fake .credentials.json> \
  claude -p /usage --output-format stream-json --verbose --no-session-persistence
```

Do this inside a sandbox without network (the session sandbox, or `bwrap
--unshare-all`), or the CLI's other requests go to the real hosts with the
fake token. With a real login the same check is one command, see "Still to
verify".

## Claude Code 2.1.347

### What exists

| Surface | Works without a terminal? | Notes |
|---|---|---|
| `/usage` sent as the prompt of `-p` | **yes** [RUN] | what the probe uses, below |
| `/status` | no: "/status isn't available in this environment." [RUN] | the help center's "Monitor your remaining allocation using the /status command" is about the terminal UI |
| Status line script input `rate_limits.{five_hour,seven_day}.{used_percentage,resets_at}` | no: the script was not run in `-p` mode [RUN] | [DOCS, <https://code.claude.com/docs/en/statusline>, no date] "appears only for claude.ai Pro, Max, and Ultra subscribers … Even then, it appears only after the first API response in the session", so it needs a model call anyway. Since 2.1.80 (changelog) |
| `rate_limit_event` in stream-json | yes, but only when a model call happens | already read by `internal/agent` during turns [RUN, stand-in]: `unifiedWindows.{five_hour,seven_day}.{utilization,resetsAt}` |
| `system/api_retry.usage_limit` | only while a retry waits for a limit | [DOCS, headless page] needs 2.1.348 |
| Hook payloads | no percentages | [DOCS, hooks page]: only `StopFailure` with `error: rate_limit` |
| `claude auth status` | no usage in it | [RUN] logged out: `loggedIn`, `authMethod`, … |
| A flag or subcommand | none | [RUN, help]; [DOCS, cli-reference] |
| `cachedUsageUtilization` in `<config dir>/.claude.json` | a file | where the CLI saves its last answer (`fetchedAtMs`, and the server's JSON with RFC 3339 reset times) [RUN]. Undocumented internal state: **not read** by the probe. It would give exact reset times and the answer's age; see "Options not taken" |

### `claude -p /usage`

[DOCS, <https://code.claude.com/docs/en/agent-sdk/typescript>, no date]:
"When you send `/usage` as a prompt, Claude Code delivers the report as an
assistant message whose `message.content` holds the text. It attaches
`usage_report` to that same message only when the session meets all of
these conditions: The session authenticates with a claude.ai credential;
The credential shows a known plan type or carries the `user:profile` scope;
The account isn't on usage-based billing". And: "A `claude setup-token`
token passed as `CLAUDE_CODE_OAUTH_TOKEN` doesn't qualify by default,
because it carries only the `user:inference` scope." The type
(`SDKUsageReport`, "experimental: its shape may change") has
`rate_limits.limits[]` with `kind` ("The server's meter kind, such as
`session`, `weekly_all`, or `weekly_scoped`"), `percent` ("Share of the
window used, 0-100") and `resets_at` ("ISO 8601 timestamp … | null").

Seen [RUN, stand-in]:

- The process makes **no request to `/v1/messages`**. Its requests:
  `GET /api/oauth/profile`, `GET /api/claude_cli/bootstrap`, `GET
  /api/oauth/usage` (header `anthropic-beta: oauth-2025-04-20`, the stored
  bearer token), and telemetry, all to `api.anthropic.com`.
- Output, stream-json: `system/init`, one `assistant` line with
  `"model":"<synthetic>"`, `local_command_run:{"command":"usage"}` and
  `usage_report`, then `result` with `num_turns: 0`, `total_cost_usd: 0`,
  `local_command:"usage"`. Exit 0. `--output-format json` gives only the
  result (text in `result`, `usage_report: null`), so stream-json is used.
- The text, with `TZ=UTC`:

  ```
  You are currently using your subscription to power your Claude Code usage

  Current session: 100% used · resets Dec 21, 11:27pm (UTC)
  Current week (all models): 42% used · resets Dec 25, 9:30am (UTC)
  Current week (Sonnet only): 11% used · resets Dec 25, 9am (UTC)
  ```

  Reset times are in the process's time zone (`(Europe/Zurich)` without
  `TZ`), to the minute, without a year. Percentages are whole numbers (42.6
  printed as 42). A row whose data is missing is left out.
- `usage_report.rate_limits.limits` stayed `null` in every run: the
  stand-in's answer to `/api/oauth/usage` was written from third-party
  descriptions of that endpoint (`five_hour`, `seven_day`,
  `seven_day_sonnet`, `extra_usage`, each with `utilization` and
  `resets_at`; e.g. GitHub issue anthropics/claude-code#34348). The CLI
  accepted it, printed the rows from it and saved it unchanged, but it
  evidently builds `limits` from something a real server sends in addition. So the structured form is
  **[DOCS] only**; the probe reads it when present and falls back to the
  text rows, which were seen.
- Caching: a second run within about 60 s made no usage request ("Usage
  read answered from a snapshot 59s old; endpoint not asked" in the debug
  log; a 75 s old snapshot was refetched).
- Failure of the usage request (stand-in answering 429 or 401): with
  nothing saved, only the first line is printed and `rate_limits` is
  `null`; **with a saved answer (tried: 10 minutes old) the old rows are
  printed with no note**. [DOCS, <https://code.claude.com/docs/en/costs>]:
  "If you see the `Showing last-known usage` note, the bars were saved on
  this machine within the past 60 minutes" (that note is the terminal
  UI's). And: "most often because the usage endpoint is rate limited": the
  endpoint has a rate limit of its own, which is why the probe has a floor.
  On 401 the CLI refreshed its token itself (`POST
  platform.claude.com/v1/oauth/token`).
- Without a subscription login, or with a token that has only
  `user:inference`: a cost summary ("Estimated cost: $0.0000 …"), no usage
  request, exit 0.

UNVERIFIED: everything a real server answers, i.e. the rows a real plan
shows (an Ultra plan has no five-hour limit [DOCS]; plans with a separate
weekly limit for one model), the `limits` array, and whether the wording is
the same in newer versions.

### Terms: the usage endpoint, headless use

Calling `GET /api/oauth/usage` ourselves with the token from
`.credentials.json` would be the cheapest probe. **No official text allows
it, and the endpoint is not documented** (the changelog only mentions "the
plan-usage endpoint", 2.1.284). The texts that bear on it:

- Claude Code legal page [DOCS,
  <https://code.claude.com/docs/en/legal-and-compliance>, no date]: "**OAuth
  authentication** is intended exclusively for purchasers of Claude Free,
  Pro, Max, Ultra, Team, and Enterprise subscription plans and is designed
  to support ordinary use of Claude Code and other native Anthropic
  applications." and "developers may not collect, store, or intermediate
  Claude.ai credentials or session tokens".
- Consumer Terms [DOCS, <https://www.anthropic.com/legal/consumer-terms>,
  "Effective Oct 8, 2025", EEA/Switzerland version], among the things one
  may not do: "Except when you are accessing our Services via an Anthropic
  API Key or where we otherwise explicitly permit it, to access the Services
  through automated or non-human means, whether through a bot, script, or
  otherwise."
- Usage Policy [DOCS, <https://www.anthropic.com/legal/aup>, "Effective Dec
  8, 2026"]: not to "Resell, proxy, or otherwise provide access to Claude
  through unauthorized means, including services that route requests through
  consumer subscriptions or misrepresent the product or client being used".

A request of our own with that token is automated access that nothing
explicitly permits, by a client that is not Claude Code. So the probe does
not do it; it runs the CLI.

Running the unmodified CLI headless with a subscription login is described
by Anthropic itself:

- [DOCS, <https://code.claude.com/docs/en/authentication>]: "For CI
  pipelines, scripts, or other environments where interactive browser login
  isn't available, generate a one-year OAuth token with `claude
  setup-token`" (that token cannot read plan usage, see above; a normal
  `/login` is needed for the probe).
- [DOCS, legal page]: nothing in it prevents "an end user from signing in to
  the unmodified Claude Code binary with their own Claude subscription,
  including where a platform hosts Claude Code"; with the conditions "The
  Claude Code binary must not be modified" and that customers "may not
  remove, disable, or restrict any authentication method built into it".
- The limit of that permission is in the same page: "Advertised usage limits
  for Pro, Max, and Ultra plans assume ordinary, individual usage of Claude
  Code and the Agent SDK." and "Anthropic reserves the right to take
  measures to enforce these restrictions and may do so without prior
  notice." Nothing says where "ordinary, individual usage" ends for a
  machine that runs sessions around the clock. For questions "about
  permitted authentication methods for your use case, please contact sales".

### Limits are per account

[DOCS, <https://support.claude.com/en/articles/11647753>, "Updated this
week"]: "Paid plans have two types of usage limits: a session limit that
resets every five hours, and weekly limits that reset once every week."
"Note that your usage of all different Claude product surfaces (claude.ai,
Claude Code, Claude Desktop, Claude Duet) counts towards the same usage
limit." "The five-hour limit … The period starts when you send your first
message". "Weekly limits reset at a fixed time each week that is assigned
to your account." Nothing mentions devices. Consequence: an account's usage
also moves when the owner uses Claude elsewhere, so stored numbers go stale
without any Galactus session.

## Codex CLI 0.177.4

### What exists

| Surface | Works without a terminal? | Notes |
|---|---|---|
| `codex app-server`, `account/rateLimits/read` | **yes** [RUN] | what the probe uses |
| Rollout files, `token_count.rate_limits` | **yes**, a file [RUN] | written during every turn; read by `internal/agent` after a turn, and by the probe when it has no process |
| `codex exec --json` | no rate limits in it | [RUN]: a whole successful turn printed `thread.started`, `turn.started`, `item.completed`, `turn.completed {usage}` only |
| `/status`, `/usage` | terminal UI only | [DOCS, <https://learn.chatgpt.com/docs/pricing>]: "If you want to see your remaining limits during an active Codex CLI session, you can use `/status`." |
| `account/rateLimits/updated` | only in a long-lived app-server session | [DOCS] "emitted whenever a user's ChatGPT rate limits change" |
| Usage dashboard `chatgpt.com/codex/settings/usage` | browser | |

### `account/rateLimits/read`

[DOCS, <https://learn.chatgpt.com/docs/app-server>, no date]:
"`account/rateLimits/read` - fetch ChatGPT rate limits." "`usedPercent` is
current usage within the quota window." "`windowDurationMins` is the quota
window length." "`resetsAt` is a Unix timestamp (seconds) for the next
reset." "`rateLimitsByLimitId` (when present) is the multi-bucket view keyed
by metered `limit_id` (for example `codex`)." The method is not among those
marked experimental ("Omit `capabilities` … to stay on the stable API
surface"); `codex --help` calls the whole `app-server` subcommand
"[experimental]" [RUN].

Seen [RUN, stand-in; the backend's answer copied from
`app-server/tests/suite/v2/rate_limits.rs`]:

- Requests on stdin: `initialize` (with `clientInfo`), `initialized`,
  `account/rateLimits/read` with `{"excludeResetCreditDetails": true}`
  (documented in the generated schema as "for background usage polls").
- The CLI then asks its backend: `GET /backend-api/wham/accounts/check`,
  `GET /backend-api/wham/usage`, a plugin list. **No request to
  `/responses`.** The `clientInfo.name` becomes part of the user agent
  (`galactus/0.177.4 (…) (galactus; 0)`), so the probe says who it is.
- Answer: `{"id":…,"result":{"ordinaryUsageAllowed":true,"rateLimits":
  {"limitId":"codex","primary":{"usedPercent":42,"windowDurationMins":300,
  "resetsAt":1797897600},"secondary":{"usedPercent":17,
  "windowDurationMins":10080,"resetsAt":1798190400},"credits":{…},
  "planType":"plus",…},"rateLimitsByLimitId":{"codex":{…}},…}}`.
- Signed out: `{"error":{"code":-32600,"message":"codex account
  authentication required to read rate limits"},"id":…}`. Backend failure:
  code -32603, "failed to fetch codex rate limits: GET … failed: 429 Too
  Many Requests; …".
- **The app-server exits at end of input without answering what it has
  already read.** With the three lines piped in and stdin closed, only
  `initialize` was answered. `Runner` hands stdin over as a whole, so the
  probe wraps the CLI in a few lines of `/bin/sh` that keep its stdin open
  through a fifo until the answer has passed or a time limit is over. The
  whole probe took 0.5 s.
- Windows are told apart by length only. On Pro plans "only the weekly
  limit applies" [DOCS, <https://help.openai.com/en/articles/11369540>], so
  the weekly window can be the `primary` one; the probe sorts by
  `windowDurationMins` (six days and more is weekly), not by position.

### Rollout snapshot

A whole turn was run for the first time in this project ([RUN, stand-in];
`agent-clis.md` had this as unverified): `codex exec --json` with a
`model_providers` entry pointing at the stand-in (`wire_api = "responses"`,
`requires_openai_auth = true`, `supports_websockets = false`) and the
headers `x-codex-primary-used-percent`, `-window-minutes`, `-reset-at` and
the `secondary` ones (names from `codex-api/src/rate_limits.rs`). The
rollout then holds:

```
{"timestamp":"2026-12-21T21:56:26.121Z","type":"event_msg","payload":{"type":"token_count","info":{…},
 "rate_limits":{"limit_id":"codex","limit_name":null,
  "primary":{"used_percent":42.5,"window_minutes":300,"resets_at":1797897386},
  "secondary":{"used_percent":17.0,"window_minutes":10080,"resets_at":1798190186},
  "credits":{…},"plan_type":null,…}}}
```

Without those headers the line is there with `primary` and `secondary`
`null`. This confirms the shape `internal/agent/codex.go` reads.
UNVERIFIED: that the real backend sends the headers on every turn.

### Terms: the backend endpoint, headless use

Calling `https://chatgpt.com/backend-api/wham/usage` ourselves with the
token from `auth.json`: **not addressed anywhere** (the path appears in no
documentation). What there is:

- Terms of Use [DOCS, <https://openai.com/policies/row-terms-of-use/>,
  "Effective: January 1, 2026"; same in the Europe version, "Updated:
  January 16, 2026"]: you may not "Automatically or programmatically extract
  data or Output".
- CI/CD auth guide [DOCS, <https://learn.chatgpt.com/docs/auth/ci-cd-auth>,
  no date]: "the supported CI/CD strategy is not "call the refresh API
  yourself." It is "run Codex and persist the updated `auth.json`."", and
  the guide "does not apply to: … generic OAuth clients outside Codex".
- Auth page [DOCS, <https://learn.chatgpt.com/docs/auth>]: "Treat
  `~/.codex/auth.json` like a password".

Not allowed in words, and the documented way is to run Codex. The probe
does that and never opens `auth.json`.

Headless use with a ChatGPT login is documented, with reservations:

- [DOCS, auth page]: "Use API key authentication for programmatic Codex CLI
  workflows, such as CI/CD jobs." "API keys are still the recommended
  default for automation." For headless machines: "prefer device code
  authentication (beta)", or "copy your cached credentials to the headless
  machine".
- [DOCS, <https://learn.chatgpt.com/docs/non-interactive-mode>]: the
  ChatGPT-managed path is for "users who need ChatGPT/Codex rate limits
  instead of API key usage", on "trusted runners".
- [DOCS, CI/CD auth guide]: "the runner is trusted private infrastructure";
  "Use one `auth.json` per runner or per serialized workflow stream. Do not
  share the same file across concurrent jobs or multiple machines." Galactus
  keeps one config directory per account on one machine; several sessions
  of one account do share that file concurrently, which this sentence
  advises against (token refresh races). Not tested.
- About the app-server [DOCS, app-server page]: "If you are automating jobs
  or running Codex in CI, use the Codex SDK instead." and, under "Auth
  endpoints": "App-server authentication has never been permitted for
  commercial or hosted services." Galactus does not log anyone in through
  the app-server (the login is `codex login --device-auth` in the CLI) and
  is neither commercial nor offered to others; it uses the app-server for
  one read. Whether OpenAI would count the owner's own server as "hosted" is
  not stated.

### Limits are per account

[DOCS, <https://learn.chatgpt.com/docs/pricing>]: "Local messages and cloud
chats share your plan's usage allowance. Weekly limits may also apply."
[DOCS, help article 11369540, "Updated: 14 hours ago"]: "On Plus and
Business Standard, shared usage has both five-hour and weekly limits. On
Pro and Business Premium, only the weekly limit applies." "ChatGPT and
Codex share one included allowance on Pro, … and on Plus accounts with
shared usage." Nothing mentions devices. As with Claude, usage moves
without Galactus.

## Antigravity CLI 1.5.29

### What exists

[DOCS, <https://antigravity.google/docs/cli/commands/usage.md>, no date]:
"In Antigravity CLI `v1.5.22` and later, run `agy usage` to check your
quota without starting an interactive session. It prints one row per quota
limit, showing the model group, the limit, how much is left (a percentage
or a count), and when it resets" and "For scripts, add `--json` or
`--output-format` (`text`, `json`, or `stream-json`)". "This produces the
same output as `agy -p "/usage"`." "The models in a group share a weekly
limit and a five-hour limit." Groups named: "Gemini models (Gemini Flash
and Gemini Pro) and Claude and GPT models".

Cost [DOCS, changelog 1.1.11, 2026-08-07]: `-p "/usage"` and the other
read-only commands answer "without starting an agent turn, spending quota,
or leaving a conversation behind"; 1.5.22 (2026-12-02): `agy usage` checks
quota "without starting a conversation, matching `agy -p "/usage"`".

Seen [RUN]: `agy help usage` lists `--json` and `--output-format`; signed
out, `agy usage --json` prints "Error: Please sign in to view account
usage. Launch the CLI without arguments to sign in." and exits 1 (after
11.6 s in a sandbox without network).

**Seen since [RUN, agy 1.6.2, 2026-12-25]:** `command.data.groups[]` with a
name and `buckets[]` (`id` "gemini-weekly", "gemini-5h", "3p-weekly", "3p-5h";
`window`, `remaining_fraction`, `reset_time`). A free account has only
"gemini-weekly". No plan and no quota for pictures in it. The status line gets
`plan_tier`: "Google AI Pro", "Antigravity Starter Quota". Fixtures:
`usageprobe/testdata/antigravity/usage_*.json`. What follows was written before.

**The JSON's layout is documented nowhere and was not seen.** What is known
of it:

- Field names of one quota bucket: changelog 1.5.28 (2026-12-10): "JSON
  output omits `remaining_amount` and `remaining_fraction` when absent"; the
  status line documentation
  (<https://antigravity.google/docs/cli/statusline.md>) describes its own
  `quota` object as mapping "quota bucket IDs to their status:
  `remaining_fraction` or `remaining_amount`, `reset_time`,
  `reset_in_seconds`, and `disabled` (optional)", with the example
  `"gemini-weekly": {"remaining_fraction": 0.9378, "reset_time":
  "2026-07-06T07:50:32Z", "reset_in_seconds": 560580}`. That page does not
  say `agy usage --json` has the same shape.
- "piped and `--json` output still use UTC timestamps" (changelog 1.2.15).
- The only bucket ID in the documentation is `gemini-weekly`. How the
  five-hour bucket and the Claude/GPT group are named is unknown. The
  binary's strings add nothing beyond the field names.
- The text form is "one tab-separated record per line" with no documented
  column order, so it is not parsed.

The probe is built on exactly that much: it finds objects with
`remaining_fraction` / `remaining_amount` anywhere in the JSON, names them
by their key or their own name fields, and sorts them into weekly and
five-hour **by name**. If the names do not say which is which, it returns
an error that lists them; it does not guess. A count without a total
(`remaining_amount`) gives no percentage unless it is 0. Until someone has
run it with a login, treat the Antigravity probe as untested.

Other surfaces: the status line payload (terminal UI only); `/usage` in an
`agy acp` session (1.5.31, newer than the dev shell's version); not in a
`--input-format stream-json` session ("A streaming session can't use these
types of slash commands", headless page).

### Terms

Quoted in full in `agent-clis.md`: the terms
(<https://antigravity.google/terms>, no date) forbid "using entitlements or
credentials (such as OAuth tokens) provided by the Antigravity service
directly within third-party software, tools, or services outside the
official Antigravity runtime" and permit "running the unmodified Antigravity
harness through its supported interfaces—such as … using the Antigravity
CLI in headless mode". `agy usage` is the unmodified harness; reading the
token is out.

Two replies on Google's developer forum narrow this in practice. Neither is
part of the terms:

- [FORUM, a responder whose Google affiliation is not shown (title
  "Regular"), 2026-10-28, <https://discuss.ai.google.dev/t/190756>]:
  "calling the unmodified agy -p --output-format json binary from your own
  personal local script—where the CLI handles its own login—is supported
  for direct local scripting." but "unattended/automatic background requests
  (like event-driven daemons or polling loops) are not supported on consumer
  plans—even with local rate limits, automated background traffic can
  trigger automated abuse/ToS enforcement and lockouts." The published
  documentation says the opposite about CI use of `agy -p`.
- Suspensions are real: [FORUM, account with the title "Google", admin,
  2026-03-12, <https://discuss.ai.google.dev/t/131424>]: "Banned users will
  see a UI / error message explaining that they were violating ToS, and can
  fill out a form to lift their ban. A subsequent violation will lead to a
  permanent ban."

Because of the first reply the probe schedule never polls Antigravity in
the background: its usage is read only when the owner starts a session and
after a turn, at most every ten minutes.

### Limits are per account (and per family)

No official page says "per account" or mentions devices. [DOCS, Google One
Help, <https://support.google.com/googleone/answer/9004015>]: "For some
products like Google Flow and Google Antigravity, usage limits are shared
by the entire family group rather than each member having their own
separate limit." [FORUM, unverified responder, 2026-10-23,
<https://discuss.ai.google.dev/t/191634>]: "quotas are tracked per
individual Google Account" and shared across "the Antigravity App,
Antigravity CLI (agy), Antigravity IDE, and IDE extensions". AI credits can
take over when the quota is used up (`useG1Credits`, default `false`
[DOCS]); the pool's percentages say nothing about credits.

## Several accounts of one person

The question: may the owner hold several subscriptions of one provider and
have Galactus put each new session on the one with the most allowance left?

### Anthropic: the terms are silent

- Nothing in the Consumer Terms or the Usage Policy speaks about how many
  accounts a person may have, or about several paid plans.
- Account sharing is forbidden, which is not our case (one owner):
  "You may not share your Account login information, Anthropic API key, or
  Account credentials with anyone else or make your Account available to
  anyone else." [DOCS, Consumer Terms]
- The clauses about several accounts are all tied to a purpose we do not
  have [DOCS, Usage Policy, "Effective Dec 8, 2026"]: "Coordinate malicious
  activity across multiple accounts, or create multiple accounts, to avoid
  detection, circumvent product guardrails, or generate identical or
  similar inputs that otherwise violate our Usage Policy"; "Circumvent a ban
  through the use of a different account".
- What could be turned against pooling: the Consumer Terms' "bypassing any
  of our systems or protective measures", their description of usage limits
  as a "Technical Limitation" of each subscription, the Usage Policy's
  "Intentionally bypass or interfere with capabilities, restrictions, or
  guardrails established within our products", and the legal page's
  "Advertised usage limits … assume ordinary, individual usage". No text
  says that a second paid plan is a way of bypassing the first one's limit,
  and none says it is not. The plans Anthropic sells for more usage are the
  higher tiers ("The Max plan includes five times the Pro plan's usage").
- Pages read for this: Consumer Terms (EEA version) and Usage Policy by
  keyword plus their account, restriction and abuse sections in full; the
  Claude Code legal page and two help articles in full; a help-center
  search for an article on several personal accounts found none.

Position: **not forbidden, not allowed, undecided by the text.** The only
way to know is to ask (the legal page names sales as the contact).

### OpenAI: silent on the number of accounts, not on the purpose

- The Terms of Use do not limit accounts per person. The help center treats
  several accounts as normal: "You can stay signed in to up to 2 ChatGPT
  accounts at a time and switch between them without signing out. Each
  account keeps its own chats, memory, settings, and subscriptions." [DOCS,
  ChatGPT release notes, entry of October 30, 2026].
- Sharing is forbidden: "You may not share your account credentials or make
  your account available to anyone else" [DOCS, Terms of Use].
- But the Terms of Use forbid [DOCS, same pages as above]: "Interfere with
  or disrupt our Services, including circumvent any rate limits or
  restrictions or bypass any protective measures or safety mitigations we
  put on our Services."
- And OpenAI has written down what it counts as that, in the terms for
  developers who integrate "Sign in with ChatGPT" [DOCS,
  <https://openai.com/policies/sign-in-with-chatgpt-terms/>, "Effective:
  November 4, 2026"]: "You must not enable or encourage: Creating multiple
  accounts, splitting usage, rotating accounts, or otherwise bypassing usage
  limits." and "Pooling, transferring, reselling, gifting, or sharing
  ChatGPT plan usage or Authentication Tokens". These terms bind such
  developers, not a user of the Codex CLI, and Galactus does not use that
  sign-in. They still show how OpenAI reads its own rule: rotating accounts
  is a way of bypassing usage limits.

Position: **holding two subscriptions is not forbidden; moving work between
them because one has reached its limit is, on OpenAI's own reading, what
"circumvent any rate limits" means.** R2.3 for Codex accounts is a terms
risk. The route OpenAI sells is the Pro plan (no five-hour limit) or API
keys.

### Google: silent in the terms, answered on the forum

- The Antigravity terms speak only of several *users*: "sharing, pooling,
  or reselling individual entitlements across multiple users". The Google
  Terms of Service forbid "bypassing our systems or protective measures"
  and "creating fake accounts" [DOCS, <https://policies.google.com/terms>,
  "Effective July 30, 2026"]. The Google One terms have nothing on the
  number of subscriptions [DOCS, "Last Modified: October 1, 2026"]. No
  published term addresses one person with several paid accounts.
- [FORUM, account with the title "Google", 2026-12-08,
  <https://discuss.ai.google.dev/t/207470>], answering a user who was
  suspended after "automated requests from my server, which rotated between
  several of my accounts when rate limits were reached": "per the
  Antigravity Terms and FAQ, sharing or rotating accounts to bypass limits
  is prohibited, so removing … automation and revoking extra tokens at
  Account Permissions is important before signing back in." The terms and
  FAQ do not contain those words; this is how the person answering for
  Google reads them. Also there: "repeat violations are permanent".
- [FORUM, responders without shown affiliation]: "circumventing rate limits
  or automating account rotation/switching is not permitted under consumer
  plans" (2026-11-16, <https://discuss.ai.google.dev/t/200536>, about one
  developer with several paid Pro accounts on one machine); and the
  permitted case: "it is officially permitted … for one person to maintain
  two separate, fully paid Google AI Pro subscriptions on two different
  @gmail.com accounts and manually switch between them on the same
  computer … without automated account-rotation scripts or third-party
  tools" (2026-10-19, <https://discuss.ai.google.dev/t/190436>).
- Users report suspensions for less [FORUM, users]: at the moment of
  manually switching to a second personal account
  (<https://discuss.ai.google.dev/t/200651>, 2026-11-15); for "a local
  multi-agent setup where agents directly execute the Antigravity CLI as a
  tool" with no account sharing (<https://discuss.ai.google.dev/t/197297>,
  2026-11-01). Unanswered by Google.

Position: **the written terms do not cover it; Google's people say
automatic rotation between one's own accounts is prohibited, and accounts
have been suspended for it.** The case described there is Galactus's R2.3
almost word for word. For Antigravity the pool should hold one account, or
only ever change accounts on the owner's explicit action (R2.4), until
Google says otherwise.

### Read again on 2026-12-25

All pages above were fetched again. The passages quoted from Anthropic (Consumer
Terms, Usage Policy, Claude Code legal page), OpenAI (Terms of Use, "Sign in with
ChatGPT") and Google (Terms of Service, Antigravity terms, both forum threads)
are unchanged, and so are the positions. New is only a detail: the thread that
permits two paid Google accounts (190436) speaks of switching "through the
official sign-in flow", and a later question there about it has no answer.
Galactus follows this in D141 and D156: only Claude sessions move by themselves.

### What follows

- Reading usage is not the risk; acting on it automatically across accounts
  is. `usageprobe` is equally useful with one account per provider (it
  tells the owner before a session that the allowance is nearly gone, and
  when it resets).
- If the pool stays, the least exposed form is: several accounts only where
  the provider's text is merely silent (Anthropic), explicit choice by the
  owner elsewhere, and a written question to each provider. This spike
  cannot decide D2; it can say that the basis of D2 is weaker than assumed.

## Options not taken

- **Direct HTTP calls with the stored tokens**: see the terms sections.
- **Claude Code's saved answer in `.claude.json`** (`cachedUsageUtilization`):
  exact reset times and the answer's age, no process. Not a credential and
  not a terms question, but undocumented and it changes with the CLI; and it
  is only as new as the last time the CLI asked. If the minute precision and
  the unmarked stale answers of the text form turn out to hurt, reading this
  file *in addition* (to learn the age) is the next step; the session
  manager's owner should decide, since it couples us to an internal file.
- **Driving the terminal UI through a PTY** (`/usage`, `/status` panels):
  not needed for any of the three, since each has a non-interactive way.
  Nothing was built.
- **A long-lived `codex app-server` per account** for
  `account/rateLimits/updated`: more moving parts than one read per probe;
  the turn itself already leaves a snapshot in the rollout.

## What `internal/usageprobe` does with this

- `Claude`: runs `claude -p /usage --output-format stream-json --verbose
  --no-session-persistence` with `CLAUDE_CONFIG_DIR` and `TZ=UTC`; reads
  `usage_report.rate_limits.limits` if filled, else the text rows. `session`
  is the window; of the weekly rows the fullest counts (the rule
  `internal/agent` uses for `rate_limit_event`). Reset times from text have
  no year; the nearest matching date is taken.
- `Codex`: `account/rateLimits/read` through the shell wrapper; without a
  runner, or when the read fails, the newest rollout snapshot, if it is
  newer than what the pool has (its `UpdatedAt` is the snapshot's time).
- `Antigravity`: `agy usage --json`, parsed as described; the fullest bucket
  of each kind over all model groups counts.
- `Gemini`: "not available".
- Unknown values are -1 and zero times. A probe never sets `LimitedUntil`.
- `Schedule`, `OnSessionStart`, `AfterTurn`: when to probe. Floors: two
  minutes for Claude and Codex, ten for Antigravity; no background probes
  for Antigravity; 30 minutes after a failed background probe.
- Test data: `claude/*` (except `usage_report_documented.jsonl`),
  `codex/appserver_{read,logged_out,endpoint_failed}.jsonl` and the rollout
  under `codex/home` are captures of the real binaries against the
  stand-in, with only this machine's paths replaced and the `init` line and
  the rollout's other lines cut. `usage_report_documented.jsonl`,
  `appserver_docs_example.jsonl` and
  `antigravity/statusline_quota_documented.json` are written after the
  documentation.

## Still to verify with real logins

`TestRealProbe` (build tag `realcli`) runs one prober against the installed
CLI and prints what it read:

```
GALACTUS_PROBE_KIND=claude GALACTUS_PROBE_CONFIG_DIR=<account dir> \
  nix develop -c go test -tags realcli -run TestRealProbe -v ./internal/usageprobe/
```

1. Claude Code: the rows of a real Pro/Max account; whether
   `usage_report.rate_limits.limits` is filled and with which `kind`s; that
   the numbers match claude.ai's Settings > Usage; how often the usage
   endpoint may be asked before it answers 429.
2. Codex: the real answer of `account/rateLimits/read` for a Plus and a Pro
   account (which window is `primary`); that every real turn leaves
   `rate_limits` in the rollout; several concurrent sessions on one
   `auth.json`.
3. Antigravity: **the output of `agy usage --json`**, to replace the
   tolerant parser by one for the real layout and to learn the bucket names;
   how long the command takes; that it finds the login through the
   session's home link.
4. All: that probing does not move the numbers (compare two probes a few
   minutes apart on an idle account).
5. The providers' answers on several accounts, in writing.
