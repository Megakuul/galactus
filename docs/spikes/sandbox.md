# Spike: the session sandbox

Written 2026-12-21 with `internal/sandbox`. Tested on NixOS, kernel 7.2,
bubblewrap 0.13.1 (devshell), systemd 262. Everything under "What was
observed" was run on that machine; nothing else was.

Revised the same day in the second wave (explicit PATH, attached files, the
proxy) and again after the security review (`docs/security-review.md`,
findings H1, H2 and M2): every session now has a network namespace of its
own by default, a CLI config directory of its own, and no nix daemon unless
asked for. None of the new parts was run under the hardened systemd unit of
`nix/module.nix`; they were run from a login session.

Defaults, and the environment variables that change them until
`config.Sandbox` has fields:

| Variable | Default | Other values |
|---|---|---|
| `GALACTUS_SANDBOX_EGRESS` | `open`: own network namespace, proxy to public addresses only | `allowlist` (also only listed hosts), `shared` (the host's network; development, logged as a warning) |
| `GALACTUS_SANDBOX_EGRESS_ALLOW` | empty | further hosts for `allowlist`, comma-separated, `*.name` for subdomains |
| `GALACTUS_SANDBOX_NIX` | `off` | `on`: the host's nix daemon socket is visible inside |
| `GALACTUS_SANDBOX_PATH` | galactusd's PATH | the PATH inside the sandbox |
| `GALACTUS_STALL_TIMEOUT` | `30m` | a Go duration |

## What a session can see

`internal/sandbox` runs every process of a session (the headless CLI, the
interactive CLI on attach, the memory-check script, a login) in bubblewrap:

```
bwrap --unshare-all --share-net --die-with-parent --hostname galactus
      (no --share-net with egress filtering, see "Network")
      --dev /dev --proc /proc --tmpfs /tmp --tmpfs /var/tmp --tmpfs /run
      [--new-session]                      # not on a PTY
      --ro-bind /nix/store, /usr, /bin, /sbin, /lib, /lib64, /lib32   (those that exist)
      /run/current-system                  (NixOS, as the symlink it is)
      /etc: resolv.conf hosts nsswitch.conf protocols services ssl pki
            ca-certificates ca-certificates.conf static localtime zoneinfo
            ld.so.cache ld.so.conf ld.so.conf.d alternatives nix
      /etc/passwd, /etc/group              (generated: root, agent, nobody)
      --ro-bind  cfg.Sandbox.ExtraROPaths, the session's ro/ directory,
                 the session's uploads/ directory (files the user attached),
                 the CLI binary and the galactus binary if not already visible,
                 /nix/var/nix/daemon-socket (if the host has a nix daemon),
                 paths the project store names for the checkout (none today;
                 the hook for shared git objects),
                 with egress filtering: the session's proxy socket
      --bind     the working tree, the session's own CLI config directory
                 (not the account's, see "The CLI's config directory"), the
                 session's home/ and state/ directories, the git directory of
                 a linked worktree, the agent socket
      --chdir <working tree>
```

Every path is mounted at its host path. That is deliberate: Claude Code and
Gemini CLI key their conversation storage on the working directory, and it
makes sandboxed and unsandboxed runs interchangeable.

Not visible: other projects, other accounts, the rest of the data directory
(the parents of the bound paths exist as empty directories), the host home,
the rest of `/etc`, `/run`, `/var`, `/sys`, host processes (own PID
namespace), host IPC.

The process keeps the uid of galactusd (bubblewrap maps it one to one), so
files in the working tree have the same owner inside and outside.

The environment is built from nothing by `internal/session`: `PATH`
(galactusd's own PATH, reduced to what is visible inside, with the session's
`bin/` holding `galactus` in front), `HOME`, `LANG`, `TERM`, git author and
committer, `GALACTUS_SOCKET`, `GALACTUS_SESSION`, the CLI's config-home
variable, and a few TLS and time zone variables passed through. No API key or
token of galactusd's environment reaches an agent.

**The agent's tools are what is on the sandbox's PATH**: the environment
variable `GALACTUS_SANDBOX_PATH` if galactusd has it (the NixOS module sets
it), otherwise galactusd's own PATH; entries that are not visible inside are
dropped. At start galactusd logs which of `sh git ls cat sed grep find rg
curl jq nix` that PATH does not provide (`sandbox.Toolbox`). A CLI that is
not in the nix store or a system directory (an npm-global install under a
home directory, say) is only visible as the one resolved file; list its
installation directory in `sandbox.extra_ro_paths`. `config.Sandbox` has no
field for the PATH yet; the variable stands in for it.

**Nix is opt-in** (finding M2). With `GALACTUS_SANDBOX_NIX=on`,
`/nix/var/nix/daemon-socket` is bound read-only (connecting to a socket on a
read-only mount works) and `NIX_REMOTE=daemon` is set, so `nix build` and
`nix develop` hand their store writes to the host's daemon while
`/nix/store` stays read-only. Observed with it on (assertions in
`egress_linux_test.go` and a run by hand): `nix store info` answers "Store
URL: daemon"; `nix build` of a new derivation builds and its output is
readable; `nix develop --offline path:$PWD -c …` on a copy of this
repository's flake gave a shell with the flake's Go, ripgrep and git.

It is off by default because of what it costs: builds asked of the daemon
run as the daemon's build users in the daemon's cgroup, so the session's CPU
and memory caps do not apply and store writes are bounded only by the disk;
and fixed-output derivations are fetched by the daemon on the host's
network, so an agent can reach any host and carry data out in request URLs
whatever the egress mode says. With it off there is no socket inside and no
way to the host's daemon; `nix` uses the project's own store instead (next
paragraph). Anything heavy still belongs on a node (R6.3). An owner who turns it on should also limit the daemon on the host
(`max-jobs`, `cores`, a cgroup limit on `nix-daemon.service`).

**The project's own store** (D85). Without a daemon nix used to make a private
store in every session's home, 3.5 GB each. Now the sessions of a project share
`<data>/caches/<project>/nix/root`, bound read-only, with
`NIX_REMOTE=unix://<session>/nx.sock?root=<store>`. For every connection to that
socket galactusd starts `nix-daemon --stdio --force-untrusted` in a sandbox like
the session's, so nothing of M2 comes back:

| M2 was | Here |
|---|---|
| builds run outside the session's CPU and memory limits | the daemon and its builds have the same limits as a process of the session; at most four at a time per session |
| fetches use the host's network | the only network is the session's own proxy, with its egress mode |
| the host's store is written to | only this one store is writable; the host's stays read-only |

The client is not trusted: `sandbox = false` from a session is ignored, builds
always run in Nix's sandbox, and an output can only come from its derivation, a
signature or its own content. `TestSharedNixStore` checks this with the real nix.
What remains: everything in the store can be read by the project's other
sessions (hence one store per project, not one for all), and a session can
ask for a garbage collection of it, which costs the others a download or build.
`--force-untrusted` needs Nix's experimental feature `daemon-trust-override`.

### Things an administrator may want to add

- **`/sys`** is not mounted. Nothing the CLIs do needs it; a tool that reads
  CPU topology from `/sys/devices/system/cpu` would fall back or fail.

## What was observed

`go test -race ./internal/sandbox/...` on the machine above; all of these are
assertions in `sandbox_linux_test.go`, not prose:

- The working tree, config dir and home are writable and writes reach the
  host; `/tmp` is private; another project, another account, a file in the
  data directory, the host home and `/etc/shadow` do not exist inside;
  `/nix/store` is read-only; `/proc` shows only the sandbox's own processes.
- Piped stdio and a PTY both work, with and without bubblewrap. On a PTY the
  process has a controlling terminal and resize works.
- SIGINT reaches the command itself and the sandbox stays up (see below).
- Kill takes down a grandchild that ignores SIGINT, SIGTERM and SIGHUP, and
  stdout reaches EOF.
- With `memory_max` and `cpu_quota` set, the process's cgroup has
  `memory.max` and `cpu.max` set to exactly those values, through
  `systemd-run --user --scope` and through the delegated-cgroup path.

### Signals

bubblewrap does not forward signals, and signalling bubblewrap itself kills
the sandbox (its child gets SIGKILL through the parent-death signal). The
CLIs treat SIGINT as "stop this turn, keep the conversation", so
`Process.Interrupt` and `Process.Terminate` signal the command directly: with
`--unshare-pid` the tree is always `bwrap → bwrap (PID 1 inside) → command`,
and the command's host PID is read from `/proc/<pid>/task/<pid>/children`
(falls back to scanning `/proc` on kernels without `CONFIG_PROC_CHILDREN`).

One consequence on a PTY: bubblewrap is the session leader, so closing the
terminal (SIGHUP) or a Ctrl-C delivered as a signal ends the sandbox at once.
The three CLIs put the terminal into raw mode, where Ctrl-C is a byte and not
a signal, so this only matters for closing: `Terminal.Close` sends SIGTERM to
the CLI first and kills after three seconds.

### No orphans

Children are started with a parent-death signal (`--die-with-parent`,
`Pdeathsig`). For the kernel the "parent" is the thread that forked, and the
Go runtime may retire threads, so all processes are started from one OS
thread that lives as long as galactusd (`spawn` in `sandbox_linux.go`).
`systemd-run --scope` execs the command in place, so the chain is unbroken.
When galactusd dies for any reason, every session process is killed by the
kernel. With the sandbox disabled the same holds for the CLI, but not for
grandchildren that left its process group (development only).

## CPU and memory limits

`sandbox.cpu_quota` (cores) and `sandbox.memory_max` (bytes) are applied per
process through cgroup v2, by the first of these that works:

1. **`systemd-run --user --scope`**: a transient scope
   `galactus-<session>-<random>.scope` with `MemoryMax=` and `CPUQuota=`.
   At startup a probe scope is created and its `memory.max` / `cpu.max` are
   read back, because systemd accepts properties for controllers that are
   not delegated to the user manager and then does nothing. Many
   distributions delegate only `memory pids` to user managers by default;
   `cpu` then needs
   `/etc/systemd/system/user@.service.d/delegate.conf` with
   `[Service] Delegate=cpu cpuset io memory pids`. A controller that is
   missing is named in a warning and in `Runner.Limits()`.
   Needs a user manager for galactusd's user (a login session or
   `loginctl enable-linger`).
2. **The service's delegated cgroup**: with `Delegate=yes` on the galactusd
   unit, galactusd moves itself into a `supervisor` leaf (cgroup v2 allows no
   processes in a cgroup that distributes controllers), enables `memory` and
   `cpu` for children, and creates `session-<session>-<random>` per process,
   which the process is cloned into (`CLONE_INTO_CGROUP`). It also handles
   `DelegateSubgroup=`. A cgroup counts as delegated if systemd marked it
   (`user.delegate` / `trusted.delegate` xattr) or, for a non-root galactusd,
   if galactusd's uid owns it. Observed: the user manager of systemd 262 does
   not set the xattr, hence the ownership rule. This path was tested inside a
   `systemd-run --user --scope -p Delegate=yes` scope, **not** as a real
   system service.
3. **Neither**: a warning is logged once and sessions run without caps.

Recommended unit settings: `Delegate=yes`, or run galactusd as a user with
lingering enabled.

Not set: `MemorySwapMax`, `TasksMax`, `memory.oom.group`. When a session
exceeds `memory_max` the kernel kills one process in its cgroup, usually the
one using the memory (a build), and the CLI sees its tool die. The private
`/tmp` is a tmpfs and counts against the session's memory.

## Network: a namespace per session, a proxy as the only way out

Finding H1 of the security review: with the host's network a session reaches
everything bound to the control plane's loopback (the reverse proxy's admin
endpoint, galactusd's own backend listener, any local service) and the
cloud metadata address. `TestSandboxNetworkIsolation` and
`TestSessionNetworkModes` show both sides: a sandboxed process in the shared
network gets an answer from a server on the host's loopback; in a network of
its own it does not.

So the default changed. `GALACTUS_SANDBOX_EGRESS` selects:

- **`open`** (default): a network namespace per session; its proxy connects
  to any public address.
- **`allowlist`**: the same, and the host name must also be on the list.
- **`shared`**: the old behaviour, `--share-net`, no proxy. For development
  on a machine without user namespaces for networks; galactusd logs a
  warning at start. With `sandbox.disabled` there is no namespace at all and
  the mode is moot (also logged).

How the private network works, in both modes:

1. The sandbox is started without `--share-net`: a network namespace with a
   loopback interface of its own and nothing else. No pasta or slirp4netns,
   no nftables, no DNS inside.
2. galactusd serves an HTTP proxy per session (and per login) on a unix
   socket (`<data>/sessions/<id>/px.sock`, or a private temporary directory
   when that path is too long for a socket address), bound into the sandbox.
3. Inside, a forwarder listens on `127.0.0.1:3128` and carries each TCP
   connection to that socket. The forwarder is galactusd's own executable in
   another role (`sandbox/netfwd_linux.go`, hooked in from `init`): it opens
   the listener, starts the forwarding as a child, and then execs the CLI,
   so the CLI keeps its place in the process tree and signals reach it.
4. The proxy serves `CONNECT host:port` and plain HTTP requests and never
   looks inside TLS. For every request it **resolves the name itself,
   checks every address, and connects to the address it checked**, so a name
   that answers differently the second time (DNS rebinding) gains nothing.
   Refused in every mode (`sandbox.PublicAddr`): loopback, link-local
   (`169.254.0.0/16` with the metadata address, `fe80::/10`), RFC 1918 and
   unique-local (`fc00::/7`), carrier-grade NAT (`100.64.0.0/10`),
   unspecified, multicast and reserved ranges, the same inside IPv4-mapped,
   NAT64 and 6to4 addresses, and every address of the control plane's own
   interfaces (read when the session starts), so its listeners are not
   reachable through its public address either. A side effect: an agent
   cannot fetch a preview URL of its own control plane.
5. A refused request gets a 403 whose text says what happened (it ends up in
   the tool's error message, which the agent reads), and the host is
   reported once in the session's events (`error` with `egress_denied`).
6. The agent socket is a unix socket and is not affected.

What programs inside are told (`sandbox.egressEnv`): `HTTP_PROXY`,
`HTTPS_PROXY`, `ALL_PROXY` in both spellings, `NO_PROXY` for loopback,
`NODE_USE_ENV_PROXY=1`, `npm_config_proxy`/`npm_config_https_proxy`, and for
git `http.proxy` through `GIT_CONFIG_COUNT`/`GIT_CONFIG_KEY_0`/
`GIT_CONFIG_VALUE_0`. curl, pip, cargo and go read the variables. **Only
HTTP(S) works.** git over SSH cannot: `GIT_SSH_COMMAND` is set to a command
that prints "galactus: ssh does not work inside a session … Use an https://
remote; pushes and pull requests go through galactus ship." and fails, instead
of a timeout. Anything else with raw sockets, UDP or its own resolver fails
too; it does not get around the proxy. nix, when enabled, goes through the
daemon, which is outside (above).

The allowlist of `allowlist` mode is `sandbox.DefaultEgressHosts` (GitHub,
npm, Go, crates.io, PyPI, the nix caches), the hosts the session's adapter
names for its CLI (`EgressHosts()` in `internal/agent`), and
`GALACTUS_SANDBOX_EGRESS_ALLOW`. There is no per-project list yet. The
provider hosts are from the first wave's notes plus what the CLIs were seen
to ask the proxy for; they were not measured with a logged-in CLI and will
be incomplete, which is why `allowlist` is not the default.

What was observed (`go test`, and the `realcli` tests of
`internal/session`; in those every outbound connection is led to a stand-in
or refused by the test, nothing left the machine):

- Inside: one interface (loopback); the host's loopback, the metadata
  address and the internet are unreachable directly; through the proxy,
  public names work over plain HTTP and CONNECT and inward destinations get
  the 403 (literal addresses, a name that resolves inward, IPv4-mapped
  forms); the rest of the data directory stays invisible; SIGINT still
  reaches the command; an ssh remote fails with the message above.
- **Claude Code 2.1.347** ran complete turns in `open` and in `allowlist`
  mode against a stand-in API (streaming, tools, background tasks,
  interrupt, compaction, resume, the limit). It also asked for
  `api.anthropic.com:443` on the side.
- **Codex CLI 0.177.4** (WebSocket and HTTPS transport), **Gemini CLI
  0.47.0** and **agy 1.5.29** sent requests through the proxy in `open`
  mode: `chatgpt.com`, `api.openai.com`, `github.com`, `api.github.com`;
  `generativelanguage.googleapis.com`, `play.googleapis.com`;
  `play.googleapis.com`. Codex and Gemini had a made-up API key, agy was
  logged out, and the test refused every connection: this shows that they
  honour the proxy, not that a turn works. Codex also refreshed an expired
  login through the proxy against a stand-in token endpoint.
- **The login terminals** were started in `open` mode with the real
  binaries (`TestRealLoginStarts`): `claude auth login --claudeai` printed
  its sign-in URL and the prompt for the code; `codex login --device-auth`
  went through the proxy to `auth.openai.com` for the device code (refused
  by the test, so it stopped there); Gemini CLI's UI came up and waited for
  authentication; `agy login --no-browser` printed its URL and prompt.

**Not verified, and it matters**: no login was completed and no turn was
run with a real account in either mode. The owner adds accounts through
these terminals, so the first real login on a deployment is the test: if it
fails, `GALACTUS_SANDBOX_EGRESS=shared` for that one galactusd start is the
way back, and the events and logs name the host the proxy refused. Also not
run: anything under the hardened unit. By the unit file it needs only what
the sandbox needs already (user, mount, pid and net namespaces, `AF_UNIX`,
`AF_INET`), and no device or helper binary; that is reading, not running.
Codex's browser login needs an inbound callback and cannot work in any
mode on a server; the device flow is what Galactus uses.

## The CLI's config directory: one per session

Finding H2 of the security review: the account's config directory was
mounted read-write into every session of every project on the account. A
prompt-injected session could read the other projects' conversations there
and leave settings, hooks, MCP servers or instruction files that load in
every later session. `TestConfigIsolation` showed exactly that before the
change (session B printed session A's conversation; what B wrote was in the
account directory for C to load) and passes now.

What a session gets instead (`internal/session/config.go`,
`agent.PrivateConfig`), for Claude Code, Codex and Gemini CLI:

- `<data>/sessions/<id>/config` as `CLAUDE_CONFIG_DIR` / `CODEX_HOME` /
  `GEMINI_CLI_HOME`, created when the session first runs and kept for its
  life. Conversations, history and caches live there, so resume works
  across the idle stop, a crash restart and a restart of galactusd, and no
  other session sees them. A handoff starts a new session with a new
  directory (it rebuilds its context from the project memory anyway).
- A **copy** of what the owner set up through the login terminal, made
  once: for Claude `settings.json`, `CLAUDE.md`, `keybindings.json`,
  `skills/`, `agents/`, `commands/`, `plugins/`, `output-styles/`, `rules/`
  and `.claude.json` without its per-project records; for Codex
  `config.toml`, `AGENTS.md`, `prompts/`, `skills/`, `rules/`,
  `hooks.json`; for Gemini `settings.json`, `GEMINI.md`, `extensions/`,
  `skills/`, `commands/`, `policies/` and two identity files. What a
  session changes in its copy stays there. A setting the owner changes
  later reaches sessions started after that.
- The **credential file** (`.credentials.json`, `auth.json`,
  `.gemini/oauth_creds.json`), carried in both directions by galactusd
  because the CLIs rewrite it when they refresh their OAuth token: the
  account's file is copied in when it is newer (first start, a new login,
  another session's refresh); the session's file is copied back when it is
  newer **and still parses as a credential file of that CLI**. This happens
  before every turn, every five seconds during one, and when a process
  ends. Nothing else is ever copied back. galactusd opens the session's
  file without following links out of the session's directory, since the
  agent can put a link to another account's credentials there.
- The file is copied, not bound into the sandbox, because Codex replaces
  `auth.json` by rename when it refreshes: with the file bound from the
  account directory the real Codex 0.177.4 failed with "Device or resource
  busy" and sent the same refresh token to the token endpoint again and
  again. With the copy it refreshed and the new token reached the account
  (`TestRealCodexRefresh`).

Only the login terminal runs on the account directory itself.

**Antigravity is not covered.** agy keeps everything under `$HOME/.gemini`
and its credential store is not known (keyring or a file that only exists
after a real login), so there is nothing galactusd could carry. Its sessions
still link `$HOME/.gemini` to the account directory and share it, with the
exposure H2 describes, among sessions on the same Antigravity account.

**Residual risk, plainly:**

- An injected agent can read its own session's subscription token and send
  it somewhere. `open` egress does not prevent that at all. `allowlist`
  narrows where it can go, but the list includes hosts that accept uploads
  (GitHub, package registries). This cannot be fixed while unmodified CLIs
  run with their login.
- An agent can put a credential file of the right shape with tokens of its
  choosing into its directory; galactusd cannot tell it from a refresh and
  copies it to the account. Garbage breaks the account's sessions until the
  owner logs in again; another account's valid login would make later
  sessions of the account run on that one. It is a write of one file, not a
  place to leave instructions or hooks.
- Two sessions of one account no longer share the CLI's own lock around a
  refresh. If both find the token expired at the same moment, both present
  the same refresh token (seen with Codex against the stand-in, which
  accepted both). A provider that rotates refresh tokens and rejects reuse
  would fail one of them or revoke the login; the next turn picks up
  whatever the account then holds. **Not tested against a real provider.**
- How Claude Code rewrites `.credentials.json` on a refresh, and whether a
  running process re-reads a file that changed under it, was not observed
  (its token endpoint has no stand-in here). The copy handles either way of
  writing; a long-lived process that keeps an old token in memory after
  another session refreshed is the case to watch with a real login.
- Settings are copied when the session is created. A session that runs for
  days does not see a setting the owner changed since.

## Agents' own sandboxes inside this one

Nested user namespaces are allowed (bubblewrap is run without
`--disable-userns`). See `docs/spikes/agent-clis.md` for what each CLI does;
in short Galactus turns the CLIs' own sandboxes off or leaves them off,
because the session sandbox is the boundary and a second one inside would
cut the agent off from the network and the agent socket.

## Known gaps

- The private network and the private config directory are unproven with
  real logins (above). `config.Sandbox` has no fields for the network mode,
  the PATH or the nix daemon; environment variables stand in.
- Antigravity sessions still share their account's directory (above).
- The forwarder is reached through `os.Executable()`: a galactusd that is
  not in a directory the sandbox shows is bound into it read-only.
- `/etc/resolv.conf` that is a symlink out of `/etc` is bound as the file it
  points to at start. If the host rewrites it by replacing the file (network
  change), a running process keeps the old one until its next start.
  One-turn CLIs pick it up with the next turn.
- The delegated-cgroup path was not run under a real system service.
- Not tested on a distribution with a setuid bubblewrap, or with AppArmor
  restricting unprivileged user namespaces (Ubuntu 24.04 and later need an
  AppArmor profile for bwrap). `sandbox.New` fails with the reason in that
  case; it does not fall back to running unsandboxed.
- The git directory of a linked worktree is writable inside the sandbox,
  including its `hooks/` and `config`. Whoever runs git on that repository
  outside the sandbox (the project store's push) must not let the repository
  run code: `-c core.hooksPath=/dev/null`, no `core.fsmonitor`, no
  `core.sshCommand` from the repository's config.
