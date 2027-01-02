# Galactus: HTTP API

Contract between `internal/api` (server) and `internal/web` (browser UI).
JSON types are the Go structs in `internal/core` and `internal/proto` with
their JSON tags. Errors are `{"error": "message"}` with a fitting status code.

All paths below are under `/api/v1` and need a login cookie, except `/auth/*`.

**While galactusd restarts** a request may break off, or get 503 with
`{"error", "restarting": true}`: send it again under the same key, also when it had
begun. While galactusd stops, every error of a request that can be sent again
arrives like this, because the stop may be what caused it. A `POST` that
creates something takes an `Idempotency-Key` header (any text, new for each
action); sent again with the same key it answers with what the first one created:
sessions, messages, ideas, answers, uploads, the project chat, projects,
accounts, previews, clusters, machines, deployments, rollbacks, moves, restores
and backups. So do interrupting, closing, handing off and delivering a session
and canceling a job or a deployment. A stream that ends without `done` or
`error` was cut off: connect again. A terminal closes with WebSocket code 1012.

## Auth (passkeys)

| Method | Path | Body -> Response |
|---|---|---|
| GET | `/auth/state` | -> `{"setup_needed": bool, "logged_in": bool}` |
| POST | `/auth/register/begin` | `{"setup_token": "..."}` -> WebAuthn creation options |
| POST | `/auth/register/finish` | WebAuthn attestation -> `{}` and sets the cookie |
| POST | `/auth/login/begin` | -> WebAuthn request options |
| POST | `/auth/login/finish` | WebAuthn assertion -> `{}` and sets the cookie |
| POST | `/auth/logout` | -> `{}` |

Registration needs the setup token that galactusd prints to its log on first
start (and whenever no passkey exists). Adding a further passkey while logged
in needs no token.

## Projects

| Method | Path | Body -> Response |
|---|---|---|
| GET | `/projects` | -> `[Project]` |
| POST | `/projects` | `CreateProject` -> `Project` |
| GET | `/projects/{id}` | -> `Project` |
| DELETE | `/projects/{id}` | archives -> `{}` |
| GET | `/projects/{id}/memory` | -> `Memory` |

## Sessions

| Method | Path | Body -> Response |
|---|---|---|
| GET | `/sessions?project={id}` | -> `[Session]` |
| POST | `/sessions` | `StartSession` -> `Session` |
| GET | `/sessions/{id}` | -> `Session` |
| GET | `/sessions/{id}/events?after={seq}&limit={n}` | -> `[Event]` |
| POST | `/sessions/{id}/messages` | `{"text": "..."}` -> `{}` |
| POST | `/sessions/{id}/interrupt` | -> `{}` |
| GET | `/sessions/{id}/auto-resume` | -> `{"on": bool}`: whether the session continues by itself after a usage limit |
| PUT | `/sessions/{id}/auto-resume` | `{"on": bool}` -> `{}`; a `state` event with `auto_resume` follows |
| GET | `/sessions/{id}/free-account` | -> `{"account": {"id", "label", "provider", "left", "by_itself"} \| null}`: the account with the most left that a session waiting at a limit could go on with; `left` in percent, -1 if unknown; `by_itself`: the session is about to move there without anybody's doing. Only accounts that the caller, the session's user and its project may use. Needs `use` |
| POST | `/sessions/{id}/move` | `{"account_id"}` (optional: the one with the most left) -> `Session`: the same session goes on there with its conversation and queue. 409 if it does not wait at a limit or the account has no room |
| POST | `/sessions/{id}/pause` | -> `{}` once the pause is under way, see below |
| POST | `/sessions/{id}/resume` | -> `{}`; on a `limited` session: try the account again now; 409 while the session is not paused or still writes its status |
| POST | `/sessions/{id}/close` | -> `{}`. Also deletes the session's caches on the control plane; its other files and its working tree follow after `folder_days`, a tree with unsaved work only when the session is closed once more |
| GET | `/trouble` | what is wrong in the background, the oldest first: `[{"id", "kind", "severe"?, "quiet"?, "title", "text", "url", "since"}]` (`core.Trouble`), kinds `service`, `backup`, `update`, `disk`; `quiet`: told within the last day already, so no message is sent. Needs `instance.manage` |
| GET | `/disk` | free space of the data directory: `{"settings": {"warn_gb", "stop_gb"}, "level", "free_bytes", "total_bytes", "checked_at", "further"?}` (`core.DiskStatus`); `further` has `name`, `level`, `free_bytes`, `total_bytes` of the other disks in use; `doing` says, while a disk is short, what Galactus does about it. `no_reserve`: the space kept back for the cleanup is missing. `holds`: sessions that write to it wait until there is room (their `waits_for_disk` and `waits_for_room` are set). `level` is `ok`, `low` (below `warn_gb`), `full` (below `stop_gb`: starting a session, a delegate or a handoff is 507) or `unknown` |
| PUT | `/disk` | any of the settings, in GiB (0: never); the others stay -> as GET. Needs `instance.manage` |
| GET | `/disk/usage?refresh=1` | what uses the disks, all of them together: `{"kinds": [{"kind", "bytes"}], "disks", "work", "measured_at", "measuring"}` (`core.DiskUsage`); `disks` is the same for each (`core.DiskShare`: `id`, free space, `projects` with their `sessions`, `others`, `cache_bytes`, `finished_bytes`), largest first, `work` as `/disk/work`, `limits` what is cleaned by itself (`[{"name", "limit"}]`), `store` the last collection of garbage in the server's Nix store (`core.StoreCleanup`: `at`, `freed_bytes`, `error`, `running`, `below_bytes`: with less free it is collected); kinds `sessions`, `caches`, `projects`, `logs`, `system` (everything else). Answers at once with the last measurement (`kinds` is null before the first) and starts a new one in the background when that is older than 10 minutes, or with `refresh`; ask again while `measuring`. Needs `instance.manage` |
| GET | `/disk/work` | what is being done to give disks room and what was lately, newest first: `[core.DiskWork]` with `kind` (`move`, `free`, `remove`), `state` (`waiting`, `running`, `done`, `failed`), `auto`, `bytes`, `done_bytes`, `freed_bytes`, `detail`. Needs `instance.manage`, as the next four |
| POST | `/disk/move` | `{"project_id", "session_id", "to"}`: begins to move a session, or without one the whole project, to the disk with the ID `to` -> as GET `/disk/work`. 507 if it has too little room, 409 if it is there or on its way. Goes on after a restart |
| POST | `/disk/free` | `{"disk"}`: begins to delete the caches there and the files of closed sessions without work of their own -> as GET `/disk/work` |
| GET | `/disk/sessions/{id}` | what removing the files of a session gives and takes: `{"session_id", "state", "bytes", "lost"?}`; `lost` is work that is nowhere else |
| GET | `/disk/sessions/{id}/room` | what each way to make room in a session frees (`core.SessionRoom`), measured now; how far packing is, and why it ended |
| POST | `/disk/sessions/{id}/room` | `{"action": "clean" or "assets" or "pack" or "start"}` -> `{"freed_bytes"}`. Packing and starting go on afterwards. 409 while it works, for `clean` and `assets`. A packed session has `packed` set and answers 409 to messages; `POST /sessions/{id}/resume` starts it as well |
| POST | `/disk/sessions/{id}/remove` | `{"discard": false}`: closes the session if it is open and deletes its files -> as GET `/disk/work`. 409 while something would be `lost`, unless `discard` |
| POST | `/disk/clean` | deletes the caches nobody uses -> `{"freed_bytes", "at_work"}` once that is done: `at_work` sessions have a process running, so theirs and their projects' stay. Needs `instance.manage` |
| GET | `/sessions/cleanup` | closing finished sessions: `{"settings": {"enabled", "idea_minutes", "intervened_minutes", "other_minutes", "folder_days"}, "sessions": [{"session_id", "project_id", "state", "reason", "at"}]}` (`core.CleanupStatus`): the idle sessions, `scheduled` to close at `at` or `kept` for `reason`. None while it is off |
| PUT | `/sessions/cleanup` | any of the settings (0 to 129600 minutes; `folder_days` 0 to 365: how long the files of closed sessions stay, also while `enabled` is false); the others stay -> as GET. Needs `instance.manage` |
| GET | `/sessions/follow-ups` | checking sessions at rest: `{"settings": {"enabled", "wait_minutes"}, "sessions": [{"session_id", "project_id", "state", "reason", "at"}]}` (`core.FollowUpStatus`): the idle and failed sessions, `scheduled` (something happens at `at`, or at the next look), `done`, `asked` (waits for an answer) or `off`, with the `reason`. `needs_user`: it failed, or waits at a limit (a `limited` session is listed only then), or is at rest with something left to do on an account that is switched off or logged out, and Galactus cannot get it going again. Also in `GET /overview`, as `follow_ups` |
| PUT | `/sessions/follow-ups` | any of the settings (`wait_minutes` 0 to 10080); the others stay -> as GET. Needs `settings.manage`. A `user` event with `follow_up` is a message Galactus sent for this |
| POST | `/sessions/{id}/handoff` | `{"account_id", "model", "effort"}` -> `Session` (the new one). At least one is required. No `account_id`: the session's own account. No `model`: the current one within a provider, the default with another. 400 if nothing would change. Stops the running turn, has the agent write its context down, and moves the queued messages (same IDs) and attached files to the new session; answers when that is done (minutes), and goes on if the client disconnects. 409 while a handoff is under way or a terminal is attached |
| POST | `/sessions/{id}/pr` | `{"title": "...", "body": "..."}` -> `PullRequest` |
| GET | `/sessions/{id}/jobs` | -> `[Job]` |
| GET (WebSocket) | `/sessions/{id}/terminal?cols=&rows=` | terminal, see below |

A session that was closed by itself ends with a `state` event with
`"state": "closed", "auto_closed": true` and the reason in `detail`. A message
or a file sent to a closed session opens it again (a `state` event with
`reopened`); 409 if it was handed over or was a delegate.

How a request was understood is a `state` event with `brief` (`core.Brief`) and
"Understood as: ..." in `detail`; the result of a check is one with `check`
(`core.WorkVerdict`).

Pausing: a `state` event with `"pausing": true` opens it, the agent's status
turn follows (its prompt is a `user` event with `"auto": true`), and a `state`
event with `"state": "paused", "paused": true` closes it. That event carries
`working` (whether work was cut off), `status` (what the agent wrote) and
`agents` (the sub-agents that were at work: `id`, `description`, `kind`,
`prompt`, `background`, `steps`, `recent`, `said`), each only when there is
something. A session at rest is paused at once. While `Session.state` is
`paused`, messages are accepted and queued, `now` included. Pausing twice is
no error. 409 when a terminal is attached or the session is a delegate.

## Inbox

| Method | Path | Body -> Response |
|---|---|---|
| GET | `/questions?project={id}` | open questions -> `[Question]`, without those of closed sessions that no other continues and of sessions whose user is blocked or disabled (D123). Besides `text` and `options`: `option_notes` (a line for each option, in the same order), `recommended` (one of `options`) and `details` (Markdown, shown folded), each left out when empty. With `?session={id}` instead: all that session asked, answered ones too, with `answer` and `answered_by` |
| POST | `/questions/{id}/answer` | `{"answer": "..."}` -> `{}` |
| POST | `/questions/{id}/pass` | `{"to": user ID or "*", "note"?: "..."}` -> `Question`. Hands an open question to somebody else, or to everyone who may answer; also how one takes over what is for another. 400 when they may not answer it, 409 once it is answered |
| GET | `/questions/{id}/people` | who may answer it -> `[{"id", "name", "role"}]` |
| GET | `/ideas?project={id}&unassigned=1` | -> `[Idea]` |
| POST | `/ideas` | `{"project_id": "...", "text": "...", "files": [], "after": []}` -> `Idea`. `files`: see "Attached files". `after`: IDs of at most 20 ideas of the same project that must be done first; 400 for a circle, an unknown idea or one of another project |
| POST | `/ideas/{id}/start` | `{"project_id": "...", "early": false}` starts a session with the idea as prompt -> `Session`. 409 while an idea it waits for is not done, unless `early` is true |

## Accounts

| Method | Path | Body -> Response |
|---|---|---|
| GET | `/accounts` | -> `[Account]` |
| GET | `/accounts/at-limit` | -> `{"claude": bool}`: whether sessions go on with another account by themselves when a limit lasts longer than 5 hours. Providers that are not named never do |
| PUT | `/accounts/at-limit` | any of them; the others stay -> as GET. Needs `settings.manage` |
| POST | `/accounts` | `{"provider": "claude", "label": "..."}` -> `Account` |
| DELETE | `/accounts/{id}` | -> `{}` |
| POST | `/accounts/{id}/disabled` | `{"disabled": bool}` -> `{}` |
| POST | `/accounts/{id}/headroom` | `{"percent": 20}` -> `{}`; sets `Account.headroom`, the part of every usage limit that Galactus leaves to the owner: 0 to 90, 400 otherwise |
| POST | `/accounts/{id}/size` | `{"size": 10}` -> `{}`; sets `Account.size_set`, the size of the plan in multiples of the provider's smallest paid one: 0.1 to 1000, or 0 to take it from the plan; 400 otherwise |
| POST | `/accounts/{id}/keep-window` | `{"on": bool}` -> `{}`; sets `Account.keep_window`. 400 for a provider other than claude and codex, 409 with `GALACTUS_ACCOUNT_CHECKS=manual` |
| GET (WebSocket) | `/accounts/{id}/login?cols=&rows=` | terminal running the CLI login |

## Nodes

| Method | Path | Body -> Response |
|---|---|---|
| GET | `/nodes` | -> `[Node]` |
| GET | `/server` | the machine galactusd runs on (`core.ServerStatus`): what it is, load, memory, the last hour, its disks (`use`: `system`, `storage` or `unused`, with why in `note`; `grown`: `{"from_bytes", "to_bytes", "at"}`, when its file system was enlarged in the last 30 days), and `update` (`core.ServerUpdate`), how the server's update of Galactus itself is doing: `phase` while one runs (`checking`, `building`, `switching`, `reverting`), `current`, `target`, `failed`; omitted where the server does not update itself. `session_load` (`core.ServerLoad`) is how many sessions it `carries`, how many work and wait, the memory one needs (`measured` or assumed), and what was heavy on it in the last `days` days: `heavy`, `stopped`, `programs`, beside the `jobs` that ran on machines. What uses the disks: `/disk/usage`. Needs `instance.manage` |
| GET | `/nodes/{id}` | -> `Node` |
| DELETE | `/nodes/{id}` | -> `{}` |
| PUT | `/nodes/{id}/name` | `{"name"}` -> `{}`. 1 to 63 letters, digits, `.`, `_`, `-`, starting with a letter or digit (else 400); 409 when another node has the name, in any case |
| PUT | `/nodes/{id}/limits` | `Limits` -> `{}` |
| POST | `/nodes/enrol-token` | `{"ttl_minutes": 30}` -> `EnrolCommand`: `{"token": "...", "command": "galactus-node enrol ... && galactus-node run", "enrol": "galactus-node enrol --url ... --token ...", "permission_flags": ["--allow-screenshots=false", "--allow-local-tunnels=false", "--allow-display=false"], "isolation_flag": "--require-isolation", "isolation_option": "--isolation", "run": "galactus-node run", "service": "galactus-node service install"}` (see "Enrol command" below) |
| GET | `/nodes/{id}/screenshot` | -> `image/png` |
| POST | `/nodes/{id}/screen` | -> `Preview` of the machine's own live screen, to be opened like any preview; `manage` on the node |
| POST | `/jobs/{id}/cancel` | -> `{}` |

## Live updates

`GET /events` is a Server-Sent Events stream. Each message has `event:` set to
a bus topic (`session.event`, `session.state`, `question`, `idea`, `node`,
`job`, `account`, `pull_request`) and `data:` set to the JSON payload listed
for that topic in `core.go`. Optional filter: `?topics=a,b`.

## Terminals

Terminal WebSockets carry binary frames with raw terminal bytes in both
directions. A text frame from the browser is a control message:
`{"type": "resize", "cols": 120, "rows": 40}`.

## Previews

Removed in Revision 2: previews are served on their own host names. See
"Previews" under Revision 2 and "Previews in detail" under Revision 3.

### Whom it concerns

`for` on a `Question` and a `Session` is the ID of the user who is told when it needs somebody, `"*"` for
everyone who may work in the project (D202). It is worked out, never chosen in a request: who wrote to the session last, else who
started it (the longest-serving administrator for one from Discord), else the project's owner; whoever may not
answer there is passed over. Only `pass` sets another one, for that question alone, with `passed_by` and `pass_note`.
`for` is no right: everybody with `use` on the project still sees the question and may answer it. Push messages, the
console's counters and mentions on Discord follow it. A lost login concerns the owner of the account, a failed
deployment whoever started it by hand (`started_by`), else whoever the session concerns that delivered the commit; servers and the background concern everyone who runs the installation.

## Push notifications

| Method | Path | Body -> Response |
|---|---|---|
| GET | `/push/key` | -> `{"public_key": "..."}` (VAPID) |
| POST | `/push/subscribe` | browser PushSubscription JSON -> `{}` |
| POST | `/push/unsubscribe` | `{"endpoint": "..."}` -> `{}` |

A notification is sent for each new question and each session that turns
failed or limited. What worked is not pushed (D118).

A subscription with `"close": true` says that its service worker understands
`close` in the payload: a list of notification tags to take off the screen,
because their matter is settled (D126). A payload without a `title` only closes.
Subscribing again with the same endpoint updates the entry and keeps its age.
Each user can have 10 subscriptions; one more is answered 409.

# Revision 2

Everything above still holds unless changed here. `internal/api` owns this
file from now on.

## Changes

- The `/preview/{nodeID}/{port}/` path is removed. See "Previews".
- `GET /sessions` without `project` returns all sessions.
- `GET /sessions/{id}/events?tail={n}&before={seq}` returns the last `n`
  events with `seq < before` (no `before`: the newest), ascending. `after`
  and `tail` are mutually exclusive.
- `DELETE /sessions/{id}` deletes a closed session and its events.
- Errors: `core.ErrInvalid` is 400, `core.ErrForbidden` 403. A 503 for
  `ErrNoAccount` is `{"error": "...", "until": RFC3339 or null}`.
- `GET /nodes/{id}/screenshot` must be loaded with `fetch()` and shown from a
  `blob:` URL; an `<img src>` to it is refused.
- Providers offered in the UI: `claude`, `codex`, `antigravity`. `gemini` is
  accepted by the API but not offered.

## Meta

| Method | Path | Body -> Response |
|---|---|---|
| GET | `/meta` | -> `{"version", "providers": ["claude", ...], "preview_domain", "node_url", "backup_configured": bool, "backups", "discord_enabled": bool}` |

## Auth additions

| Method | Path | Body -> Response |
|---|---|---|
| GET | `/auth/passkeys` | -> `[{"id", "name", "created_at", "last_used_at"}]` |
| DELETE | `/auth/passkeys/{id}` | refuses the last one (409) -> `{}` |

`/auth/register/begin` also takes `"name"`. Begin responses are
`{"publicKey": {...}}`. Status codes: login begin 409 while no passkey exists;
register begin 403 for a bad setup token and 401 when a passkey exists and the
caller is not logged in; finish 400 for an expired or replayed ceremony, login
finish 401; rate limits 429 with `Retry-After`.

## Inbox additions

| Method | Path | Body -> Response |
|---|---|---|
| POST | `/ideas/{id}/move` | `{"project_id": "..."}` -> `Idea` |
| POST | `/ideas/{id}/hold` | `{"hold": true}` keeps the idea from starting by itself -> `Idea`; 409 once it has a session |
| GET | `/ideas/auto` | starting ideas automatically: `{"settings": {"enabled", "wait_minutes", "max_parallel", "reserve_percent"}, "working": 0, "ideas": [{"idea_id", "project_id", "state", "reason", "at"}]}` (`core.AutoIdeaStatus`). `state` `after`: it waits for the ideas in its `after`, `reason` names them. `rounds` has the rounds of "Go on your own" that are due, in the same form. An idea Galactus had itself has `source` `galactus` and a `reason`; a session has `own` (`round`, `idea` or `undo`) |
| PUT | `/ideas/auto` | any of the settings; the others stay -> as GET. `max_parallel` is 1 to 8, or 0 for as many as the allowance and the machines carry. Needs `instance.manage` |
| GET | `/projects/{id}/onward` | "Go on your own" (D197): `{"enabled", "user_id", "state", "at"?, "reason"?, "preset", "wish", "needs": [...], "max_ideas", "direction": {"text", "at"?, "by_user"}, "ideas": [...], "rounds": [...], "auto_start", "waits"?}` (`core.Onward`), ideas and rounds newest first. `preset` (D214): `build`, `polish`, `free`, or `""` as long as nobody has chosen and it was never on; `needs` are `{"id", "text", "assumed"?, "by_user"?, "has", "seen"?, "round"?, "dropped"?: "user"\|"galactus"}`, what a finished version has to do for `wish`. `auto_start`: ideas start by themselves on this server; `waits`: what a round that is due waits for, as an entry of `/ideas/auto` |
| PUT | `/projects/{id}/onward` | `{"enabled"?: bool, "preset"?: "build"\|"polish"\|"free", "wish"?: "..."}` -> as GET; what is missing stays. Another preset or wish holds from the next round. `build` without a wish: 400. Needs `manage` on the project |
| POST | `/projects/{id}/onward/needs` | `{"text": "..."}` adds to what a finished version has to do -> as GET |
| PUT | `/projects/{id}/onward/needs/{need}` | `{"text"?: "...", "dropped"?: bool}` -> as GET. Ideas that are planned only for a dropped one are refused |
| PUT | `/projects/{id}/onward/direction` | `{"text": "..."}`, how the project is to be understood -> as GET |
| POST | `/projects/{id}/onward/look` | a round begins as soon as there is room, also after "finished" -> as GET |
| POST | `/projects/{id}/onward/ideas/{idea}/refuse` | `{"why"?: "..."}` -> as GET. The idea is dropped, its session stopped, and it is not proposed again |
| POST | `/projects/{id}/onward/ideas/{idea}/undo` | `{"why"?: "..."}` -> `Session`, which takes back what was delivered for it. The idea is `undoing` until that is on the default branch, then `undone`; `undo-failed` when it came to nothing, which allows another try |
| POST | `/projects/{id}/onward/ideas/{idea}/allow` | forgets that it was refused or undone; one in state `undo-failed` stays in the product and is `done` again -> as GET |
| POST | `/ideas/{id}/done` | `{"done": bool}` -> `Idea` with `done` (`user`; `past` for ideas that ended before this existed; `merged` when its pull request was merged and another idea waits for it). An idea whose sessions have all ended can be started again |
| PUT | `/ideas/{id}` | `{"text": "...", "files": []}` -> `Idea`. `files` is all it has from now on (`idea:{id}/{name}` keeps one, see "Attached files"); absent leaves them alone. `after` likewise is all it waits for from now on. `user_id` becomes the caller. 409 once it has a session or one is being started |
| DELETE | `/ideas/{id}` | removes the idea and its files -> `{}`; 409 as above |
| POST | `/ideas/{id}/editing` | `{"editing": bool}`: an editor is open or closed -> `{}`; 409 as above. While one is open the idea does not start by itself (state `editing` in `/ideas/auto`); it lapses after 10 minutes unless it is said again |
| PUT | `/ideas/{id}/priority` | `{"priority": "high" \| "normal" \| "low"}` -> `Idea`. Ideas are listed by priority, then newest first |
| GET | `/pull-requests?project={id}&limit={n}` | -> `[PullRequestOpened]`, newest first |

## Jobs

| Method | Path | Body -> Response |
|---|---|---|
| GET | `/jobs/{id}` | -> `Job` |
| GET | `/jobs/{id}/logs?follow=1` | -> `text/plain` stream, stdout and stderr interleaved in arrival order |

## Previews

No route opens a port any more, and the previews of ports there were are removed (D159).
What the list still holds are live screens (D161, below), which outlive a restart.
`open` is the login for deployed projects under the preview domain too.

Each preview is served on its own hostname `<id>.<preview_domain>` so that a
previewed page never shares an origin with the UI.

| Method | Path | Body -> Response |
|---|---|---|
| GET | `/previews?session={id}` | -> `[Preview]` |
| DELETE | `/previews/{id}` | -> `{}` |
| GET | `/previews/{id}/open` | -> 302 to the preview host (top-level navigation, not fetch) |

`open` redirects to `https://<id>.<preview_domain>/__galactus/auth?t=<one-time
token>`, which sets a host-only cookie on the preview host and redirects to
`/`. Requests to a preview host without that cookie are redirected to the UI's
`open` URL. The UI links to `open` with `target="_blank" rel="noopener"`.

## Deployments

Types are in `internal/core/deploy.go`.

| Method | Path | Body -> Response |
|---|---|---|
| GET | `/machines` | -> `{"unavailable"?, "cluster_unavailable"?, "installs": [MachineInstall]}`, newest first; the first two say why this server cannot install fleet or cluster machines. `state` is `queued`, `installing`, `installed`, `failed` or `interrupted` (cut off, `error` says why); `holds_restart`: Galactus was told to stop and waits for this one |
| POST | `/machines/look` | `{"host", "port"?, "user"?, "key_id", "role"?}` logs in and changes nothing; `role` is `fleet` (default) or `cluster` -> `{"system", "name", "host_key", "disks": [{"path", "size", "model"}]}` |
| POST | `/machines` | the same, and `"name", "disk", "host_key", "authorized_key"?`, for a cluster machine also `"cluster_id"`: erases the disk and installs a fleet machine, or a cluster machine, which then joins -> `MachineInstall`, with the state `installing`, or `queued` while this server has no memory for one more; 409 while the same address or name is being installed |
| DELETE | `/machines/{id}` | takes a queued installation back, or forgets one that ended -> `{}`; 409 while it runs |
| GET | `/machines/{id}/logs?follow=1` | -> `text/plain` stream |
| GET | `/deploy/keys` | -> `[SSHKey]` |
| POST | `/deploy/keys` | `{"name"}` generates -> `SSHKey` |
| POST | `/deploy/keys/import` | `{"name", "private_key"}` -> `SSHKey` |
| DELETE | `/deploy/keys/{id}` | 409 while a machine uses it -> `{}` |
| GET | `/clusters` | -> `[ClusterView]`, by name: `{"id", "name", "domain"?, "created_at", "machines": [ClusterMachine], "services": [ClusterService], "secrets": [{"project_id", "name", "missing"?, "set_at"?}]}` (docs/cluster.md). `missing`: a deployment was refused because the secret has no value. No route returns a value |
| POST | `/clusters` | `{"name"}` -> `Cluster`; 409 when the name is taken |
| PUT | `/clusters/{id}` | `{"name"}` renames it -> `Cluster` |
| PUT | `/clusters/{id}/domain` | `{"domain"}` sets the domain its projects have their addresses under, `""` for none -> `Cluster`; 400 when it is related to the console's or the preview domain, 409 when another cluster or a service has it. `ClusterService.url` is where the address is now, `address_error` why it is not under the domain yet, `certificate` how the one for it is: `{"domain", "state", "issuer"?, "starts_at"?, "ends_at"?, "error"?, "next_try_at"?}` with the state `valid`, `ordering`, `waiting` (the name does not lead to the cluster yet) or `failed` |
| DELETE | `/clusters/{id}` | -> `{}`; 409 while it has machines |
| PUT | `/clusters/{id}/projects/{project}/secrets` | `{"values": {"NAME": "value"}}` gives a project secrets there, or new values; others stay -> `{}`. Running services that get them restart. 400 for a name or value that cannot be used |
| DELETE | `/clusters/{id}/projects/{project}/secrets/{name}` | takes one away, also from running services -> `{}` |
| POST | `/clusters/{id}/machines` | `{"name", "host", "port"?, "key_id"}` adds a server that is a cluster machine already -> `ClusterMachine`. Its `update` says how its base system updates itself: `on`, `off` (not set up yet, Galactus will do it), `setup` (it does it now), `setup_failed`, `disabled` (switched off in its configuration), `manual` (a NixOS of the user's own), `failed` or `restart` (a new kernel waits for one); missing: not known yet. `update_detail`: what the setup does, why it failed, or what it waits for; `update_retry_at`: when it is tried again |
| GET | `/clusters/{id}/dns` | looks up the domains of its services, and its own as `*.<domain>` with an empty `project_id`, now -> `{"records": [DNSRecord], "domains": [{"domain", "project_id", "state", "records": [DNSRecord], "others": ["203.0.113.9"], "problems": [{"address", "why"}], "error"?}]}`. `DNSRecord` is `{"machine_id", "type": "A" or "AAAA", "value", "private"?}`; the outer `records` are those of all its servers, of which a domain needs those of one. Each address is asked what a certificate authority asks (HTTP-01); `problems` has those where that does not arrive at the cluster, `others` those that are no server of it, such as a proxy. `state`: `ok` (it arrives), `partly`, `blocked` (it points to servers, but nothing arrives), `down` (only servers that do not answer), `elsewhere`, `missing`, `unknown` (the lookup failed, or nothing could be checked) |
| PUT | `/clusters/{id}/dns` | `{"provider": "cloudflare" or "hetzner", "token"}` lets Galactus and the servers keep the records of the cluster's names at the servers that answer, `{"provider": ""}` ends that and deletes the token -> `{}`; 400 when the provider refuses the token or it opens no zone with one of the names. `Cluster.dns` says how it goes: `{"provider", "working", "trouble"?: [{"domain"?, "error", "yours"?}]}`, `yours` for names that are left alone because of how they are set. The token is never given out |
| GET | `/clusters/{id}/audit?limit={n}` | -> `[AuditEntry]` |
| POST | `/clusters/machines/{id}/drain` | `{"drain": bool}` moves its services away and places none, or ends that -> `{}` at once |
| POST | `/clusters/machines/{id}/updates` | sets up the updates of its base system now, also with a version that was taken back before -> `{}` when that has started; 409 while another server is at it, something is deployed, moved or backed up in its cluster, it does not answer, or its `update` is neither `off` nor `setup_failed` |
| DELETE | `/clusters/machines/{id}` | -> `{}`; 409 while services are placed there |
| POST | `/clusters/services/{id}/move` | `{"machine_id"?, "from_backup"?}` -> `{}` when the move has started; without a machine, where most memory is free. Only within its cluster |
| PUT | `/clusters/services/{id}/failover` | `{"minutes", "loss_minutes"}` what becomes of a service with data when its server dies: goes on with a copy that is at most `loss_minutes` (1 to 1440) old, starts from its latest backup after `minutes` (5 to 1440), or waits when both are 0 -> `{}`; 400 when both are set, or it has no data. `ClusterService.if_lost` is what would happen now, absent when it has: `{"does": "moves", "copy", "backup" or "waits", "machine_id"?, "after_minutes"?, "loss_minutes"?, "needs_galactus"?, "why"?, "text"}`; `copy_problem` is why a copy was not used, and `halted` why the server stopped the service although nothing is wrong with it (it does not reach enough of the others) |
| POST | `/clusters/services/{id}/publish` | `{"public": bool}` opens the project's address to everyone, or puts it behind the login again -> `{}`; 400 when no address leads to the service. `ClusterService.published` says how it is |
| POST | `/clusters/services/{id}/check` | `{"domain"}` looks at one of its domains, or at the project's address under the cluster's domain, from outside -> `{"domain", "steps": [{"name", "state", "detail", "hint"?}], "addresses", "proxied"?, "record", "records": [DNSRecord], "certificate"?: {"issuer", "starts_at", "ends_at"}, "checked_at"}`. The steps are `dns`, `reach` and `certificate`, each `ok`, `warning`, `failed`, `waiting` or `skipped`. Takes up to a minute; 400 for any other domain |
| POST | `/clusters/services/{id}/certificate` | orders the certificate of the address again -> `{}` when that has started, `certificate` in the service says how it goes; 400 when no address under the cluster's domain leads to the service, 409 while it is ordered, when it is younger than 36 hours, or after four refusals within an hour |
| DELETE | `/clusters/services/{id}` | stops it; its data stays on the machine -> `{}` |
| GET | `/clusters/services/{id}/logs?lines={n}` | -> `text/plain`, the last lines it printed |
| GET | `/clusters/services/{id}/snapshots` | -> `[BackupSnapshot]` |
| POST | `/clusters/services/{id}/restore` | `{"snapshot_id"}` -> `{}` when the restore has begun. It goes on by itself, also over a restart of galactusd; `restore` in the service says how it goes: `step` (`save`, `stop`, `copy`, `start`, `check`), `ended_at`, `error`, and `saved_at` or `save_error` for the data it had before. 409 while the project's services there are busy |
| GET | `/deployments?project={id}&cluster={id}&limit={n}` | -> `[Deployment]` |
| POST | `/deployments` | `{"project_id", "cluster", "ref"?, "address"?, "domains"?, "skip_backup"?}`, `cluster` is an ID or a name, `address` the name under the cluster's domain or the preview domain, `domains` host names of the user's own (absent: as they are, `[]`: none; `ClusterService.own_domains`) -> `Deployment`, or 202 `{"session": Session}`: without `ref`, a project whose `galactus.json` is missing or refused is left to a session that prepares and deploys it. 409 when another project has the address. 400 with `"missing_secrets": ["NAME"]` beside `error` when a service lists secrets that have no value |
| GET | `/deployments/{id}` | -> `Deployment`; `automatic: true` when an update of the default branch started it |
| POST | `/deployments/{id}/cancel` | -> `Deployment` with `canceling: true`; it ends as `canceled`. 409 when it has ended or is being confirmed or undone |
| GET | `/deployments/{id}/logs?follow=1` | -> `text/plain` stream |
| POST | `/deployments/rollback` | `{"project_id", "cluster_id"}` -> `Deployment` |
| GET | `/backups?project={id}&cluster={id}` | -> `{"status": BackupStatus, "snapshots": [BackupSnapshot]}` |
| POST | `/backups` | `{"project_id", "cluster_id"}` -> `BackupSnapshot` |

## What I have seen

Each user has marks for what they have seen, on any device: a name and the time
up to which. The console uses the ID of a session, `d:ID` for a failed deployment
that was put aside, `n:ID` for a notification, `p:ID` for when they last had to do with a
project and `visit` for the end of the last visit.

| Method | Path | Body -> Response |
|---|---|---|
| GET | `/me/seen` | -> `{"marks": {name: time}}` |
| PUT | `/me/seen` | `{"marks": {name: time}}`, added to what is there -> `{}` |

An older time never replaces a newer one, one in the future counts as now, and
what is no time is left out. At most 2000 marks are kept. What changed goes to
the user's other devices as the SSE topic `seen`, in the same shape, and to nobody else.

## Live updates additions

Further SSE topics: `project`, `deployment`, `clusters` (payload:
`[ClusterView]`, every cluster, administrators and maintainers only), `machines` (payload: every
`MachineInstall`, administrators and maintainers only), `approval` (payload: `Approval`, new or changed, for
everybody who sees the project), `guard` (payload:
`GuardReport`, new or changed, for administrators; of the category `purpose` for who decides and who wrote it), `disk` (payload: `DiskStatus`, when the
level changes and every 30 s while space is short), `trouble` (payload: `[Trouble]`, all that
is wrong in the background, when that changes and every minute while there is any;
administrators and maintainers only), `preview`,
`preview.removed` (payload: the preview ID as a JSON string), `session.delta`
(see "Session additions" and Revision 3),
`node.removed` and `account.removed` (payload: the ID as a JSON string). The
stream starts with `retry: 3000` and sends `: ping` comments every 20 s. An
unknown topic in `?topics=` is 400.

## Push payload

`{"title", "body", "url", "tag", "kind", "project_id", "session_id",
"question_id", "deployment_id"}`. `url` is always a UI path. `kind`
is `question`, `approval`, `session`, `account`, `guard` or `deployment` (sent when a
deployment failed or was rolled back; its `url` is `/deployments/{id}`).

## Session additions

`StartSession` and `Session` carry `model` and `effort` (free text passed to
the CLI; empty = its default). `Session.queued_messages` counts user messages
waiting for the current turn to end. The SSE topic `session.delta` carries
streaming pieces of the assistant message being written (`Event` with kind
`delta`, `seq` 0, data `{"text", "thinking"}`); they are not persisted and
not returned by `/events`. The complete message follows as an `assistant`
event, at which point the UI replaces what it accumulated.

# Revision 3

Written by `internal/api` with the second-wave implementation. Everything
above still holds unless changed here; what changes something above is marked
**Changed**. Routes whose backing part of galactusd is not wired answer `501`
with `{"error": "... is not available on this server"}`; the UI should treat
that like a feature that is switched off.

## Errors and status codes

| Status | Meaning |
|---|---|
| 400 | malformed request, or `core.ErrInvalid` with a message for the user |
| 401 | not logged in (`{"error": "login required"}`) |
| 403 | refused: wrong origin or not a `fetch()` (see "How the UI must call the API"), `core.ErrForbidden`, or re-authentication needed |
| 404 / 409 | `core.ErrNotFound` / `core.ErrConflict` |
| 413 | body too large: 1 MiB for JSON, 64 MiB for a request that carries a file or a piece of one |
| 415 | a JSON route was sent another content type |
| 421 | the request reached the UI/API handler under a preview host name |
| 429 | rate limit, with `Retry-After` |
| 501 | the route's backing service is not wired |
| 507 | `ErrNoSpace`: the server's disk is nearly full |
| 503 | `ErrNoCapacity` (`{"error"}`) or `ErrNoAccount` (`{"error", "until"}`; `until` is RFC 3339 UTC or `null`, the key is always present) |

## How the UI must call the API

Unchanged from the first wave, written down here because it is enforced:

- Every request is `fetch()`, `EventSource` or `WebSocket` from the UI's own
  origin. A request whose `Sec-Fetch-Site` is not `same-origin` (or `none` for
  a plain GET) is refused with 403, and so is one whose `Sec-Fetch-Dest` is
  not `empty`: no `<img src>`, `<a href>`, `<iframe>` or form may point at the
  API. The two exceptions are `GET /previews/{id}/open` (a page navigation)
  and `GET /sessions/{id}/artifacts/{name}` (may also be a same-origin link).
- State-changing requests carry `Origin` (browsers add it) and, when they have
  a JSON body, `Content-Type: application/json`.
- Bodies of JSON routes are at most 1 MiB.

## Re-authentication

**Changed** (adds a precondition to routes of Revision 2). A login cookie can
be weeks old. Routes that destroy something that cannot be recreated from the
UI, or that change who can log in or where deployments go, additionally need
a passkey assertion made within the last 5 minutes by the same login session
("confirmed"). A login or first registration counts as one.

Without it these routes answer

```
403 {"error": "this action needs a fresh passkey confirmation", "reauth_required": true}
```

before looking at the request body. The UI then runs the ceremony below and
repeats the request.

| Method | Path | Body -> Response |
|---|---|---|
| POST | `/auth/reauth/begin` | -> WebAuthn request options `{"publicKey": {...}}` (login required) |
| POST | `/auth/reauth/finish` | WebAuthn assertion -> `{"confirmed_until": RFC3339}` |

Status codes as for login: finish is 400 for an expired, replayed or foreign
challenge, 401 for a failed assertion or when the challenge was begun by
another login session; both are rate limited (429). No cookie is set; the
confirmation is stored with the login session on the server.

`GET /auth/state` additionally returns `"confirmed_until"`: RFC 3339 while the
session is confirmed, otherwise `null`. `GET /meta` returns the window as
`"reauth_seconds"`.

Routes that need a confirmed session:

| Route | Why |
|---|---|
| `POST /machines` | erases a disk, and this server keeps a root login there |
| `POST /clusters/{id}/machines` | the server is given services and their data |
| `PUT /clusters/{id}/domain` | whoever has the domain gets the logins to what is behind it |
| `PUT /clusters/{id}/projects/{project}/secrets`, `DELETE …/secrets/{name}` | an app gets other keys, or loses them |
| `DELETE /clusters/machines/{id}`, `DELETE /clusters/services/{id}` | takes down what runs there |
| `PUT /clusters/{id}/dns` with a provider | whoever has the records of a domain has the domain |
| `PUT /clusters/services/{id}/failover` with a number | gives up what was written last |
| `POST /clusters/services/{id}/move` with `from_backup` | gives up what was written since the backup |
| `POST /clusters/services/{id}/publish` with `public` | everyone on the internet can open the service |
| `POST /clusters/services/{id}/restore` | replaces the live data of a service |
| `PUT`, `DELETE /settings/backups/{kind}`, `POST /settings/backups/state/confirm` | whoever sets the storage of a backup gets all that is in it |
| `DELETE /deploy/keys/{id}` | the private key cannot be recovered |
| `DELETE /auth/passkeys/{id}` | removes a way to log in |
| `POST /auth/register/begin` while logged in and a passkey exists | a new passkey is a permanent way in; a stolen session cookie must not be able to create one |

Not in the set, deliberately: starting deployments and rollbacks (agents may
do both without approval, R10.4), creating, renaming and deleting (empty)
clusters, archiving projects, removing nodes and
accounts (all can be undone or redone from the UI), deleting a closed session.

## Auth additions (details)

- `POST /auth/register/begin` takes `"name"` (free text, shortened to 64
  characters; default `"Passkey"`).
- **Changed**: adding a passkey while logged in needs a confirmed session
  (above). The first registration with the setup token does not.
- `GET /auth/passkeys` -> `[{"id", "name", "created_at", "last_used_at"}]`,
  oldest first. `id` is the credential ID in base64url; `last_used_at` is
  `null` until the passkey was used for a login or confirmation.
- `DELETE /auth/passkeys/{id}`: 404 unknown, 409 for the last one, needs a
  confirmed session. It also **ends every other login session** (and their
  preview logins): sessions do not record which passkey created them, and a
  passkey is deleted because its device is lost or no longer trusted. The push
  subscriptions of the user's other browsers end with it; a browser that is
  still used renews its own at the next start of the console.
- The client address used for rate limits is the TCP peer. Only with
  `trust_proxy` set in the configuration is it the last `X-Forwarded-For`
  element. galactusd behind a reverse proxy without `trust_proxy` sees every
  client as the proxy and limits them together.

## Meta (details)

`GET /meta` -> `{"version", "providers", "preview_domain", "node_url",
"backup_configured", "discord_enabled", "upload_max_bytes", "reauth_seconds"}`.
`providers` is `["claude", "codex", "antigravity"]`. `preview_domain` is empty
when previews are disabled. `backups` is `{"state": {"on", "attention"},
"projects": {"on", "attention"}}`; `attention` is a failed, overdue or
unconfirmed backup. `backup_configured` is true when both are on.

## Overview

`GET /overview` is one call for the home screen.

```
{
  "questions":        [Question],           // open, all projects, newest first
  "sessions":         [Session],            // state idle, waiting, limited or failed; most recently updated first, at most 50
  "sessions_running": 3,
  "pull_requests":    [PullRequestOpened],  // newest 10
  "deployments": {
    "running": [Deployment],                // pending, backing_up, building, activating
    "recent":  [Deployment]                 // the newest 10 that have ended
  },
  "nodes":         [{"id", "name", "online": true, "last_seen", "limits": Limits, "load": Load}],  // online nodes only, by name
  "nodes_offline": 1,
  "accounts":      [Account],               // with usage and limits, as GET /accounts
  "errors":        {"nodes": "message"}     // only present when a part could not be loaded
}
```

The response is 200 even when a part fails: that part is empty and named in
`errors` (keys: `questions`, `sessions`, `pull_requests`, `deployments`,
`nodes`, `accounts`). Arrays are never `null`.

## Sessions (details)

| Method | Path | Body -> Response |
|---|---|---|
| POST | `/sessions/{id}/messages` | `{"text", "now": bool}` -> `{}`. With `"now": true` the message is delivered into the running turn instead of being queued. A session whose account is at its usage limit keeps messages until it lifts, unless `now` is true |
| DELETE | `/sessions/{id}/queue/{messageID}` | removes a queued message -> `{}` |
| PUT | `/sessions/{id}/queue/{messageID}` | `{"priority": "high" \| "normal" \| "low"}` -> `{}`. The message moves behind what waits with the same or a higher priority; a state event carries `prioritized: {id, priority}` |
| POST | `/sessions/{id}/files?name={file name}` | the file -> `{"path", "name", "size"}` |
| GET | `/sessions/{id}/checkout` | -> the working tree status (shape defined by `internal/project`: `CheckoutStatus`) |
| POST | `/sessions/{id}/sync` | synchronises the working tree with the remote -> the result of `SyncCheckout`, `{}` if it has none |
| GET | `/sessions/{id}/artifacts` | -> `[Artifact]` (shape defined by `internal/agentapi`) |
| GET | `/sessions/{id}/artifacts/{name}` | -> the file, as a download |
| DELETE | `/sessions/{id}` | -> `{}`; 409 unless the session is closed |

- `/files` takes either the raw file as the body (any content type except
  `multipart/form-data`; `name` is required) or a `multipart/form-data` body,
  of which the first part with a file name is taken (`name` overrides the
  part's file name). `name` is a plain file name: no `/` or `\`, no control
  characters, not `.` or `..`, at most 255 bytes. At most 64 MiB (413);
  a larger file, up to 256 MiB, is uploaded in pieces ("Attached files") and handed over with `POST /sessions/{id}/files/{upload}`.
  `path` is where the agent finds the file.
- Artifacts are files built by agents. The download is always
  `Content-Type: application/octet-stream` with `Content-Disposition:
  attachment`, `nosniff` and a `sandbox` policy; it is never rendered. Range
  requests work. The UI may `fetch()` it or link to it with
  `<a href download>` from its own pages.
- `/checkout`, `/sync` and `/pr` act on the session's working tree, which
  after a handoff is the one of the session it continues
  (`Session.checkout_id`).
- `GET /sessions/{id}/events`: `tail` is 1 to 5000; `before` needs `tail` and
  is at least 1; `tail` cannot be combined with `after` or `limit` (400).
- `StartSession.model` and `.effort`: at most 100 characters, one line, and
  **not starting with `-`** (400), because they become arguments of the agent
  CLI.
- `POST /ideas/{id}/move`: `project_id` is required; the empty string moves
  the idea back to unsorted.

## Jobs and logs

`GET /jobs/{id}/logs` and `GET /deployments/{id}/logs` answer `200 text/plain;
charset=utf-8`, unbuffered: each piece of output is flushed as it arrives.
Read them with `fetch()` and a stream reader. Without `follow` the response
ends after what is stored; with `follow=1` it stays open until the job or
deployment ends, and the response head is sent at once. Aborting the fetch
stops the server side. Errors that occur before the first byte have their
normal status code (404 for an unknown ID); if the source fails later, the
connection is cut without the terminating chunk, so the fetch stream rejects:
a log that ended cleanly is complete. A job log contains output only; state
and exit code are on `GET /jobs/{id}` and the `job` topic. Streams end on
logout.

`GET /nodes/{id}/screenshot` answers 502 when the node returned something that
is not a PNG.

## Deployments (details)

- `POST /deploy/keys/import`: the private key is passed to the key store and
  appears in no response or log.
- `GET /backups` needs both `project` and `cluster`.
- `POST /deployments/rollback` and `POST /backups` act as the user (no session).

## Live updates (details)

- Topics: `session.event`, `session.state`, `session.delta`, `question`,
  `idea`, `idea.removed` (the ID), `node`, `node.removed`, `job`, `account`, `account.removed`, `account.login`,
  `pull_request`, `project`, `preview`, `preview.removed`, `deployment`,
  `clusters`, `machines`, `disk`, `trouble`, `guard`, `approval`, `seen`. A stream without `?topics=` delivers exactly these.
- `session.delta` is coalesced per client: the pieces of one session that
  arrive within about 50 ms are joined into one event (`Event` with kind
  `delta`, `seq` 0, data `{"text", "thinking": bool}`; a change between
  thinking and answer text starts a new event). Appending the `text` of
  successive events of a session gives the message so far.
- Deltas are best effort. A client that reads too slowly loses pieces (more
  than 256 KiB pending for it, or a full queue), without notice. All deltas of
  a session that were published before one of its `session.event`s are
  delivered before that event, so on the `assistant` event the UI can replace
  what it accumulated and start empty.
- A UI that does not show streaming text should pass `?topics=` without
  `session.delta`.

## Previews in detail

Configuration: `preview_domain` is a DNS name with a wildcard record
(`*.preview.example.org`), optionally with `:port` for setups without a
reverse proxy. It must not be the host of `public_url`, nor a parent or child
of it; galactusd refuses to start otherwise. Prefer a domain that is its own
site (another registrable domain, or one on the public suffix list): see
`docs/spikes/preview-security.md`.

Projects in a cluster with a domain use the same login on
`https://<name>.<cluster domain>`. The servers there ask `GET
/api/v1/cluster-gate` on the UI host about each request, which they describe in
`Galactus-Host`, `Galactus-Method`, `Galactus-Uri` and `Galactus-Upgrade`; 204 lets it
pass, any other answer goes to the browser. `/api/v1/cluster-gate/acme/<token>`
answers the certificate authority. Both need no login (`internal/preview/clustergate.go`).

`Preview.url` is `<scheme of public_url>://<id>.<preview_domain>`. The app is
served at `/` with its paths and query untouched. Upstream it sees
`Host: localhost:<port>`, `Origin`/`Referer` rewritten to that, and
`X-Forwarded-Host`/`X-Forwarded-Proto` with its public name.

**IDs are stable.** `Create` returns the existing preview for the same
node, job and port. Beyond that, when the request names a session (directly
or through its job) and an earlier preview of that session on that port is
gone (its job ended), the new preview gets the earlier one's ID and thus its
host name. A dev server that is restarted keeps its address, and no new TLS
certificate is needed. The name stays reserved for the session and port for
100 days after its last use. Two live previews never share an ID.

**Screens (D161).** Port 1 is no port but a screen: with `job_id` the display the
helper made for that job, without one the machine's own. The latter takes `manage` on
the node, to create and to open, whatever the preview is filed under, and never shares
its ID with a job's. What its owner allows is in `Node.capabilities.live_screen`
(`off`, `view`, `control`; omitted by helpers that are too old), and
`capabilities.virtual_display` says that jobs get displays of their own.

Previews are removed when their job ends or their node is removed
(`preview.removed`), and by `DELETE /previews/{id}`.

### Opening a preview

The UI links to `GET /api/v1/previews/{id}/open` with `target="_blank"
rel="noopener"`. It must be a link the user follows (a top-level navigation):
`fetch()`, frames and images are answered 403.

1. `open`, logged in and reached from the UI itself (or typed): `302` to
   `<preview url>/__galactus/auth?t=<token>`. The token is random, valid for
   60 seconds and once, for this preview only, and dies with the login
   session that requested it.
2. The preview host exchanges the token for the cookie
   `__Host-galactus_preview` (host-only, `HttpOnly`, `Secure`,
   `SameSite=Lax`, 12 hours; `galactus_preview` without `Secure` on plain
   http) and answers `303` to `/`. A token that does not fit gets a 403 page
   with a link back to `open`.
3. Requests to the preview host with that cookie are proxied. Without it, a
   page navigation is answered `302` to the UI's `open` URL and anything else
   `401`.

Other answers of `open`, all HTML pages because a tab is looking at them:

- `401` when not logged in, with links "Continue to the preview" (the same
  address) and "Log in to Galactus" (`/`). This is also what the redirect
  from a preview host in step 3 shows when the preview domain is another site
  than the UI, because the login cookie is `SameSite=Strict`; the user
  follows the link and is through.
- `200` with a link "Open the preview" when the browser reports that the
  navigation was started by another site or a sibling host
  (`Sec-Fetch-Site: same-site` or `cross-site`). No page other than the UI
  can send a tab into a preview without a click.
- `404` when the preview does not exist (any more).

What the preview host enforces besides the cookie (of a deployed project that is
open to everyone, neither the cookie nor the rule about other origins holds):

- The cookie opens one preview. It is tied to the login session: logout,
  session expiry, deleting a passkey and a lower role end it, including open
  WebSockets. So does losing access to what it shows (a share withdrawn, another
  owner), for the users who lost it. On a cluster's own domain requests are
  refused from that moment too, but a WebSocket that is already open there is not
  asked about again and ends after an hour at most.
  A restart of galactusd ends all preview logins (the browser is sent through
  `open` again).
- The UI's cookies are never accepted there and never forwarded; neither is
  the preview cookie. `/__galactus/...` never reaches the app.
- `Set-Cookie` from the app loses its `Domain` attribute (the cookie becomes
  host-only), and cookies named like Galactus's are dropped.
- **Only the app's own pages may call it.** Requests from other origins
  (another preview, the UI, any site) are refused with 403 unless they are a
  top-level navigation. A frontend preview cannot `fetch()` a backend preview
  on another port; let the dev server proxy its API instead. Previews cannot
  be framed by other origins.
- Request bodies up to 256 MiB; responses are streamed; WebSockets work.

### Certificates: `GET /internal/tls-check?domain=<host>`

Not under `/api/v1` and not for the UI: the reverse proxy on the same machine
asks it before obtaining a certificate on demand (Caddy `on_demand_tls { ask
http://127.0.0.1:8420/internal/tls-check }`).

- `200` (`{}`): `domain` is the host of an existing preview and the budget
  allows it. Anything else means no certificate: `404` for every other name,
  `429` with `Retry-After` when the budget is used up.
- No login. It is answered only when the TCP peer is loopback, the request's
  `Host` is a loopback name or address (`127.0.0.1`, `[::1]`, `localhost`),
  and none of `X-Forwarded-For`, `X-Forwarded-Host`, `X-Forwarded-Proto`,
  `Forwarded`, `X-Real-IP`, `Via` is present. Everything else under
  `/internal/` is 404. The reverse proxy must additionally not expose
  `/internal/*` on the public site.
- Budget, because certificate authorities ration issuance (Let's Encrypt: 50
  per registered domain and week): a host that was approved stays approved
  for 24 hours at no cost; a new host takes one token from a bucket of 6 that
  refills one token every 4.5 hours, so at most 43 new hosts are approved in
  any week. The state is stored and survives restarts. Asking about names
  that are not previews costs nothing.

### What cmd/galactusd and the reverse proxy must do

- Route by `Host` on the one HTTP listener: hosts under `preview_domain` go to
  the preview handler, everything else to the UI/API handler
  (`preview.Service.Route`). As a second line the UI/API handler answers
  `421` to any request whose `Host` is under `preview_domain`.
- The reverse proxy passes `Host` through unchanged for both sites, sets
  `X-Forwarded-For` (and `trust_proxy` is set), and does not buffer or
  compress `text/event-stream` and the log streams.

# Revision 4

Two project settings: AI traces and audience. Everything above still holds
unless changed here.

## Types

`Project` gains two fields; both are always set in responses:

- `ai_traces`: `"hidden"` (default) or `"visible"`.
- `audience`: the ID of an audience profile; `"balanced"` is the default.
- `auto_push` (added later): `"on"` (default) or `"off"`: whether what a
  session commits goes to its branch on GitHub after each turn.
- `stand_in` (added later): who does the work that starts by itself where the
  project's agent may not: `"auto"` (default: Claude or Codex, whichever has the
  most left), `"claude"`, `"codex"` or `"off"`.

`CreateProject` accepts the same fields; leaving one out or sending `""`
means the default. `AudienceProfile` is `{"id", "name", "description"}`;
`description` is one or two plain sentences for a picker.

`UpdateProject` is any subset of `{"name", "default_agent", "account_id",
"ai_traces", "audience", "auto_push", "stand_in"}`. A field that is absent is left alone.
`"account_id": ""` removes the pin, `"audience": ""` means `"balanced"`,
`"ai_traces": ""` means `"hidden"`, `"auto_push": ""` means `"on"`, `"stand_in": ""` means `"auto"`. The slug cannot be changed. The repository has a route of its
own, and the default branch is the repository's.

## Routes

| Method | Path | Body -> Response |
|---|---|---|
| PATCH | `/projects/{id}` | `UpdateProject` -> `Project` |
| GET | `/projects/{id}/export/look` | What the file of the project would have and what stays behind: `{"ideas", "questions", "sessions", "unsaved": [{"session_id", "title", "files"}], "secrets": [names], "clusters": [names]}`; the last two only for who runs the installation. Manage |
| GET | `/projects/{id}/export` | The project as a tar archive: `project.json`, `code.bundle` (a git bundle), `files/<n>`. Manage |
| POST | `/projects/import?name=&link=1&start=1&accounts=a,b` | Such a file as the body, `application/octet-stream`, at most 8 GiB -> `{"project", "ideas", "questions", "notes": [sentences]}`. `name` replaces its own; `link` links the repository it had (administrators and maintainers); `start` lets ideas start by themselves; `accounts` are needed for an isolated project. Right to create projects |
| GET | `/projects/{id}/states?before=&limit=` | -> `[{"commit", "subject", "author", "at", "delivered"}]`, the commits of the default branch, newest first; `delivered`: Galactus delivered exactly this state. `before` continues after that commit |
| GET | `/projects/{id}/states/{commit}` | what going back to it would do: `{"to", "tip", "undone": [state], "count", "files", "pull_request"}` (`core.GoingBack`) |
| POST | `/projects/{id}/go-back` | `{"commit", "tip"}` -> `Delivery`. The files of `commit` as a new commit, or a pull request. `tip` is that of the look; 409 if the branch moved since |
| PUT | `/projects/{id}/repository` | `{"github_repo": "owner/name", "create"?: true}` -> `Project`. `create` makes a new private repository. Users who may not link existing ones get 403 without it. 409 if both sides have commits the other lacks. **Needs a fresh passkey confirmation** |
| GET | `/projects/{id}/checks` | -> `{"checks": [{"name", "run", "if"?, "os"?, "from": "shared" or "project", "off"?, "applies"}]}`: what a delivery has to pass, as the default branch has it |
| GET | `/projects/{id}/audience` | -> `{"profile": AudienceProfile, "instructions": "markdown"}` |
| GET | `/audiences/{id}` | -> the same shape for any profile, for a preview before it is selected |
| GET | `/meta` | additionally `"audiences": [AudienceProfile]` and `"ai_traces": ["hidden", "visible"]` |
| POST | `/ideas/{id}/start` | **Changed**: besides `project_id` accepts the optional `agent`, `account_id`, `model`, `effort`, `title` of `StartSession`, and `prompt` and `files` in place of the idea's own text and files |

- `PATCH /projects/{id}` answers 400 with a message for the user when
  `ai_traces` is not one of the two values, `audience` is not the ID of a
  profile in `/meta`, `default_agent` is not a known provider, `account_id`
  names no account or one of another provider than the project's default
  agent, or `name` is empty. Nothing is changed when any field is refused.
  404 for an unknown project. A `project` event is published on the live
  stream, as for every project change.
- `PUT /projects/{id}/repository` links the project to another repository, or
  one without a repository to its first. It needs `manage` on the project and
  the permission `projects.create`. With the project's history in it, only
  the link changes; an empty one gets the project's default branch first; one
  with another history replaces the project's copy, and answers 409 while a
  session still has a working tree. 400 when the repository cannot be read,
  is the current one, or has no commit on its default branch. Nothing is
  changed on an error. A `project` event is published.
- `POST /projects` validates `ai_traces` and `audience` the same way.
- `audiences` in `/meta` is in display order: the built-in profiles below
  first, then the owner's own. The list is read when asked for, so a profile
  the owner adds appears without a restart. On a server where the settings
  are not wired it is `[]`, and the three routes above answer 501.
- `instructions` is the markdown document that agents of the project are
  given for the profile, to show as a read-only preview ("what does this
  profile do"). At most about 40 lines; render it as markdown or
  preformatted text.
- A project whose stored profile no longer exists (the owner removed a custom
  one) keeps its `audience` value, and its sessions work as with `balanced`;
  `GET /projects/{id}/audience` then returns the `balanced` profile.

## AI traces

Whether the repository and GitHub may show that agents did the work.

- `hidden` (default): commits made in sessions carry no agent attribution (no
  `Co-Authored-By` trailer naming an agent, no "Generated with ..." line),
  neither do pull request titles and bodies; session branches are named
  `work/<short id>`; agent tool folders and files (`.claude/`, `.codex/`,
  `.gemini/`, `.agents/`, `.cursor/`, `CLAUDE.md`, `AGENTS.md`, `GEMINI.md`,
  `.mcp.json` and similar) that are not already tracked by the project stay
  out of git. What the project already tracks is left as it is. This is
  enforced: `POST /sessions/{id}/pr` (and the agent's own push) answers 400
  with a message naming the commit and what was found in it when a commit
  being pushed carries attribution or adds such a path. Nothing is stripped
  silently; the session's agent has to amend. The UI should show that
  message as it is.
- `visible`: commits end with one line that names Galactus, whichever agent
  made them: `Co-Authored-By: Galactus <address>` with the `galactus_email` of
  `/settings/integrations`, `Assisted-by: Galactus` while none is set. The
  agents' own co-author lines are taken out. Pull request bodies end with one line naming the agent and Galactus,
  session branches are named `galactus/<short id>`, and agent folders and
  files may be committed.
- The memory files under `docs/` are project documentation in both modes.
- Changing the setting applies to new sessions and to commits made from then
  on. A session that is already running keeps its branch name; the check at
  push time uses the setting in force at that moment. **History is never
  rewritten**: turning a project to `hidden` does not remove attribution from
  existing commits or untrack files, and existing pull requests keep their
  text. Suggested UI wording for the switch: "Show that AI worked on this
  project (commit co-authors, pull request notes, agent folders in git)".

## Audience profiles

Who the code is written for. A profile changes how agents write and maintain
the project: testing depth, comments, structure, documentation, commit style
and what "done" means. It works with every agent.

Built-in IDs, in display order (the names and descriptions come from
`/meta`; do not hard-code them):

| ID | Name | In one line |
|---|---|---|
| `balanced` | Balanced | The default: sensible tests and comments, no special emphasis. Today's behaviour. |
| `agents` | For AI agents | Agents will maintain it: few tests that say what matters, explicit types and invariants, intent comments, small modules, decisions recorded, everything machine-checkable. |
| `developers` | For developers | People will maintain it: readability and idiom first, few but good comments, conventional layout, clean history and pull requests, nothing clever. |
| `prototype` | Prototype | Speed: happy path, minimal tests, shortcuts allowed and listed as debt in the status file. |
| `production` | Production | It runs for real users: failure modes, observability, migrations, backwards compatibility, security checklist, health checks and a deploy declaration. |
| `library` | Library | Others depend on it: stable public API, semantic versioning, user documentation and examples, changelog, tests across platforms. |

`full_tests` is true for a profile whose projects test thoroughly (`production`);
all others run a short check and the tests a change could break.

The owner can add profiles (and replace the text of built-in ones) in the
defaults repository; added ones have IDs matching `[a-z0-9][a-z0-9-]{0,31}`.
The UI should render whatever `/meta` lists, as a single choice (radio cards
or a select with the description underneath), and may offer "Preview" from
`GET /audiences/{id}`.

Changing the audience of an existing project takes effect for new sessions.
Agents are told to move existing code to the new style gradually, as they
touch it, and not to rewrite the project unasked.

## Smaller changes

- `POST /sessions/{id}/pr` records the pull request (and its `pull_request`
  event) for the session in the path. Before, after a handoff it named the
  closed predecessor whose working tree the session continues.
- `POST /projects` with a `github_repo` that does not exist, or that the
  configured token cannot read, answers 400 with a message saying so (was
  500 with git's output).
- `POST /nodes/enrol-token`: `command` is
  `galactus-node enrol --url <node_url> --token <token>`.
- The UI is served with `Permissions-Policy: microphone=(self)`, so the
  dictation button may ask for the microphone. Everything else stays off.
- A request that reaches galactusd over a unix socket counts as coming from
  this machine, like one from `127.0.0.1`: for rate limiting, and for
  `GET /internal/tls-check`, whose other conditions (loopback `Host`, no
  forwarding headers) are unchanged.
- New IDs (`id` of projects, sessions, ...) use the characters `0-9a-v` and
  sort by creation time as strings. Treat IDs as opaque; older ones keep
  their form.

# Revision 5

Integrations the owner sets in the console instead of in files on the
server: the GitHub token, the owner of new repositories and the commit
identity. Everything above still holds unless changed here.

A value set through these routes is stored under `<data_dir>/settings/`
(the token in its own file with mode 0600) and wins over the configuration
file (`github_token_file`, `github_owner`, `git_name`, `git_email`). While a
value is not set here the configuration file's value applies, so an
installation set up with files works unchanged. Changes take effect with the
next operation, without a restart.

## Types

`Integrations` is

```
{"github": {"token_set": bool, "token_source": "console"|"config"|"none",
            "login": "...", "owner": "...",
            "checked_at": RFC3339|null, "error": "..."|null},
 "git": {"name": "...", "email": "...", "galactus_email": "..."}}
```

- `token_source` says where the token in force comes from; `token_set` is
  `token_source != "none"`. **The token, or any part of it, is never
  returned** by any route, and it appears in no log line, error message or
  event.
- `login` is the GitHub account the token in force authenticates as, `""`
  when there is no token or GitHub did not accept it. `checked_at` is when
  GitHub was last asked (`null`: no token, so never), and `error` is why the
  last check failed (`null`: it did not). The answer is remembered for ten
  minutes (one minute after a failure), so a `GET` may take as long as a
  request to GitHub, at most ten seconds.
- `owner` is the user or organisation new repositories are created under,
  `""` when none is set anywhere. `owner`, `name` and `email` are the values
  in force, whichever place they come from.

## Routes

| Method | Path | Body -> Response |
|---|---|---|
| GET | `/settings/rules` | -> `{"text", "repository", "repository_fixed", "max_bytes", "problem"?}`: what every agent is told in every project. `repository` is the global configuration repository in force (`""`: none), `repository_fixed`: the server's configuration names it; `problem`: what is wrong with it |
| PUT | `/settings/rules` | `{"text"?, "repository"?}` changes what is given -> as GET. 400 when the text has more than `max_bytes` or the repository cannot be read (nothing is stored then), 409 when the configuration names it. Open sessions get a change with their next message. Right to manage settings, like GET |
| GET | `/settings/checks` | -> `{"checks": [DeliveryCheck], "in_force": [DeliveryCheck], "repository"?, "problem"?, "outdated"?}`. A check is `{"name", "run", "if"?, "os"?}`. `checks` are those written in the console, `in_force` with those of the global configuration `repository`; `problem`: they cannot be read, and nothing is delivered; `outdated`: the repository cannot be read now and its last copy is in use |
| PUT | `/settings/checks` | `{"checks": [DeliveryCheck]}` replaces those of the console -> as GET. Right to manage settings, like GET |
| GET | `/settings/integrations` | -> `Integrations` |
| PUT | `/settings/integrations/github` | `{"token": "...", "owner": "..."}` -> `Integrations`. **Needs a fresh passkey confirmation** |
| PUT | `/settings/integrations/git` | `{"name": "...", "email": "...", "galactus_email": "..."}` -> `Integrations` |
| GET | `/meta` | additionally `"github_configured": bool`: whether a token is in force, and `"github_owners": [string]`: where new repositories can be created (the default first; empty for users who may not create projects) |

- `PUT /settings/integrations/github`: both fields are optional, at least
  one must be there, and a field that is absent is left alone.
  - A non-empty `token` is first checked against GitHub (`GET /user` with
    it, ten seconds at most). When GitHub does not accept it the answer is
    400 with GitHub's message and nothing is stored, the owner included;
    when GitHub cannot be reached it is 502, likewise with nothing stored.
    Otherwise the token is stored, `login` is the account it belongs to, and
    when no owner is set anywhere (neither here, nor in this request, nor in
    the configuration file) `owner` becomes that login.
  - `"token": ""` removes the token set in the console. The configuration
    file's token, if there is one, is in force again (`token_source`
    `"config"`).
  - `owner` must be a GitHub user or organisation name (400 otherwise);
    `""` removes the one set here.
  - 403 with `"reauth_required": true` before the body is looked at, as for
    the routes under "Re-authentication". The route is rate-limited (429
    with `Retry-After`): a burst of 6 per client address, then one every 30
    seconds.
- `PUT /settings/integrations/git` sets the identity of commits made in
  sessions and by Galactus itself. 400 with a message for the user when
  `name` is empty or longer than 100 characters, `email` is not of the form
  `local@domain`, or either contains a line break, another control
  character, `<` or `>`. It is the default for users without an identity of
  their own (below) and applies at once; commits that exist are not rewritten. A project
  with hidden AI traces should use the owner's own name and address here,
  since this is what GitHub shows as the author.
  `galactus_email` (optional; absent leaves it alone, `""` removes it) is an
  address of Galactus's GitHub account, in the same form as `email`. Commits
  of projects with visible AI traces name Galactus as co-author with it, see
  "AI traces"; open sessions use a changed one at once.
- On a server where the settings are not wired the three routes answer 501
  and `github_configured` tells whether the configuration names a token
  file.
- No event is published for these changes; a client that shows them reads
  `GET /settings/integrations` again after its own `PUT`.

## Further GitHub accounts

`Integrations.github` also has `"accounts": [GitHubAccount]`, tokens beside
the main one: `{"id", "login", "owners": [string], "checked_at", "error"}`.
`owners` are the users and organisations whose repositories are reached with
that token, for git and for the REST API; every other repository uses the main
token. An owner belongs to one account at most.

| Method | Path | Body -> Response |
|---|---|---|
| POST | `/settings/integrations/github/accounts` | `{"token": "...", "owners": [...]}` -> `Integrations` |
| PUT | `/settings/integrations/github/accounts/{id}` | `{"owners": [...], "token"?: "..."}` -> `Integrations` |
| DELETE | `/settings/integrations/github/accounts/{id}` | -> `Integrations` |

An entry with `"app"` is a GitHub App instead of a token:
`{"app_id", "url", "installations": [{"id", "owner", "personal": bool, "suspended": bool, "missing": [string], "updated_at"}]}`.
`login` is the app's name and `owners` where it is installed and not suspended,
as GitHub said at `checked_at`. `missing` are the permissions Galactus needs and
was not given there. For the repositories of an owner Galactus uses a token
named for that owner, else an app installed there, else the main token.

- `POST .../accounts` with `{"app_id": "...", "private_key": "<PEM>"}` adds an
  app after GitHub accepted both (400 if it did not, 502 if it could not be
  asked, 409 if the app is there already). `app_id` is the App ID or the client
  ID. The key is never returned. When no owner of new repositories is set, the
  first organisation the app is installed in becomes it.
- `PUT .../accounts/{id}` of an app takes `{"private_key"?: "..."}` and always
  asks GitHub again where the app is installed; `{}` does only that. `owners`
  is refused: that is decided on GitHub.
- `github_configured` of `/meta` counts an app only once it is installed
  somewhere, and `github_owners` leaves out personal accounts only an app
  reaches, since GitHub lets no app create repositories there.

All three are for administrators and need a fresh passkey confirmation. A
token is checked like the main one before it is stored and is never returned.
Without `owners` a new account is for the login of its token. 409 when an owner
has another account. `POST /projects` takes `github_owner` (optional): who gets
the repository made with `create_remote`.

## Backup settings

For administrators. `kind` is `state` (Galactus itself) or `projects`.
`BackupSettings` is `{"backups": [BackupSetting]}`, see `internal/core/backup.go`;
it has the names of the access keys that are set, and no secret.

| Method | Path | Body -> Response |
|---|---|---|
| GET | `/settings/backups` | -> `BackupSettings` |
| PUT | `/settings/backups/{kind}` | `{"enabled", "repository", "schedule", "password"?, "new_password"?, "env"?}` -> `BackupSettings` with `"password"` and `"warnings": [string]`. **Needs a fresh passkey confirmation** |
| DELETE | `/settings/backups/{kind}` | -> `BackupSettings`. Forgets the settings, not the snapshots. **Fresh confirmation** |
| POST | `/settings/backups/state/confirm` | -> `BackupSettings`. The recovery password is kept elsewhere; starts the first backup. **Fresh confirmation** |
| POST | `/settings/backups/{kind}/test` | -> `{"ok", "message"}`, 200 also when the storage does not answer |
| POST | `/settings/backups/state/try` | `{"password"?}` -> `BackupSettings`. Reads the newest backup of Galactus itself to its end and opens its database, in the background; `trial` in the setting says how it goes and what was found; `error` with `unfinished` kept it from its end and says nothing about the backup. With `password` that one is used, not the stored one, and not kept. 409 while a backup or another test runs |
| POST | `/settings/backups/{kind}/run` | -> `BackupSettings`; the backup goes on in the background |

- `password` in the answer is the new password, the only time it is told, or
  `""`. Without one in the request the current one stays; the first time one is
  made.
- `env` are the access keys by the names restic knows (`AWS_ACCESS_KEY_ID`);
  only those of the kind of storage are taken. Empty or missing keeps them.
- 409 when the other backup uses the repository, and for a backup whose
  `source` is `config`: `set_in` names the NixOS option.

## The user's own commit identity

Every user has one for the commits agents make on their request:
`{"name", "email", "sign": bool, "public_key": "ssh-ed25519 ..."|"", "default": {"name", "email"}}`.
`default` is the installation's identity (`PUT /settings/integrations/git`),
which applies while name and email are empty.

| Method | Path | Body -> Response |
|---|---|---|
| GET | `/me/git` | -> the above |
| PUT | `/me/git` | `{"name", "email", "sign"}`; name and email both empty: the default again |
| POST | `/me/git/key` | makes a signing key, in place of an earlier one. **Needs a fresh passkey confirmation** |
| DELETE | `/me/git/key` | removes it and stops signing. **Needs a fresh passkey confirmation** |

`sign` needs a key and an identity (400), and an address another user commits
with is refused (409). Changes reach running sessions at once. The private key
is never returned.

## What the token needs

A fine-grained personal access token with access to the repositories
Galactus should work on, and the repository permissions **Contents: read and
write**, **Pull requests: read and write** and **Metadata: read**.
**Administration: read and write** only if Galactus should create new
repositories. The UI should say exactly this next to the field.

# Revision 6

Project icons. Everything above still holds unless changed here.

## Types

`Project` gains `icon` in every response that carries a project
(`GET /projects`, `GET`/`POST`/`PATCH` of one): the version of the project's
icon, a short opaque string that changes when the image does, or `""` when the
project has none. The `project` event of the live stream carries it too, and
is sent again when the icon changes. An event without the field means that the
icon is still being looked for; a client keeps the value it has.

## Routes

| Method | Path | Body -> Response |
|---|---|---|
| GET | `/projects/{id}/icon` | -> the image itself, not JSON |

- The icon is found in the repository: the tree of the default branch as the
  control plane last fetched it. In order:
  1. a file with a well-known name (`favicon.*`, `icon.*`, `app-icon.*`,
     `icon-192.png`, `android-chrome-192x192.png`, `apple-touch-icon*.png`,
     `logo.*`, also with a variant as in `logo-dark.svg`, Android launcher
     icons, iOS app icons, size-named files in an `icons` directory),
     preferring files near the root and in directories such as `public`,
     `static`, `assets` or `icons`, SVG over PNG over ICO, and rasters of at
     least 64px;
  2. what the repository names as its icon: a web manifest, `<link rel="icon">`
     of a page, layout or template (also a `data:` URL), a project file such as
     `package.json`, `app.json`, `project.godot` or a `.csproj`;
  3. a file whose name suggests it: `acme-logo.svg`, `brand.png`, or the name
     of the project;
  4. the first roughly square images at the top of the README, if they are
     files of the repository.

  An icon that a project generator put there (Vite, Next.js, Create React App,
  Vue, Svelte, Angular, Expo, Tauri, Flutter, Docusaurus) is used only when
  there is nothing else. Dependency, fixture and build directories
  (`node_modules`, `vendor`, `third_party`, `testdata`, `examples`, `dist`,
  ...) are ignored, and so are SVG, WebP and ICO files over 512 KiB and other
  images over 8 MiB. A PNG, JPEG or GIF over 64 KiB is served as a PNG of at
  most 256px. To choose the icon of a project, commit a `favicon.svg` or
  `icon.svg` at the root of its repository.
- `Content-Type` is one of `image/svg+xml`, `image/png`, `image/x-icon`,
  `image/jpeg`, `image/webp`, `image/gif`, decided from the content of the
  file. An SVG with a script, an event handler, a `foreignObject`, a
  `javascript:` URL or a reference to anything outside itself is not used.
- 404 when the project has no icon or does not exist; 501 when icons are not
  wired, and `icon` is then always `""`.
- **Changed** for this route only: the response is cacheable
  (`Cache-Control: private, max-age=300`) and has an `ETag`; a request with a
  matching `If-None-Match` is answered 304. Ask for
  `/projects/{id}/icon?v=<icon>` so that a new version is fetched at once.
- The rules of "How the UI must call the API" apply unchanged: the route
  answers `fetch()` only, so an `<img src>` pointing at it gets 403. Fetch
  it and show the result from a `blob:` URL, as with a node's screenshot.
  The response carries `Content-Security-Policy: default-src 'none';
  style-src 'unsafe-inline'; sandbox`, `X-Content-Type-Options: nosniff`
  and `Content-Disposition: inline`.
- `icon` is computed when a project is sent, from a cache keyed by the commit
  of the default branch. It can lag a push by the time until the control
  plane next fetches the repository. A list that is asked for right after a
  start may report `""` for a project whose icon was not found within two
  seconds; a `project` event brings it when the search is done.

## Enrol command

`POST /nodes/enrol-token` answers with `core.EnrolCommand`. `token` and
`command` are as before: `command` enrols and then runs the helper in the
foreground and names no owner setting, so it works with every helper
version. The other fields are additive and let a client offer variants:

| Field | Meaning |
|---|---|
| `enrol` | the enrolment alone: `<helper> enrol --url <node_url> --token <token>` |
| `permission_flags` | the helper's defaults written out (`--allow-screenshots=false`, `--allow-local-tunnels=false`, `--allow-display=false`); append to `enrol` |
| `isolation_flag` | `--require-isolation`; append to `enrol` to make the node refuse jobs it cannot run in a container |
| `isolation_option` | `--isolation`; append `=none`, `=standard` or `=strong` to it and the result to `enrol`. Replaces `isolation_flag`, which older helpers know |
| `run` | `<helper> run`: what follows `enrol &&` to stay in the foreground |
| `service` | `<helper> service install`: what follows `enrol &&` to install the background service |
| `setup` | the whole command for a Windows server: `.\galactus-node-windows-amd64.exe setup --url <node_url> --token <token>`; `permission_flags` may be appended, `isolation_flag` should not (Windows has no containers) |
| `msi` | the same with the installer package: `msiexec /i galactus-node-windows-amd64.msi URL=<node_url> TOKEN=<token>`; takes no flags. Omitted until a release of the helper carries the package |
| `node_url` | the address the node connects to; with `token`, what the package asks for when it is opened by hand |
| `install` | the same for Linux and macOS with Nix: `<helper> setup --url <node_url> --token <token>`; enrols, installs the background service, keeps the machine awake and shows the tray icon. Both kinds of flags may be appended |
| `script` | the same without Nix: `curl ... packaging/get.sh \| sh -s -- --url <node_url> --token <token>`; omitted when `node_helper_flake` is not on GitHub |
| `machine` | `nix run <flake>#install-fleet-machine -- root@ADDRESS --ssh-key ~/.ssh/id_ed25519 --url <node_url> --token <token>`: replaces the system of the machine at ADDRESS with a NixOS node (docs/machines.md). Takes no flags |

A full line is `enrol + " " + flags + " && " + (run or service)`. `<helper>`
is `galactus-node`, or `nix run <node_helper_flake>#galactus-node --` when
the flake is configured. The consent flags on `enrol` and the `service`
command need a helper of the version that introduced them; older helpers
only understand `command`.

`Node.capabilities` gained `owner` (omitted by older helpers): what the
machine's owner decided on the machine, for display only.
`{"allow_screenshots": false, "allow_local_tunnels": false, "allow_display":
false, "live_screen": "off", "require_isolation": true, "isolation": "standard", "max_cores": 8, "max_memory_bytes": 0}`.
`require_isolation` is true for `standard` and `strong`, for older readers.

Room a machine keeps for itself (D74). `Node.limits` is what the user set;
what applies is that less `proto.Reserve`. `Node.load.memory_available_bytes`
(omitted if unknown) is what programs can get without swapping, and
`Node.load.disk_low` is true when the disk with the workspaces is too full for
another job. A node short of either gets no jobs. `exit.reason:
"low_memory"`: the node ended the job because the machine was running out of
memory; `peak_memory_bytes` is then what the job held at that moment.

Isolation of a node (D70). `Node.limits.isolation` is the level asked for in
the console: `none`, `auto`, `standard`, `strong`, or omitted for no wish; a
`PUT` of the limits without the field keeps what is stored. The stricter of it
and `capabilities.owner.isolation` is in force. `Node.capabilities` reports:

| Field | Meaning |
|---|---|
| `isolation` | what jobs get: `container`, `sandbox` (macOS) or `none` |
| `isolation_level` | the level in force; omitted by helpers that know no levels |
| `isolation_unavailable` | `{level: reason}` for levels that do not work on the machine |
| `jobs_refused` | why the node runs no jobs at all; omitted when it does |

`container_rt` names what isolates the jobs of a Linux node: `podman 5.4.0`,
`docker ...` or `bubblewrap 0.13.1` (D77).

`Node.capabilities.update` (omitted by older helpers) is what a helper says
about its own updates (D78). It is for display; nothing in this API starts one.
`mode` is `auto`, `off` (by the machine's owner), `nixos` or `nixos-timer` (the
program comes from the machine's configuration) or `none` (not from a signed
release); `available` is the version of a newer signed build, `waiting` is true
when it is verified and waits for jobs to end, `reverted` names a version that
did not work and was taken back, and `error` says why the last look failed.
`Node.load.updating` is true just before the change; the node gets no new jobs
then.

A job on a node that refuses jobs fails with `reason: "start_failed"` and that
reason.

## Account checks and the model catalogue

| Method | Path | Body -> answer |
|---|---|---|
| POST | `/accounts/{id}/check` | -> `Account`. Asks the account's CLI now for plan, version, models and usage, without a model turn. Takes a few seconds; 501 when the session manager cannot run checks |
| GET | `/agents` | -> `[AgentCatalog]`: per agent the union of what its accounts reported; agents nobody has checked yet come with `models: []` |

`Account.usage` has `window_percent` and `weekly_percent` (-1: unknown) with
`window_resets` and `weekly_resets`. `no_window: true` or `no_weekly: true`
says that the plan has no such limit, as the CLI's last full report showed;
both are left out otherwise. `window_started` is when Galactus last started a
5-hour window that the provider then reported as running, `window_next` when it
starts the next one if it holds it back to spread the accounts' resets (counts
while it is ahead and no window runs), `window_problem` why the last start did
not work. Each is absent if there is nothing to say.

`Account.usage.models` lists the limits of single models, apart from the numbers
above; absent if there are none: `name` ("Fable"), `models` (lower-case words; the
limit is that of a model with one of them in its ID or name), the same
`window_…`, `weekly_…`, `no_…` and `limited_until` fields, and `own: true` where these
models have a quota of their own and the account's numbers do not count for them.

`Account.size` is the size new work is assigned by: `size_set` if the user set
one, else what the plan in `info.plan` is known to have, else 0 for unknown.
A session with `waits_for_room: true` has a message that waits until the server has
memory for another turn; interrupting it takes it out of the line, and a message sent
with `now: true` does not wait.

`usage.working_sessions` counts the sessions at work, `usage.active_sessions`
idle ones too.

`Session.account_why` says why the session is on its account ("most left",
"set for this project"); left out for sessions from before 2026-12-25.

`Account.needs_login` is true while the account has no usable login. A turn, a
side question or a check sets it; only a login through `/accounts/{id}/login`
clears it. Such an account is chosen for nothing, naming it as the target of
a handoff is a 400, and the 503 of a start names it when no other account is
left. The topic `account.login` carries the `Account` once when it loses its
login.

A turn that finds its account without a login runs again on another account
of the same agent: `Session.account_id` changes, and a `state` event says so
with `account` and `account_from`. With none left the session is `failed`,
keeps the message and continues by itself once an account it may use has a
login.

`Account.info` is what the last check found:

```
{
  "plan": "Claude Max", "cli_version": "2.1.347", "logged_in": true,
  "checked_at": "...", "error": "",
  "models": [{"id": "claude-fable-5-2", "name": "Fable 5.2", "resolved": "",
              "description": "...", "efforts": ["low","medium","high","xhigh","max"],
              "default_effort": "high", "default": false, "legacy": false,
              "features": ["..."]}]
}
```

`id` is what `Session.model` takes. An alias (`opus`) carries the model it
stands for today in `resolved`. A check that fails keeps the models, plan
and version of the last good one and sets `error`. `AgentCatalog` is
`{"agent", "models", "plans", "cli_version", "checked_at"}`.

## Speed of a node

`capabilities.cpu.speed` (one busy core) and `speed_all` (all threads together)
are measured by the helper, in cores of a Ryzen 7 3800X; both are absent from
older helpers. `RunRequest.unprepared` lists platforms (`darwin/arm64`) the
project's toolchain is not declared for: they are taken last. While
`RunRequest.no_hints` is false, a job limited to a system, architecture or node
may get a notice naming a much faster machine that is free.

## Jobs that run again

A job of `galactus run` whose node is lost ends with `exit.reason:
"node_lost"` as before. The agent API then starts the same request again as
a new job (so `GET /sessions/{id}/jobs` lists both, the first one failed),
at most two more times. `exit.reason: "oom"` (killed at its memory limit) is
treated the same when a machine that is online may give the job at least a
quarter more: the new job reserves twice what the last one had, or what the
largest such machine allows. `RunRequest.no_rerun` turns both off.

## Resync of the requirements

`POST /projects/{id}/resync` (access to work in the project; no body) ->
`{"session": Session, "started": true}`. Starts a session that checks everything
ever asked for in the project against what is there and finishes what is missing
(D128). While an earlier one has not come to its end (working, waiting, at a
limit, paused or failed), that one is returned and `started` is false. While
the sandbox is off only administrators may call it. Errors as for `POST /sessions`.

## Project memory of an imported repository

`POST /projects/{id}/memory` (as for `resync`; no body) -> `{"session": Session,
"started": true}`. Starts a session that writes those of `docs/IDEA.md`,
`REQUIREMENTS.md`, `STATUS.md` and `DECISIONS.md` that are missing or empty on the
default branch, from the code and the documents there (D160). Its delivery is refused
when it changes anything else, until a user writes to the session. While an earlier
one has not come to its end that one is returned with `started` false; 409 when
nothing is missing.

## Project chat

The user's own chat about a project (`core.Chat`); it needs access to work in
the project. While the sandbox is off only administrators may ask.

| Method | Path | Body -> answer |
|---|---|---|
| GET | `/projects/{id}/chat` | -> `{"messages": [{"role": "user" or "assistant", "text", "time", "error"?, "agent"?, "commit"?, "files"?: [{"name", "size"}], "ideas"?: [{"id", "text", "priority", "change"?, "note"?}]}], "busy": false}`. `ideas` are those the answer added or changed; `change` is what it did with one that existed, `note` says it in words. `error` is why an answer is missing or incomplete, `commit` what it looked at |
| POST | `/projects/{id}/chat` | `{"text": "...", "files": []}` -> a stream as for side questions, without `aside`, and with `{"idea": {"id", "text", "priority", "change"?, "note"?}}` for each idea the answer added (source `chat`, written by the asking user) or changed. 409 while the last question is being answered. Ending the request does not stop the answer. A question that a restart cut off is answered by itself after it |
| GET | `/projects/{id}/chat/answer` | -> the stream of the answer being written, from its start; only `{"done": true}` when there is none |
| DELETE | `/projects/{id}/chat/answer` | -> `{}`. Stops the answer; what it said is kept |
| DELETE | `/projects/{id}/chat` | -> `{}`. Forgets the chat |

## Attached files

Files for an idea, a question in the project chat or the first message of a
session are uploaded one by one before the request that uses them. (Those for
a running session go to `/sessions/{id}/files`.)

| Method | Path | Body -> answer |
|---|---|---|
| POST | `/attachments/uploads` | `{"name", "size", "session": "", "chat": ""}` -> `{"id", "name", "size", "offset": 0}`. Begins an upload, or refuses it before anything is sent: 400 over 256 MiB, or when the user has 200 files or 1 GiB waiting; 507 when the disk has no room. `session` or `chat` (a project) say what it is for, so that a full one refuses it now |
| PUT | `/attachments/uploads/{id}?offset={n}` | the bytes from `n` on, at most 64 MiB in one request -> the same object. It is complete, and `id` can be used, when `offset` is `size`. 409 with the right `offset` when `n` is another one |
| GET | `/attachments/uploads/{id}` | -> the same object: how much has arrived. Ends a request that still writes to it |
| POST | `/sessions/{id}/files/{upload}` | -> `{"path", "name"}`. Hands a complete upload to a session |
| POST | `/attachments?name={file name}` | a file of at most 64 MiB in one request, as for `/sessions/{id}/files` -> `{"id", "name", "size"}` |
| DELETE | `/attachments/{id}` | -> `{}`. Discards an upload; unused ones go after a day |
| GET | `/ideas/{id}/files/{name}` | -> a file of the idea |
| GET | `/projects/{id}/chat/files/{name}` | -> a file of a question in the user's own chat |
| GET | `/questions/{id}/images/{name}` | -> a picture an agent asked with. `Question.images` lists them as `[{"name", "size"}]`; with `options` there is one for each, in the same order. PNG, JPEG, WebP or GIF, true to the extension of the name |

`files` in `POST /sessions`, `/ideas`, `/ideas/{id}/start` and
`/projects/{id}/chat` is a list of at most 20 names: the ID of an upload of
the same user, or `idea:{idea ID}/{name}` for a file of an idea the user may
see. Each request takes copies, so one upload can be used several times. 400
when an upload is no longer there. `Idea.files` and the messages of the chat
list what is attached as `[{"name", "size"}]`; the agent is given the paths at
the end of the text. Files are sent back as `application/octet-stream`
attachments; the UI fetches them and shows pictures from a `blob:` URL.

What arrived before a connection broke is kept, also over a restart: the UI asks with
GET and goes on from there. An unfinished upload goes after a day, or after 10 quiet
minutes when its user needs the room. Copies are hard links where the disk allows
it. `upload_max_bytes` in `/meta` is the 256 MiB; the UI refuses larger files itself.

## Side questions

| Method | Path | Body -> answer |
|---|---|---|
| POST | `/sessions/{id}/asides` | `{"text": "...", "aside": "", "files": []}` -> a stream, see below. `aside` is empty for a new branch of the conversation and the ID an earlier answer began with for a follow-up; `files` names attachments, as everywhere |
| DELETE | `/sessions/{id}/asides/{aside}` | -> `{}`. Stops an answer being written and deletes the branch. Unknown IDs are not an error |

The answer is `text/plain`, one JSON object (`core.AsideEvent`) per line, in
this order: `{"aside": "<id>"}`, then any number of `{"delta": "..."}`
(text as it is written), `{"step": "Read internal/x.go"}` (what the agent
looks at) and `{"text": "..."}` (a finished piece of the answer, replacing
the deltas since the last one), and last `{"done": true}` or `{"error":
"..."}`. A question that cannot be asked at all is an ordinary error
response: 400 for an empty question, 404 for a closed branch,
503 with `restarting` when a restart cut it off (ask again, with the same `aside`),
409 while the previous question of the branch is still being answered, when
four branches are open. Where the CLI cannot branch the conversation, a new one
that reads Galactus's record of the session answers.
Ending the request stops the answer. Nothing of this appears in the
session's events. Branches are also dropped when the session closes.

## Users, roles and sharing

Every request acts as the logged-in user. `GET /auth/state` adds `user`:
null, or `{"id", "name", "role", "permissions"}` with role `admin`,
`maintainer`, `member` or `guest` and permissions out of `users.manage`,
`settings.manage`, `instance.manage`, `projects.create`, `accounts.add`, `nodes.enrol`.

What the user may not see answers **404**, exactly like something that does
not exist; what they may see but not do answers **403**. Lists, `/overview`,
`/agents`, the event stream and push notifications contain only what the
user may see. Each project, account and node has a level per user: `read`,
`use` or `manage` (owner, administrators and maintainers).

| Needs | Routes |
|---|---|
| any user | `/meta`, `/overview`, the list routes, `/events`, `/me/*`, `/push/*`, `GET /users`, `GET /shares` |
| `projects.create` | `POST /projects` (the caller becomes the owner) |
| `accounts.add` | `POST /accounts` (owner) |
| `nodes.enrol` | `POST /nodes/enrol-token` (the node enrolled with the token is the caller's) |
| project `read` | `GET /projects/{id}` and below, `GET /sessions/{id}`, its events, jobs, checkout, artifacts, `GET /jobs/{id}`, its logs |
| project `use` | `POST /sessions`, every other `/sessions/{id}/...` route, `DELETE /sessions/{id}`, `POST /jobs/{id}/cancel`, answering questions and passing them on, ideas, previews of the project |
| project `manage` | `PATCH`, `DELETE /projects/{id}` |
| account `use` | `POST /accounts/{id}/check`, naming it in `POST /sessions`, in a handoff or as a project's account |
| account `manage` | remove, disable, the login terminal |
| node `use` | `GET /nodes/{id}` |
| node `manage` | remove, limits, screenshot |
| `instance.manage` (administrators, maintainers) | `/server`, `/trouble`, `/machines`, `/deploy/*`, `/clusters`, `/deployments`, `/backups`, `/disk/*` |
| `settings.manage` (administrators) | `/settings/*`, `PUT /disk`, `PUT /sessions/cleanup`, `PUT /ideas/auto` |
| `users.manage` (administrators) | `PATCH`, `DELETE /users/{id}`, `POST /users/{id}/unblock`, `/invites`, `/guard/reports` |
| being an administrator | `/sessions/{id}/terminal`, and only in a project that is theirs: what is typed there cannot be checked |

With the sandbox switched off (`sandbox.disabled`), routes that tell an
agent something answer 403 for everyone but administrators.

| Method | Path | Body -> answer |
|---|---|---|
| GET | `/users` | -> `[{"id", "name", "role", "disabled", "blocked", "block"?, "created_at", "passkeys"}]`; `passkeys` (a count) and `block` (`{"at", "reason", "report"}`) only for administrators |
| PATCH | `/users/{id}` | `{"name"?, "role"?, "disabled"?}` -> the user. Re-authentication. 409 for one's own role or disabling, and for the last administrator. Disabling and a lower role end the user's logins and everything open on them; a higher role ends nothing |
| DELETE | `/users/{id}` | -> `{}`. Re-authentication. What the user owned goes to the caller; their passkeys and logins are deleted. 409 for oneself and the last administrator |
| POST | `/users/{id}/unblock` | -> the user. Re-authentication. Closes the reports that blocked them |
| GET | `/guard/reports` | -> `[GuardReport]`, newest first. Administrators get all but the category `purpose`; of that everybody gets those they decide about (`for`) and those they wrote |
| POST | `/guard/reports/{id}/deliver` | lets a message to a session through that the check stopped (`held` on the report); once -> `GuardReport`. Re-authentication, except for the category `purpose`, which only the owner of the project may let through: that is done as if its author had just sent it, or, with `then.again` in the answer, allowed for when they send it again |
| POST | `/guard/reports/{id}/close` | -> `GuardReport`. Changes nothing about the user. For the category `purpose` it is the owner's refusal |
| POST | `/users/{id}/passkey-link` | -> like `POST /invites`: a link with which an existing user registers a new passkey. Re-authentication. The invitation then has `user_id`, and its answer `existing` |
| GET | `/invites` | -> `[{"id", "name", "role", "invited_by", "created_at", "expires_at"}]` |
| POST | `/invites` | `{"name", "role"}` (role defaults to `member`) -> `{"invite", "token", "url"}`. Re-authentication. `url` is the link to send; the token is not stored and cannot be read again |
| DELETE | `/invites/{id}` | -> `{}` |
| GET | `/shares` | -> `{"project": {"<id>": info}, "account": {...}, "node": {...}}` for everything the caller may at least see. `info` is `{"owner", "level", "grants"}`: `owner` a user ID or `""` (the administrators), `level` the caller's, `grants` (only at level `manage`) a map from user ID or `"*"` (everyone) to `read` or `use` |
| PUT | `/shares/{kind}/{id}` | `{"grants"?: {...}, "owner"?: "<user>"}` -> info. For the owner and administrators; a maintainer may change it only for what is theirs. What is open to somebody who loses access by it (terminals, followed logs, previews) ends at once. `grants` replaces the whole map; projects take `read` and `use`, accounts and nodes `use`. `owner` of a project only for its owner, with re-authentication and never `""`; of accounts and nodes only for administrators |

### The owner's approval (D213)

| Method | Path | |
|---|---|---|
| GET | `/approvals` | -> `[Approval]` of the projects the caller sees, newest first: the open ones and the last 50 decided ones |
| POST | `/approvals/{id}/approve`, `/approvals/{id}/refuse` | only the owner of the project -> `Approval`. 403 for everybody else, 409 when it was decided otherwise or the work has changed since |
| GET | `/approvals/{id}/images/{name}` | a picture of the request |
| GET | `/projects/{id}/trusted` | -> `{"owner", "trusted": [user ID], "others": bool}`. `others`: somebody else than the owner can work in it, so the lock is on |
| PUT | `/projects/{id}/trusted` | `{"trusted": [user ID]}` -> the same. Only the owner, with re-authentication |

`Approval` is `{"id", "at", "project_id", "session_id", "checkout_id", "title", "action", "target"?, "target_id"?, "commit", "base"?,
"asked", "commits", "files", "more_commits"?, "more_files"?, "images"?, "no_images"?, "for", "decision"?, "decided_at"?, "decided_by"?, "used"?}`.
`action` is `delivery`, `deploy` or `rollback` (`target` is then the cluster); `asked` is `[{"user_id", "name", "how", "text"?, "at"}]` with
`how` `start`, `message`, `answer`, `terminal`, `file` or `ship`, and an empty `user_id` for somebody nobody can name; `decision` is
`approved`, `refused` or `replaced` (the work changed or needs none any more).

A delivery or deployment that waits answers **409** and one that was refused **403**; the `galactus` command exits with 3 and 126. Actions of
a person who is not the owner and not trusted that would change what the project delivers (going back, another repository, deleting the
project, its `name`, `audience`, `delivery` and `ai_traces`, the direction of "Go on your own") answer **403**, and so do `PUT /settings/rules`
and `/settings/checks` for everybody but the longest-serving administrator and whoever may do this in every project. An `Idea` has `earlier`:
`[Asked]`, who wrote it before it was edited.

### The guard

Every message of a user who is not an administrator is judged before an agent
gets it: messages to sessions, side questions, the project chat, answers to
questions in the user's own words, ideas, and the files attached to any of these, with their pictures and what
archives hold. A file with an attack that somebody else seems to have written is
refused and reported, but blocks nobody. A message to a session is judged
in its queue; the others answer **403** when they are refused, and so does
everything else once the user is blocked (**401**: their logins end; logging in
again answers 403 and says that the account is blocked).
A check that fails says nothing about the message: after another account was
tried, a message to a session waits (the session is `failed` and says why; the
next message makes it try again), and the others answer **409**.

`GuardReport` is `{"id", "at", "user_id", "user_name", "role", "project_id",
"session_id", "source", "category", "reason", "text", "blocked", "closed_at"?,
"closed_by"?}`. `source` is `session`, `aside`, `chat`, `question`, `idea`, `file`, `project`,
`agent` (an agent reported it) or `repo` (text in the repository of the project:
`user_id` is empty and nobody is blocked); `category` is `attack`, `injection`, `foreign`
(a project that is not theirs), `unclear` (no verdict, only one answer that calls
it an attack, or the provider's safety filter stopped the check: not delivered,
not blocked) or `reported` (an agent's report that was not confirmed). Push
notifications of `kind` `guard` go to administrators.

The category `purpose` is no attack: somebody who does not own the project, maybe an administrator,
asked for a prank or for something that clearly goes against what the project is for. It is
held until the owner has decided, and blocks nobody. Such a report has `for` (who decides: the owner, or the
administrator who has been here longest where none can), `decision` (`allowed` or `refused`), `sum` and
`then` (what the text was for: `question`, `idea`, `again`). It goes to `for` and to its author only,
as a push to the one it is news for. The request that was held answers **403** and says so.

`user` events carry `by`, the ID of who wrote the message. A `state` event with
`guard: true` and `cancelled` says that the guard removed a queued message.

Accepting an invitation needs no login and must be done logged out:

| Method | Path | Body -> answer |
|---|---|---|
| POST | `/auth/invite` | `{"invite": "<token>"}` -> `{"name", "role", "expires_at"}`, 404 when it is not valid (any more). Does not use it up |
| POST | `/auth/register/begin` | `{"invite": "<token>", "name": "<passkey name>"}` -> creation options; 403 for an invalid invitation, 409 with a login cookie. `/auth/register/finish` then creates the user, stores the passkey and logs in; of two registrations begun with one invitation the second gets 403 |

The first registration (`setup_token`) takes `user_name` for what the
administrator is called (default "Admin"). `/auth/passkeys` lists and
deletes the caller's own passkeys only.


# Revision 7

How a session's finished work reaches the repository is a setting of the
project (2026-12-22, `docs/DECISIONS.md` D8 as reversed).

## Types

```
Project            adds "delivery": "push" | "pull_request"
Delivery           {"mode", "commit", "branch", "pr"?: PullRequest, "url"?, "unchanged"?}
Delivered          {"project_id", "session_id", "mode", "commit", "branch", "title", "url"?, "delivered_at"}
```

`delivery` is `push` by default, also for projects created before this
revision: finished work is put straight onto the default branch, as a
fast-forward. `pull_request` is the behaviour of the earlier revisions.

In a `Delivery`, `branch` is where the work is now (the default branch for
`push`, the session branch for `pull_request`), `commit` the delivered
commit, `url` the commit or the pull request on GitHub (absent for a
project without a GitHub repository). `unchanged` is true when the default
branch already contained the session's commits and nothing was pushed.

## Routes

| Method | Path | Body -> answer |
|---|---|---|
| POST | `/projects` | also takes `"delivery"` (empty: `push`); 400 for another value |
| PATCH | `/projects/{id}` | also takes `"delivery"`; applies from the next delivery on |
| GET | `/meta` | adds `"agent_features"`: `{"checked_at", "checked_with", "agents": ["claude", ...], "features": [{"id", "name", "agents": {"claude": {"state": "yes"\|"partly"\|"no", "reason"?: "cli"\|"terms"\|"open"\|"choice", "why"?, "instead"?}}}]}` |
| GET | `/meta` | adds `"delivery": ["push", "pull_request"]`, the values the server takes |
| POST | `/sessions/{id}/ship` | `{"title"?, "body"?}` -> `Delivery`, plus `number` and `title` of the pull request at the top level in `pull_request` mode |
| POST | `/sessions/{id}/pr` | the older name of `/ship`; still needs `title`, answers the same body (which contains the fields of `PullRequest` it always had when the project uses pull requests) |
| GET | `/deliveries?project={id}&limit={n}` | -> `[Delivered]`, newest first: the pushes onto default branches. Pull requests stay in `/pull-requests` |

`/ship` in `push` mode needs no title (the last commit's subject is
recorded) and ignores `body`. It answers **409** when the default branch
has commits the session branch does not contain: nothing was pushed, and
the message says to sync the session, rebase or merge, and ship again. The
default branch is only ever fast-forwarded, never force-pushed. The AI
traces check of Revision 4 applies (400). In `pull_request` mode `title` is
required (400).

## Live updates

The event stream has the topic `delivery` with a `Delivered` as data, sent
after a push onto a default branch. `pull_request` is sent for pull
requests only, as before.

# Isolated projects and deletion

2026-12-24, `docs/DECISIONS.md` D105.

```
Project            adds "isolated": bool, "accounts": [account ID]
CreateProject      adds "isolated"?, "accounts"?
UpdateProject      adds "isolated"?, "accounts"?   (absent: left alone)
```

Only `accounts` may work on a project that is `isolated`; other projects have
an empty list. 400: no account, one that does not exist, none for the default
agent, or a pin to an account that is not on the list. 409: an open session
works with an account that is not on it. The caller must be allowed to use
every account they add. Starting or moving a session with another account
answers 403.

| Method | Path | Body -> answer |
|---|---|---|
| POST | `/projects/{id}/delete` | `{"confirm": "<slug>"}` -> `{"offline_nodes": [name]}`. Deletes the project for good, except on GitHub. Needs `manage` and **a fresh passkey confirmation**. 400 when `confirm` is not the slug, 409 while it is deployed or another project is being deleted. `offline_nodes` delete their copies when they connect again |

`DELETE /projects/{id}` still archives. The event stream has the topic
`project.removed` with the project's ID as data.

Between galactusd and a node: `workspaces.remove` with `{"ids": []}` asks the
node to delete these workspaces, `workspaces.removed` answers with those that
are gone. Helpers from before this do not answer and are asked again after
each connection.
