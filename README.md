# Galactus

Galactus is a self-hosted control plane for coding agents. It runs Claude
Code, Codex and Antigravity CLI unmodified and in the background on one small
server, keeps each project's memory in its repository, and lets the agents
borrow compute from your own machines (Linux, macOS, Windows) that join as
nodes. You steer it from a web app on any device or from Discord: write
ideas, answer the agents' queued questions, try previews, merge pull
requests, and let agents deploy to NixOS servers with automatic revert and
backups.

```
   you: browser / phone (PWA) / Discord
                 |
                 | HTTPS (Caddy)
 +---------------v--------------------------------------------+
 | galactusd, the control plane (4 vCPU / 8 GB VPS, NixOS)    |
 |   web UI + API, inbox, account pool, projects (git/GitHub) |
 |   one bubblewrap sandbox per session:                      |
 |     [agent CLI] + working tree + `galactus` CLI            |
 +------^---------------------------------------------|-------+
        | outbound WebSocket, mutual TLS              | SSH
 +------+--------+---------------+--------------+     v
 | galactus-node | galactus-node | galactus-node |  NixOS deployment
 | Linux         | macOS         | Windows       |  targets (test /
 | rootless      | native        | native        |  production),
 | containers    |               |               |  restic backups
 +---------------+---------------+---------------+
```

## What works today, and what does not yet

Galactus has not been installed on a real server yet, and no agent has done
real work through it. Everything below "works" in the sense that it is
implemented and passes tests in this repository, on Linux. `docs/STATUS.md`
says how each part was tested; `docs/REQUIREMENTS.md` gives the state of
every requirement.

Implemented and tested:

- Sessions: an agent CLI in a bubblewrap sandbox with CPU and memory caps,
  message queue, interrupt, attach in a web terminal, questions to an inbox,
  end-of-turn check of the memory files, usage limits with automatic
  continuation, handoff to another account. Tested with a fake CLI, and
  with the real Claude Code and Antigravity binaries against mock model
  APIs.
- Account pool: choice of account by remaining usage, limits and their
  reset times.
- Projects: bare repository per project, one clone and branch per session,
  pull requests through galactusd (the token never enters a session),
  global defaults repository. Tested against a fake GitHub.
- Linux nodes: enrolment, capability probe, jobs in rootless podman or
  natively, live core and memory limits, pause, incremental workspace sync,
  Nix devShells, detached jobs, previews, screenshots.
- Previews on their own subdomains behind your login; artifacts for
  download.
- Deployments to NixOS targets: SSH keys held by the control plane, pinned
  host keys, build on the target, guarded activation with automatic revert,
  rollback, brokered commands, restic backups and restore, audit log.
  Tested with the real ssh client and restic; a two-machine NixOS VM test
  exists.
- Web UI (PWA, push notifications) and the NixOS modules for the server and
  for Linux nodes.

Experimental, untested, or missing:

- **No agent CLI has completed a turn with a real subscription.** Logins
  through the web terminal, real usage limits and real usage numbers are
  unverified. Codex and Gemini CLI have not run a successful turn at all,
  even against a mock.
- **macOS and Windows helpers cross-compile but have never run** on a real
  machine; neither has the Windows toolchain support (Scoop).
- **The Windows VM** on Linux nodes is experimental: the host side (QEMU,
  limits) was run, the guest side never, and it is driven by hand with
  `galactus-winvm`, not by the helper or the UI.
- **The Discord bot** was tested against a fake Discord API only.
- **Not safe to expose yet.** The security review of 2026-12-21
  (`docs/security-review.md`) found a probable sandbox escape and three
  high-severity issues; fix them before a public installation with real
  credentials.
- The full stack together: galactusd was rewired into `internal/app` on
  2026-12-21 and starts (checked locally), but the full-stack VM test
  (`vm-galactus`) and the end-to-end tests have not been recorded passing.
- The sandbox's egress allowlist is off by default and experimental.
- Not built: live screen streaming with input, a secrets store for
  projects, building deployments on a node, an MCP server for agents.
- No measurement of how many sessions fit on 4 vCPU / 8 GB.

## Quick start (local, for trying it)

Everything comes from the flake. On NixOS (or any machine with Nix and
flakes):

```sh
git clone <this repository> galactus && cd galactus
nix develop            # Go, git, bubblewrap, podman, ssh, restic, the agent CLIs
```

**The web UI alone**, against a fake API with canned projects, sessions,
nodes and deployments and simulated live activity:

```sh
nix develop -c go run ./internal/web/devserver -demo    # no login
nix develop -c go run ./internal/web/devserver          # with the passkey flow (any passkey is accepted)
# open http://127.0.0.1:8080
```

**The real control plane** with a throwaway configuration. Nothing here
talks to GitHub; projects stay local:

```sh
tmp=$(mktemp -d)
nix develop -c go build -o "$tmp/bin/" ./cmd/galactusd ./cmd/galactus ./cmd/galactus-node
cat > "$tmp/galactus.json" <<EOF
{
  "data_dir": "$tmp/data",
  "listen": "127.0.0.1:8420",
  "node_listen": "127.0.0.1:8421",
  "public_url": "http://localhost:8420",
  "node_url": "https://localhost:8421",
  "galactus_bin": "$tmp/bin/galactus"
}
EOF
nix develop -c "$tmp/bin/galactusd" -config "$tmp/galactus.json"
```

galactusd logs a one-time **setup token** on its first start; open
<http://localhost:8420>, paste it and register a passkey (browsers allow
passkeys on `localhost` without HTTPS). It warns that `public_url` is not
HTTPS; that is expected here. Running it inside `nix develop` puts the
agent CLIs and bubblewrap on its PATH. To add this machine as a node, create
a token under **Fleet > Add a node** and run:

```sh
"$tmp/bin/galactus-node" enrol --url https://localhost:8421 --token <token> --state-dir "$tmp/node"
"$tmp/bin/galactus-node" run --state-dir "$tmp/node"
```

`galactusd -check-config -config "$tmp/galactus.json"` prints what is
missing or risky in a configuration without starting anything. If
`cmd/galactusd` does not build, the tree is mid-change; see
`docs/STATUS.md`.

**A real installation** on a VPS, with Caddy, ACME, secrets, nodes on every
OS, deployment targets and backups: [docs/deploy.md](docs/deploy.md).
**Day-to-day use:** [docs/USER-GUIDE.md](docs/USER-GUIDE.md).

## Documentation

| Document | What it is |
|---|---|
| [docs/USER-GUIDE.md](docs/USER-GUIDE.md) | how to use Galactus, task by task |
| [docs/deploy.md](docs/deploy.md) | installing and operating the server and nodes |
| [docs/cluster.md](docs/cluster.md) | the production cluster: a few servers that share the services of all projects |
| [docs/deployments.md](docs/deployments.md) | deployment targets, `galactus.json`, revert, backups |
| [docs/discord-setup.md](docs/discord-setup.md) | the Discord bot |
| [docs/API.md](docs/API.md) | HTTP API between server and web UI |
| [docs/IDEA.md](docs/IDEA.md), [docs/REQUIREMENTS.md](docs/REQUIREMENTS.md), [docs/DECISIONS.md](docs/DECISIONS.md) | why and what |
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) | how it is built |
| [docs/STATUS.md](docs/STATUS.md) | what is verified, what is not, what is next |
| [docs/CONTRIBUTING.md](docs/CONTRIBUTING.md) | rules and test commands |
| [docs/spikes/](docs/spikes/) | research behind the decisions: agent CLIs, sandbox, previews, Firecracker, Windows VM |

## Repository layout

| Path | Content |
|---|---|
| `cmd/galactusd` | control plane |
| `cmd/galactus` | CLI agents use inside sessions |
| `cmd/galactus-node` | node helper |
| `cmd/galactus-winvm` | manual driver for the experimental Windows VM |
| `internal/app` | wiring of the control plane |
| `internal/core`, `internal/proto`, `internal/config` | contracts: domain interfaces, node protocol, configuration |
| `internal/*` | one package per component, see `docs/ARCHITECTURE.md` |
| `internal/web/ui` | the web UI (plain JavaScript modules, no build step); `internal/web/devserver` its demo server |
| `internal/e2e` | end-to-end tests |
| `nix/` | packages, NixOS modules (`module.nix`, `node-module.nix`, `deploy-target.nix`), VM tests |
| `deploy/` | example server configuration (its own flake) |
| `docs/` | documentation |

## Licence

MIT. See `LICENSE`. The Linux node helper carries unchanged builds of bubblewrap
(LGPL-2.0-or-later) and pasta (GPL-2.0-or-later) as separate programs; see
`internal/node/tools/README.md`.
