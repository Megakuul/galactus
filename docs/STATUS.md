# Galactus: status

What is true now; last updated 2026-12-26. Keep this file short: what was tried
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

- **Finished sessions close by themselves** 10 minutes after their check says that everything
  is done (D166), and "Needs you" lists only what Galactus cannot settle. Tested with
  stand-ins and the demo server; not yet seen on the real server.

- **Files of up to 256 MiB** can be attached, in pieces that survive a broken line, and
  `galactus shrink3d` makes heavy 3D models fit for a game (D175). Needs a Linux machine
  with Nix. Not yet tried with a model from Tripo's website.

- **3D models from a picture** (`galactus make3d`) work with the owner's Tripo account, a paid
  plan: seen 2026-12-26 with one picture, not yet with several views.
- **In progress: more of Tripo** (parts, skeletons, movements; `REQUESTS.md`, "more of
  Tripo"). Nothing of it is built. Tripo hides those tools from a login without
  `asset:edit`; Galactus asks for that since 2026-12-26 (D177), and the owner has to log in
  again. Next: read the tools with `galactus make3d --tools` (free), then try each step
  once: split a tank so that its turret turns, a skeleton and a walk for a character. Build
  only what comes out well, behind the limit and the orders of `model3d`. The trial tank is a
  model of the account already; the same order fetches it for six days.

## What does not do what was asked for yet

The list with the user's words is in `REQUESTS.md`, "Open".

1. **The live screen works fully on Linux only (R9.3, D161).** Programs on macOS and
   Windows are on the machine's own screen: view only, and only if its owner allows it.
2. **Rules for all projects (R5.1)** can only be set in the server's
   configuration and are not set there. An agent checks work before delivery (D134); a command of yours that must pass cannot be set.
3. **A limit of one model closes the whole account (R2.12)**, and automatic ideas
   expect the same use per session on every plan (R2.6).
4. **Antigravity may not work unattended** (Google). A Claude or Codex account does the ideas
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
  and gaps in the copies for failover, the repository check, imports and uploads. All fixed (D178).
- **The fixes reach** the servers of a cluster with the next look at them, once Galactus
  itself runs this version; every service restarts once for it. Machines need the new helper.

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
- What somebody writes into a session bounds it until the next person writes (D178). A process the
  agent left running in the background, or an order it keeps in mind, can still act then.
  Who may ship to a project's default branch still updates its deployment by that (D159).

## How it is tested

| Kind of test | What it covers | Command |
|---|---|---|
| Unit tests with fakes | every package; core interfaces faked per package; no network, root or agent CLI needed | `nix develop -c go test ./...` |
| Same, in the Nix build sandbox | `go vet` and `go test` without network, bubblewrap or `$HOME`; tests skip what needs those | `nix build .#checks.x86_64-linux.go-test` (and `go-vet`) |
| Real tools on Linux | bubblewrap sandboxes and cgroup caps (`internal/sandbox`, inside a delegated systemd scope, not a system service); rootless podman, native jobs, live limits and pause (`internal/node/runner`); Nix devShells; git and a fake GitHub over smart HTTP (`internal/project`, `internal/e2e`); the real `ssh` client against an in-process SSH server and real restic against a local repository (`internal/deploy`); QEMU/KVM, swtpm and the config drive (`internal/winvm`) | part of `go test` where the tools are on PATH (the dev shell has them) |
| Real CLI binaries against mock APIs | Claude Code 2.1.347: full turns, tools, streaming, background tasks, sub-agents, compaction, interrupt, resume, Stop hook, behind the egress proxy. Antigravity 1.5.29: tool turn, Stop hook, resume, limit, SIGINT. Codex 0.177.4 and Gemini CLI 0.47.0 only logged out or with made-up keys (error paths and proxy use, no turn) | `go test -tags realcli ./internal/session/`; `GALACTUS_AGY_BIN=... GALACTUS_AGY_GEMINI_URL=... go test ./internal/agent/` |
| Fake agent CLI | process handling, queue, interrupt, limits, handoff, attach, memory hook end to end | `internal/agent/fakecli`, used by `internal/session` and `internal/e2e` |
| NixOS VM tests | `vm-sandbox-probe` passed: the hardened unit with bubblewrap, cgroups, the nix daemon, outbound SSH, Caddy with SSE, WebSockets and on-demand preview certificates, and a node with rootless podman. `vm-galactus` (the real galactusd behind Caddy) has not passed yet: its build stops before the test (`galactus-sandbox-tests`: no `sandbox.test` to install). `cluster` (three servers, one of which dies, and a second cluster beside them): see "Clusters: what was run". `failover` (servers that take over from each other while Galactus is away): see "Failover between servers (D163)". `vm-backup`: see "Backups in the console: what was run". `caddyfile` checks the generated Caddyfile | `nix build -L .#checks.x86_64-linux.<name>` |
| Web UI | JavaScript library tests with `node:test`; Go tests of the UI server (content types, caching, CSP compliance of every file) and of the demo server. No browser test is committed | `nix shell nixpkgs#nodejs -c node --test internal/web/test/*.test.mjs`; `nix develop -c go test ./internal/web/...` |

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
6. A signed Windows program and MSI. What it takes is a question to the owner since
   2026-12-26; unsigned, Windows warns before the first start. The MSI is built and
   tried on a throwaway Windows by every release of the helper (`node-release.yml`,
   `TestMSI`); the console offers it as soon as a release
   carries one (`internal/api/msi.go`).
7. Several copies of a service; building deployments on a machine.
