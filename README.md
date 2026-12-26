# Galactus

Galactus is a self-hosted control plane for coding agents. It runs Claude
Code, Codex and Antigravity CLI unmodified and in the background on one small
server, keeps each project's memory in its repository, and lets the agents
borrow compute from your own machines (Linux, macOS, Windows) that join as
nodes. You steer it from a web app on any device or from Discord: write
ideas, answer the agents' queued questions, try the deployed applications, merge pull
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
 | galactus-node | galactus-node | galactus-node |  your clusters:
 | Linux         | macOS         | Windows       |  NixOS servers
 | rootless      | native        | native        |  with services,
 | containers    |               |               |  restic backups
 +---------------+---------------+---------------+
```

## What works today, and what does not yet

Galactus runs on a real server and builds itself there every day.
`docs/STATUS.md` says where it stands and what is missing;
`docs/REQUIREMENTS.md` says for every requirement what is built, tested with
stand-ins and seen for real; `docs/VERIFIED.md` says how it was tried.

Implemented and tested:

- Sessions: an agent CLI in a bubblewrap sandbox with CPU and memory caps,
  message queue, interrupt, attach in a web terminal, questions to an inbox,
  end-of-turn check of the memory files, usage limits with automatic
  continuation, handoff to another account. In daily use with real Claude
  subscriptions.
- Account pool: choice of account by what is really left (plan size times free
  share), limits and their reset times.
- Projects: bare repository per project, one clone and branch per session,
  delivery to the default branch or as a pull request through galactusd (the token never enters a session),
  global defaults repository.
- Linux nodes: enrolment, capability probe, jobs in rootless podman or
  natively, live core and memory limits, pause, incremental workspace sync,
  Nix devShells, detached jobs, screenshots.
- Artifacts for download.
- Deployments to clusters of NixOS servers, which follow the default branch by
  themselves: SSH keys held by the control
  plane, pinned host keys, placement by memory, builds on the servers, health
  checks with return to the version before, moving services off a dead server,
  rollback, restic backups and restore, audit log. Tested with the real ssh
  client and restic, and on virtual machines.
- Web UI (PWA, push notifications) and the NixOS modules for the server and
  for Linux nodes.

Experimental, untested, or missing:

- **Codex and Antigravity** have done delegated tasks with real
  subscriptions, but no long sessions; a real usage limit was not seen yet.
- **Windows tools** (`scoopfile.json`) were never tried on a real machine; the
  helper itself runs there and takes jobs.
- **The Windows VM** on Linux nodes is experimental: the host side (QEMU,
  limits) was run, the guest side never, and it is driven by hand with
  `galactus-winvm`, not by the helper or the UI.
- **The Discord bot** was tested against a fake Discord API only.
- The sandbox's egress allowlist is off by default and experimental.
- Programs with a window can be watched and operated live on Linux only. On
  macOS and Windows there is just the machine's own screen, without input.
- Not built: building deployments on a node.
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
agent CLIs, bubblewrap, and poppler and libarchive (with which attached files are
checked) on its PATH. To add this machine as a node, create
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
OS, clusters and backups: [docs/deploy.md](docs/deploy.md).
**Day-to-day use:** [docs/USER-GUIDE.md](docs/USER-GUIDE.md).

## Documentation

| Document | What it is |
|---|---|
| [docs/USER-GUIDE.md](docs/USER-GUIDE.md) | how to use Galactus, task by task |
| [docs/deploy.md](docs/deploy.md) | installing and operating the server and nodes |
| [docs/cluster.md](docs/cluster.md) | clusters: servers that share the services of all projects; `galactus.json`, deploying, backups |
| [docs/discord-setup.md](docs/discord-setup.md) | the Discord bot |
| [docs/API.md](docs/API.md) | HTTP API between server and web UI |
| [docs/IDEA.md](docs/IDEA.md), [docs/REQUIREMENTS.md](docs/REQUIREMENTS.md), [docs/DECISIONS.md](docs/DECISIONS.md) | why and what |
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) | how it is built |
| [docs/STATUS.md](docs/STATUS.md) | where it stands, what is missing, what is next |
| [docs/REQUESTS.md](docs/REQUESTS.md) | what the owner asked for, and what is open |
| [docs/VERIFIED.md](docs/VERIFIED.md) | what was tried for each feature, and how |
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
| `nix/` | packages, NixOS modules (`module.nix`, `node-module.nix`, `cluster-machine.nix`), VM tests |
| `deploy/` | example server configuration (its own flake) |
| `docs/` | documentation |

## Licence

MIT. See `LICENSE`. The Linux node helper carries unchanged builds of bubblewrap
(LGPL-2.0-or-later) and pasta (GPL-2.0-or-later) as separate programs; see
`internal/node/tools/README.md`.
