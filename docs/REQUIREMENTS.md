# Galactus: requirements

Terms: the **control plane** is the always-on server. A **node** is a machine
running the helper that lends compute. A **session** is one agent CLI working on
one project.

Each requirement carries its state as of 2026-12-21:

- **met**: implemented and covered by tests in this repository.
- **partly**: implemented with a stated gap, or implemented but never run in
  the setting the requirement is about.
- **not yet**: not implemented.

"Never run for real" is common below: no agent CLI has completed a turn with
a real subscription through Galactus, and the macOS and Windows code has
never run on those systems. `docs/STATUS.md` lists what was verified and how.

## R1 Agents

- R1.1 Run Claude Code, Codex and Gemini CLI unmodified, in headless mode.
  **Partly.** Adapters exist for Claude Code, Codex, Gemini CLI and
  Antigravity CLI (`internal/agent`); Antigravity replaced Gemini CLI as the
  Google default (D20). Claude Code ran full turns against a mock API and
  Antigravity against a stand-in Gemini API; no CLI has run a turn with a
  real login (`docs/spikes/agent-clis.md`).
- R1.2 Never alter the agent loop. Extend only through instruction files,
  hooks and tools (MCP or CLI). **Met.** The adapters pass the CLIs' own
  flags, settings files and Stop hooks; the tool is the `galactus` CLI. No
  MCP server is offered.
- R1.3 Sessions run in the background and survive the user disconnecting.
  **Met.** A restart of galactusd cuts off a running turn; the session
  continues it by itself afterwards, then the queued messages (D51), however
  often that happens. What goes down is no reason to ask the user (D132).
- R1.4 A raw terminal attach to any session exists as an escape hatch.
  **Met** (tested with the fake CLI). The headless run pauses while attached.
- R1.5 When an agent is blocked on a decision, it files a question in an inbox
  and continues with other work where possible. **Met.** `galactus ask`,
  with `--no-wait` to continue.
- R1.6 When the look of something matters and is open, the agent generates
  pictures of a few directions, the user picks one, and it is built after that
  picture. **Met** (D107), with an Antigravity account.
- R1.7 (added) No requirement gets stuck unnoticed in a session that stopped:
  answers reach it, it is checked for what is missing, and the user is asked
  when that does not help. **Met** in code with the stand-in CLIs (D112); not
  seen with a real account.
- R1.8 (2026-12-25) On demand, one session checks everything the user ever asked
  for in a project against what is really there, finishes what is missing and
  shows the result for each requirement. **Met** in code with the stand-in CLIs
  (D128); not seen with a real account.
- R1.9 (2026-12-25) Every session, in every project, works out what the user
  really wants before it builds, and somebody else checks the result before it
  counts as done. In the user's words: "sessions take requests too literally and
  then tick them off themselves. [...] The user does not want to have to spell
  out such things." It cannot be skipped, costs a small change next to nothing
  and does not lead to more questions. **Partly** (D133): delivery without a
  brief and a check is refused for every agent; edits before the brief are held
  back in Claude Code only. Seen with real Claude sessions, not with Codex or
  Antigravity.

## R2 Model accounts

- R2.1 Authentication is by subscription, not API key. **Partly.** Logins
  run each CLI's own login in a web terminal; no login has been completed
  through Galactus. Subscription terms were read for Antigravity only.
- R2.2 Several subscriptions can be registered as a pool. **Met.**
- R2.3 New sessions are assigned to a subscription by remaining usage.
  **Partly.** By plan size times free share, the same rule wherever an account
  is chosen (`internal/core/allowance.go`, D129). Usage, plan and models are read from each
  account's CLI without a model turn (D35): observed with a real Claude
  account, not yet with a signed-in Codex or Antigravity account. An
  account whose CLI reports nothing counts as half used until a limit is
  hit.
- R2.4 When limits run out, the user can explicitly move a project to another
  subscription or provider. **Met** for a session (handoff in the web UI and
  with `/handoff` on Discord). For a limit Galactus never
  switches by itself (D31); for a lost login it does (R2.8).
- R2.5 That move is guided: the new agent rebuilds its context from the project
  memory (R3) and the repository, and the user sees when it is ready.
  **Met.** The old agent is stopped and writes a handover and the memory
  files first; when its account is limited, Galactus's own record of the
  conversation stands in. The new session takes over the whole queue, reports
  its understanding and continues interrupted work without a separate confirm
  step (D46). The same move changes only the model.
- R2.8 (added) An account that lost its login is recognised, marked, announced
  and given no work until it is logged in again (D98, D99). The turn runs
  again on another account of the agent; only without one does the session
  wait for the login, and then continues by itself (D100). Logins are
  renewed ahead of their expiry by one process at a time (D101). **Met** with the
  stand-in CLIs; not seen with a real account.
- R2.6 (added) Ideas are worked on automatically after a while when an account
  has allowance to spare, so that limits are used and not lost. **Met** in
  code and end to end with the stand-in CLI (D44); not yet observed with a
  real subscription. Off until switched on.
- R2.7 (added) A chat per project that is always there and answers questions
  about the state of the project, without a session and without changing
  anything in it; told to, it adds ideas (D73). **Met** in code, with the stand-in CLIs and with the real Claude
  Code against a mock API (D47); not yet with a real subscription.
- R2.8 (added) The owner of an account can keep a part of its limits free;
  Galactus treats that part as used up (D96). **Met** in code and with the
  stand-in CLIs; not yet observed with a real subscription.

## R3 Project memory

- R3.1 Each project keeps `IDEA`, `REQUIREMENTS`, `STATUS` and `DECISIONS` as
  markdown in its repository, readable by any model. **Partly.** New empty
  projects get the four files under `docs/` from a template; a cloned
  repository does not, and the agent is told to keep them.
- R3.2 The files hold the current state, not the conversation transcript.
  **Met** as an instruction to the agent.
- R3.3 They are updated as part of every session, enforced by an end-of-turn
  hook, not left to the agent's goodwill. **Partly.** One hook script for all
  CLIs blocks the end of a turn once if files changed and no memory file
  did; the session manager runs it itself when a CLI did not. Seen working
  with Claude Code against a mock; not seen with the other CLIs.

## R4 Projects and GitHub

- R4.1 Projects are strictly separated on the control plane. **Met.** Each
  session's sandbox mounts only its own checkout (`internal/sandbox`).
- R4.2 Every project is synchronised to GitHub. **Partly.** A project can
  clone an existing repository or create a private one; work reaches GitHub
  when a pull request is opened or updated. A project created without a
  repository stays local, and there is no way to link one later.
- R4.3 The agent pushes work branches and opens pull requests. It never pushes
  to the default branch. **Changed 2026-12-22 (DECISIONS D44).** By default
  finished work is fast-forwarded onto the default branch by galactusd
  (`galactus ship`); pull requests are a setting per project. The agent
  itself still cannot push, and nothing but a fast-forward reaches the
  default branch.
- R4.4 The GitHub credential is held by the control plane and is never readable
  from inside a session. **Met.**
- R4.5 A project can be isolated: only the accounts chosen for it work on it.
  Any project can be deleted with everything Galactus has about it, on the
  server and on the machines; its GitHub repository stays. **Met, as far as
  Galactus reaches** (D105, D106): what remains is listed in the user guide,
  section 3.

## R5 Global configuration

- R5.1 One overarching config defines defaults and preferences for all
  projects: build conventions, pipelines, templates, coding guidelines.
  **Partly.** The global repository supplies instructions (for all agents
  and per agent) and templates for new projects
  (`internal/project/instructions.go`). Pipelines are not a concept.
- R5.2 Projects can override it. **Met** by precedence stated to the agent:
  project instructions follow the defaults and are declared to win.

## R6 Control plane

- R6.1 Fits on 4 vCPU / 8 GB and runs several sessions at once. **Not
  verified.** Nothing was measured; an idle Claude Code process holds a few
  hundred MB and is stopped after 10 minutes without a turn.
- R6.2 Sessions are sandboxed: access to their own project directory only, an
  outbound network allowlist, and CPU and memory caps. **Partly.** bubblewrap
  and cgroup caps are implemented and tested; the allowlist exists but is
  off by default (D24).
- R6.3 Heavy work (builds, tests, anything long) is sent to nodes. **Met** as
  a tool (`galactus run`) and an instruction; nothing forces it.
- R6.4 Reachable over public HTTPS with strong login. Nodes authenticate with
  mutual TLS after enrolling with a one-time token. **Met** in code and
  tests (passkeys, rate limiting, mutual TLS, D26). A passkey login against
  the real galactusd in a real browser has not been done.

## R7 Nodes

- R7.1 Helpers exist for Linux, macOS and Windows and connect outbound only.
  **Done.** One helper, cross-compiled for all three, installed by `setup`
  with a background service, no sleep and a tray icon (D48, D50). A whole
  machine becomes a self-updating NixOS node with `install-fleet-machine`
  (D49). STATUS, "Machines and setup", says what was tried.
  Helpers keep themselves up to date with signed builds, on by default, and
  go back when one does not work (D78).
- R7.2 Each node reports exactly what it can do: CPU model, cores, instruction
  set flags, memory, disk, GPU model, VRAM, driver and API support (Vulkan,
  CUDA, Metal, DirectX), OS and architecture, virtualisation support, power
  source, and live load. **Partly.** `internal/node/probe` reports all of
  these; the macOS and Windows probes were never run.
- R7.3 The user sets per node how many cores and how much memory the agent may
  use, live from the control panel, while working on that machine. **Partly.**
  Live and hard on Linux (cgroups), plus a pause switch that freezes jobs.
  Every machine keeps a reserve for itself at any setting (D74).
  Windows uses job objects (never run); macOS throttles CPU by duty cycling
  and only reports memory (never run).
- R7.4 Linux: work runs in rootless containers with cgroup limits, with shared
  access to the host GPU. **Partly.** Rootless podman with `/dev/dri` and
  NVIDIA through CDI; without a working podman in bubblewrap, which the helper
  brings along (D77); where neither works jobs run natively,
  unless the node's level is `standard` or `strong` (D33, D70), in which case
  the node refuses them. `strong` adds walls inside the container.
  GPU access was not checked on real NVIDIA, AMD or Intel hardware.
- R7.5 macOS and Windows: work runs natively as the user, without isolation;
  on macOS its own sandbox can be switched on (D70).
  No VMs are used on these machines. **Partly**:
  jobs ran on a real Mac and on Windows Server in CI; STATUS says what did not.
- R7.6 A Linux node can optionally split off part of its capacity into a
  Windows VM that registers as its own node. It has no GPU. There is no
  equivalent for macOS. **Partly** (experimental, D25). The host side runs
  under `galactus-winvm`; the guest side is untested; the helper and the
  web UI do not manage the VM.
- R7.7 Work is distributed by matching what a job needs against what nodes
  report and what is currently free. **Met.** A job that no node can ever
  run fails at once with the reason per node; one that fits a busy,
  paused or offline node waits.

## R8 Toolchains

- R8.1 Each project declares its toolchain as a Nix flake. Linux and macOS
  nodes build the environment from it. **Met** on Linux: jobs run in the
  flake's default devShell when the workspace has a `flake.nix`.
- R8.2 Windows nodes use a package-manager fallback declared by the project.
  **Partly.** `scoopfile.json` and `.vsconfig` (D23) are implemented in
  `internal/node/winenv` and tested against fakes; never run on Windows.

## R9 Interface

- R9.1 A responsive web app, installable on a phone, with push notifications.
  **Met** in code (PWA, Web Push). Push to a real push service was not
  observed.
- R9.2 A Discord bot for writing down ideas and answering agent questions.
  **Partly.** Implemented with more than that (sessions, handoff,
  deployments, quiet hours); tested only against a fake Discord API.
- R9.3 Testing support for all project types: preview URLs for web apps, logs
  and downloadable binaries for CLIs and services, screenshots and live screen
  streaming with input for desktop and graphics software. **Partly.**
  Previews, job logs, artifacts and screenshots exist. Live screen streaming
  with input does not.
- R9.4 (added) Previews are served each on its own subdomain of a separate
  preview domain and need the user's login (D18). **Met.**
- R9.5 (added) Agents can hand files to the user for download next to the
  session (`galactus artifact`), with a size limit per file and per session.
  **Met.**

## Out of scope for now

- Teams or groups of users, custom roles, a GitHub login per user (R11
  has users; they push through the installation's tokens, one per owner of
  repositories, while their commits carry their own name and signature: D79, D80).
- Git hosts other than GitHub.
- GPU access inside the Windows VM.

## R10 Deployments to clusters

Added 2026-12-21 for single servers ("targets"), which D92 removed on
2026-12-23. Implemented in `internal/deploy`; behaviour in `docs/cluster.md`.

- R10.1 A few servers form a cluster that runs the services of projects for
  weeks or months. There can be several clusters; they have names and share
  nothing. **Met.**
- R10.2 Deployment is pushed over SSH from the project's flake. The build runs
  on the servers, not on the control plane (D28). The previous version can be
  rolled back to, and comes back by itself when the new one fails its health
  check. **Met.**
- R10.3 The user gives SSH keys to the control plane (generated there or
  imported). Private keys never enter a session. Host keys are pinned.
  **Met.**
- R10.4 Agents may deploy to any cluster without approval. **Met**, with a
  backup of persistent services before every deployment that agents cannot
  skip (D22).
- R10.5 Every action in a cluster is recorded in an audit log. **Met.** Agents
  running commands on servers went away with the targets (D92).
- R10.6 Each project declares which of its services keep data. Galactus runs
  scheduled, encrypted backups to a storage location configured once, shows the
  last successful one, takes one before each deployment, and can restore.
  Restore is a user action only. **Met.**
- R10.8 (2026-12-23) Administrators set up, test and run the backups of project
  data and of Galactus itself in the console, without a change of the server's
  configuration, and see when one failed or is overdue. **Met.** Not for the
  data of test targets, which went away with them (D92).
- R10.7 (2026-12-23) The user registers servers with an SSH key, Galactus
  installs NixOS on them, decides which project's services run where, moves
  services when a server is full, emptied or gone, and routes to wherever they
  run. **Met** except that DNS records have to be changed by hand when the
  server they point to is gone (D66). See STATUS for what was tried where.

- R10.9 (2026-12-24) Deploying a project takes one action of the user: where,
  and under which name of the cluster's domain or the preview domain. What the project lacks for it,
  `galactus.json` included, a session adds by itself and then deploys. Agents
  do not ask for a domain or whether to write that file. The user can add
  domains of their own in the same dialog. **Met** (D103, D114); see STATUS for
  what was not tried.

- R10.10 (2026-12-24) A cluster can have a domain, set in the console, whose
  wildcard record points to all its servers. Any of them answers for every
  project in the cluster and passes the request on privately, so the traffic
  does not go through the control plane. The login stays the default, a service
  can be opened to everyone, and addresses from before keep leading to the
  project. **Met** (D113) in the VM test; see STATUS for what was not tried.
- R10.11 (2026-12-24) The servers of a cluster update their base system from
  the upstream of their flake by themselves, without disturbing services, and
  go back when an update does not work. **Met** (D125). A server installed
  before that needs one update by hand. For a new kernel they restart at night,
  one at a time.

Not in the first version: GitOps pull, running a deployment on a reserved
slice of a node, custom deploy scripts, building on a node.

## R11 Users and sharing

Added 2026-12-22 (was out of scope before). Implemented in `internal/access`
and enforced in `internal/api`, `internal/session`, `internal/nodes` and
`internal/agentapi`; decisions D40 to D43.

- R11.1 The first person to register is the administrator. Administrators
  invite others with a one-time link, give each a role (admin, maintainer,
  member, guest), change it, disable and remove them. **Met.**
- R11.2 A member can bring their own model accounts, create their own
  projects and enrol their own nodes; these are theirs and nobody else
  (except administrators and maintainers) sees or uses them. **Met.**
- R11.3 An owner can share a project (to view, or to work in: start and
  steer sessions), an account (to run sessions on) and a node (to run jobs
  on) with single users or with everyone. **Met.**
- R11.4 A session only ever uses the accounts and nodes of the user it
  works for, also when nobody is logged in. **Met** for the pool, the
  scheduler and the agent API; see STATUS for what was not run for real.
- R11.5 A user sees nothing of what is not shared with them: not in lists,
  not in the live stream, not in notifications, not by guessing IDs.
  **Met** in the API (a test walks every route as a user with nothing).
- R11.6 An installation from before there were users keeps working: its
  passkeys become the first administrator's. **Met.**
- R11.7 A maintainer sees and does everything except administration: other
  people's roles, settings, GitHub apps, unblocking. **Met.**
- R11.8 Whoever but an administrator asks for an attack on a server, a node, a
  deployment, Galactus or somebody else's project is blocked at once, their
  sessions stop, and the administrator sees who, what and why, and can unblock.
  Two answers of the check must say so; with one alone, or when the model
  provider's own safety filter stops the check, the message is held back and
  reported without a block.
  **Met** for what people write and the text of files they attach; not for
  pictures and packed files, and not for what is in repositories.
- R11.9 An administrator is never blocked, whatever happens. **Met.**
