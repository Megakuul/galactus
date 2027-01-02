# Galactus: architecture

This describes the system as built on 2026-12-21. The design intent is in
`IDEA.md`, `REQUIREMENTS.md` and `DECISIONS.md`; what is verified is in
`STATUS.md`. The contracts between packages are code:
`internal/core/core.go` and `internal/core/deploy.go` (domain types and
interfaces), `internal/proto/proto.go` (node protocol),
`internal/config/config.go` (configuration), `docs/API.md` (HTTP API).

```
 browser / phone (PWA)        Discord
        | HTTPS                  | gateway (outbound)
 +------v------------------------v-----------------------------------+
 | reverse proxy (Caddy): UI host  +  *.preview domain               |
 +------|------------------------------------------------------------+
        | plain HTTP, Host passed through
 +------v------------------------------------------------------------+
 | galactusd (one Go binary, SQLite, data dir /var/lib/galactus)     |
 |  api + web UI   preview proxy   discord bot   push               |
 |  projects (git, GitHub)   accounts (pool)   inbox   deploy (ssh)  |
 |  sessions --> sandbox (bubblewrap + cgroup) per session           |
 |                [agent CLI] --unix socket--> agentapi <- `galactus`|
 |  nodes: CA, enrolment, scheduler, job logs, tunnels  :8421 mTLS   |
 +------^-----------------------------------------^------------------+
        | WebSocket over mutual TLS (outbound     | SSH (outbound)
        | from the node)                          |
 +------+-------+--------------+-------------+    +-------------------+
 | galactus-node| galactus-node| galactus-node|   | clusters of NixOS |
 | Linux:       | macOS:       | Windows:     |   | servers: units,   |
 | rootless     | native       | native,      |   | Caddy, WireGuard  |
 | podman       | (untested)   | job objects  |   +-------------------+
 |              |              | (untested)   |
 +--------------+--------------+--------------+
```

## Binaries

| Command | What it is |
|---|---|
| `cmd/galactusd` | The control plane. A thin `main` around `internal/app`. Linux only. |
| `cmd/galactus` | The CLI agents use inside a session: nodes, jobs, inbox, previews, artifacts, pull requests, deployments. Talks to its session's unix socket (`GALACTUS_SOCKET`). |
| `cmd/galactus-node` | The node helper: `enrol`, `run`, `probe`, `status`, `gc`. Cross-compiled for Linux, macOS and Windows on amd64 and arm64. |

## Packages

Each package under `internal/` imports `core`, `proto`, `config` and outside
modules, not its siblings; `internal/app` imports them all.

| Package | Responsibility |
|---|---|
| `app` | Wires the services into one control plane: construction order, the two listeners, `/healthz`, systemd notification, event retention, shutdown order. |
| `core` | Domain types and the interfaces between packages; the error values every package wraps. |
| `proto` | Wire contract between galactusd and the helper. |
| `config` | The JSON configuration of galactusd; secrets only as file paths. |
| `store` | `core.Store` on SQLite (pure Go driver, one writer connection, WAL readers), with SQL migrations. |
| `bus` | In-process publish/subscribe for live updates; slow subscribers drop. |
| `project` | `core.Projects`: bare repository per project, session clones, instruction files, the global defaults repository, GitHub pushes and pull requests. The only code that uses the GitHub tokens and the keys of GitHub Apps. |
| `accounts` | `core.Accounts`: the subscription pool and the choice of account by what is left (`core.ChooseAccount`). |
| `agent` | One adapter per agent CLI (Claude Code, Codex, Gemini CLI, Antigravity): command line, output parsing, hooks, usage and limit detection. The only agent-specific code. `agent/fakecli` stands in for all four in tests. |
| `sandbox` | Runs a session's processes in bubblewrap with cgroup caps; optional egress proxy. |
| `session` | `core.Sessions`: one CLI per session in the sandbox, the turn loop and message queue, events, attach, login terminals, usage limits and auto-resume, handoff, the memory check. |
| `agentapi` | One unix socket per session serving the `galactus` CLI; everything it does is scoped to that session. `agentapi/wire` is the protocol. Stores artifacts. |
| `attach` | Files users attach: storing them under safe names within limits, and keeping those of ideas and of messages not sent yet (D102). |
| `inbox` | `core.Inbox`: agents' questions and the user's ideas, which can be edited and removed until a session is started (D173) and can wait for one another (D188). |
| `autoidea` | `core.AutoIdeas`: starts sessions for ideas in the background while accounts have allowance to spare, in the order the ideas ask for. |
| `onward` | "Go on your own" (D197): per project the understanding, the rounds and what became of Galactus's own ideas; says when a round is due. `autoidea` starts rounds and ideas, `session` has their prompts. |
| `ownpreset` | What makes the presets of "Go on your own" different (D214): limits, the skills of their rounds and idea sessions (`build/`, `polish/`), and what the check before delivery goes by. `onward` keeps the list of what is needed and refuses what does not fit, `session` writes the skills, limits size and questions, and has small work checked too. |
| `nodes` | Control-plane side of nodes: private CA, enrolment, one WebSocket per node, the scheduler, workspace downloads, stored job output, TCP tunnels, screenshots. |
| `wsync` | Moves a working tree to a node: a manifest of content hashes; the node fetches only what changed and keeps build outputs. |
| `preview` | Previews: registry, access gate (one-time token for a per-preview cookie) and reverse proxy over node tunnels, each on its own host. |
| `deploy` | `core.Deployments`: SSH keys, clusters of servers with pinned host keys, placement, the deploy pipeline, rollback, moving services, restic backups and restore, the audit log. `deploy/cmd/deploy-vmtest` drives it in the VM test. |
| `backup` | `core.BackupSettings`: where the backups go, as set in the console (D94), and the root service that backs up the data directory, which is galactusd started as `state-backup`. `deploy` imports it for the repository of project data. |
| `guard` | Who is checked, blocking with everything that follows, the reports for administrators, and what waits for a project's owner (D205). The judging itself is in `session` (`screen.go`; `purpose.go` for what goes against a project; files in `screenfile.go`, repositories in `repotext.go`). |
| `approval` | `core.Gate`, the lock in front of deliveries and deployments (D213): what others than its owner had a part in leaves a project only after the owner approved those commits. `project` and `deploy` ask it in their lowest places; `session` records who had a part; `access` knows the owner and whom they trust. |
| `filetext` | What can be read in an attached file: text, pictures, documents, archives, within limits. galactusd starts itself for that as a process of its own, in a sandbox and with a memory limit; what Go cannot parse goes to poppler and libarchive there. |
| `api` | The public HTTP server: passkey login, the JSON API, the event stream (SSE), terminal WebSockets, Web Push, the preview handoff. |
| `web` | The browser UI as plain HTML, CSS and JavaScript modules, embedded without a build step. `web/devserver` serves it against a fake API. |
| `disk` | Measures what uses the disk (D89) and watches the free space of the data directory: warns, and refuses new work below a second level (D83). |
| `trouble` | Watches services, backups, updates and the disk for what the user must hear of, once (D164); `api` and `discord` tell it. |
| `discord` | The Discord bot: ideas, questions, sessions, handoff, deployments, quiet hours; obeys one user in one guild. |
| `node/agent` | Helper side of the node protocol: the WebSocket, reconnects, output spooling while disconnected. |
| `node/identity` | Enrolment and the node's key, certificate and pinned CA. |
| `node/probe` | Capabilities and live load of a machine. |
| `node/runner` | Runs jobs: rootless container or native process, live limits, pause, Nix devShell, workspaces and their disk budget. |
| `screencast` | Displays for jobs, and live screens with input as a small web page (D161). |
| `node/screenshot` | Screen capture with whatever the platform offers. |
| `node/winenv` | Windows toolchain from `scoopfile.json` and `.vsconfig` (D23). |
| `node/nodetest` | An in-process control plane for testing the helper. |
| `testlog` | `core.TestLog`: per project what tests ran on which content, suites that take too long, unreliable tests (D189). |
| `storage` | Which disk a project's repository, copies and caches and a session's directories, working tree and artifacts are on (D91), and moving one of them to another disk. |
| `diskroom` | Keeps disks from running full: decides what moves when, what uses which disk by project and session, and what people do about it (D191). |
| `hoststat` | How the control plane's own machine is doing, for Fleet > This server. |
| `e2e` | End-to-end tests: the control plane as `app` wires it, the real `galactus` CLI and node helper, a fake GitHub and the fake CLI. |

## Wiring

`internal/app.New` validates the configuration, makes the data directory
private (0700), and constructs in this order: store, bus, projects,
accounts, inbox, nodes, deployments, previews, the agent API, sessions, the
HTTP API (with the UI), the Discord bot; then it binds the web listener
(`listen`, plain HTTP behind the proxy) and the node listener
(`node_listen`, mutual TLS terminated by galactusd itself). On the web
listener, requests for hosts under `preview_domain` go to the preview proxy
and everything else to the API and UI. `Close` stops sessions first, so no
agent process outlives the daemon, and the store last.

`cmd/galactusd` only parses flags (`-config`, `-check-config`,
`-log-json`, `-version`), loads the configuration, sets up logging and
signals, and runs the `App`. `app.Check` validates a configuration and is
what `-check-config` prints.

## Data directory

Everything lives under `data_dir` (`/var/lib/galactus` with the NixOS
module), mode 0700.

| Path | Content |
|---|---|
| `galactus.db` | SQLite: projects, sessions and their events, jobs, questions, ideas, nodes, accounts, pull requests; a key-value space with passkeys and login sessions, the node CA and enrolment tokens, deployment keys' metadata, clusters with their machines and services, deployments, audit log and backup status, session queues, Discord channel maps |
| `events/<session>/` | session events older than a day, in compressed files; may be a link to a further disk (D192) |
| `projects/<slug>/repo.git` | the project's bare repository, mirroring GitHub |
| `projects/<slug>/sessions/<session>/` | a session's working tree (a standalone clone, D19); one being deleted is called `.removing-...`, here and under `sessions/` |
| `projects/<slug>/look/<user>/` | the copy of the default branch a user's project chat reads (D47); replaced as a whole |
| `accounts/<account>/` | one CLI config home per account: the subscription login and the account's own settings |
| `sessions/<session>/` | per-session state outside the working tree: `ro/` (settings, hook, the `galactus` link; read-only inside), `home/`, `state/`, `uploads/` (files the user attached). When the session closes, the caches in `home/` are deleted, the rest `folder_days` later (D84) |
| `caches/<project>/` | what a project's sessions share: `nix/root`, their Nix store (D85), `go-build` and `go-mod`, their Go caches (D86). Deleted `folder_days` after its last session |
| `sessions/chat-<project>-<user>/` | the CLI's files of a project chat, removed whenever its conversation starts anew; `sessions/` in it holds the transcripts and undelivered work it may read (D67), only while an answer is written |
| `sessions/chat-<project>-<user>-files/` | files attached to questions of that chat, read-only inside; they go with their message |
| `attachments/` | `staged/<user>/<id>/`: uploads no request has used yet, for a day, those still on their way as `.part` and `.meta`; `ideas/<idea>/`: files of ideas, until a week after their session closed |
| `sock/` | one unix socket per session for the `galactus` CLI |
| `artifacts/<session>/` | files agents handed over (`index.json`, `files/`) |
| `joblogs/` | stored output of jobs: 16 MB per job, 256 MB in all, 30 days (D88) |
| `global-config.git` | mirror of the global defaults repository |
| `deploy/keys/` | deployment SSH private keys (0600) |
| `deploy/secrets/` | secrets of projects per cluster, values included (0600); nothing returns them |
| `deploy/known_hosts/`, `deploy/cm/`, `deploy/git/` | generated known_hosts per machine, SSH connection sockets, the repository used to export commits |
| `deploy/logs/` | deployment logs |

The node CA is in the database, not in a directory of its own.

## Sessions

1. **Start.** The pool picks an account (or the one requested). The project
   service makes a clone on a new branch (`work/...`) and the session gets
   its directories under `sessions/<id>`. The Galactus rules and the user's
   global defaults are placed where the CLI reads them (D32). The agent API
   opens the session's socket. The CLI starts in bubblewrap with its
   own config directory, the working tree and the socket mounted.
2. **Turns.** User messages go into a queue; one goroutine per session takes
   them one at a time, so a message sent mid-turn waits. "Send now"
   interrupts the turn and goes first. Every CLI line is stored as an event;
   streaming pieces go only to the bus.
3. **States.** `idle` (waiting for the user), `running`, `waiting` (blocked
   on `galactus ask`), `limited` (usage limit; continues on the same account
   when it lifts unless auto-resume is off), `failed`, `closed`. A turn
   silent for 30 minutes is reported as stalled. An idle CLI process is
   stopped after 10 minutes and resumed with the next message.
4. **End of turn.** The memory check runs (`internal/agent/hook.sh`): if
   files changed and no memory file did, the agent is asked once to update
   them.
   A turn that changed files for a message whose brief is missing is held
   back in the same way.
5. **Attach.** Opens the CLI's interactive UI on the same conversation in
   the same sandbox; the headless run pauses until the terminal closes.
6. **Handoff** (another account, provider or model;
   `internal/session/handoff.go`). The session stops taking work and a
   running turn is interrupted; the old agent writes `state/handover.md` and
   the memory files (unless its account is limited); its process ends.
   Galactus combines that file with its own record of the conversation into
   the new session's read-only `ro/handover.md`. The new session starts in
   the same working tree, held until it has the queue (same message IDs) and
   the attached files; only then is the old one closed. A failure before
   that puts the old session back to work. `galactus answer` and
   `galactus jobs` also cover the sessions a session continues.
7. **Close.** Processes stop and the caches in the session's home are deleted.
   Some days later (D84) its other files go, and the working tree unless it has
   uncommitted changes or commits not on GitHub; the closing event says so, and
   closing again discards such a tree.
8. **Restart of galactusd.** Running turns are cut off. The message of an
   unfinished turn stays in the session's meta record, and the next galactusd
   continues it on the same conversation, before queued messages
   (`internal/session/restart.go`, D51). Everything else that was under way is
   taken up as well (D151): project chat (`chatresume.go`), side questions,
   delegates and handoffs (`internal/session`), jobs, which run on at the machine
   (`internal/nodes`), deployments, moves and backups (`internal/deploy/work.go`),
   restores (`restore.go`), installations (`machines.go`), notifications
   (`internal/api/push_told.go`, `internal/discord/catchup.go`). Until galactusd is
   back Caddy holds requests; the browser repeats those that broke off under the
   same `Idempotency-Key` (`internal/core/request.go`). Something new that takes
   longer than a request needs the same: a record before it starts, a way to go
   on, and a test with a restart in the middle.

### What the user really wants

Every message of a user that can be a request (not a slash command, not one
Galactus sent) becomes the session's open request (D134,
`internal/session/work.go`):

- **Brief.** The message reaches the agent with a note to run `galactus brief`,
  which without flags shows the user's accounts, machines and clusters, and with
  flags records goal, expectations, annoyances, examples, assumptions and
  deviations in the session's meta record. The marker `state/brief-due` exists
  until then: Claude Code's PreToolUse hook denies its edit tools while it does,
  and the Stop hook (or the manager, for CLIs without one) sends the agent back
  once.
- **Check.** `galactus check` starts a delegate in the same working tree.
  Galactus writes its prompt: the user's messages and answers, the examples, the
  commit range, earlier objections, and the test runs Galactus recorded with the
  content they ran on; nothing of the agent's own claims. Its last
  line is `Verdict: pass` or `Verdict: fix`. The verdict is kept with the commit
  it was given for.
- **Gate.** `MayDeliver` refuses `ship`, `pr` and `deploy` from the session's
  socket without a brief for the latest message, without a passed check of a
  full brief, while an objection is open, and when more than 40 lines came since
  the last check, those delivered meanwhile included. `--despite` is there after
  a check that failed or objected twice; the user is asked once the delivery has
  taken place. The follow-up of idle sessions does not accept "done" for the
  same reasons, nor while unchecked work is not committed.

## Node protocol

A node enrols once over HTTPS with a one-time token that carries the CA
fingerprint (D26): it checks the server's CA, sends a CSR, and gets a client
certificate. From then on it keeps one WebSocket to `/node/v1/connect` open
over mutual TLS; each frame is a JSON envelope. The node sends `hello`
(capabilities, jobs still running from before a reconnect), `load` every few
seconds, job state, output (with sequence numbers, deduplicated after a
reconnect) and exits. The control plane sends limits (applied live), job
start, stdin, cancel and resize, screenshot requests, and TCP tunnel frames
with flow control for previews. Before a job runs, the node fetches the
workspace manifest and the blobs it lacks over HTTPS (`wsync`). Jobs that
were started detached keep running without a connection; others get a grace
period (D27). See `internal/proto/proto.go`.

## Deployments

Covered in full by `docs/cluster.md` (D66, D92). In short: a cluster is a few
servers that share the services of all projects, and there can be several that
share nothing. For a deployment, galactusd exports the committed tree, streams
it over SSH to the servers, builds each package on the one it will run on,
starts it and checks its health; if one fails, all services of the project go
back to what ran before. restic runs on the servers.

Records in the store say which service belongs on which machine; every change,
and a look every 30 seconds, derives from them what each machine should have
(units, WireGuard peers, Caddyfile) and writes it as a whole. The servers need
the control plane only for changes and, in a cluster with a domain of its own
(D113), for the login: any server answers for `<name>.<domain>`, asks galactusd
whether the request may pass, and passes it on through the private network.
galactusd orders the certificates for these addresses. Without such a domain,
requests go through galactusd. Each cluster has its own lock, network and
look, so one that is busy or gone does not hold up another.

## Security model

The threat is a confused or prompt-injected agent, not a hostile one (D3).

- **Sessions** see their working tree, their CLI's own config directory,
  their own directories, `/nix/store` and a small part of `/etc`; not other
  projects, other accounts, the rest of the data directory or the host home
  (`docs/spikes/sandbox.md`). Each has a network of its own and reaches
  public addresses only, through Galactus's proxy; an allowlist of names is
  possible and off (D24). The account's access token is readable inside its
  sessions; the CLI needs it. The refresh token stays outside: only one
  process per account renews the login, on a copy, and only a complete new
  login replaces the account's (D101). The sessions of one project share a Nix store
  they cannot write to; a nix daemon in a sandbox of its own adds to it (D85).
- **Credentials** that are not the CLI's own stay outside: the GitHub tokens
  (only in the environment of git processes on the bare repository), the
  users' signing keys (a sandbox asks for a signature over its socket),
  deployment keys (read only by the `ssh` client `internal/deploy` starts),
  the node CA and the backup credentials. `internal/project` never runs git
  on a session's `.git` in a way that executes its hooks or config, and the
  workspace sync for `galactus run` runs no git at all (`internal/wsync`).
- **Agents' reach** beyond the sandbox is the agent API: jobs on nodes,
  questions, previews, artifacts, pull requests (never to the default
  branch), deployments (production included, D15; backup not skippable,
  D22), no restore (D30) and no commands on servers (D92).
- **Nodes:** each has an isolation level (D70). Linux jobs run in rootless
  containers, with further walls on `strong`; macOS jobs run as the user or, on
  `standard`, in the system's sandbox; Windows jobs run as the user (D5), the
  weakest point. A node only
  holds its own certificate.
- **The public side:** passkey login with short reauthentication for
  destructive actions, a `__Host-` session cookie, same-origin checks on
  every API request, rate limiting; previews on separate origins (D18).
- **Clusters:** a session may deploy to any cluster if its user may (D15, D135).
  What it deploys is evaluated and built on the server by a user made for that
  build, through the Nix daemon (D165), and runs there without privileges, under a user of its own, but in one network with the
  services of the other projects.

## Known gaps

`STATUS.md` has the list.
