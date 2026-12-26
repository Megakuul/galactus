# Installing the node helper

`galactus-node` is one static binary. It dials out to the control plane,
reports what the machine can do, and runs the agent's build and test jobs
within limits you change live in the web UI. This guide installs it on each
kind of machine, in order: NixOS, other Linux, macOS, Windows. It then
covers updating, removing, troubleshooting, a proposed one-command install
served by the control plane, and notes for maintainers.

| Machine | How the helper runs | Jobs run | Limits |
|---|---|---|---|
| NixOS | systemd user service, from `services.galactus-node` | rootless podman container | enforced by the kernel (cgroup v2) |
| Debian, Ubuntu, Fedora, Arch | systemd user service, from `packaging/linux/install.sh` | rootless podman container, or bubblewrap where podman does not work (D77) | enforced by the kernel once the controllers are delegated |
| macOS | LaunchAgent, from `packaging/macos/install.sh` | natively as you, or in macOS's sandbox with `--isolation=standard` (D70) | best effort: CPU by pausing and resuming jobs, memory only reported |
| Windows server | Windows service from boot, from `galactus-node setup` | natively as the service's own account, not isolated (D48) | Job Object: CPU rate and memory |
| Windows desktop, for GUI tests | logon scheduled task, from `packaging/windows/install.ps1` | natively as you, not isolated (D5) | Job Object: CPU rate and memory |

**The short way.** One command per machine does all of it: enrolment,
background service, keeping the machine awake with its lid closed, tray icon.
**Fleet > Add a node** shows it with your URL and a token filled in:

```sh
# Linux or macOS with Nix
nix run github:megakuul/galactus#galactus-node -- setup --url <node URL> --token <token>
# Linux or macOS without Nix (not on NixOS)
curl -fsSL https://raw.githubusercontent.com/megakuul/galactus/main/packaging/get.sh |
  sh -s -- --url <node URL> --token <token>
```

```powershell
# Windows, as a server
.\galactus-node-windows-amd64.exe setup --url <node URL> --token <token>
```

To give a whole machine to Galactus, with NixOS on it that updates itself, see
[machines.md](machines.md). The rest of this guide explains the parts.

In every command below, `https://galactus.example.org:8421` is your node
URL (the web UI shows it in the enrol dialog) and `<token>` is a one-time
enrolment token from the web UI (**Nodes**, **Enrol**). The token is valid
once and for a short time. It embeds the fingerprint of the control plane's
CA, and `galactus-node enrol` checks that fingerprint before it sends the
token.

**What was tested.** The Linux installer, unit file and uninstaller ran in
Debian 13 and Fedora 43 containers with systemd as PID 1 (rootless podman
on a NixOS host). In those containers, `galactus-node probe` running in the
user manager reported `"isolation": "container"` and `"hard_limits": true`.
`galactus-node setup` has since installed helpers on real Linux, macOS and
Windows machines. The older scripts for macOS and Windows passed only static
checks: shellcheck, plist validation and PSScriptAnalyzer. See
[For maintainers](#for-maintainers) for what was checked and how.

## After enrolling

The short answers, for a machine enrolled with the command from the web UI.

**Do I have to keep the terminal open?** With `galactus-node run`, yes: it
runs in the foreground, and the node goes offline when the terminal closes,
you log out or the machine reboots. Nothing is lost: the enrolment stays, and
`galactus-node run` connects again without a new token. The token was used
once and is worthless afterwards.

**Can it be installed permanently?** Yes:

```sh
galactus-node service install     # stop a running `galactus-node run` first
galactus-node service status      # installed? enabled? running? which executable? what is allowed?
galactus-node service uninstall   # the enrolment and the workspaces stay
```

| Machine | What `service install` does |
|---|---|
| Linux | writes `~/.config/systemd/user/galactus-node.service` (the settings of `packaging/linux/galactus-node.service`), then `systemctl --user daemon-reload` and `enable --now`. It tries `loginctl enable-linger $USER` so that the service starts at boot and survives logout; if that needs an administrator it prints `sudo loginctl enable-linger <user>` for you to run. It never calls sudo |
| Linux, helper started with `nix run` | as above, and it registers `<state-dir>/helper-gcroot` as a garbage collector root (`nix-store --realise <store path> --add-root ...`) so that `nix-collect-garbage` cannot delete the helper under the service. The service keeps starting that exact version; after an update, run `service install` again from the new one |
| NixOS | works as above, but the `services.galactus-node` module ([section 2](#2-nixos)) is the better way: it is declarative, and it sets up what a user command cannot (rootless podman, subordinate ids, cgroup delegation), which is what makes jobs run in containers with enforced limits. `service install` refuses to shadow a service the module already defines |
| macOS | writes `~/Library/LaunchAgents/org.galactus.node.plist` and loads it with `launchctl bootstrap gui/<uid>`; the helper then runs while you are logged in. **Not run on a real Mac** |
| Windows | the same as `galactus-node setup` ([section 5.1](#51-a-windows-server-setup)): a Windows service that starts at boot. An enrolment you made with `enrol` moves to the service |

The unit gets a fixed `PATH` (NixOS' `/run/wrappers/bin` for `newuidmap`,
the helper's own directory, your profile and the system directories), not
the `PATH` of the shell that ran the command; `service install` prints it
and says if `podman`, `nix` or `git` are not on it. `service install` was
tested with unit tests against stand-ins for `systemctl`, `loginctl` and
`nix-store`, **not against a real systemd**.

**What is this machine allowing?** `enrol` writes every setting to
`config.json` in the state directory and prints it; `galactus-node config`
shows it again and changes it, and a running helper logs it at every start.
Screenshots, tunnels to the machine's own localhost ports and the real
display are **off** unless you turn them on, on the machine. `enrol`,
`run`, `service install` and `config` all take the same flags
(`--allow-screenshots=false` and so on), and a flag you do not give leaves
the stored decision alone. See
[section 6](#6-after-enrolling-what-this-machine-allows).

**What does `isolation: none` mean?** Jobs are an agent's build and test
commands. With isolation `container` they run in a rootless podman
container, or in bubblewrap where podman does not work, and can write only
their workspace. With `sandbox` (macOS) they
run in the system's own sandbox and cannot read home directories or
keychains. With `none` they run as the user the helper runs as, and can read
and write everything that user can: the home directory, SSH keys, browser
profiles. That is the default on macOS, always the case on Windows, and
happens on Linux when neither podman nor bubblewrap works for that user.
`galactus-node status`, the helper's log (a `WARNING` line at start) and the
node's page in the web UI ("Not isolated") all say so.

The Linux helper built with Nix (`nix run`, the NixOS module) brings podman
along and uses it when none is installed. It still needs `newuidmap` and a
range in `/etc/subuid` and `/etc/subgid`, which NixOS sets up for normal
users.

**Without podman.** Every Linux helper, the download included, carries
bubblewrap and pasta (`internal/node/tools`). Where podman, `newuidmap` or the
subordinate ids are missing, it runs jobs in those instead (D77). Jobs see the
same files as in a podman container, have a private network that reaches the
internet and the local network but not this machine's localhost, and have core
and memory limits enforced by the kernel. `galactus-node status` and the
node's page in the web UI name what is in use, for example "Podman 5.4.0" or
"Bubblewrap 0.13.1". It takes:

- a kernel that lets ordinary users create user namespaces. Ubuntu 23.10 and
  later forbid that to programs without an AppArmor profile; there,
  install podman, or Ubuntu's own `bubblewrap` package if it has one;
- delegated cgroup controllers for cores and memory
  ([3.2](#32-run-the-installer)), as limits would otherwise be promises only;
- a helper that does not run as root, and no `--image` or `--network`.

If one is missing, bubblewrap is not used, and `standard` refuses jobs with the
reason. `strong` always needs podman.

**Isolation levels.** Choose by what the machine holds (decision D70):

```sh
galactus-node config --isolation=strong    # or none, auto, standard; also accepted by enrol, setup, run and service install
```

| Level | Linux | macOS | Windows |
|---|---|---|---|
| `none` | as the user, also where containers would work | as the user | as the user |
| `auto` (default) | container where that works, otherwise as the user | as the user | as the user |
| `standard` | container, or no jobs | macOS sandbox | no jobs |
| `strong` | container with further walls, or no jobs | no jobs | no jobs |

- `none` suits a machine with nothing to protect: a build server, a Mac or
  Windows machine kept for tests.
- `standard` suits a machine someone works at. Jobs do not see its files.
  They still reach the network, the local one included.
- `strong` suits a machine with tokens or access to other systems.

The level can also be raised on the node's page in the web UI. The stricter
of the two counts: the console can never go below what is set here, so
nothing the control plane or a job sends can lift it (D33).
On NixOS, `services.galactus-node.extraArgs = [ "--isolation=strong" ];` sets it.
`--require-isolation` is the older name of `--isolation=standard`.

Where the level does not work, the node runs no jobs. A job fails at once with
the reason, the node stays online, its page says why, and `galactus nodes`
lists it as "refuses jobs". Docker with its usual root daemon does not count
as a container runtime: its jobs would be root on the machine. Once podman
works ([Jobs are not isolated](#jobs-are-not-isolated-podman-not-rootless-or-not-used))
and the helper is restarted, jobs run again.

**What `strong` adds** to the rootless container, each layer on its own:

- Landlock, a second lock on files that the kernel enforces even if the
  container's own view of them were wrong (kernel 5.19 or newer);
- no capabilities, no way to gain privileges, a limit on processes;
- only the few files of `/etc` that programs need, no `/opt`, and of the GPU
  only its render nodes;
- no private networks: the local network, directly attached networks and
  VPNs with private addresses are unreachable, only the machine's first name
  server stays;
- no display, screenshots or tunnels to local ports, even where allowed
  below, and no `/dev/kvm`.

It costs jobs that need one of these: tests against another machine in the
network, a proxy or package mirror there, containers inside the job. It is
refused when the helper runs as root, with `--network`, with a single-user
Nix, or when its user is a trusted user of Nix, because each of those is a way
around the walls.

What it does not cover: a hole in the kernel (containers share it), VPN routes
to public addresses, and the downloads of Nix builds, which Nix's own service
makes from the machine's network. It is no virtual machine (D3, D4).

**A Nix installed for a single user** (no daemon) is a gap in `standard`: its
store belongs to you and is writable in jobs, because Nix could not work in
them otherwise, so a job can replace a program you run later. `galactus-node
probe` and the node's page say so. Installing Nix with its daemon closes it.

**The macOS sandbox** (`standard`) blocks home directories, keychains, other
programs' windows and events, and launching programs outside of it. Compilers,
Nix and the network work. Programs that need a window session or start a
sandbox of their own (simulators, some of Xcode) may not: use `none` on a Mac
kept for those.

## What `setup` does on Linux and macOS

It runs as you and calls `sudo` for one step only. In order:

1. **Enrols** the machine, if it is not a node yet.
2. **Installs the background service**, as `service install` above.
3. **Keeps the machine awake.** While the helper runs it holds a request not
   to sleep (`systemd-inhibit`, `caffeinate`), which needs no administrator.
   The request ends two minutes after the helper, so that a laptop with a closed
   lid does not go to sleep while the helper restarts or updates itself; after
   **Quit** or `service stop` the machine may sleep that much later.
   `galactus-node config --keep-awake=false` ends it at once, or, in the first two
   minutes after a restart, when the request from before has run out as well.
   What happens when the lid closes does, so setup shows the command and runs
   it with `sudo`:
   - Linux: two files, `/etc/systemd/logind.conf.d/50-galactus-node.conf`
     (closing the lid does nothing) and
     `/etc/systemd/sleep.conf.d/50-galactus-node.conf` (nothing may suspend
     the machine, not even the login screen).
   - A MacBook: `pmset -a disablesleep 1`, a switch Apple does not document.
     A Mac without a lid needs no `sudo`.
   - NixOS: setup prints the options; with the module it is
     `services.galactus-node.keepAwake = true`. Without that option the module
     still lets the helper make its request before anyone has logged in.
4. **Shows the tray icon**, now and at every login: whether the node is
   connected, how many jobs run, a link to the console, and **Quit until the
   next start**, which stops the helper and its jobs (`service stop`;
   `service start` brings it back before the next start). It is a separate
   program (`galactus-node tray`) that reads the helper's status. GNOME
   shows such icons only with the AppIndicator extension.

`--keep-power-settings` and `--no-tray` leave steps 3 and 4 out, and the owner
settings (`--require-isolation`, ...) are accepted too. If you decline `sudo`,
the rest still works and the command stays on the screen. Running `setup`
again updates the service to the helper it is run from. `service uninstall`
removes the icon and restores the sleep settings.

Without Nix, `packaging/get.sh` first downloads the helper from the
[rolling release](https://github.com/megakuul/galactus/releases/tag/node) of
the main branch, checks it against `SHA256SUMS` (against a broken download;
both come from the same place), and on Linux runs `install.sh`
([3.2](#32-run-the-installer)) for rootless containers and enforced limits.

## Contents

1. [Getting the binary](#1-getting-the-binary)
2. [NixOS](#2-nixos)
3. [Other Linux distributions](#3-other-linux-distributions)
4. [macOS](#4-macos)
5. [Windows](#5-windows)
6. [After enrolling: what this machine allows](#6-after-enrolling-what-this-machine-allows)
7. [Updating the helper](#7-updating-the-helper)
8. [Removing the helper](#8-removing-the-helper)
9. [Troubleshooting](#9-troubleshooting)
10. [Proposed: install served by the control plane](#10-proposed-install-served-by-the-control-plane)
11. [For maintainers](#for-maintainers)

## 1. Getting the binary

The helper exists for `linux`, `darwin` and `windows`, each for `amd64` and
`arm64`. There are four ways to get it.

**From the rolling release `node`.** Every change of the helper on the main
branch is published at
`https://github.com/megakuul/galactus/releases/download/node/<file>`, with the
file names below.

**From a versioned GitHub release.** Every release has these files:
`galactus-node-<os>-<arch>` (`.exe` on Windows), `SHA256SUMS`, and
`galactus-node-packaging.tar.gz`, which holds the installers. The installers
take `--url` together with `--sha256` (`-Url` and `-Sha256` on Windows).
They refuse to download anything without a checksum, and they refuse a file
whose checksum does not match. Take the checksum from `SHA256SUMS`, which
you download separately from the binary:

```sh
curl -fsSLO https://github.com/megakuul/galactus/releases/latest/download/SHA256SUMS
grep galactus-node-linux-amd64 SHA256SUMS
```

**Built with Nix**, on any machine that has Nix. Copy the result to the
target machine and pass it to the installer with `--binary`:

```sh
nix build github:megakuul/galactus#galactus-node-linux-amd64     # or -linux-arm64
nix build github:megakuul/galactus#galactus-node-darwin-arm64    # Apple silicon
nix build github:megakuul/galactus#galactus-node-darwin-amd64    # Intel Mac
nix build github:megakuul/galactus#galactus-node-windows-amd64   # or -windows-arm64
ls result/bin/
```

On the machine itself, `nix build github:megakuul/galactus#galactus-node`
builds the native helper.

**From your control plane.** This is proposed and not implemented yet; see
[section 10](#10-proposed-install-served-by-the-control-plane).

The installers are in `packaging/` of this repository, or in
`galactus-node-packaging.tar.gz` of a release. Read them before you run
them. They are written to be read.

## 2. NixOS

Use the module, not the Linux installer. It does everything the installer
does, declaratively. See [docs/deploy.md, section 6](deploy.md#6-nodes) for
the configuration. In short:

```nix
services.galactus-node = {
  enable = true;
  user = "alice";            # your own account
  # allowScreenshots = true; # only on a dedicated test machine
};
```

After `nixos-rebuild switch`, enrol as that user:

```sh
galactus-node enrol --url https://galactus.example.org:8421 --token <token>
systemctl --user restart galactus-node
```

Then verify the node as in [3.4](#34-verify). The logs are in
`journalctl --user -u galactus-node`.

## 3. Other Linux distributions

The installer needs a systemd-based distribution with cgroup v2. That is the
default in Debian 11+, Ubuntu 21.10+, Fedora 31+ and Arch. It runs as **your
user**, not as root, and calls `sudo` only for the three steps that need
root. It explains each of those steps before sudo asks for your password.

### 3.1 Packages

The installer checks for these packages and reports what is missing. It
installs none of them itself. Install them first:

```sh
# Debian, Ubuntu
sudo apt install podman uidmap passt git pciutils
# Fedora
sudo dnf install podman shadow-utils passt git pciutils
# Arch
sudo pacman -S --needed podman shadow passt git pciutils
```

What each package is for:

- `podman` runs every job in its own rootless container. Without it, jobs
  run in the bubblewrap that comes with the helper
  ([Without podman](#after-enrolling)).
- `uidmap` (Debian) or `shadow-utils`/`shadow` (Fedora, Arch) provide
  `newuidmap` and `newgidmap`. Rootless podman uses them to map container
  users onto your subordinate id range.
- `passt` provides `pasta`, the network for rootless containers.
  `slirp4netns` works too. Very old podman versions use only `slirp4netns`.
- `fuse-overlayfs` is needed only on kernels older than 5.13. Newer kernels
  have rootless overlayfs. The installer tells you if you need it.
- `git` is used by jobs and by Nix flakes. `pciutils` provides `lspci`,
  which names GPUs in the capability report.

**Optional: Nix.** Projects that declare their toolchain in a `flake.nix`
get it through `nix develop` (R8.1). Install Nix as a **multi-user**
installation, which runs the nix-daemon. Container jobs then use the daemon
instead of writing to `/nix` themselves. Then enable flakes:

```sh
curl -fsSLo nix-install.sh https://nixos.org/nix/install   # read it, then:
sh nix-install.sh --daemon
echo 'experimental-features = nix-command flakes' | sudo tee -a /etc/nix/nix.conf
sudo systemctl restart nix-daemon
```

**Optional: GPU.** Jobs reach the GPU through `/dev/dri/renderD*`, which
requires membership in the `render` group (and `video` on some
distributions). The installer reports this and does not change groups for
you, because group membership applies to everything you run:

```sh
sudo usermod -aG video,render "$USER"
```

NVIDIA GPUs reach rootless containers through CDI. Install the NVIDIA
Container Toolkit, then run
`sudo nvidia-ctk cdi generate --output=/etc/cdi/nvidia.yaml`.

### 3.2 Run the installer

```sh
tar xzf galactus-node-packaging.tar.gz && cd galactus-node-packaging/packaging/linux
less install.sh
sh install.sh --url https://github.com/megakuul/galactus/releases/latest/download/galactus-node-linux-amd64 \
  --sha256 <sum from SHA256SUMS>
# or, with a binary you have:
sh install.sh --binary ./galactus-node-linux-amd64 --sha256 <sum>
```

The installer takes these options:

| Option | What it does |
|---|---|
| `--system-bin` | install to `/usr/local/bin` (needs sudo) instead of `~/.local/bin` |
| `--no-sudo` | never call sudo; print the root steps at the end, for you or an administrator to run |
| `--node-url URL --token T` | enrol right away |
| `--no-service` | stop after step 6 (`get.sh` uses this, then runs `setup`) |
| `--print-unit` | print the systemd unit and exit |

The installer takes these steps in order. Each one is skipped when it is
already done, so you can run the installer again at any time:

1. **Checks.** Linux, systemd, cgroup v2, not root, not NixOS.
2. **Binary.** It verifies the checksum, runs `galactus-node version` to
   make sure the binary fits this CPU, and installs it. The new file is
   written next to the old one and then renamed, so a running helper keeps
   its old file until it restarts.
3. **Linger** (`sudo loginctl enable-linger $USER`). Your systemd user
   manager, and with it the helper, then starts at boot and keeps running
   after you log out.
4. **Controller delegation.** The installer writes
   `/etc/systemd/system/user@.service.d/galactus-node-delegate.conf` with
   `Delegate=cpu cpuset io memory pids`. Rootless podman can enforce only
   the cgroup controllers that systemd hands to your user manager, and
   several systemd versions hand over only `memory` and `pids` (Debian 13
   and Fedora 43 hand over `cpu memory pids`). Without `cpu`, core limits
   are not hard. The change takes effect when your user manager restarts:
   log out of every session, or reboot.
5. **Subordinate ids.** If you have no range in `/etc/subuid` and
   `/etc/subgid`, the installer adds 65536 ids after every existing range
   with `usermod --add-subuids/--add-subgids`.
6. **Report.** It lists the packages still missing, the GPU groups, and
   Nix, each with the command to run.
7. **Service.** It writes `~/.config/systemd/user/galactus-node.service`
   (the same file as `packaging/linux/galactus-node.service`), then enables
   and restarts the service. Before enrolment the service exits and retries
   every 15 seconds. That is expected.

Put your own changes in a drop-in, `systemctl --user edit galactus-node`, so
that the next installer run does not overwrite them.

**Without the installer.** `packaging/linux/galactus-node.service` explains
every setting it has, and why it has no further hardening. Do the same
steps by hand:

```sh
sudo loginctl enable-linger "$USER"
sudo mkdir -p /etc/systemd/system/user@.service.d
printf '[Service]\nDelegate=cpu cpuset io memory pids\n' |
  sudo tee /etc/systemd/system/user@.service.d/galactus-node-delegate.conf
sudo systemctl daemon-reload
grep -q "^$USER:" /etc/subuid || sudo usermod --add-subuids 100000-165535 --add-subgids 100000-165535 "$USER"
install -Dm0755 galactus-node-linux-amd64 /usr/local/bin/galactus-node   # as root, or edit ExecStart=
install -Dm0644 galactus-node.service ~/.config/systemd/user/galactus-node.service
systemctl --user daemon-reload && systemctl --user enable --now galactus-node
```

### 3.3 Enrol

```sh
galactus-node enrol --url https://galactus.example.org:8421 --token <token>
```

The installer prints this command with the full path if `~/.local/bin` is
not on your `PATH` yet. Within 15 seconds the service starts again, finds
the enrolment and connects. Add `--name` to choose the node's name; the
default is the hostname.

### 3.4 Verify

```sh
galactus-node status
```

On a working node it looks like this:

```
enrolment:       node <id> (<name>) at https://galactus.example.org:8421
control plane:   reachable (TCP)
helper:          running (pid 1234), connected since ...
jobs run:        isolation "container" via ...; limits enforced by the kernel
```

`galactus-node probe` prints the full capability report as JSON. These
fields matter:

- `"isolation": "container"` means jobs run in rootless podman or bubblewrap,
  `"sandbox"` in macOS's sandbox. `"none"` means they run as you.
- `"isolation_level"` is the level in force, and `"isolation_unavailable"`
  says for each level that does not work here why.
- `"hard_limits": true` means the kernel enforces core and memory limits.
- `"container_rt"` names what is actually used: podman or bubblewrap.
- `"notes"` says why something is weaker than it could be, and how to fix
  it.

`status` and `probe` run a trial container, which can take a few seconds.
Run them in a login shell. To see exactly what the service sees, run the
probe inside your user manager:

```sh
systemd-run --user --wait --pipe -p Delegate=yes "$(command -v galactus-node)" probe
```

Logs:

```sh
journalctl --user -u galactus-node -f
systemctl --user status galactus-node
```

If `journalctl --user` shows nothing, your distribution keeps the journal
in memory only, or only for root. In that case, run
`sudo journalctl _SYSTEMD_USER_UNIT=galactus-node.service _UID=$(id -u)`.

## 4. macOS

Jobs run natively as you, unless you ask for the sandbox with
`--isolation=standard` ([Isolation levels](#after-enrolling)). Limits are best
effort: cores are limited by pausing and resuming the job's processes, and
memory use is only reported, never enforced. The helper runs as a
**LaunchAgent**, while you are logged in. It is not a daemon, because
screenshots and GUI tests need your window session.

### 4.1 Prerequisites

- **Command Line Tools**: `xcode-select --install`. Without them,
  `/usr/bin/git` is a stub that opens an installation dialog, and a job
  would hang on that dialog while you are away.
- **Nix**, optional, for projects with a flake. Use a multi-user
  installation, then enable flakes as in 3.1.
- **Homebrew**, optional. The agent's PATH includes `/opt/homebrew/bin`
  and `/usr/local/bin`.

### 4.2 Gatekeeper and an unsigned binary

Release binaries are not signed with an Apple Developer ID and not
notarized. Gatekeeper refuses to run a quarantined unsigned program with
"cannot be opened because the developer cannot be verified". A file is
quarantined when it carries the `com.apple.quarantine` attribute, which
browsers, Mail and AirDrop set. `curl` does not set it. You have two
choices:

- **Remove the quarantine attribute.** The installer does this after the
  checksum matched. From then on you vouch for the binary, not Apple, on
  the strength of the checksum from your release or control plane. By
  hand: `xattr -d com.apple.quarantine galactus-node-darwin-arm64`.
- **Build it yourself with Nix.** A local build is never quarantined:
  `nix build github:megakuul/galactus#galactus-node` on Apple silicon, or
  `#galactus-node-darwin-amd64` for an Intel Mac. nixpkgs no longer
  supports x86_64-darwin, so build that one on any Nix machine.

Apple silicon runs only signed code. Go's linker gives darwin/arm64
binaries an ad-hoc signature, which is enough to run them. It is not a
Developer ID signature, so Gatekeeper still treats the binary as unsigned.
If the binary is killed at once with `Killed: 9`, its signature is broken,
for instance by a tool that modified the file. Build it with Nix instead.

### 4.3 Run the installer

```sh
cd galactus-node-packaging/packaging/macos
less install.sh
sh install.sh --url https://github.com/megakuul/galactus/releases/latest/download/galactus-node-darwin-arm64 \
  --sha256 <sum from SHA256SUMS>
```

It takes the same `--binary`, `--system-bin`, `--node-url` and `--token`
options as the Linux installer. The installer:

1. verifies the checksum and removes the quarantine attribute
2. installs to `~/.local/bin`
3. reports missing Command Line Tools, Nix and Homebrew
4. writes `~/Library/LaunchAgents/org.galactus.node.plist` and loads it
   with `launchctl bootstrap gui/$(id -u)`

The template for that file is `packaging/macos/org.galactus.node.plist`. It
does the following:

- `RunAtLoad` and `KeepAlive` start the helper at login and again 15
  seconds after any exit.
- It sets a PATH with Nix's and Homebrew's locations.
- It raises the open-file limit from launchd's 256 to 10240.
- `ProcessType Interactive` keeps macOS from throttling builds.
- It logs to `~/Library/Logs/galactus-node.log`.

Run the installer while you are logged in at the Mac. Over SSH alone, the
`gui/<uid>` domain may not exist. In that case the installer tells you the
command to run after you log in.

### 4.4 Permissions macOS asks for

- **Screen Recording**, for `galactus-node`. Screenshots of GUI tests need
  it. Allow screenshots on the helper's side first (see
  [section 6](#6-after-enrolling-what-this-machine-allows)); macOS asks
  the first time one is taken. The permission is tied to the binary's code
  signature. With an ad-hoc-signed binary, macOS may ask again after every
  update.
- **Accessibility** only if input injection (clicking and typing into GUI
  tests) is ever enabled. The helper does not use it today.
- **Full Disk Access is not needed.** Workspaces live in
  `~/Library/Application Support/galactus-node`. Do not grant it.
- **Folder prompts** for Documents, Desktop or Downloads appear only if a
  job reaches into those folders. Answer No unless you meant that.
- **Login Items.** macOS lists the helper as a background item under
  System Settings, General, Login Items. Leave it allowed, or it will not
  start at login.
- **Local Network** (macOS 15 and later). If the control plane is on your
  LAN, macOS may ask whether `galactus-node` may reach local devices.

### 4.5 Enrol and verify

```sh
~/.local/bin/galactus-node enrol --url https://galactus.example.org:8421 --token <token>
~/.local/bin/galactus-node status
~/.local/bin/galactus-node probe
launchctl print gui/$(id -u)/org.galactus.node | head -30
tail -f ~/Library/Logs/galactus-node.log
```

On macOS, `probe` reports `"hard_limits": false` and
`"ends_at_memory_limit": true` (the helper ends a job above its memory limit), and `"isolation": "none"`
unless you chose `standard`. That is how macOS nodes work, not an error.

## 5. Windows

Jobs run natively, without isolation (D5); `standard` and `strong` mean no
jobs here. Each job sits in a Job Object,
which enforces its CPU rate and memory and can change them while it runs.

There are two ways to install, for two uses:

- **A server** (Windows Server, or a PC or laptop used as one): the helper
  installs itself as a Windows service, [5.1](#51-a-windows-server-setup).
- **A desktop that runs GUI tests**: a scheduled task in your session,
  [5.2](#52-a-desktop-for-gui-tests-the-scheduled-task).

### 5.1 A Windows server: setup

Download
[`galactus-node-windows-amd64.exe`](https://github.com/megakuul/galactus/releases/download/node/galactus-node-windows-amd64.exe). It is a single file and
its own installer. Double-click it, or run the command that **Fleet > Add a
node** shows under **Windows server**:

```powershell
.\galactus-node-windows-amd64.exe setup --url https://galactus.example.org:8421 --token <token>
```

Windows asks for administrator rights; without `--url` and `--token` the
program asks for them. Then it:

1. **Enrols** the machine. The key and the workspaces live in
   `C:\ProgramData\galactus-node`, which only administrators, the system and
   the service can open.
2. **Installs** itself to `C:\Program Files\Galactus\galactus-node.exe` and
   registers the service **GalactusNode** ("Galactus node"). It starts at
   boot with nobody logged in, and Windows restarts it 15 seconds after a
   failure.
3. **Keeps the machine awake**, in every power plan, plugged in and on
   battery: closing the lid and the sleep button do nothing, and the machine
   neither sleeps nor hibernates (`powercfg /hibernate off`). The power
   button still shuts down, and so does an empty battery. Where a group
   policy decides one of these, setup names it. `--keep-power-settings`
   leaves all of this alone.
4. **Starts** the service and waits until it is connected.
5. **Shows a tray icon** for everyone who logs in at the machine
   (`galactus-node-tray.exe`, a copy of the program without a console window,
   started from the registry's `Run` key). It can read the service's status
   and nothing else of it. `--no-tray` leaves it out.

The service runs as `NT SERVICE\GalactusNode`, an account Windows manages: it
has no password and no administrator rights. Jobs run as that account, so
they can use what every user of the machine can (programs in `Program Files`
and on the system PATH) but not your profile. If jobs need another account,
choose it in `services.msc`, give it access to
`C:\ProgramData\galactus-node` by running `setup` again, and later updates
keep it.

**The same as an installer package.** For those who prefer an `.msi`, or hand
out software with one: download
[`galactus-node-windows-amd64.msi`](https://github.com/megakuul/galactus/releases/download/node/galactus-node-windows-amd64.msi),
open it and enter the node URL and the token from **Fleet > Add a node**. Or
without questions, in a terminal opened as administrator:

```powershell
msiexec /i galactus-node-windows-amd64.msi URL=https://galactus.example.org:8421 TOKEN=<token> /qn
```

It carries the program above and runs its `setup`, so everything here holds for
both, and the helper updates itself either way. What setup said is in
`C:\Program Files\Galactus\setup.log`. Remove it in the Windows settings under
*Installed apps*; that stops the service and restores the power settings. The
package is not signed ([5.3](#53-smartscreen-and-an-unsigned-binary)).

In a terminal opened as administrator:

```powershell
$g = "$env:ProgramFiles\Galactus\galactus-node.exe"
& $g status                 # enrolment, connection, how jobs run
& $g config                 # what this machine allows (section 6)
& $g service status
& $g service uninstall      # also restores the power settings
Get-Content -Wait C:\ProgramData\galactus-node\logs\galactus-node.log
```

A service has no desktop: this node takes no screenshots and shows no
windows.

### 5.2 A desktop for GUI tests: the scheduled task

Here the helper starts as a **scheduled task at your logon**, not as a service.
Services run in session 0 and cannot show windows or take screenshots, and
GUI tests need both (`docs/spikes/windows-vm.md`). The helper therefore
runs only while you are logged on.

### 5.3 SmartScreen and an unsigned binary

Release binaries are not code-signed. Windows treats them as follows:

- **SmartScreen.** A browser marks a download with the Mark of the Web.
  When you open a marked file from Explorer, SmartScreen shows "Windows
  protected your PC". The installer verifies the checksum and then removes
  the mark with `Unblock-File`. From then on you vouch for the file, not
  Microsoft. For `setup`, compare `Get-FileHash` with `SHA256SUMS`
  yourself, then `Unblock-File` the program or choose *More info*, *Run
  anyway*.
- **Smart App Control** (Windows 11) blocks unsigned programs outright,
  with no exception per program. The helper cannot run while it is on.
- **Microsoft Defender** sometimes flags unsigned Go programs on
  heuristics. If it quarantines `galactus-node.exe`, compare the checksum
  again before you restore the file.

### 5.4 Run the task's installer

Use a normal PowerShell, **not** "Run as administrator":

```powershell
cd galactus-node-packaging\packaging\windows
Get-Content .\install.ps1 | more
powershell -ExecutionPolicy Bypass -File .\install.ps1 `
  -Url https://github.com/megakuul/galactus/releases/latest/download/galactus-node-windows-amd64.exe `
  -Sha256 <sum from SHA256SUMS>
```

`-ExecutionPolicy Bypass` applies to this one command and changes no
setting. The installer:

1. **Verifies** the checksum, removes the Mark of the Web, and checks that
   the binary runs on this CPU.
2. **Installs** to `%LOCALAPPDATA%\Galactus\galactus-node.exe` and adds
   that folder to your user PATH. It writes the registry value so that
   `%VARIABLES%` in your PATH stay unexpanded. New terminals see the
   change.
3. **Writes** `%LOCALAPPDATA%\Galactus\run-node.ps1`. That script starts
   the helper, restarts it 15 seconds after any exit, and appends its
   output to `%LOCALAPPDATA%\Galactus\logs\galactus-node.log`, keeping
   about 20 MB.
4. **Registers** the scheduled task **Galactus node** and starts it:
   - It is triggered at your logon and runs in your desktop session
     (`Interactive`, `Limited` rights).
   - It starts `powershell.exe -WindowStyle Hidden`. A console window may
     flash for a moment at logon.
   - It has no time limit, runs on battery, and restarts if the script
     itself fails.
   - Its priority is normal. Task Scheduler's default priority (below
     normal, with low I/O priority) slows builds.

Optional switches:

- `-InstallScoop` installs [Scoop](https://scoop.sh) for your user now,
  with its official installer. The installer is downloaded to a file and
  its checksum printed before it runs. Projects declare their Windows
  toolchain in `scoopfile.json` (R8.2). Without the switch, the helper
  installs Scoop itself the first time a job needs it. To use `scoop` in
  your own terminals, also run
  `Set-ExecutionPolicy -Scope CurrentUser RemoteSigned`.
- `-AddDefenderExclusion` excludes the workspace folder
  `%LOCALAPPDATA%\galactus-node\work` from Defender real-time scanning. It
  asks for administrator rights through UAC. **The trade-off:** builds read
  and write many small files, and they are often several times slower while
  Defender scans each one. With the exclusion, Defender no longer scans
  anything agents build or download into the workspaces. Use it on machines
  where build speed matters more than that.
- `-NodeUrl` and `-Token` enrol right away.

### 5.5 Enrol and verify the task

In a **new** terminal, so that the new PATH applies:

```powershell
galactus-node enrol --url https://galactus.example.org:8421 --token <token>
galactus-node status
galactus-node probe
Get-ScheduledTask 'Galactus node' | Get-ScheduledTaskInfo
Get-Content -Wait $env:LOCALAPPDATA\Galactus\logs\galactus-node.log
```

The enrolment and the workspaces live in `%LOCALAPPDATA%\galactus-node`.
That folder is the helper's own state directory, separate from the
program folder `%LOCALAPPDATA%\Galactus`.

## 6. After enrolling: what this machine allows

Some powers can only be granted on the machine itself, never from the
control plane. The helper stores them in its state directory, and a
running helper applies a change within seconds. Every permission is off by
default, and one restriction (`--isolation`, see
[After enrolling](#after-enrolling)) can be added:

```sh
galactus-node config                        # show what is allowed
galactus-node config --allow-screenshots    # screenshots of the real display
galactus-node config --live-screen=view     # the real display live for who manages this machine; =control to operate it (Linux), =off to end it
galactus-node config --allow-display        # Linux: container jobs may use your display session (galactus run --real-display)
galactus-node config --max-cores 8 --max-memory 16GiB   # caps on whatever the UI sets
galactus-node config --allow-local-tunnels  # tunnels to this machine's own localhost ports
galactus-node config --keep-awake           # Linux, macOS: no sleep while the helper runs (setup turns it on)
galactus-node config --isolation=strong     # none, auto, standard or strong: how jobs are kept away from this machine
galactus-node config --allow-screenshots=false          # revoke
galactus-node config --auto-update=false    # no automatic updates (section 7)
```

The web UI shows these settings on the node's page ("What the owner
allows"). It cannot change them, except that it can ask for stronger
isolation. If `config.json` becomes unreadable, the helper allows nothing
extra and isolates as with `strong` until it is fixed.

Leave screenshots and display access off on a machine someone works at,
and turn them on for dedicated test machines. On NixOS, use
`services.galactus-node.allowScreenshots` and `liveScreen`.

None of them is needed for `galactus run --display` on Linux: such a job gets a
display of its own that shows only what it draws. The helper takes `sway` and
`ffmpeg` from the PATH, or fetches them with Nix into its state directory at the
first use.

## 7. Updating the helper

**It updates itself** on Linux, macOS and Windows, however it was started:
`nix run`, a service, the task or a terminal (D78). The helper looks every few
hours for a newer build of the main branch and installs it when no job runs.

- **Only signed builds.** The release workflow signs a build after its tests
  passed on all three systems. The helper has the public key compiled in and
  checks the signature and the checksum before the download is kept and again
  before every start. The control plane has no part in it and cannot start,
  skip or redirect an update; a build older than the running one is refused.
- **Jobs are waited for.** If there has been no quiet moment for a day, the
  node takes no new jobs for 30 minutes at most, so that the running ones can end;
  then it takes jobs again and tries a day later.
- **Settings, enrolment and workspaces stay.**
- **It goes back by itself.** The program you installed stays where it is and
  runs the newer one from `updates/` in the state directory. If that ends, or
  does not connect within five minutes, the version before runs again and the
  failed one is not tried again. If the version before does not connect either,
  the network is to blame and the new one gets another chance.

```sh
galactus-node status                       # what runs, and what the updates do
galactus-node update                       # is there something newer? Installs nothing
galactus-node config --auto-update=false   # off; the helper then does not even look
```

The node's page in the web UI shows the same. A machine that does not reach
GitHub can get releases from a copy: set `GALACTUS_NODE_RELEASES` to its
address in the service's environment. The signature is needed there as well.

- **macOS** ties Screen Recording to the exact program, so screenshots need the
  permission again after an update (4.4). On a Mac used for GUI tests you may
  prefer to turn updates off.
- **NixOS module.** The helper belongs to the machine's configuration, so it
  only says that something newer is there, on the node's page and in `status`.
  A timer can do the rest:

  ```nix
  services.galactus-node.autoUpdate = {
    enable = true;
    flake = "/etc/nixos";   # with the input "galactus"; both are options
  };
  ```

  It builds the machine's configuration with the revision of the newest signed
  release, switches when no job runs, and switches back if the node does not
  connect again. It does nothing while the files hold changes that are not in
  use yet, and it does not touch `flake.lock`: a `nixos-rebuild switch` by hand
  goes back to the locked version until the timer runs again.
- **Fleet machines** ([machines.md](machines.md)) follow the main branch as a
  whole system. That does not check the signature.
- **Not updated:** builds from a checkout with changes, and helpers from before
  this existed. Those need one last update by hand.

**By hand**, for example to replace the program that everything falls back to:

- **Installed with `setup`.** Run the same command again, without URL and
  token.
- **NixOS.** Update the flake input and rebuild:
  `nix flake update galactus && nixos-rebuild switch`.
- **Linux.** Run `install.sh` again with the new `--url`/`--sha256` (or
  `--binary`). It replaces the binary and restarts the service. Every other
  step is skipped because it is already done.
- **macOS.** Run `install.sh` again. It reloads the agent. You may have to
  allow Screen Recording again (see 4.4).
- **Windows, service.** Run `setup` of the new `galactus-node-windows-*.exe`,
  without a token. It stops the service, replaces the program and starts it.
- **Windows, scheduled task.** Run `install.ps1` again. It stops the task, replaces the
  binary and starts the task. Windows cannot replace a running `.exe`, so
  running jobs end with the helper.

Enrolment and workspaces stay where they are. `galactus-node status` shows
the new version. The UI shows each node's helper version.

## 8. Removing the helper

```sh
sh packaging/linux/uninstall.sh            # service, unit, binary
sh packaging/linux/uninstall.sh --purge    # also the enrolment and workspaces
sh packaging/linux/uninstall.sh --system   # also linger and the delegation drop-in
sh packaging/macos/uninstall.sh [--purge]
```

```powershell
& "$env:ProgramFiles\Galactus\galactus-node.exe" service uninstall   # the service, as administrator
powershell -ExecutionPolicy Bypass -File packaging\windows\uninstall.ps1 [-Purge] [-RemoveDefenderExclusion]
```

The uninstallers leave subordinate ids, group memberships and Scoop in
place, because other software may use them. Delete the node in the web UI
(**Nodes**) as well; otherwise it stays listed, offline.

## 9. Troubleshooting

### The node cannot connect

- Run `galactus-node status`. If it shows `control plane: unreachable`,
  this machine cannot reach TCP port 8421. Check outbound firewalls.
- Port 8421 must reach galactusd directly. A load balancer or proxy that
  terminates TLS breaks mutual TLS, and so does TLS inspection by a
  corporate firewall. Exempt the node port from inspection.
- If enrolment fails with a CA fingerprint mismatch, something between you
  and the control plane presented a different certificate. Do not work
  around it. Find out what intercepts the connection.
- If the certificate shows `EXPIRED` in `status`, enrol again with
  `--force` and a new token.

### Behind a corporate proxy

The helper uses the standard variables `HTTPS_PROXY` and `NO_PROXY` for
enrolment and for its connection. The proxy must allow `CONNECT` to port
8421; many proxies allow only 443. Set the variables for the helper:

- **Linux:** run `systemctl --user edit galactus-node` and add the lines
  below, then restart the service:

  ```ini
  [Service]
  Environment=HTTPS_PROXY=http://proxy.example.com:3128 NO_PROXY=localhost,127.0.0.1
  ```

- **macOS:** add `HTTPS_PROXY` under `EnvironmentVariables` in
  `~/Library/LaunchAgents/org.galactus.node.plist`, then run `install.sh`
  again or `launchctl kickstart -k gui/$(id -u)/org.galactus.node`. Running
  `install.sh` again overwrites the plist; keep your change in the template.
- **Windows:** run `setx HTTPS_PROXY http://proxy.example.com:3128`, then
  log off and on again. The task inherits your user environment.

Jobs need the proxy too, for git, package managers and Nix:

- On macOS and Windows, jobs inherit the helper's environment.
- On Linux, **container jobs currently do not** receive `HTTPS_PROXY` (see
  the note in the maintainers' section). Until that changes, run
  `galactus-node run --mode native` behind a proxy.
- The nix-daemon is a system service. Configure its proxy in its own unit
  (`systemctl edit nix-daemon`).

### Limits are not enforced (Linux)

`probe` reports `"hard_limits": false`, and its `notes` name the missing
controller, for example: *the cpu cgroup controller is not delegated to
this user's systemd manager, so core limits cannot be enforced by the
kernel. Fix, as root: ...*

Check what your user manager has:

```sh
cat /sys/fs/cgroup/user.slice/user-$(id -u).slice/user@$(id -u).service/cgroup.controllers
systemctl show -p DelegateControllers user@$(id -u).service
```

The first line must contain `cpu` and `memory`. If the drop-in from 3.2 is
in place but the controllers are still missing, your user manager has not
restarted since. Log out of every session (check with `loginctl
list-sessions`) or reboot.

### Jobs are not isolated (podman not rootless, or not used)

`probe` reports `"isolation": "none"` on Linux, or a node with level
`standard` or `strong` refuses jobs. `isolation_unavailable` in `probe` and
the node's page say why.

- In the current helper, when it falls back to a delegated cgroup, `notes`
  may not say why containers failed. Ask directly:
  `galactus-node probe --mode container`. It fails with the runtime's
  error.
- Run `podman info --format '{{.Host.Security.Rootless}}'`. It must print
  `true`.
- Run `grep "^$USER:" /etc/subuid /etc/subgid`. Both files need a range.
  After adding one, run `podman system migrate`.
- `newuidmap` and `newgidmap` must be setuid root (Debian, Arch) or carry
  file capabilities (Fedora, check with `getcap /usr/bin/newuidmap`).
  Reinstall `uidmap` or `shadow-utils` if they are neither.
- **Ubuntu 23.10 and later** restrict unprivileged user namespaces through
  AppArmor (`kernel.apparmor_restrict_unprivileged_userns`). Ubuntu's own
  podman package ships a profile that permits them. A podman installed
  from elsewhere needs its own profile.
- **Older Debian kernels** need
  `sysctl kernel.unprivileged_userns_clone=1`.
- "bubblewrap cannot take the place of a container runtime here" in `notes`
  says what the fallback lacks ([Without podman](#after-enrolling)).
- Podman installed after the helper started: restart the service. The
  helper decides how jobs run when it starts, and its `notes` say so.

### GPU not visible in containers

- Check `ls -l /dev/dri`. You must be in the group that owns
  `renderD128`, usually `render`. After `usermod -aG`, the helper sees the
  group only once your user manager restarts (log out of every session or
  reboot). Check with
  `systemd-run --user --wait --pipe id -nG`.
- NVIDIA needs a CDI specification
  (`sudo nvidia-ctk cdi generate --output=/etc/cdi/nvidia.yaml`).
  `probe` lists the GPUs it found.
- Jobs that use your own desktop (`--real-display`) need `galactus-node config --allow-display`. Wayland is found
  by itself. For X11, the service needs `DISPLAY`. Most desktops import it
  into the user manager at login. If yours does not, run
  `systemctl --user import-environment DISPLAY XAUTHORITY` in your session
  and restart the service.

### macOS: the helper does not start

- Run `launchctl print gui/$(id -u)/org.galactus.node`. Check
  `last exit code` and the state there, then read
  `~/Library/Logs/galactus-node.log`.
- `Killed: 9` or "cannot be verified": see 4.2.
- If it is not loaded after a reboot, check Login Items (4.4).

### Windows: the helper does not start

- The service: `& "$env:ProgramFiles\Galactus\galactus-node.exe" service status`,
  then `C:\ProgramData\galactus-node\logs\galactus-node.log` (and `crash.log`
  beside it).
- The scheduled task:
- Run `Get-ScheduledTaskInfo 'Galactus node'`. Check `LastTaskResult`,
  then read the log.
- If nothing runs at all, check whether Smart App Control or Defender
  blocked the binary: Windows Security, Protection history.
- If builds fail on long paths, enable long paths as administrator:
  `Set-ItemProperty HKLM:\SYSTEM\CurrentControlSet\Control\FileSystem LongPathsEnabled 1`.

## 10. Proposed: install served by the control plane

**Status: design only. Nothing below is implemented.** It is written for
the engineers who would build it. The goal: enrolling a new machine is one
command copied from the web UI's enrol dialog, with no GitHub release
involved. The control plane already has the binaries, because it is built
from the same flake.

### 10.1 What the server holds

The flake gets a new package, `packages.<system>.galactus-node-helpers`, a
`runCommand` over the six cross packages with this layout:

```
$out/VERSION                          0.1.0-<rev>
$out/SHA256SUMS                       sha256sum format, one line per file below
$out/linux-amd64/galactus-node
$out/linux-arm64/galactus-node
$out/darwin-amd64/galactus-node
$out/darwin-arm64/galactus-node
$out/windows-amd64/galactus-node.exe
$out/windows-arm64/galactus-node.exe
$out/install/linux.sh                 = packaging/linux/install.sh
$out/install/macos.sh                 = packaging/macos/install.sh
$out/install/windows.ps1              = packaging/windows/install.ps1
```

`nix/module.nix` gets a new option. The default comes from the flake, as
with `services.galactus.package`:

```nix
services.galactus.nodeHelpers = mkOption {
  type = types.nullOr types.package;
  default = null;   # nixosModules.galactus sets
                    # lib.mkDefault self.packages.${system}.galactus-node-helpers
  description = ''
    Cross-built node helpers that galactusd serves at /node/v1/download,
    so that the enrol dialog can offer one-command installs. null turns
    the downloads off.
  '';
};
```

The module writes the option into galactusd's config as
`node_helpers_dir = "${cfg.nodeHelpers}"`. That needs a new field in
`internal/config/config.go`. The config file has one owner, so this is a
contract change:

```go
// NodeHelpersDir holds cross-built node helpers to serve at
// /node/v1/download (layout: <os>-<arch>/galactus-node[.exe], SHA256SUMS).
// Empty: downloads are off.
NodeHelpersDir string `json:"node_helpers_dir"`
```

At start, galactusd reads `SHA256SUMS` and hashes each file once (six
files of about 9 MB). If any file does not match, it refuses to serve that
file and logs why. It never hashes per request. The directory is a
read-only store path, so nothing can change it underneath a running
server.

The six cross builds cost a few minutes of Go compilation on a deploy.
Build them on the deploying machine (`nixos-rebuild --build-host`) or take
them from a binary cache, not on the 8 GB server.

### 10.2 Routes

The routes are on the **web listener**, the UI host behind Caddy, for
example `https://galactus.example.org`. They are not under `/api/v1`, and
they need no login.

| Method | Path | Response |
|---|---|---|
| GET, HEAD | `/node/v1/download/{os}/{arch}` | the binary |
| GET, HEAD | `/node/v1/download/{os}/{arch}.sha256` | `text/plain`: `<hex>  galactus-node-{os}-{arch}[.exe]\n` |
| GET, HEAD | `/node/v1/download/SHA256SUMS` | `text/plain`, the whole file |
| GET, HEAD | `/node/v1/install/{linux.sh,macos.sh,windows.ps1}` | the installer script, `text/plain; charset=utf-8` |

`{os}` is one of `linux`, `darwin` or `windows`, and `{arch}` is `amd64` or
`arm64`. Anything else gets `404` with
`{"error": "...", "available": ["linux/amd64", ...]}`. The binary response
has these headers:

```
Content-Type: application/octet-stream
Content-Disposition: attachment; filename="galactus-node-linux-amd64"
Content-Length: 8643248
ETag: "<sha256 hex>"
Repr-Digest: sha-256=:<base64 of the sha256>:
X-Galactus-Helper-Version: 0.1.0-<rev>
Cache-Control: no-cache
X-Content-Type-Options: nosniff
```

Serve it with `http.ServeContent`, which handles `HEAD`, `Range` and
`If-None-Match`. The routes are unauthenticated: the helper is open source,
and a new machine has no credential before it enrols. Rate-limit them per
client address, for example 30 requests per minute, and log each download.

The same routes should also be mounted on the **node listener**. Enrolled
helpers reach it with the pinned CA, which is what a future self-update
would use (see the maintainers' notes).

Why the web listener: its certificate comes from a public CA (ACME), so
`curl` and `Invoke-WebRequest` verify it with the system's trust store and
need no flags. The node listener presents a certificate from galactusd's
private node CA. A machine that is not enrolled does not trust that CA
yet. Its fingerprint is in the token, but neither curl nor PowerShell 5.1
can pin a CA fingerprint from a one-liner.

### 10.3 The enrol dialog

`POST /api/v1/nodes/enrol-token` (docs/API.md) returns more fields. The
`install` field is new; `token` and `command` exist today:

```json
{
  "token": "...",
  "command": "galactus-node enrol --server https://galactus.example.org:8421 --token ...",
  "helper_version": "0.1.0-abc123",
  "install": {
    "linux-amd64": {"url": "https://galactus.example.org/node/v1/download/linux/amd64",
                    "sha256": "<hex>",
                    "installer_url": "https://galactus.example.org/node/v1/install/linux.sh",
                    "installer_sha256": "<hex>",
                    "command": "<the one-liner below>"},
    "...": {}
  }
}
```

The dialog shows a tab per OS with a selector for amd64 or arm64. Each tab
shows one command, a copy button, and both checksums in plain text. Linux
example; macOS is the same with `macos.sh` and `shasum -a 256 -c`:

```sh
curl -fsSLo galactus-install.sh https://galactus.example.org/node/v1/install/linux.sh &&
echo "<installer sha256>  galactus-install.sh" | sha256sum -c - &&
sh galactus-install.sh --url https://galactus.example.org/node/v1/download/linux/amd64 \
  --sha256 <binary sha256> --node-url https://galactus.example.org:8421 --token <token>
```

Windows (PowerShell 5.1):

```powershell
$f="$env:TEMP\galactus-install.ps1"; iwr -UseBasicParsing https://galactus.example.org/node/v1/install/windows.ps1 -OutFile $f; if ((Get-FileHash $f -Algorithm SHA256).Hash -ne '<INSTALLER SHA256>') { throw 'installer checksum mismatch' }; powershell -ExecutionPolicy Bypass -File $f -Url https://galactus.example.org/node/v1/download/windows/amd64 -Sha256 <binary sha256> -NodeUrl https://galactus.example.org:8421 -Token <token>
```

The one-liners never pipe a download into a shell. The installer lands in
a file, its checksum is checked, and only then is it run. The installer in
turn checks the binary's checksum. The installers already accept every
option these commands use; nothing in `packaging/` has to change.

### 10.4 Security considerations

- **Transport.** Both downloads come over TLS from the same host the owner
  is logged in to, verified against public roots.
- **What the displayed checksum buys.** The UI shows the checksum over the
  authenticated UI session, and the installer verifies it. That catches a
  file that differs from the one the owner was shown: a truncated
  download, a caching or intercepting proxy that serves something else, a
  CDN in front of the host, or a file swapped between dialog and download.
  It does **not** protect against a compromised control plane, which would
  serve a matching checksum. That is not a new trust root: such a control
  plane already runs arbitrary jobs on every enrolled node.
- **Enrolment is authenticated separately.** The token embeds the node
  CA's fingerprint, and `enrol` checks it before sending the token. Even a
  download path with a trusted intercepting proxy (a corporate MITM CA)
  cannot redirect the enrolment to another server.
- **The token appears in the command line.** It lands in shell history
  and, while the installer runs, in the process list. It is single-use and
  short-lived, so the exposure is small. In bash, a leading space keeps the
  command out of history when `HISTCONTROL=ignorespace`. Better: the
  helper reads the token from an environment variable or stdin (see the
  maintainers' notes). The token must never be part of a download URL,
  because URLs end up in access logs.
- **Unauthenticated downloads** reveal the helper version to anyone who
  asks. That is acceptable for open-source software. If not, require
  `?token=` checked without consuming it, and accept the logging problem
  above.
- **Later: signed releases.** A signature key whose fingerprint is
  embedded in the token, like the CA, would let the installer verify
  binaries independently of the server that serves them.

## For maintainers

**The release and its key.** `.github/workflows/node-release.yml` builds the
helpers from every relevant change on main, tests those files on Linux, macOS
and Windows, then signs the list of their checksums
(`galactus-node-release.signed`) and publishes it as the release `node`.
`just node-signing-key` makes the key, once: the private half goes straight into
the secret of the GitHub environment `node-release`, which only the main branch
can use; the public half is added to `internal/node/update/keys.txt` and has to
be committed. Without a key files are published unsigned and helpers do not
update. To replace a key, add the new one, wait until all helpers have updated,
sign with the new one, then remove the old line. Whoever can push to main can
run code on every node that updates itself, as the tests decide only whether a
build works.

**The bundled programs.** `just node-tools` renews bubblewrap and pasta from the
locked nixpkgs; do that after `nix flake update`, or the `node-tools` check fails.

**Files:**

| File | What it is |
|---|---|
| `packaging/linux/install.sh`, `uninstall.sh` | POSIX sh installer and uninstaller for systemd distributions |
| `packaging/linux/galactus-node.service` | the user unit, commented; also embedded in `install.sh` |
| `packaging/macos/install.sh`, `uninstall.sh`, `org.galactus.node.plist` | LaunchAgent; the plist is also embedded in `install.sh` |
| `packaging/windows/install.ps1`, `uninstall.ps1` | PowerShell 5.1; `install.ps1` writes `run-node.ps1` |
| `packaging/check.sh` | static checks; the embedded unit and plist must equal the standalone files |
| `packaging/release.sh` | builds all six helpers through the flake, writes `SHA256SUMS`, optional `gh release create` |
| `packaging/github/release.yml` | release workflow on tags; inert until copied to `.github/workflows/`; pin its actions to commit SHAs first |

**Checks.** Run `sh packaging/check.sh` after changing anything in
`packaging/`. Edit the unit or the plist in both places, the standalone
file and the copy in `install.sh`; `check.sh` fails if they differ. The
PowerShell checks need PSScriptAnalyzer from the PowerShell Gallery
(network access):

```sh
HOME=$(mktemp -d) nix shell nixpkgs#powershell -c pwsh -NoProfile -Command '
  Install-Module PSScriptAnalyzer -Scope CurrentUser -Force
  Invoke-ScriptAnalyzer -Path packaging/windows/install.ps1
  Invoke-ScriptAnalyzer -Path packaging/windows/install.ps1 -IncludeRule PSUseCompatibleSyntax,PSUseCompatibleCommands `
    -Settings @{ Rules = @{ PSUseCompatibleSyntax = @{ Enable = $true; TargetVersions = @("5.1") };
      PSUseCompatibleCommands = @{ Enable = $true; TargetProfiles = @("win-48_x64_10.0.17763.0_5.1.17763.316_x64_4.0.30319.42000_framework") } } }'
```

**Testing the Linux installer** without touching your machine: run a
distribution image with systemd as PID 1 in rootless podman, as an
unprivileged user inside it. Nested rootless podman needs some help that a
real machine does not:

- `--privileged` (still only your own privileges)
- a subordinate id range inside the container's 65536 ids, for example
  `alice:10000:50000`
- `newuidmap` and `newgidmap` with file capabilities instead of setuid
- `fuse-overlayfs`, because the container's own root is overlayfs

**Released binaries** are named `galactus-node-<os>-<arch>[.exe]`, without
a version, so that `releases/latest/download/<name>` is a stable URL. The
version is in `galactus-node version` and in the release title.
