# Deploying Galactus

Everything is built and deployed with Nix. This guide is a complete first
installation, in order, followed by day-two operations (backups, restore,
updates, rollback).

| Flake output | What it is |
|---|---|
| `packages.<system>.galactusd` (default on Linux) | control plane |
| `packages.<system>.galactus` | CLI agents use inside sandboxes |
| `packages.<system>.galactus-node` (default on macOS) | node helper |
| `packages.<system>.galactus-node-{windows,darwin,linux}-{amd64,arm64}` | cross-built node helpers |
| `nixosModules.galactus` | `services.galactus`, see `nix/module.nix` |
| `nixosModules.galactus-node` | `services.galactus-node`, see `nix/node-module.nix` |
| `nixosModules.cluster-base` | `services.galactus-cluster-machine` for your own NixOS server in a cluster, see `docs/cluster.md` |
| `nixosModules.fleet-machine`, `cluster-machine` | complete minimal systems for nodes and for servers of a cluster, see `docs/machines.md` |
| `packages.<system>.install-fleet-machine`, `install-cluster-machine` | install such a machine over SSH |
| `deploy/` | example server configuration (its own flake) |

**What was verified and what was not.** A real server has run Galactus since
2026-12-22 and updates itself. Steps marked **(not run)** were not tried by
following this guide word for word; what was seen working for real is in
[REAL.md](REAL.md).

Throughout, `galactus.example.org` is the UI host and `preview.example.org`
the preview domain. Replace both with your own names.

## Contents

1. [DNS](#1-dns)
2. [Configure and install the server](#2-configure-and-install-the-server)
3. [Secrets](#3-secrets)
4. [First login](#4-first-login)
5. [Model accounts](#5-model-accounts)
6. [Nodes](#6-nodes)
7. [Clusters](#7-clusters)
8. [Backups and restoring the control plane](#8-backups-and-restoring-the-control-plane)
9. [Updating and rolling back](#9-updating-and-rolling-back)
10. [Troubleshooting](#10-troubleshooting)
11. [For maintainers](#11-for-maintainers)

## Requirements

- A VPS with 4 vCPU and 8 GB RAM (x86_64 or aarch64) and 40 GB of disk or
  more, booted into any Linux rescue system you can reach as root over SSH.
  nixos-anywhere replaces whatever is on the disk.
- A domain where you can create DNS records.
- A machine with Nix and flakes for running the installation. `nix develop`
  in this repository provides `nixos-anywhere` and `nixos-rebuild`.
- These ports open in the provider's firewall. NixOS opens them on the host.

| Port | Use |
|---|---|
| 22/tcp | SSH (your updates) |
| 80/tcp | ACME HTTP challenge, redirect to HTTPS |
| 443/tcp, 443/udp | web UI, API and previews (HTTP/1.1, HTTP/2, HTTP/3) |
| 8421/tcp | nodes; mutual TLS terminated by galactusd itself, never proxied |

Outbound, the server needs HTTPS (GitHub, the model providers, the backup
storage) and SSH to the servers of your clusters.

## 1. DNS

Create these records **before** the first boot. Caddy requests the UI
certificate as soon as it starts.

| Name | Type | Value |
|---|---|---|
| `galactus.example.org` | A | server IPv4 |
| `galactus.example.org` | AAAA | server IPv6 (only if the server has one) |
| `*.preview.example.org` | A | server IPv4 |
| `*.preview.example.org` | AAAA | server IPv6 (only if the server has one) |

The wildcard record is all that previews need. Each preview is served at
`<id>.preview.example.org`, and Caddy obtains a certificate for each such
name the first time a browser opens it (on-demand TLS with the ordinary
HTTP/TLS-ALPN challenge). It needs no DNS provider API key and no wildcard
certificate. Before it requests a certificate, Caddy asks galactusd
(`GET /internal/tls-check?domain=<host>` on the loopback listener), and
galactusd approves only the names of previews that exist. That is the only
thing that limits how many certificates can be requested: the Caddy version
in nixpkgs (2.11) no longer supports the `interval`/`burst` rate limits.
Let's Encrypt allows 50 certificates per registered domain per week, and
the UI host counts toward that limit too. A separate registrable domain for
previews (for example `example-preview.net`) keeps the two apart.

Rules for the preview domain (the module enforces them):

- It is neither the UI host nor a parent or subdomain of it. A sibling like
  `preview.example.org` next to `galactus.example.org` works, and so does a
  separate domain. A separate registrable domain gives the strongest
  isolation: a previewed page cannot even set cookies for the UI's parent
  domain. The UI's session cookie is a `__Host-` cookie, so with a sibling
  domain no preview can overwrite it either.
- UI and previews are separate origins. Every preview host gets its own
  host-only cookie (docs/API.md, "Previews"), and the wildcard site never
  matches the UI host.
- Optional: a CAA record `example.org. CAA 0 issue "letsencrypt.org"` (plus
  `"sectigo.com"` for Caddy's ZeroSSL fallback) restricts who can issue
  certificates for the domain.

Check the records from your workstation:

```sh
dig +short galactus.example.org A
dig +short anything.preview.example.org A      # any label must resolve
```

**nginx instead of Caddy.** nginx cannot get certificates on demand. With
`reverseProxy = "nginx"` previews need a **wildcard certificate** for
`*.preview.example.org`, set with
`services.galactus.nginx.previewCertificateFile` and
`previewCertificateKeyFile`. ACME issues wildcards only through the DNS-01
challenge, which needs your DNS provider's API credentials on the server
(for example `security.acme.certs."preview.example.org" = { domain =
"*.preview.example.org"; dnsProvider = "..."; environmentFile = "..."; group
= "nginx"; }` and the paths under `/var/lib/acme/preview.example.org/`).
You can also buy a wildcard certificate. Caddy is the documented and tested
path; the nginx variant has only been evaluated. **(not run)**

## 2. Configure and install the server

### Configure

Copy `deploy/` into a repository of its own (or use it in place) and change
`inputs.galactus.url` in `deploy/flake.nix` to `github:megakuul/galactus`
if it is not inside this repository. Then replace every `REPLACE-ME`:

- `deploy/disk-config.nix`: the disk device (`lsblk` in the rescue system;
  `/dev/sda` on Hetzner Cloud, `/dev/vda` on most others).
- `deploy/configuration.nix`:
  - `nixpkgs.hostPlatform` for ARM servers;
  - `services.galactus.domain`, `previewDomain` (or `null` to run without
    previews), `acmeEmail`;
  - `github.owner`, `git.name`/`email`;
  - Discord IDs if you use the bot (see `docs/discord-setup.md`);
  - the backup repositories (section 8; you can leave them `null` for now);
  - your SSH public key, and static IPv6 if your provider does not hand it
    out by DHCP/RA.

The agent CLIs `claude-code` and `antigravity-cli` (`agy`) are unfree. The
example allows exactly these two through `nixpkgs.config.allowUnfreePredicate`.
The default agents are `claude`, `codex` and `antigravity`. Gemini CLI still
works for paid API/Workspace tiers but is no longer a default: add `gemini =
pkgs.gemini-cli;` to `services.galactus.agents` and uncomment the
`problems.handlers` line next to the unfree predicate.

Check that it evaluates. This builds nothing:

```sh
cd deploy
nix eval .#nixosConfigurations.galactus.config.system.build.toplevel.drvPath
```

### What the module sets up

- galactusd as the system user `galactus`, with all state in
  `/var/lib/galactus` (mode 0700). It listens on `127.0.0.1:8420` behind the
  proxy and on `:8421` for nodes. The unit is `Type=notify`: it becomes
  active only once both listeners are up. Before each start it runs
  `galactusd -check-config`, which refuses a broken configuration (for
  example a missing secret file) with an explanation in the journal.
- Caddy with two sites. `galactus.example.org` is the UI; `/internal/` is
  closed there with a 404 because galactusd's loopback-only API lives under
  it. `*.preview.example.org` serves the previews with on-demand
  certificates. Both proxy to the same listener, and galactusd routes by the
  Host header. Both are unbuffered (Server-Sent Events), keep WebSockets open
  without idle timeout, and pass `X-Forwarded-For` with the client appended
  last, which galactusd trusts (`trustProxy`, default on with a proxy).
- Caddy's admin API is moved off TCP `localhost:2019`, where by default
  anything on the host could reconfigure the proxy without authentication.
  It is a unix socket, `/run/caddy/admin.sock`, mode 0600 in a 0700
  directory, so only the caddy user and root can open it. `systemctl
  reload caddy` (what NixOS does when the configuration changes) still
  works through it, which keeps open terminals and SSE streams alive.
- The service PATH, which is also the PATH inside session sandboxes
  (`GALACTUS_SANDBOX_PATH`): git, coreutils, gnused, gnugrep, findutils,
  ripgrep, curl, jq, bash, nix, openssh, restic, the `galactus` CLI, the
  agent CLIs, and `services.galactus.agentPackages` (default: gawk,
  diffutils, patch, archivers, file, which, less, tree, procps, make, fd,
  python3, sqlite, openssl).
- The sandbox network, `services.galactus.sandbox.egress`
  (`GALACTUS_SANDBOX_EGRESS`):
  - `open` (default): each session has its own network namespace and
    reaches public destinations through a user-mode network stack (pasta
    or slirp4netns, on galactusd's PATH, via `/dev/net/tun`). The host's
    loopback (galactusd's listener, anything else bound to 127.0.0.1) and
    private and link-local addresses are out of reach.
  - `allowlist`: as `open`, but only the hosts of the outbound allowlist
    plus `sandbox.egressAllow` are reachable, through a local proxy.
  - In both, the addresses behind `publicUrl` and `nodeUrl` are closed too, and port 25
    to every server. Behind a shared proxy such as Cloudflare's those addresses also
    belong to other sites, which sessions then cannot reach.
  - `shared`: **insecure opt-out for development.** Sessions share the
    host's network and reach every loopback service on the control plane,
    including galactusd's listener, where they can forge
    `X-Forwarded-For`.

  **(not run with galactusd; the modes are implemented in internal/session
  and internal/sandbox)**
- The nix daemon is **not** available in sandboxes by default
  (`sandbox.nixDaemon = false`, `GALACTUS_SANDBOX_NIX=off`). Builds requested
  over its socket would run outside the session's CPU and memory limits,
  fixed-output fetches would bypass the allowlist, and the whole store
  would be readable. Heavy work and project toolchains belong on nodes
  (R6.3). If you turn it on, keep the daemon limits of the example
  configuration (`max-jobs`, `cores`, `MemoryMax` on `nix-daemon.service`).
- `galactus-disks.service` and its timer, which take the disks nobody uses; see
  "Further disks" below.
- Hardening that keeps bubblewrap, cgroup delegation, `/dev/net/tun` and
  outbound SSH working, and denies link-local addresses (the cloud
  metadata service at 169.254.169.254) to galactusd and every session
  (`IPAddressDeny`). `nix/module.nix` explains each setting.

### Further disks

Every five minutes, and before galactusd starts, `galactus-disks.service` looks
at the server's disks and takes those that are free:

- a blank disk (no signature, and zeros in its first 16 MiB) gets an ext4 file
  system,
- a disk with an ext4 or xfs file system that has no file in it, as providers
  deliver volumes, is used as it is.

Each is mounted at `/var/lib/galactus-disks/<UUID>`. Repositories, sessions,
working trees, artifacts and the caches of projects are spread over them, and
when one gets short Galactus moves files to another by itself while the sessions
go on (D191). Attachments, job logs and deployment sources move when it starts (D196). Only the system, the database and deployment logs stay on the
main disk. When you enlarge a disk at the provider, its new space is used within
five minutes, without a restart or a command. That holds for the main disk too,
if its partition is the last one and holds ext4 or xfs directly. Disks with LVM,
encryption or btrfs do not grow by themselves (D194). A disk with
partitions, files or data of an unknown format, a removable one, and the disk
of another Galactus installation are left as they are. **Fleet > This server** says why, and shows a command
that empties the disk if you want it used.

```nix
services.galactus.storage.ignoreDisks = [ "/dev/disk/by-id/scsi-0HC_Volume_12345678" ];
services.galactus.storage.useAllDisks = false;   # only the main disk
```

The warning about a full disk, and the level below which nothing new starts
(Settings > Cleanup), go by the disk with `/var/lib/galactus`: the database is
there. A further disk with less than 4 GB free gets no new sessions.

The server's own Nix store is cleaned by galactusd through the Nix daemon, so its user must be in
`nix.settings.allowed-users` (the default `*` is fine). Limits for the journal, crash dumps and
access logs are defaults of the module: what your configuration sets wins (D208).

A blank disk you attach for something else is taken too, so list it in
`ignoreDisks` first. Before you detach a disk for good or set
`useAllDisks = false`, move what is on it to another one: **Fleet > This server**
lists every project on each disk with **Move all of it to**. A disk that fails takes the
repositories, sessions and artifacts on it along. What was pushed to GitHub is
there, the rest is in the state backup, which covers the further disks too
(without the caches). While that backup reads, nothing is moved to the main disk,
so that it misses nothing.

### First install

From your workstation, with the rescue system booted:

```sh
cd deploy
nix run github:nix-community/nixos-anywhere -- --flake .#galactus --target-host root@<server-ip>
# or, inside `nix develop` of this repository:
nixos-anywhere --flake .#galactus --target-host root@<server-ip>
```

If your workstation is not the server's architecture (for example an Apple
Silicon Mac deploying to x86_64), add `--build-on remote`. **(not run)**

The server reboots into NixOS. Until the secrets of the next section exist,
`galactus.service` does not start: its `-check-config` step reports the
missing `github-token` file in `journalctl -u galactus`, and systemd retries
every few seconds. That is expected. Create the secrets next.

## 3. Secrets

Secrets are files on the server, never in the repository or the Nix store.
The module only takes their paths, so sops-nix or agenix work as well: point
the `*File` options at `config.sops.secrets.<name>.path` or
`config.age.secrets.<name>.path`, with owner/group `galactus` for
galactusd's secrets and `root` for the state backup's.

Without either, create them once by hand. The example configuration creates
`/var/lib/secrets/galactus` as `root:galactus 0750` (read by galactusd) and
`/var/lib/secrets/galactus-state` as `root:root 0700` (read by the state
backup, which runs as root). Each `install` below reads the value from
standard input: paste it, press Enter, then Ctrl-D. Nothing ends up in your
shell history.

```sh
ssh root@galactus.example.org
cd /var/lib/secrets/galactus
install -m 0440 -o root -g galactus /dev/stdin github-token                  # unless a GitHub App is used
install -m 0440 -o root -g galactus /dev/stdin discord-token                 # only with the bot
install -m 0440 -o root -g galactus /dev/stdin backup-test-password          # with backup.test
install -m 0440 -o root -g galactus /dev/stdin backup-test-env               # with backup.test
install -m 0440 -o root -g galactus /dev/stdin backup-production-password    # with backup.production
install -m 0440 -o root -g galactus /dev/stdin backup-production-env         # with backup.production
install -m 0400 -o root -g root /dev/stdin /var/lib/secrets/galactus-state/password
install -m 0400 -o root -g root /dev/stdin /var/lib/secrets/galactus-state/env
systemctl restart galactus
```

Generate repository passwords with `openssl rand -base64 32`, and keep a
copy outside the server (a password manager): without the password, a
restic repository cannot be read.

| File | Read by | Contents |
|---|---|---|
| `github-token` | galactusd only, never sessions | fine-grained GitHub token, below |
| `discord-token` | galactusd | Discord bot token (also set `discord.tokenFile`) |
| `backup-production-password` | galactusd, sent to the servers of the clusters | restic password of that repository |
| `backup-production-env` | galactusd, sent to the servers of the clusters | `KEY=VALUE` lines, e.g. `AWS_ACCESS_KEY_ID=...` and `AWS_SECRET_ACCESS_KEY=...` |
| `galactus-state/password`, `galactus-state/env` | root (restic timer) | the same for the control plane's own state backup |

Agent subscription logins and deploy SSH keys are not files you create.
They are made in the web UI and stored under `/var/lib/galactus`.

### The GitHub token

Create a **fine-grained personal access token** at
<https://github.com/settings/personal-access-tokens/new>:

- **Resource owner:** the user or organisation set as `github.owner`. An
  organisation must allow fine-grained tokens, and may have to approve the
  request.
- **Expiration:** as long as you are comfortable with. galactusd reads the
  file each time it uses the token, so rotating means replacing the file.
- **Repository access: All repositories.** Galactus creates new
  repositories, and a token limited to selected repositories cannot reach
  repositories created after it.
- **Repository permissions:**

| Permission | Access | Why |
|---|---|---|
| Metadata | Read | mandatory for every token |
| Administration | Read and write | create the private project repositories |
| Contents | Read and write | clone, fetch and push work branches |
| Pull requests | Read and write | open, update and list pull requests |
| Workflows | Read and write | *only* if agents may change `.github/workflows/*`; otherwise GitHub refuses pushes that touch them |

A fine-grained token reaches one owner's repositories. For further users and
organisations add their tokens in the console, under Settings > Integrations >
More GitHub accounts.

**A GitHub App works as well**, beside the token or instead of it. It is added in
the console (user guide, "A GitHub App instead of a token") with the same
permissions; its key is stored in `/var/lib/galactus/settings`. Without a token,
leave out `services.galactus.github.tokenFile` and the `github-token` file.

Nothing else: no account permissions, and no Actions, Secrets, Issues or
Webhooks. Administration write also allows deleting and reconfiguring
repositories, but it is the narrowest permission GitHub offers for creating
them. That is why the token stays with galactusd and is never readable
inside a session (R4.4). galactusd itself refuses pushes to default
branches (D8). Use branch protection on `main` if you want GitHub to
enforce that too.

GitHub Enterprise Server: set `services.galactus.github.apiUrl` (e.g.
`https://github.example.org/api/v3`) and `github.gitUrl`
(`https://github.example.org`). **(not run)**

## 4. First login

Open `https://galactus.example.org`. Registering the first passkey needs the
one-time setup token that galactusd writes to its log on first start, and
whenever no passkey exists:

```sh
ssh root@galactus.example.org journalctl -u galactus | grep -i 'setup token'
```

Paste it into the setup page and register a passkey (phone, security key or
platform authenticator). Register a second passkey right away in your
Profile: passkeys are bound to the UI host, and losing your only one locks
you out until you clear the passkeys in the database. **(not run against a
real browser)**

## 5. Model accounts

Galactus authenticates to the model providers with your subscriptions, not
API keys (R2.1). Under **Accounts**, add an account and choose the provider:
`claude` (Claude Code), `codex` (Codex) or `antigravity` (Antigravity CLI,
`agy`). A web terminal opens with the provider's CLI running its login on
the server. Follow the link or device code it prints in your own browser,
and paste back a code if it asks for one. The login is stored under
`/var/lib/galactus/accounts/<account>` and never leaves the server. Add
several accounts of a provider to form a pool (R2.2). **(not run: the exact
prompts are each CLI's own)**

## 6. Nodes

Nodes lend compute. Create an enrolment token in the web UI under
**Nodes**. It is valid once and for a short time, and it embeds the SHA-256
fingerprint of the control plane's CA. `galactus-node enrol` checks that
fingerprint before it sends the token, so there is no trust-on-first-use
prompt. The helper generates a key, gets a certificate signed through the
node port, and stores both in its state directory. From then on
`galactus-node run` connects with mutual TLS and needs no token.

The node URL is `https://galactus.example.org:8421`. In every command below,
`<token>` is the token from the UI.

A machine that should be nothing but a node gets a system of its own with one
command: [machines.md](machines.md). A machine that keeps its system is set up
with one command too: [node-install.md](node-install.md).

### NixOS

Add this repository as a flake input and enable the module:

```nix
# flake.nix of the node's system configuration
inputs.galactus.url = "github:megakuul/galactus";
# modules = [ galactus.nixosModules.galactus-node ./configuration.nix ];

# configuration.nix
services.galactus-node = {
  enable = true;
  user = "alice";            # run as your own account (your caches, your GPU)
  # user = null;             # or: a dedicated account "galactus-node"
  # extraArgs = [ "--mode" "native" ];   # see `galactus-node run -h`
  # allowScreenshots = true;  # lets the control plane and agents capture this screen
  # autoUpdate.enable = true; # follow the signed releases (node-install.md, section 7)
};
```

This sets up rootless podman for that account (subuid/subgid ranges, linger
so it starts at boot without a login, and `cpu cpuset io memory pids`
delegated to the user manager so core and memory limits apply live). It
also enables Nix with flakes, adds the account to `video` and `render` for
GPU render nodes, and installs a systemd **user** service `galactus-node`
that runs `galactus-node run`. Until the node is enrolled, that service
exits and retries every 15 s. Enrol once:

```sh
# as your own user (user = "alice")
galactus-node enrol --url https://galactus.example.org:8421 --token <token>
systemctl --user restart galactus-node

# dedicated account (user = null); its home /var/lib/galactus-node keeps the state
sudo -u galactus-node -H galactus-node enrol --url https://galactus.example.org:8421 --token <token>
sudo systemctl --user -M galactus-node@ restart galactus-node
```

Logs: `journalctl --user -u galactus-node` (as that user) or
`journalctl _SYSTEMD_USER_UNIT=galactus-node.service`.
Status: `galactus-node status`.

**Nix builds.** `nix build` in a job runs in the nix daemon, outside of the
job and its limits. The module therefore switches builds that need KVM (NixOS VM
tests) off unless `nixDaemon.allowVMs = true`, for your own builds too, and can cap the
daemon, which also slows your own builds. Its memory is capped at 90 % of the
machine's unless you say otherwise (`null`: no cap):

```nix
services.galactus-node.nixDaemon = { cores = 8; memory = "8G"; };
```

Without the module (the helper started by hand), the same in the machine's
NixOS configuration:

```nix
systemd.services.nix-daemon.serviceConfig = { CPUQuota = "800%"; MemoryMax = "8G"; OOMPolicy = "continue"; };
nix.settings.system-features = lib.mkForce [ "benchmark" "big-parallel" ]; # no VMs
```

**Screenshots (off by default).** A node only lets the control plane and
agents capture its real screen when its owner allows it locally: `allowScreenshots = true`
on NixOS, `galactus-node run --allow-screenshots` everywhere else (add it to
the service, launch agent or scheduled task below). Leave it off on a
machine someone works at. Watching it live is
`liveScreen = "view"` (or `"control"`), `galactus-node config --live-screen=view`
elsewhere. Programs with a window need neither on Linux (D161).

### Other Linux distributions

You need Nix with flakes, podman, and the rootless setup that the NixOS
module would otherwise do for you:

```sh
# subordinate ids for rootless containers (skip if already in /etc/subuid)
sudo usermod --add-subuids 100000-165535 --add-subgids 100000-165535 "$USER"
# start your user manager at boot and keep it after logout
sudo loginctl enable-linger "$USER"
# delegate cpu too (memory and pids are delegated by default)
sudo mkdir -p /etc/systemd/system/user@.service.d
printf '[Service]\nDelegate=cpu cpuset io memory pids\n' | sudo tee /etc/systemd/system/user@.service.d/delegate.conf
sudo systemctl daemon-reload
# GPU render nodes
sudo usermod -aG video,render "$USER"

nix profile install github:megakuul/galactus#galactus-node
galactus-node enrol --url https://galactus.example.org:8421 --token <token>
```

Run it as a user service, `~/.config/systemd/user/galactus-node.service`:

```ini
[Unit]
Description=Galactus node helper

[Service]
ExecStart=%h/.nix-profile/bin/galactus-node run
Restart=always
RestartSec=15

[Install]
WantedBy=default.target
```

```sh
systemctl --user daemon-reload && systemctl --user enable --now galactus-node
```

To try it without installing:
`nix run github:megakuul/galactus#galactus-node -- enrol --url ... --token ...`,
then `nix run github:megakuul/galactus#galactus-node -- run`.

### macOS

Install Nix (for project toolchains, R8.1), then:

```sh
nix profile install github:megakuul/galactus#galactus-node
galactus-node enrol --url https://galactus.example.org:8421 --token <token>
```

Jobs run natively as you (D5). Start the helper at login with a launch
agent, `~/Library/LaunchAgents/org.galactus.node.plist`:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>org.galactus.node</string>
  <key>ProgramArguments</key>
  <array>
    <string>/Users/YOU/.nix-profile/bin/galactus-node</string>
    <string>run</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardErrorPath</key><string>/tmp/galactus-node.log</string>
</dict>
</plist>
```

```sh
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/org.galactus.node.plist
```

Intel Macs: nixpkgs no longer supports x86_64-darwin, so build
`.#galactus-node-darwin-amd64` on any Nix machine and copy the binary.
**(not run)**

### Windows

Build the helper on any machine with Nix and copy it over:

```sh
nix build github:megakuul/galactus#galactus-node-windows-amd64   # or -windows-arm64
# result/bin/galactus-node.exe
```

On the Windows machine, as your normal user (jobs run natively as you, D5):

```powershell
mkdir $env:LOCALAPPDATA\Galactus
copy galactus-node.exe $env:LOCALAPPDATA\Galactus\
& $env:LOCALAPPDATA\Galactus\galactus-node.exe enrol --url https://galactus.example.org:8421 --token <token>
# start at logon, in your interactive session (needed for screenshots and GUI tests)
schtasks /Create /TN "Galactus node" /SC ONLOGON /RL LIMITED /TR "\"$env:LOCALAPPDATA\Galactus\galactus-node.exe\" run"
schtasks /Run /TN "Galactus node"
```

**(not run)**

## 7. Clusters

Projects are deployed to clusters: a few NixOS servers that Galactus installs
over SSH and that share the services of all projects (R10). [cluster.md](cluster.md)
is the whole guide. In short:

1. **Deploy > SSH keys**: generate a key, or import an unencrypted Ed25519,
   ECDSA or RSA key. The private half is stored as
   `/var/lib/galactus/deploy/keys/<id>` (0600) and never enters a session.
2. Set up the [repository for backups](#81-project-backups). Services with data
   cannot be deployed without, unless you skip the backup.
3. **Deploy > Clusters > New cluster**, then **Add a server**.
4. Declare the project's services in its `galactus.json` and deploy.

Packages are built on the servers and the control plane only runs `ssh`, so
**no Nix trust is needed on the control plane**: `nix.settings.trusted-users`
stays `[ "root" ]`. Sessions get the local nix daemon only with
`sandbox.nixDaemon = true` (section 2).

## 8. Backups and restoring the control plane

There are two backups, each with a repository and credentials of its own:

| Settings > Backups | NixOS option | Holds | restic runs on | Who can read the credentials |
|---|---|---|---|---|
| Data of projects | `services.galactus.backup.production` | data of persistent services in all clusters | the server a service runs on | galactusd; root on every such server |
| Galactus itself | `services.galactus.stateBackup` | this server's `/var/lib/galactus` | the control plane (root) | root on the control plane |

**Set them up in the console** ([below](#80-in-the-console)) or with the NixOS
options, each one where you like. What the NixOS configuration sets wins; the
console shows it, tests it and runs it, but cannot change it.

Why two: scheduled backups need the password and storage credentials on the
servers ([cluster.md](cluster.md#backups)). The state backup contains the SSH
keys of all of them, so none of them may read it. Galactus refuses equal
repositories, and one inside the other, wherever they are set.

`services.galactus.backup.test`, for the test targets there used to be, has no
effect any more. A configuration that sets it still evaluates, with a warning.

**Use append-only credentials** wherever the storage supports them, so that
a compromised server can add snapshots but not delete existing ones:

- restic's `rest-server --append-only`, with one user per repository;
- S3 with a key that has `s3:DeleteObject` for `<bucket>/<folder>/locks/*` only,
  or for everything in a bucket with versioning and object lock (retention);
- a Hetzner Storage Box sub-account per repository (not append-only, but
  separate credentials).

**Never take the right to delete away altogether**: restic then cannot remove its
own locks, and the lock of one cleanup blocks all backups after it. Galactus says
so in **Test connection** and with each backup. Keys for Backblaze B2 therefore
need `deleteFiles`.

With append-only credentials, `restic forget --prune` (retention) on the
servers fails, which shows as a warning. Run pruning yourself from a trusted machine with full
credentials. **(not run)**

### 8.0 In the console

**Settings > Backups**, for administrators; saving asks for your passkey.

1. Make a bucket, or a directory or account on the storage, for each backup.
2. **Set up**: the address of the restic repository (`s3:`, `rest:`, `b2:`,
   `azure:` or `sftp:`), the access keys and a schedule. Leave the password empty
   to have one made. A repository that exists needs its own password.
   For Amazon S3 that is `s3:https://s3.<region>.amazonaws.com/<bucket>/<folder>`;
   the form with the bucket in the server's name, as the AWS console shows it, is
   translated. In the NixOS option `stateBackup.repository` it is not: the backup
   there runs restic directly.
3. For *Galactus itself*, **save the recovery password somewhere else**, with
   the address and the keys. It is shown once. The backup does not run before you
   confirmed that you have it: without it nobody can open the backup when this
   server is lost.
4. **Test connection** opens the storage, for project data from every server of
   your clusters. If there is a repository already, it also shows whether the keys
   may delete, with a lock it sets and removes. **Back up now** shows whether it can
   be written to.
5. **Test the recovery** (Galactus itself) reads the newest backup to its end, as a
   restore would, and opens its database as galactusd's user in
   `/var/lib/galactus/backup/trial`, which is deleted again. Type the password you
   saved to test that one instead of the stored one. It needs room for the database
   once more, and downloads the whole backup, which some storages charge for.
6. **If this server is lost…** shows the steps below with your address, storage and
   domain filled in. Save it as a file next to the password.

Changes apply at once, without a rebuild. Project data: Galactus brings the
settings to the servers over SSH, and to one that is away when it is back.
Switched off, they are taken from the servers, and earlier snapshots can still be
restored.

The schedule is one of `hourly`, `daily`, `weekly`, `monthly`, or a time such as
`03:00`, `Sun 04:30`, `Mon..Fri 22:00` or `*-*-* 00/6:00:00`. A backup is overdue
when it is late by one more interval, but at least 3 hours and at most a day.
Failed, overdue and unconfirmed backups are shown to administrators on every page.

With `sftp:`, the root user of the machine that runs restic needs an SSH key that
the storage accepts and its host key in `known_hosts`. The console cannot set
those up. `rclone:` and local directories work through the NixOS options only.

How the backup of *Galactus itself* gets its rights: galactusd has none. It
writes a request to `/var/lib/galactus/backup/requests`, and
`galactus-state-backup.service` (root, but limited to reading files and to
becoming galactusd's user) checks and carries it out. Password and keys are in
`/var/lib/galactus-backup/secret.json`, for root only.

```sh
journalctl -u galactus-state-backup.service
galactus-state-restic snapshots        # restic with those settings, as root
```

**Restore** onto a fresh install with the same `domain`, or after data loss.
Give restic the settings by hand; do not set the backup up in the new console
first, because its first snapshot, of an empty Galactus, would be the latest:

```sh
systemctl stop galactus
mv /var/lib/galactus /var/lib/galactus.old      # or remove it on a fresh install
export RESTIC_REPOSITORY=s3:https://s3.example.org/galactus-state
export RESTIC_PASSWORD=...                      # the recovery password
export AWS_ACCESS_KEY_ID=... AWS_SECRET_ACCESS_KEY=...
nix shell nixpkgs#restic -c restic restore latest --tag galactus-state --target /
mv /var/lib/galactus/backup/dump/galactus.db /var/lib/galactus/galactus.db
chown -R galactus:galactus /var/lib/galactus
chmod 0700 /var/lib/galactus
systemctl start galactus
```

Then set the backup of *Galactus itself* up again with the same address and
password; its settings are not in its own backup. Those for project data are.

### 8.1 Project backups

The same in the NixOS configuration:

```nix
services.galactus.backup.production = {
  repository = "s3:https://s3.example.org/galactus-production";
  passwordFile = "/var/lib/secrets/galactus/backup-production-password";
  envFile = "/var/lib/secrets/galactus/backup-production-env";
  schedule = "*-*-* 03:00:00";        # systemd OnCalendar, on the servers
};
```

The servers must reach the repository. Without one, deployments with
persistent services fail unless you skip the backup explicitly. Restoring a
service's data is done in the UI and is the user's action only.

### 8.2 The control plane's own state

`/var/lib/galactus` holds:

| Path | Contents | Lost means |
|---|---|---|
| `galactus.db` | SQLite: projects, sessions, inbox, nodes, passkeys, clusters with their servers and services, pinned host keys | re-register passkeys, nodes and clusters |
| `events/` | what sessions said and did more than a day ago | the start of old conversations is gone; everything else works |
| `ca/` | the node CA key | re-enrol every node |
| `deploy/keys/` | deploy SSH keys | new keys on every server of a cluster |
| `accounts/` | agent subscription logins | log in again |
| `projects/` | one git repository per project | work not yet pushed to GitHub |
| `sessions/`, `joblogs/` | session state, job output | history |

`caches/` (the Nix store and Go caches of each project) is not backed up; it
fills again. With further disks, a part of `sessions/`, `artifacts/` and the
working trees is in `/var/lib/galactus-disks`, which the backup includes.

To set its backup up in the NixOS configuration instead of the console:

```nix
services.galactus.stateBackup = {
  enable = true;
  repository = "sftp:u123456@u123456.your-storagebox.de:/galactus-state";
  passwordFile = "/var/lib/secrets/galactus-state/password";
  environmentFile = "/var/lib/secrets/galactus-state/env";   # e.g. S3 keys; optional for sftp
  schedule = "daily";
  # exclude = [ ... ];   # default: .cache, caches of projects, deploy/cm (sockets), node_modules, .direnv
  # pruneOpts = [ "--keep-daily 7" "--keep-weekly 5" "--keep-monthly 12" ];
};
```

This adds the NixOS restic job `galactus-state`. It runs as root. Before
each run it takes an online SQLite backup of `galactus.db` to
`/var/backup/galactus-state/galactus.db` while galactusd keeps running, and
the live database files are excluded. Snapshots carry the tag
`galactus-state`, and the repository is initialised on the first run. For
an `sftp:` repository, root needs an SSH key that the storage accepts
(`ssh-keygen -t ed25519 -f /root/.ssh/id_ed25519`) and the storage's host
key in `/root/.ssh/known_hosts`.

```sh
systemctl start restic-backups-galactus-state.service   # run one now
journalctl -u restic-backups-galactus-state.service
restic-galactus-state snapshots                          # wrapper with the job's settings
```

**Restore** (onto a fresh install of the same configuration, or after data
loss). Keep the same `domain`, because passkeys are bound to it:

```sh
ssh root@galactus.example.org
systemctl stop galactus
restic-galactus-state snapshots --tag galactus-state
# move the current state aside (or remove it on a fresh install)
mv /var/lib/galactus /var/lib/galactus.old
restic-galactus-state restore latest --tag galactus-state --target / \
  --include /var/lib/galactus --include /var/lib/galactus-disks \
  --include /var/backup/galactus-state
install -m 0600 /var/backup/galactus-state/galactus.db /var/lib/galactus/galactus.db
rm -f /var/backup/galactus-state/galactus.db
chown -R galactus:galactus /var/lib/galactus
chmod 0700 /var/lib/galactus
systemctl start galactus
```

Nodes, passkeys and clusters work again as before. Sessions that were
running when the backup was taken are not resumed. **(not run against a real
repository; the job definition is evaluated)**

## 9. Updating and rolling back

### Control plane

```sh
cd deploy
nix flake update galactus            # or: nix flake update (also nixpkgs/disko)
nixos-rebuild switch --flake .#galactus --target-host root@galactus.example.org
```

Add `--build-host root@galactus.example.org` when your machine cannot build
for the server's architecture. A restart of galactus stops running
sessions; galactusd stops them itself first (30 s grace). Commit
`deploy/flake.lock` so you know which version is running.

Roll back:

```sh
nixos-rebuild switch --rollback --target-host root@galactus.example.org
```

You can also pick an older generation in the boot menu (the console of your
provider), or check out an older `flake.lock` and switch to it. A rollback
does not touch `/var/lib/galactus`. If a newer galactusd migrated the
database, restore the state backup taken before the update (section 8.2).
To be safe, take one right before updating:
`ssh root@galactus.example.org systemctl start restic-backups-galactus-state`.
**(not run)**

### Nodes

Nodes on NixOS update with their system. Elsewhere run `nix profile upgrade
galactus-node` and restart the service, or copy a new Windows binary.

## 10. Troubleshooting

- `systemctl status galactus`, `journalctl -u galactus -f`,
  `journalctl -u caddy -f`.
- Previews do not load: check `dig anything.preview.example.org`, then the
  Caddy log. A preview host whose certificate galactusd refused shows a
  TLS error in the browser, and Caddy logs that the ask endpoint denied it.
- Sandboxes need unprivileged user namespaces (the default on NixOS). On a
  hardened kernel set `boot.kernel.sysctl."kernel.unprivileged_userns_clone" = 1`.
- The unit's hardening is chosen so that bubblewrap, session cgroups,
  `/dev/net/tun`, the nix daemon and outbound SSH keep working. Do not add
  `ProtectKernelTunables`, `ProtectKernelLogs`, `ProtectControlGroups`,
  `ProtectHostname`, `PrivateDevices` or a `SystemCallFilter`, and do not
  extend `IPAddressDeny` beyond link-local: each one breaks sandboxes,
  deployments or agents' toolchains.
- galactus does not start: `journalctl -u galactus` shows the result of
  `galactusd -check-config` (lines starting `error:` and `warning:`).
- Caddy's configuration as running: `curl --unix-socket /run/caddy/admin.sock http://localhost/config/` (as root).
- Nodes cannot connect: port 8421 must reach galactusd directly, not
  through Caddy/nginx or a TLS-terminating load balancer.
- Session cgroups: galactusd runs in
  `/sys/fs/cgroup/system.slice/galactus.service/supervisor`; sessions are
  its siblings under `galactus.service/`.

## 11. For maintainers

```sh
nix build .#galactusd .#galactus .#galactus-node
nix flake check                                      # go vet, go test, Caddyfile, VM tests
nix build -L .#checks.x86_64-linux.caddyfile         # generated Caddyfile adapts and provisions
nix build -L .#checks.x86_64-linux.vm-sandbox-probe  # no Go needed: unit, sandbox, nix, ssh, Caddy
nix build -L .#checks.x86_64-linux.vm-galactus       # the real galactusd behind Caddy
nix build -L .#checks.x86_64-linux.vm-backup         # the backup of the state and its root service
nix build -L .#checks.x86_64-linux.cluster           # deployments to a cluster of three servers
```

The Go build is split with [gobuild.nix](https://github.com/adisbladis/gobuild.nix)
(`nix/go.nix` explains how), so that a rebuild compiles what changed and what
imports it:

| Derivation | Contains | Rebuilt when |
| --- | --- | --- |
| `go` | the compiled standard library | nixpkgs bump |
| one per module, e.g. `modernc.org-sqlite` | a third-party module and its compiled packages | it or a module it requires is bumped |
| one per package, e.g. `galactus-go-linux-amd64-internal-session` | one compiled package of this repository | a non-test file of it, or of a package it imports, changes; `go.mod` changes |
| `galactusd`, `galactus`, `galactus-node`, ... | the main package and the linked binary | every commit (the version carries the revision) |

`gobuild-nix.lock` names the modules with their hashes and the imports between
the packages. After a change to `go.mod`/`go.sum`, and after adding a package or
an import between packages, run `nix run path:.#update-go-lock` (`just
go-lock`). A module version that differs from `go.mod` stops the evaluation;
a package or import missing from the lock is compiled again in the derivation of
every binary, until the lock is renewed. `go test ./tools/golock` and the
`go-lock` check report it.

A commit that touches only docs, tests, `examples/`, `packaging/` or `nix/`
links the binaries again and compiles nothing else. A server with
`services.galactus.selfUpdate.enable` keeps the compiled packages of its running
version out of garbage collection. After every update that works it deletes all
system generations but the newest five, writes the boot menu and collects
garbage (D87); to go back further, use the revision in the local flake. Fleet >
This server shows how it is doing; the whole output is in
`journalctl -u galactus-self-update`.

`tools/measure-rebuild.sh` times a rebuild after a one-file change.
Three binaries on 8 cores, before and after the split into packages (best to
worst of three runs):

| Changed file | One derivation for all packages | One per package |
| --- | --- | --- |
| `cmd/galactusd/main.go` | 6.1 to 6.4 s | 3.0 s |
| `internal/store/store.go` | 5.4 to 5.5 s | 4.9 to 5.0 s |
| `internal/session/queue.go` | 5.5 to 5.6 s | 5.1 to 5.5 s |
| `internal/core/core.go` (nearly everything imports it) | 5.2 to 5.4 s | 7.7 to 7.8 s |

A derivation costs about half a second before it compiles anything, which is
what the last row shows. A first build from nothing took 43 s.

The table is from before the binaries got the sources of the whole repository.
Since then all three link again after any change, not only those that contain the
file, as they do after every commit anyway. Both ways compared on 2026-12-24 on
the same machine, which was busy, so all numbers are higher than above:
`main.go` 3.6 to 3.9 s before and 5.6 to 5.7 s after, `store.go` 6.3 to 6.7 and
7.8 to 8.3 s, `queue.go` 6.7 to 7.0 and 8.7 to 9.4 s, `core.go` 15.1 to 15.6 and
15.9 to 17.1 s. The second run had 4 cores instead of 8.
