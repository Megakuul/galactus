# Galactus: status

What is true now; last updated 2027-01-02. Keep this file short: what was tried
for a feature goes to `VERIFIED.md`, what was seen for real to `REAL.md`, what the user asked for to `REQUESTS.md`,
and why something is as it is to `DECISIONS.md`.

## In short

- **Galactus runs for real** since 2026-12-22 on a small rented server (2
  processors, 3.8 GB, a second disk of 40 GB), builds itself there every day and
  updates itself from `main`.
- **Accounts:** Claude, Codex and Antigravity subscriptions are logged in. Claude
  does the daily work; Codex and Antigravity have done delegated tasks.
- **Machines:** three on Linux, one on Windows and one Mac take jobs. The Mac took
  none on the morning of 2026-12-25, because its disk was full.
- **Cluster:** one with three real servers; a real project is deployed on it.
- **Deployed projects follow their default branch** by themselves, and sessions make no
  preview links any more (D159). Seen on `hetzer` on 2026-12-26: Claw
  caught up with `main`. Updates that fail were tested with fake servers only.
- **All requirements were checked again on 2026-12-25.** `REQUIREMENTS.md` says for
  each what is built, what was tested with stand-ins and what was seen for real.

- **Disks do not run full any more while another has room** (D191): repositories, snapshots,
  sessions and caches move by themselves while sessions work, and people see and do it under
  Fleet > This server. Tested with a main disk that says it is full, sessions at work
  and stand-ins (`VERIFIED.md`). Seen on the real server on 2026-12-29: the
  update brought its main disk from 7.1 to 12.5 GB free in under four minutes, with a session open. Attachments, job logs and deployment sources
  move when galactusd starts (D196, not seen on the real server); the database, deployment logs and the Nix store stay on the main disk. A session with a background task that never ends is waited for up to 6 hours.
- **The server cleans its own Nix store, and all that grows on it has a limit** (D208): before anybody is warned,
  without a change of its configuration. Tried in a virtual machine (`checks.vm-upkeep`), not seen on the real server.
- **The database and the saved states of sessions stay small** (D192, D193): events older than a day are in
  files on any disk, and saved states hold only what the project's repository lacks. Both begin five minutes
  after an update by themselves. Open: reading on the real server how large the database is then (Fleet > This
  server; before it had 4.7 GB, estimated afterwards are 0.3 to 0.7).
- **One session can be cleaned or packed, disks are evened out while nobody works, and the system disk grows**
  (D194, D195). Tested with stand-ins and in a virtual machine, never on the real server.

- **Pranks in projects of others wait for the owner** (D205, R11.13): also those of other administrators, and nobody is
  blocked. Measured with the real models on 160 requests the wording was not tuned to: no false alarm, no miss
  (`VERIFIED.md`). Not seen: two real people.
- **What others than the owner asked for waits for the owner's approval before it is delivered or deployed** (D213, R11.14): a
  rule in code (`internal/approval`), for every project more than one person can work in, this one included. Tested with
  stand-ins and the demo server (`VERIFIED.md`). Not seen: two real people, a real phone, real Discord. Galactus cannot stop
  somebody who pushes to GitHub with their own login there.
- **Each question goes to the person it concerns** (D202): who asked for the work sees it and is notified; what waits
  for others is one folded line, and **Pass on** hands a question over with a word. Tested with stand-ins and demo data, not with two real people.
- **The product is called Raincall and shows photographs of rain frogs** (D209, D210, R9.11), with a landing page at
  `/welcome`. Commands, services and files stay `galactus`. The direction is confirmed: "Keep it" (2027-01-02); `tools/former-look.sh` takes
  look and name back in one commit. Seen only with demo data. Open: new colours if wanted, a trademark and domain search, a
  domain for the landing page. An installed app may keep the old icon until it is added again. The guards against attacks
  and pranks know the product only as Galactus; they were not measured again with the new name.

- **"Go on your own"** (D197): a switch per project, off at first, lets Galactus decide what to improve or add and
  build it, after the work of the users. Works only while ideas start by themselves. Three presets
  (D214): "Build it" from a wish, "Polish it" for what is good already, "Free hand". Tried with a real Claude in
  small test projects until each ended, not yet in a real one.

- **Finished sessions close by themselves** 10 minutes after their check says that everything
  is done (D166), and "Needs you" lists only what Galactus cannot settle. Tested with
  stand-ins and the demo server; not yet seen on the real server.

- **A used-up limit of one model stops only that model** (D182): Opus, Sonnet or Fable on
  Claude, Gemini apart from the Claude and GPT models on Antigravity, a model with its own
  limit on Codex. Automatic ideas start fewer sessions at once on a small plan. Not yet
  seen with a model of a real account at 100 %.
- **Commits of projects with visible AI traces name Galactus** as co-author, not the agent
  (D187). The owner entered the address of its GitHub account on 2026-12-28, and the server
  runs this version; the hook's script works in the real sandbox. Not yet seen: a session of
  a visible project there, and its commit on GitHub.
- **Ideas can wait for other ideas** of their project, and Ask changes, starts and removes
  ideas when told to (D188). Tested with a fake agent; not yet with a real model, nor with a
  pull request merged on the real GitHub.
- **The profile decides how much is tested** (D189): only Production tests thoroughly. Galactus
  remembers what tests ran on which content, the check does not repeat them, one session is asked to
  shorten a suite that takes too long, and unreliable tests are known per machine
  (`galactus tests`). Tested with stand-ins; no real session has worked with it yet.
- **Rules for all projects** are written in the console (Settings > Rules, D184), where a
  repository with more of them can be chosen too. Not yet used by a real session.
- **Programs are operated live on Linux only**, by the owner's choice (D186). On macOS and
  Windows they are on the machine's own screen: view only, and only if its owner allows it.
- **What was seen follows the person** (D185): what is read on the phone is read on the laptop
  too, live. A system notification already on a screen stays there until its matter is settled.
  Not yet tried on real devices.
- **Files of up to 256 MiB** can be attached, in pieces that survive a broken line, and
  `galactus shrink3d` makes heavy 3D models fit for a game (D175). Needs a Linux machine
  with Nix. Not yet tried with a large model the user made.
- **Agents build 3D models with Blender** (`galactus blender`, D198) on a Linux machine with
  Nix; there is nothing to install. Tried on 2026-12-31 with a tank (`VERIFIED.md`). On macOS and
  Windows machines alone there is no Blender: agents build in code then. Pictures are made by
  Codex only, and only where they help; not yet seen on this installation.

## What does not do what was asked for yet

The list with the user's words is in `REQUESTS.md`, "Open".

1. **Antigravity may not work unattended** (Google). A Claude or Codex account does the ideas
   of such a project, looks at its sessions that stopped and finishes them (D167); tried with a
   real Codex account in a test, not yet on this installation.
   [AGENTS-COMPARED.md](AGENTS-COMPARED.md) has every gap of every agent with its reason.

## What was seen working for real

[REAL.md](REAL.md) is the one list, ordered by the damage a failure would do, with a
checklist for the user. It counts where another document is older.

## Security

**No serious hole is known to be open** (2026-12-26). That is what two reviews and
the attacks below say, not a proof.

- **The findings of 2026-12-21** (C1, H1 to H3, M1, M2) were attacked again on the
  current code, in the real sandbox and with stand-ins. All hold. H2 did not for
  Antigravity, whose sessions shared their account's settings; now each has a copy (D165).
- **The second review** read what the first had not: machines and their helper,
  deployments, clusters, backups, logins, users, GitHub, Discord, public services, live
  screens, and secrets in logs. What it found is fixed (D165), the worst being
  that a deployed project could read what is root's on its server. `VERIFIED.md`
  says how each fix was tried, and what was only read.
- **A third look**, by somebody who had not written the fixes, tried them again and read what
  arrived since. It found that a small attached file could take all memory of the server,
  and gaps in the copies for failover, the repository check, imports and uploads. All fixed (D180).
- **The fixes are live** in Galactus itself and in the helpers of all five machines (seen on
  2026-12-26). The servers of a cluster get them with the next look at them, and every
  service restarts once for it; that was seen with virtual servers only.

Still true, and accepted:

- Lending an account hands over its login in effect: a session can read it.
- On a machine without isolation (Windows, and the Mac unless switched on) a job
  can read what the helper can, its key included.
- **`/nix/store` is readable by everybody on a machine.** Jobs of one project can read the
  sources of others that ran there with a Nix environment; services can read what
  is built on their server. Do not share machines between people who must not see each other's code.
- Services of one cluster share a network.
- A WebSocket to a deployed app that is open when somebody loses access ends within an hour.
- The guard reads pictures, PDF files, archives and the default branch of repositories (D176).
  Not videos, HEIC, archives with a password, other branches, packages and web pages. Measured
  with Claude as the judge (`VERIFIED.md`); not yet seen on the real server.
- The internet is open to sessions, private networks are not (D24): the owner decided on
  2026-12-26 to leave it so.
- What somebody writes into a session bounds it until the next person writes (D180). A process the
  agent left running in the background, or an order it keeps in mind, can still act then.
  Who may ship to a project's default branch still updates its deployment by that (D159).

## How it is tested

| Kind of test | What it covers | Command |
|---|---|---|
| Unit tests with fakes | every package; core interfaces faked per package; no network, root or agent CLI needed | `nix develop -c go test ./...` |
| Same, in the Nix build sandbox | `go vet` and `go test` without network, bubblewrap or `$HOME`; tests skip what needs those | `nix build .#checks.x86_64-linux.go-test` (and `go-vet`) |
| Real tools on Linux | bubblewrap sandboxes and cgroup caps (`internal/sandbox`, inside a delegated systemd scope, not a system service); rootless podman, native jobs, live limits and pause (`internal/node/runner`); Nix devShells; git and a fake GitHub over smart HTTP (`internal/project`, `internal/e2e`); the real `ssh` client against an in-process SSH server and real restic against a local repository (`internal/deploy`) | part of `go test` where the tools are on PATH (the dev shell has them) |
| Real CLI binaries against mock APIs | Claude Code 2.1.347: full turns, tools, streaming, background tasks, sub-agents, compaction, interrupt, resume, Stop hook, behind the egress proxy. Antigravity 1.5.29: tool turn, Stop hook, resume, limit, SIGINT. Codex 0.177.4 and Gemini CLI 0.47.0 only logged out or with made-up keys (error paths and proxy use, no turn) | `go test -tags realcli ./internal/session/`; `GALACTUS_AGY_BIN=... GALACTUS_AGY_GEMINI_URL=... go test ./internal/agent/` |
| Fake agent CLI | process handling, queue, interrupt, limits, handoff, attach, memory hook end to end | `internal/agent/fakecli`, used by `internal/session` and `internal/e2e` |
| NixOS VM tests | `vm-sandbox-probe` passed: the hardened unit with bubblewrap, cgroups, the nix daemon, outbound SSH, Caddy with SSE, WebSockets and on-demand preview certificates, and a node with rootless podman. `vm-galactus` (the real galactusd behind Caddy) has not passed yet: its build stops before the test (`galactus-sandbox-tests`: no `sandbox.test` to install). `cluster` (three servers, one of which dies, and a second cluster beside them): see "Clusters: what was run". `failover` (servers that take over from each other while Galactus is away): see "Failover between servers (D163)". `vm-backup`: see "Backups in the console: what was run". `caddyfile` checks the generated Caddyfile | `nix build -L .#checks.x86_64-linux.<name>` |
| Web UI | JavaScript library tests with `node:test`; Go tests of the UI server (content types, caching, CSP compliance of every file) and of the demo server. No browser test is committed | `nix shell nixpkgs#nodejs -c node --test internal/web/test/*.test.mjs`; `nix develop -c go test ./internal/web/...` |

Run the tests of the packages a change touches, not all of them. On a machine set `TMPDIR=/tmp
CGO_ENABLED=0`: the job's own temporary directory is too long for unix sockets. On the Mac four
tests of `internal/project` fail (seen 2026-12-28; its paths contain a space). `internal/session`
takes about ten minutes; split it with `-run '^Test[A-H]'` and so on.

Tests that need bubblewrap fail in the containers of the machines ("Can't set
hostname"): about 20 in `internal/sandbox`, `internal/session` and `internal/e2e`.
They have to run in a session on the server (how: `VERIFIED.md`) or with KVM. That is a gap: nothing
runs them on every change.

## Backlog

What nobody asked for in these words, in this order:

1. Run the tests that need bubblewrap, and `vm-galactus` with the real binary, on
   every change.
2. Bulk import of repositories.
3. Self-update from a binary cache, so that the server only downloads.
5. A project's default model; removing work branches from GitHub once they are in
   `main`; the lint findings in `.golangci.yml`'s report.
6. Several copies of a service; building deployments on a machine.
