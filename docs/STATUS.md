# Galactus: status

**Phase:** integration. Every component of the design is written and has
its own tests; the pieces are being wired into one daemon
(`internal/app`) and tested together (`internal/e2e`). Nothing has been
installed on a real server, and no agent has worked with a real
subscription through Galactus yet. Last updated 2026-12-21.

Read `IDEA.md`, `REQUIREMENTS.md` (with the state of each requirement),
`DECISIONS.md` and `ARCHITECTURE.md` first; this file says what is known to
work, what is not, and what comes next.

## Build state

On 2026-12-21 around 23:00 the tree was mid-change by several people.
`cmd/galactusd` had just moved onto `internal/app` and built; started with
a local configuration it served `/healthz`, logged the setup token and
answered the API. A full `go test ./...` run shortly before had failing or
non-compiling tests in `internal/nodes`, `internal/agent`,
`internal/session`, `internal/node/agent`, `internal/web` and
`internal/web/devserver`, all from work in progress. Run
`nix develop -c go build ./... && nix develop -c go test ./...` to see the
current state; `CONTRIBUTING.md` has every test tier.

## Security

`docs/security-review.md` (2026-12-21, by reading the code) says the system
is not yet safe to put on the internet with real credentials: a probable
escape from the sandbox through `galactus run`'s workspace sync (C1),
sandboxes reaching loopback services on the host (H1), one writable account
directory shared across projects (H2), and screenshots of any node on
demand (H3). These come before the first real installation.

## What is verified, and how

| Kind of test | What it covers | Command |
|---|---|---|
| Unit tests with fakes | every package; core interfaces faked per package; no network, root or agent CLI needed | `nix develop -c go test ./...` |
| Same, in the Nix build sandbox | `go vet` and `go test` without network, bubblewrap or `$HOME`; tests skip what needs those | `nix build .#checks.x86_64-linux.go-test` (and `go-vet`) |
| Real tools on Linux | bubblewrap sandboxes and cgroup caps (`internal/sandbox`, inside a delegated systemd scope, not a system service); rootless podman, native jobs, live limits and pause (`internal/node/runner`); Nix devShells; git and a fake GitHub over smart HTTP (`internal/project`, `internal/e2e`); the real `ssh` client against an in-process SSH server and real restic against a local repository (`internal/deploy`); QEMU/KVM, swtpm and the config drive (`internal/winvm`) | part of `go test` where the tools are on PATH (the dev shell has them) |
| Real CLI binaries against mock APIs | Claude Code 2.1.347: full turns, tools, streaming, background tasks, sub-agents, compaction, interrupt, resume, Stop hook, behind the egress proxy. Antigravity 1.5.29: tool turn, Stop hook, resume, limit, SIGINT. Codex 0.177.4 and Gemini CLI 0.47.0 only logged out or with made-up keys (error paths and proxy use, no turn) | `go test -tags realcli ./internal/session/`; `GALACTUS_AGY_BIN=... GALACTUS_AGY_GEMINI_URL=... go test ./internal/agent/` |
| Fake agent CLI | process handling, queue, interrupt, limits, handoff, attach, memory hook end to end | `internal/agent/fakecli`, used by `internal/session` and `internal/e2e` |
| NixOS VM tests | `vm-sandbox-probe` passed: the hardened unit with bubblewrap, cgroups, the nix daemon, outbound SSH, Caddy with SSE, WebSockets and on-demand preview certificates, and a node with rootless podman. `vm-galactus` (the real galactusd behind Caddy) needs galactusd to compile and has not passed yet. `deploy` (two machines: deploy, revert by the target's timer, rollback, backup and restore, brokered commands, sudo, changed host key) is defined; no passing run is recorded. `caddyfile` checks the generated Caddyfile | `nix build -L .#checks.x86_64-linux.<name>` |
| Web UI | JavaScript library tests with `node:test`; Go tests of the UI server (content types, caching, CSP compliance of every file) and of the demo server. No browser test is committed | `nix shell nixpkgs#nodejs -c node --test internal/web/test/`; `nix develop -c go test ./internal/web/...` |

## Never run for real

- A turn of any agent CLI with a real subscription, through Galactus or at
  all in this project. Also the logins through the web terminal, a real
  usage limit, and the Stop hooks of Codex and Gemini CLI.
- galactusd on a real server with real DNS, ACME, passkeys in a real
  browser, Web Push through a real push service, GitHub.com.
- Live limits on macOS and Windows, and the Windows toolchain code. What of
  the helpers there was run is under "Machines and setup" below.
- The Windows VM's guest side (no Windows ISO was used), and the helper
  managing a VM (it does not yet).
- The Discord bot against real Discord.
- GPU jobs on real NVIDIA, AMD or Intel hardware.
- The egress allowlist with logged-in CLIs; Antigravity behind it at all.
- A deployment to a real server outside the VM test; nginx instead of Caddy;
  GitHub Enterprise.

## The "to verify" list of the design, answered

| Item | Answer | Source |
|---|---|---|
| Firecracker still has no GPU passthrough (basis of D4) | No longer literally true: Firecracker 1.19 (2026-12-17) added PCI passthrough as a developer preview. Passthrough is exclusive, so D4 stands with a new reason | `docs/spikes/firecracker-gpu.md` |
| Each CLI's headless mode: streaming, resume, permission prompts, end-of-turn hooks | Documented per CLI, observed for Claude Code and Antigravity against mock APIs; Codex and Gemini from source and logged-out runs. Gemini CLI no longer serves personal Google logins (D20) | `docs/spikes/agent-clis.md` |
| Subscription terms for headless use on a server and several accounts in one pool | Antigravity: headless use of the unmodified CLI is allowed; pooling entitlements across several *users* is not. Anthropic's and OpenAI's terms were **not** researched; still open | `docs/spikes/agent-clis.md` |
| How remaining usage can be read per account | Claude Code: `rate_limit_event` in its stream (5-hour and 7-day utilisation). Codex: `token_count.rate_limits` in its rollout files. Gemini CLI: nothing headless. Antigravity: `agy usage --json` exists, shape unknown, not used. All reconstructed, none observed with a real account | `docs/spikes/agent-clis.md`, `internal/agent` |
| Rootless container GPU access for NVIDIA, AMD, Intel | Implemented (`/dev/dri`; NVIDIA through CDI, else device nodes) but **not checked on hardware**; still open | `internal/node/runner/container_linux.go` |
| Live memory limit behaviour on macOS | There is none: macOS has no cgroups or job objects. CPU is throttled by duty-cycling the job's process group; memory is only reported. Written from documentation, not run | `internal/node/runner/platform_darwin.go` |

## Open questions of the design, answered

| Question | Answer |
|---|---|
| How the working tree reaches nodes | Content-addressed manifest over HTTPS (`internal/wsync`): the node downloads only changed files, deletes what was removed, keeps build outputs and mtimes |
| Windows package-manager fallback (R8.2) | `scoopfile.json` plus `.vsconfig` (D23); untested on Windows |
| How many sessions per project, and conflicts | No limit. Each session has its own clone and branch; `galactus sync` brings in the default branch, conflicts are resolved by the agent before `galactus ship` |
| Screen streaming technology | **Still open.** Only screenshots exist |
| Secrets projects need for tests | **Still open.** There is no secret store; `galactus run -e KEY=VALUE` passes values the agent already has |

## Still open

- Anthropic's and OpenAI's subscription terms for unattended use and for
  several accounts of one person (basis of D2).
- Everything in "Never run for real".
- CLI version drift: the adapters match the versions named in
  `docs/spikes/agent-clis.md`; re-run the spike when the flake updates them.
- Resource use: whether 4 vCPU / 8 GB holds several sessions (R6.1).

## Milestones

The original milestones M1 to M8 are written in code, with the gaps listed
in `REQUIREMENTS.md`. What remains, in order:

1. **One daemon.** `cmd/galactusd` on `internal/app` (done); `go test
   ./...`, `internal/e2e`, `vm-galactus` and `deploy` green.
2. **Security fixes.** C1, H1, H2 and H3 of `docs/security-review.md`, then
   M1 and M2; `govulncheck`.
3. **First install.** `docs/deploy.md` on a real server: DNS, ACME, first
   passkey, GitHub token, one node.
4. **First real turns.** Log in one account per CLI through the web
   terminal and run the "still to verify" lists of
   `docs/spikes/agent-clis.md`: a turn with a tool call, interrupt, resume,
   attach, Stop hook, a real usage limit.
5. **First real day.** A project from idea to pull request with the agent
   unattended; previews, artifacts, a test deployment, Discord.
6. **Other platforms.** A real Mac and a real Windows machine as nodes; then
   the Windows VM guest with a real ISO, and the helper managing the VM.
7. **Next features.** Screen streaming with input; a secrets store for
   projects; building deployments on a node; the egress allowlist as
   default once the CLIs work through it.

## State on 2026-12-22

The first instance runs at a real server (NixOS, 2 vCPU / 4 GB), installed
with nixos-anywhere, behind Caddy with Let's Encrypt, with a passkey
registered. Its host-specific configuration is kept outside this repository.
The full test suite and the end-to-end suite pass. No agent CLI has completed
a turn with a real subscription through Galactus yet; the first logins are
being made now.

Found by the first real install, fixed: `RestrictNamespaces=` in the service
unit made `clone3()` fail, so no sandbox could start (the VM test used a
stand-in for galactusd and missed it); unused backup credential paths blocked
startup.

Since then: accounts are checked through their CLIs (models, plan, usage;
D35); the node helper can install itself as a user service and refuse
unisolated jobs (D33); projects show an icon found in their repository;
jobs survive the loss of their machine by running again (D36); the Go
build of the flake is split into per-package derivations (`nix/go.nix`).
The console changes of this round were loaded in headless Chromium against
the demo server (no script errors, screenshots looked at), not used by hand.
Side questions (D39): the exact Claude Code invocation was run for real
against a small conversation that was idle; branching a conversation while
its own process is in the middle of a turn has not been tried. A branch
left open when galactusd restarts or the browser dies is forgotten but its
transcript stays in the account's directory.

Project chat (D47): the console was driven in headless Chromium against the
demo server; the server side runs with stand-ins for all CLIs, and with the
real Claude Code against a mock API in the real sandbox. Not tried: an answer
of a real model with a real subscription, so neither its quality nor its cost
is known. Removing a user or archiving a project leaves the chat's record
(`chat/` in the KV store) and files (`sessions/chat-*`, `projects/*/look/`).

Users, roles and sharing (D40 to D43, R11): built and covered by tests at
every enforcement point (API routes, lists, stream filter, account pool,
scheduler, agent API, invitation and login with virtual passkeys, the
upgrade of a single-user installation). Not done for real: a second person
with a real passkey on a second device, a member's real agent session on a
shared account, a member's job on a shared node. Limits to know:

- Sharing an account hands over its login in effect: the CLI's credentials
  are inside the sandbox of every session that runs on it, and an agent can
  be told to print them. Share accounts only with people you would give the
  subscription to.
- Everybody pushes and opens pull requests through the installation's one
  GitHub token, so GitHub shows the same author for all users.
- Deploy keys, targets, deployments and backups are for administrators only
  in the web API. A session in a project can still deploy to that project's
  targets where the target allows sessions (D15), whoever steers it: do not
  share a project "to work in" with someone who must not deploy it.
- A preview that was opened stays open in that browser until its login
  ends, also if the share is withdrawn in between.
- Sessions started by the installation itself (Discord bot) are not tied to
  a user and use every account and node.
- All users see each other's names and roles.

Ideas that start by themselves (D45, R2.6): built with unit tests for every
rule, one end-to-end run with the stand-in CLI, and the console looked at in
headless Chromium against the demo server. Not seen for real: a start with a
real subscription and its real usage numbers, and an idea with Discord
attachments started this way (Discord's links to them expire, so after a long
wait the file may be gone; the session is then told so). Claude's terms for
unattended use are still an open question, see "Still open".
After a restart of galactusd every session that was working continues (D51):
tested per CLI stand-in for an orderly stop and a crash, and end to end for
both; not with a real CLI. Sessions stopped by a galactusd from before this
are recognised by their last event, for a day. An idea with attachments
whose session is created in the very moment of a shutdown can be left without
its first message.

### Machines and setup (D48 to D50, R7.1)

`docs/machines.md` and `docs/node-install.md` describe it. What was run:

- **A fleet machine, whole** (`TestRollout`, `just test-rollout`): a virtual
  machine with an empty disk (BIOS) in a rescue system, `install-fleet-machine`
  over SSH, first boot, enrolment, a job in a container; then an update that
  waits for a running job, the update itself, nothing new, and a broken
  version that is taken back and not tried again. The control plane is a
  stand-in, and the update's source an archive on the test machine instead of
  GitHub.
- **The script for Linux** (`TestGetScript`, `just test-get-script`): the
  console's command in a fresh Debian 13 machine, with files built from this tree
  instead of the release: podman set up, enrolled, a job in a container, sleep
  and lid switched off, run again as an update, connected again after a
  reboot without a login.
- **macOS**: the helper's tests, including keeping the machine awake, on a
  real Mac mini, and the menu bar icon by a script.
- **The Linux tray icon** over D-Bus, without a real panel.
- **The console's "Add a node" dialog** in headless Chromium against the demo
  server, wide and phone-sized, without script errors.
- **Windows**: `.github/workflows/windows.yml` on Windows Server, at every push.

Not run:

- `install-deployment-machine` as a whole (it builds; it shares the script and
  the disk layout with the fleet machine), and a first deployment onto one.
- UEFI, a machine that runs another Linux instead of a rescue system, aarch64,
  real hardware.
- The update of a machine from GitHub itself, and a restart for a new kernel.
- `setup` and `packaging/get.sh` on a Mac, closing a real lid anywhere, the
  icon in a real Linux panel or on a Windows desktop.
- Fedora, Arch, Ubuntu.

Open question to the owner (`06h9vs8harfbmb6mabhhlcgn2o`): should the console
install machines by itself? It would hold a root key to each of them. Until
answered it shows the command to run.

### Where the work stopped (2026-12-22)

Finished and committed:

- Users, roles and sharing in the backend (`internal/access`, the rules in
  `internal/api/access.go`, the scoping in `internal/session`,
  `internal/nodes`, `internal/accounts`, `internal/agentapi`), with tests
  and the documentation (D40 to D43, R11, USER-GUIDE 16, API.md).
- The guard that lets only administrators drive agents while the sandbox is
  off, and "removed" notices passing the stream filter for every user. Their
  tests passed in `internal/api`.

Half-done, committed as it is:

- The console for users and sharing. Nothing of it exists in
  `internal/web/ui/static`: no Users page, no invitation page at
  `#/invite/<token>` (the link the API hands out leads nowhere yet), no
  sharing controls, no hiding of what a role may not do, no "Your name"
  field in the first-run setup. USER-GUIDE section 16 describes that
  console as if it existed.
- The demo backend for it (`internal/web/devserver/access.go`,
  `seed_access.go` and edits to `routes.go`, `routes_sessions.go`,
  `seed.go`, `state.go`, `audience.go`): written, never compiled, never
  run, not reviewed. It may not build; `go build ./internal/web/...` is the
  first thing to run.
- The last complete `go test ./...` reported a failure in `internal/e2e`
  whose message was cut off; the rerun to read it was stopped. Until it is
  read, assume the multi-user change broke an end-to-end scenario. The run
  before the sandbox guard and the stream change was green.

Not started:

- Continuing after a usage limit more robustly and planning the 5-hour
  windows. What exists is D31 (a limited session continues on the same
  account when the limit lifts). The plan, none of it written: take the
  reset time from the account's usage when the CLI names none, and back off
  in steps instead of assuming an hour; continue one session per account
  first and the others once it runs; a route and a switch for a session's
  `auto_resume` (`Manager.SetAutoResume` has no caller); per account an
  opt-in "keep a window running" that starts the next window as soon as the
  last one ended, plus a forecast of when the window is used up. The start
  turn was tried once against the real Claude Code 2.1.347 and answered
  with about 580 tokens on Haiku:
  `claude -p "OK?" --model haiku --max-turns 1 --output-format json
  --no-session-persistence --system-prompt "Reply with the single word OK."
  --tools ""`. Whether such a turn starts a window was not observed.
- The pull request: `galactus pr` is refused by GitHub with 403 (the
  token lacks write access to contents and pull requests).

Known test caveats: `internal/winvm` `TestConfigDefaults` and the unix-socket
tests fail when the checkout sits under a long path, as it does in a node's
job workspace; run with `TMPDIR=/tmp`. `internal/agentapi`
`TestArtifactCapsProp` fails on a case-insensitive file system (macOS).
`internal/app` needs Linux. `internal/session` `TestBackgroundWork` failed once in a full run and passes alone (timing). `internal/access` `TestInvite`
fails about one run in ten: its "wrong token" is sometimes the right one. `internal/node/runner`
`TestNixDevelop` fails where Nix wants to update the lock file of its copied flake. One e2e run of the usage-limit scenario failed
and passed on the next run without a change.

`docs/security-review.md` is not published yet. Its critical and high
findings are fixed in code; a second review of those fixes is outstanding.

## Backlog

Ordered. Each item is sized to be one session's work.

1. **Run `vm-galactus` and the flake's `deploy` check with the real binary.**
   Both are written and have never passed inside the flake. They would have
   caught the `RestrictNamespaces` defect.
2. **Second security review** of the fixes for C1, H1 to H3, M1 and M2, and of
   the areas the first review did not read (node runner, deploy pipeline,
   passkey ceremonies, secrets in logs). Then publish the review.
3. **Self-update, remaining parts.** `nix/self-update.nix` follows a branch
   and rolls back on a failed health check, building on the server. Still to
   do: build in GitHub Actions and push to a binary cache so the server only
   downloads; an install command that generates a server's local flake and
   runs nixos-anywhere; a settings page that edits that local flake.
4. **Project export and import.** One JSON with all projects, their settings,
   ideas and open questions (session history optional), importable on a new
   instance; bulk import of GitHub repositories; an offered first session
   that writes the memory files for an imported repository.
5. **Roll back and forward from the console.** A new commit on the default
   branch whose tree equals a chosen earlier commit (never a history
   rewrite), behind passkey confirmation; deployment targets that follow a
   branch and deploy when it moves. A rollback restores code, not data: say
   so and offer the pre-deploy backup.
6. **Wire screen streaming** (`internal/screencast`) into the node helper,
   `galactus screen` and the UI, and make `galactus run --display` use a
   virtual display by default.
7. **Account checks, remaining parts.** Plan, models and usage are read
   from each CLI (D35). Seen with a real account: Claude Code (models, plan,
   `/usage` with session and weekly windows). Not seen signed in: Codex
   (`account/read`, rate limits) and Antigravity (`agy models` prints an
   error when signed out; its real layout is unknown and the parser is a
   tolerant guess). Check both after the first real login and add fixtures.
   A project-level default model is not there yet.
8. **Account switching policy.** OpenAI's and Google's terms treat moving
   work between accounts to get past a limit as prohibited
   (`docs/spikes/subscription-usage.md`). Decide whether automatic
   assignment across accounts of one provider stays.
9. **Antigravity:** separate its sessions from the shared account directory
   once a real login shows where it keeps credentials; then give it profile
   skills.
10. **Sandbox:** fall back when `clone3` is unavailable instead of failing;
    try the `allowlist` egress mode with real logins.
11. **Machines and setup, remaining parts:** an MSI and a signed .exe
    (needs a code signing certificate); try what is listed as not run under
    "Machines and setup".
12. **Smaller:** `POST /ideas/{id}/start` extra fields in the UI; a route and
    switch for session auto-resume; pinning a project to an account and
    linking a local project to GitHub later; artifacts cleanup on session
    delete; the 147 lint findings in `.golangci.yml`'s report.

Handoff and model switch (D46): stopping mid-turn, the written handover, the
queue, attached files, a limited account and a failed handoff are tested with
the stand-in CLI. Not tried: how good a handover a real model writes, and how
a real Codex or Antigravity process takes the interrupt just before it.
Messages sent to the old session in the instant it closes are refused, not
forwarded.

Usage limits a plan lacks (D52) are tested with constructed CLI answers, not
with a real account whose plan lost its weekly limit. The number disappears
with the account's next full check ("Check now" does it at once).

Sounds (D53): rendered and measured in headless Chromium, and the rumble
followed a working session in the demo console there. Not listened to by a
person, and not tried in Safari, Firefox or on a phone.
