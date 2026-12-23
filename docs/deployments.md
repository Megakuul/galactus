# Deployments

Requirement R10, decisions D14 to D17. Implemented by `internal/deploy`
(`core.Deployments`), the NixOS module `nix/deploy-target.nix` and the VM
test `nix/tests/deploy.nix`.

A **target** is a NixOS server that runs a project for weeks or months. The
control plane holds an SSH key for it, pushes the project's flake to it,
builds the system there and activates it. Agents may deploy to every target,
production included, without approval (D15). Two things protect the owner
from a bad unattended deploy, and the design puts their correctness first:

- **Automatic revert.** A new system only stays if the control plane can log
  in again afterwards and the project's health check passes. Otherwise the
  target returns to the previous system by itself.
- **Backups.** The project declares its data. It is backed up, encrypted, on a
  schedule and before every production deploy. Restoring is the user's
  action only.

Several servers that share the services of many projects are the
[production cluster](cluster.md). To everything below it is one more
production target, named `cluster`, except that it runs services and not a
whole NixOS system: there is no flake attribute, no guarded activation (a
version that does not work is replaced by the one before), and no `exec`.

## Keys

`GenerateKey` creates an Ed25519 key; `ImportKey` takes an unencrypted
OpenSSH or PEM private key (Ed25519, ECDSA, RSA from 2048 bits). Either way
the key is stored in OpenSSH format as

    <data_dir>/deploy/keys/<key id>      mode 0600, directory 0700

and nowhere else. Session sandboxes mount a project checkout, never the data
directory. The only reader is the `ssh` client started by `internal/deploy`,
which gets the path through `-i` and runs with an environment of `PATH` and
locale only (no `SSH_AUTH_SOCK`, `IdentityAgent=none`, `ForwardAgent=no`).
No method returns the private half, and it does not appear in logs, audit
entries, bus events or errors; an import that fails says why without quoting
the input. A key cannot be deleted while a target uses it.

The public half (`SSHKey.PublicKey`) goes into the target's
`authorized_keys`, normally through the module option shown below.

## Targets

port, login user, key, and the pinned host key. `AllowExec` decides whether
agent sessions may run commands on it. It is a plain boolean: `PutTarget`
with an empty ID (a new target) sets it on for a test target and leaves it
as sent, normally off, for a production target; `PutTarget` for an existing
target stores exactly what is sent.
production targets with it off.

The user must be root or have sudo without a password. Everything Galactus
does as root goes through `sudo -n`, which fails instead of prompting.

### How the control plane connects

The system `ssh` is started with exactly these properties:

| Option | Why |
|---|---|
| `-F none` | no user or system ssh config takes part |
| `BatchMode=yes`, public key only | never prompts, never falls back to passwords |
| `StrictHostKeyChecking=yes`, `UserKnownHostsFile=<per target>`, `GlobalKnownHostsFile=/dev/null`, `HostKeyAlias=galactus-<id>`, `HostKeyAlgorithms=<type of the pin>` | only the pinned host key is accepted |
| `IdentitiesOnly=yes`, `IdentityAgent=none`, `-i <key file>` | exactly one key, no agent |
| `ForwardAgent=no`, `ForwardX11=no`, `ClearAllForwardings=yes` | nothing is forwarded |
| `ControlMaster=auto`, `ControlPath=<data_dir>/deploy/cm/%C`, `ControlPersist=60` | one connection is reused; the socket directory is 0700 |
| `ConnectTimeout=15`, `ServerAliveInterval=15`, `ServerAliveCountMax=3` | a dead target is noticed within a minute |

The known_hosts file of a target is regenerated from the pinned key before
every connection; the pin itself lives in the target record.

The remote command is always the fixed words `bash -s` (or
`sudo -n -- bash -s`). What should run travels as a script on standard
input. No project data, path or argument is ever part of the command line
that the target's login shell parses, so that shell's quoting rules do not
matter, and secrets are not visible in a process list.

### Host key pinning

`CheckTarget` on a target without a host key makes the first contact, accepts
the key the server presents, proves that the login works, and stores the key
(trust on first use). Compare the fingerprint with the server's if the
network between them is not trusted.

From then on a different key is a hard error (wrapping `core.ErrHostKeyChanged`)
for every operation. Nothing is sent to the server. The error names both
fingerprints and says what to do: if the server was reinstalled, clear the
pin (save the target with an empty `host_key`) and check again. Galactus
never replaces a pin by itself. Deploy, Rollback, Exec, Backup and Restore
refuse a target that was never checked.

`CheckTarget` also reports the NixOS version, the platform, the running
system path, and says in `TargetInfo.Error` when the server is not NixOS or
the user cannot activate.

### Preparing a target

Import the module in the target's NixOS configuration, which is the
configuration the project's flake exposes for it:

```nix
{
  imports = [ galactus.nixosModules.deploy-target ];
  services.galactus-deploy-target = {
    enable = true;
    authorizedKeys = [ "ssh-ed25519 AAAA... galactus" ];
  };
}
```

It installs restic, the scheduled backup job and the login key, and asserts
that `system.switch.enable` and `nix.enable` are on. The very first
generation has to be installed by hand (or `nixos-anywhere`); from then on
Galactus deploys.

## The deploy declaration: `galactus.json`

A project describes its targets, and its services in the
[cluster](cluster.md#declare-services), in `galactus.json` at the root of its
repository. The file is read from the commit being deployed. Agents write
this file, so parsing is strict: unknown fields, wrong types and unsafe
values are errors that name the path (`targets.prod.state.directories[0]`),
say what is allowed, and are reported all at once.

```json
{
  "version": 1,
  "targets": {
    "prod": {
      "flake_attr": "web",
      "state": {
        "directories": ["/var/lib/app", "/srv/uploads"],
        "databases": [
          {
            "name": "app",
            "dump": "runuser -u postgres -- pg_dump -Fc app",
            "restore": "runuser -u postgres -- pg_restore --clean --if-exists -d app"
          }
        ],
        "services": ["app", "app-worker"]
      },
      "backup": {
        "retention": { "keep_last": 5, "keep_daily": 7, "keep_weekly": 4, "keep_monthly": 6 }
      },
      "health_check": {
        "command": "curl -fsS http://127.0.0.1:8080/health",
        "timeout_seconds": 10,
        "retries": 5,
        "interval_seconds": 3
      },
      "pre_activate": [],
      "post_activate": ["app-migrate"],
      "confirm_timeout_seconds": 300
    },
    "staging": {}
  }
}
```

| Field | Meaning | Default |
|---|---|---|
| `version` | format version, must be `1` | required |
| `targets.<name>` | one entry per Galactus target name the project deploys to | required for a target once the file exists |
| `flake_attr` | attribute under `nixosConfigurations` | the target name |
| `state.directories` | absolute paths holding the project's persistent data | none |
| `state.databases[]` | `name`, `dump` (shell command writing a consistent dump to stdout), `restore` (shell command reading that dump from stdin) | none |
| `state.services` | systemd units stopped while a restore replaces the data (`.service` is assumed) | none |
| `backup.retention` | restic `--keep-last/-daily/-weekly/-monthly` | 5 / 7 / 4 / 6 |
| `health_check.command` | shell command run on the target as root; healthy when it exits 0 | no health check |
| `health_check.url` | instead of `command`: fetched from the control plane; healthy on a 2xx answer. Restricted to the target itself, see below | |
| `health_check.timeout_seconds`, `retries`, `interval_seconds` | per attempt, attempts, pause between | 10, 5, 3 |
| `pre_activate[]` | shell commands on the target after the build, before activation; a failure aborts with nothing changed | none |
| `post_activate[]` | shell commands after activation, before the health check; a failure reverts | none |
| `confirm_timeout_seconds` | the confirm window, see below (30 to 3600) | 300 |
| `public_hostnames[]` | fully qualified DNS names under which the target itself is reachable; they only widen what `health_check.url` may address | none |

Rules worth knowing:

- Commands run as root through `bash -c`; use `runuser -u <user> --` to drop
  privileges.
- Directories must be clean absolute paths and may not be `/` or lie under
  `/nix`, `/etc`, `/run`, `/tmp`, `/boot`, `/proc`, `/sys`, `/dev`, `/bin`,
  `/usr` or Galactus' own `/var/lib/galactus-deploy`.
- Do not list the data directory of a running database server as a
  directory; declare a database with a dump command instead. Files are
  snapshotted while services run.
- The worst-case health check (`retries x timeout` plus pauses) must leave
  30 seconds of the confirm window; otherwise the file is rejected with the
  number to use.
- A URL health check is a request made by galactusd, from outside every
  sandbox, on the word of a file an agent wrote. It may therefore only
  address the target itself: the URL's host must be the target's registered
  host, or one of the target's `public_hostnames`. Whatever the name, the
  connection is only made to an IP address the target's registered host
  resolves to, redirects are not followed and no proxy is used. A URL that
  points anywhere else is rejected when the deploy is requested, with the
  advice to use a `command` check (which runs on the target and can `curl`
  what it likes). A service behind a load balancer or CDN with another
  address than the server needs a `command` check too.
- A project without `galactus.json` can still be deployed: no state, no
  health check, `flake_attr` = target name. Once the file exists it must
  name the target (an empty object is enough), so a typo in a target name
  is noticed.

`DeployRequest.FlakeAttr` overrides `flake_attr`.

## What a deployment does

`Deploy` validates what can be refused at once (unknown project or target,
host key not pinned, target busy, bad ref, invalid declaration) and returns
an error for those. Otherwise it returns the deployment in state `pending`
and continues in the background. Every state change is published on
`core.TopicDeployment`; the output is appended to
`<data_dir>/deploy/logs/<deployment id>.log` (capped at 16 MiB), which
`Logs` reads and can follow until the deployment ends.

```
pending -> [backing_up] -> building -> activating -> live
                 \             \            \
                  +-------------+------------+-----> failed
```

1. **Commit.** `Ref` if given, else the tip of the session's branch, else
   the tip of the default branch. The projects service resolves it
   (`ResolveCommit`, a method of `internal/project` outside `core.Projects`
   that this package asks for at run time; without it a deploy is refused
   with a clear error, no path is guessed). Only committed content is
   deployed: the
   copied from a working directory. The export runs through an empty
   repository owned by Galactus that borrows the project's objects, so
   filters or other commands in a session's own `.git/config` do not run on
   the control plane. Submodules are not exported.
2. **Declaration.** `galactus.json` of that commit.
3. **Probe.** The running system path is recorded as `PreviousSystem`.
4. **Backup** (production targets, unless the owner set `SkipBackup`). See Backups. If
   state is declared and the backup cannot be made, the deployment fails
   here with nothing changed.
5. **Build, on the target.** The tree is streamed over SSH into
   `/var/lib/galactus-deploy/projects/<project>/src/<commit>` and built with
   `nixos-rebuild build --flake path:<dir>#<flake_attr>` (falling back to
   the equivalent `nix build` of
   `nixosConfigurations."<attr>".config.system.build.toplevel` if the target
   has no `nixos-rebuild`). The result link in
   `projects/<project>/build/result` keeps the closure alive. A failed build
   changes nothing.
6. **`pre_activate`** commands.
7. **Guarded activation**, next section.
8. Afterwards: the scheduled backup's script and credentials on the target
   are refreshed for the new commit, old source trees are removed. Problems
   here are warnings in the log; the deployment is already live.

One deployment, rollback, backup or restore runs per target at a time; a
second one gets `core.ErrConflict`.

For a deploy on behalf of a session, the session is loaded from the store,
must belong to the project (`core.ErrForbidden` otherwise), and its working
tree is looked up by `Session.Checkout()`, so a session that took over
another one's checkout after a handoff deploys that branch.

Requests that are wrong in themselves (bad target or key name, unknown key,
invalid declaration, a ref that names no commit, a malformed snapshot ID, an
empty command) return errors wrapping `core.ErrInvalid`, with a message
meant for the person or agent who made the request.

### Guarded activation and automatic revert

This is the deploy-rs "magic rollback" idea, built from systemd units so that
it needs nothing installed on the target.

1. **Arm.** Before anything changes, the control plane writes a small revert
   script to `/run/galactus-deploy/<deployment>/revert.sh` and schedules it
   with a transient systemd timer:
   `systemd-run --unit=galactus-revert-<id> --on-active=<confirm window>`.
   The script runs `<previous system>/bin/switch-to-configuration test`. It
   belongs to the target: once armed it fires whether or not the control
   plane, the network or sshd are still there. If the previous system cannot
   be re-activated (no `switch-to-configuration`), arming fails and nothing
   is activated.
2. **Activate.** `<new system>/bin/switch-to-configuration test` runs in its
   own transient service (`systemd-run --wait --service-type=exec`, the way
   `nixos-rebuild` itself starts it), so it runs to its end even if it
   restarts sshd or the network and the connection dies. `test` activates
   the system without touching the boot default.
3. **Confirm over a new connection.** The shared SSH connection is closed.
   Over fresh connections the control plane checks that the activation
   finished with exit status 0 and that the target runs the new system. A
   connection that existed before would prove nothing: a firewall change
   that locks everyone out leaves established connections alive.
4. **`post_activate`**, then the **health check**, each attempt again over a
   new connection (or from the control plane for a URL check).
5. **Commit.** One script on the target: mark the deployment committed, stop
   the revert timer, check that the running system still is the new one,
   then `nix-env -p /nix/var/nix/profiles/system --set <system>` and
   `switch-to-configuration boot`. Only now is the new system the boot
   default. If that last step fails, the commit is withdrawn and the target
   is reverted.

If any of 2 to 5 fails, the control plane runs the revert immediately when it
can reach the target, and verifies the result. If it cannot reach the target,
it waits: the timer reverts at the end of the confirm window, the target
becomes reachable again, and the result is verified then. The deployment ends
`failed`, and `Error` says why and what became of the target, for example:

    the target could not be confirmed within the confirm window: ssh
    connection failed: ...; the target runs the previous system
    /nix/store/...-nixos-system-... again

A target that stays unreachable past the window plus two minutes ends the
deployment too, stating that the outcome could not be verified. A revert that
ran but did not bring the previous system back is reported as `REVERT
FAILED ... needs attention`.

Properties that follow from the order of steps:

- Until the commit, the boot default is the old system. A target that
  reboots or loses power mid-deploy comes back on the old system.
- The timer and a revert requested by the control plane cannot both run
  (a lock directory); a timer that fires after the commit does nothing (the
  committed marker). The commit refuses if the revert has already started.
- The confirm window (`confirm_timeout_seconds`, default 300) covers the
  activation, the confirmation and the health check. The commit is not
  started in its last 15 seconds.
- A non-zero exit of `switch-to-configuration` is a failed deployment, also
  the "some units failed to start" status 4.
- Changes that need a reboot (kernel, initrd) become the boot default but
  are not running after a deployment, as with `nixos-rebuild switch`.

### What a failed deployment says about the target

`Deployment.Error` is for people. Programs read `Deployment.Outcome`, which
is set on every failed and every canceled deployment and empty otherwise:

| Outcome | Meaning | When |
|---|---|---|
| `unchanged` | nothing was activated; the target runs what it ran before | any failure before the activation starts (unreachable target, backup, build, `pre_activate`, arming refused), also when galactusd restarted in that phase; and when the revert was armed but the activation never started and the target was then verified |
| `reverted` | the new system was started and the target verifiably runs the previous one again | failed activation, lost confirmation, `post_activate`, health check or commit failure, followed by a revert by the control plane or the target's timer, or by a reboot into the old system |
| `unknown` | what the target runs could not be established, or it is neither what it should be: someone must look | the target stayed unreachable past the revert time, the revert's result could not be read, or the revert ran and the target still does not run the previous system (`REVERT FAILED`) |

`reverted` and `unchanged` are only reported after the target itself showed
its running system. Whether the activation had started is saved before it is
started, so the distinction survives a restart of galactusd.

`Deployment.Rollback` is true for the records created by `Rollback`,
whatever their end.

### Canceling

`Cancel` (`POST /api/v1/deployments/{id}/cancel`, the **Cancel** button in the
console) stops a deployment or rollback that has not ended. `Canceling` is
true until it has; then the state is `canceled` and the outcome says how far
it had come:

- Before the activation nothing has changed on the target. What the
  deployment still runs there (a backup, the build, a `pre_activate` command)
  is ended: it outlives the SSH connection, so everything a deployment starts
  carries `GALACTUS_DEPLOYMENT=<id>` in its environment, and Galactus
  interrupts the processes that have it (after 10 s with TERM, after 20 s with
  KILL). If that fails, the deployment is canceled all the same and `Error`
  says that a command may still be running. What a stopped `pre_activate`
  command did before stays done.
- From the activation on, the target is reverted as after a failed health
  check (`reverted`). If it cannot be shown to run the previous system again,
  the deployment is `failed` with the outcome `unknown`, not `canceled`.
- From the commit on, and while a failed deployment is being undone, it is too
  late: `Cancel` answers with a conflict.

In the cluster it is the same per project: until the new versions are routed
to, what ran before keeps running or is started again.

Only administrators can cancel, not sessions. An agent that follows the
deployment is told that the user canceled it and not to deploy again.

### galactusd restarting mid-deploy

A stopping galactusd does not fail its deployments; they stay recorded in
their running state. On start, each such deployment is resolved, and its
target stays reserved until that is done:

- If the revert had not been armed, nothing was activated: the deployment is
  marked failed without contacting the target. (Whether it was armed is
  saved before the timer is set.)
- Otherwise the target decides. If the commit had started there, it is
  completed and the deployment is `live`. If the target shows the timer
  already reverted, or it rebooted into the old system, the deployment is
  `failed` saying so. Anything else, typically an activation that finished
  but was never confirmed, is reverted now and marked failed. If the target
  cannot be reached until two minutes after the timer was due, the
  deployment is marked failed stating that the outcome is unverified.

No deployment stays pending forever.

## Rollback

`Rollback(project, target, session)` returns the target to the
`PreviousSystem` of the project's latest live deployment there. It goes
through the same guarded activation (arm, activate, confirm, health check,
commit), so a rollback that breaks the server is itself reverted. It builds
nothing. It returns at once with a new deployment record that ends in state
`rolled_back` (with `System` = the system returned to, `PreviousSystem` =
the one left, and `Commit` and health check of the deployment that
originally produced that system, if Galactus made it) or `failed`.

Two rollbacks in a row are refused: after a rollback, deploy a commit.
A rollback does not touch data. If the newer version migrated a database,
restore a backup as well; that is a separate decision for the user.

The old system must still be in the target's store. It is as long as it is a
generation of the system profile; `nix-collect-garbage -d` on the target
removes that guarantee.

## Commands on targets

`Exec` runs an argument vector on the target as the login user and streams
stdin, stdout and stderr; the remote exit status is returned. Nothing is
interpreted by a shell on the control plane. On the target the arguments are
single-quoted into one `exec` line read by `bash -s`; a fuzz test checks
that bash hands back exactly the bytes given. A NUL byte cannot be passed
and is refused.

The call ends when the remote command ends, also if the caller's stdin is
still open and silent; a stdin of `nil` gives the command an empty input.

With a session ID, `Exec` requires the target's `AllowExec` and otherwise
returns an error wrapping `core.ErrForbidden` without contacting the target.
Exit status 255 is reported as a connection failure, because that is how ssh
reports its own failures.

## Backups

Backups use restic. galactusd has two configuration sections of the same
shape, `backup` for **test** targets and `backup_production` for
**production** targets: a repository, its password file and an optional
credentials file (`KEY=VALUE` lines such as `AWS_ACCESS_KEY_ID`), plus the
schedule. They are meant to be different repositories with different
credentials. There is no fallback between them: a kind whose repository is
empty has no backups, and a target only ever receives the credentials of its
own kind. Within a repository, snapshots carry the tags `galactus`,
`project=<id>`, `target=<id>`,
`commit=<deployed commit>` and `reason=<manual|pre-deploy|pre-restore|scheduled>`,
and the restic host is the target name.

### Where restic runs, and why

restic runs **on the target** and writes directly to the repository. The
alternative, pulling the data through the control plane, would move every
byte twice and put the load on the smallest machine (R6.1); and scheduled
backups must not depend on the control plane being up.

That decides how the target gets the credentials:

- **On-demand backups** (before a production deploy, `Backup`, before a
  restore) and **restores**: the control plane sends the script over the
  SSH connection's standard input, with the repository URL, password and
  credentials as `export` lines at its top. They exist in that shell's
  environment for the one invocation. They are in no command line and in no
  file on the target.
- **Scheduled backups** need the credentials without the control plane.
  After each deployment that declares state, Galactus writes
  `/var/lib/galactus-deploy/projects/<project>/backup.env` (0600 root) and
  `backup.sh` next to it. The module's `galactus-backup.timer` runs every
  project's `backup.sh`. The schedule is the `schedule` of the same configuration section,
  delivered as a timer drop-in in `/etc/systemd/system.control`.

`backup.sh` is the same script text the control plane pipes for on-demand
backups, generated from the declaration of the deployed commit. There is one
implementation of "a backup", not one in Go and one in Nix; the module only
supplies restic and the timer. A target without the module still gets
on-demand backups if restic is installed, and the deployment log warns that
no scheduled backups run.

**Consequence to be aware of.** Root on a target that has scheduled backups
can read the password of the repository of that target's kind, hence the
snapshots of every project and target of that kind, and could delete them.
That is why the kinds are separate: a compromised test server cannot touch
production's backups. Between production targets the exposure remains; use
storage that enforces append-only access for the credentials you hand out
(restic's rest-server `--append-only`, or object lock on S3) if that
matters.

**When a target changes its kind**, the next deployment delivers the new
kind's credentials in place of the old ones. If the new kind has no
repository, or the deployed commit declares no state, the delivered
`backup.env` and `backup.sh` are removed instead, so the other kind's
credentials never stay on the server. Until that next deployment the old
file is still there: deploy right after changing a kind. Snapshots taken
under the old kind stay in the old repository and are not listed for the
target any more.

The delivered files belong to the project on that server. Registering one
server as two targets is not supported for backups: a deployment through
either record replaces or removes the files of the other.

### What a backup does

1. Open the repository; initialise it if it does not exist yet.
2. Run each database's `dump` command into a root-only staging directory.
   A command that fails or writes nothing fails the backup.
3. Take one restic snapshot of the declared directories plus the dumps.
   Dumps come first, so the snapshot never contains a dump newer than the
   files beside it.
4. Remove the staging directory, record the time in `backup.last_success`
   (or the reason in `backup.last_error`).
5. Apply the retention policy to this project's snapshots on this target
   (`restic forget --prune`). A failure here is a warning; the snapshot is
   already safe.

Backups of one project are serialised by a lock file. A declared directory
that does not exist is an error. The exception is the backup before the
*first* deployment of a project to a target, where data that does not exist
yet is skipped with a line in the log.

The backup before a production deploy covers the state declared by the
*running* deployment plus anything the new commit adds, and is tagged with
the running commit. If state is declared and `backup_production` has no
repository, the deploy fails before anything is changed and says so. If no
state is declared at all, the log says there is nothing to back up and the
deploy goes on. `SkipBackup` skips this backup, for the owner only: a
request that carries a session ID and sets it for a production target is
refused with an error wrapping `core.ErrForbidden`.

### Restore

`Restore(project, target, snapshot)` has no session parameter and must stay
that way: it replaces live data and is the user's decision. The agent-facing
API must not expose it. It is audited with an empty session.

1. The snapshot must carry this project's and this target's tags (another
   project's snapshot cannot be restored here) and contain every directory
   the running deployment declares. This is checked before anything is
   stopped.
2. The current data is backed up first (`reason=pre-restore`). This is best
   effort, because a restore is needed most when the data can no longer be
   dumped; the audit entry says whether it worked.
3. The declared services are stopped.
4. Each directory is restored in place with `restic restore --delete`, so
   it ends up exactly as in the snapshot. Each database's dump is fed to its
   `restore` command.
5. The services are started, also if a step failed.
6. The health check of the running deployment runs. A failure is returned
   as an error; the data stays restored.

### Status

`BackupStatus` reports whether backups are configured for the project on the
target (a repository is set and the running deployment declares state), the
last success, the last error and the number of snapshots. The last success
is read from the target, because the scheduled job runs without the control
plane. If the target cannot be reached, the last known values are returned
with a note in `LastError`. A target without an active backup timer is
reported in `LastError` too.

## Audit log

Every Deploy, Rollback, Exec, Backup and Restore writes one `AuditEntry`:
time, target, project, session (empty for the user), action, detail and
result. The entry is written when the action starts (`started`, then
`running` for deployments) and completed when it ends, so an action that was
cut short remains visible. Refused actions are recorded as well (`refused:`,
`rejected:`). For `exec` the detail is the quoted command line; output is
never recorded.

History is bounded. Per project and target the newest 50 finished
deployments are kept, with their logs; older ones are deleted, except the
record that describes what runs on the target now and the one that produced
the system a rollback would return to. The audit log keeps the newest 5000
entries per target.

## Where things are

Control plane, under `<data_dir>/deploy/` (0700):

| Path | Content |
|---|---|
| `keys/<id>` | private keys, 0600 |
| `known_hosts/<target id>` | generated from the pinned host key |
| `cm/` | SSH connection sockets |
| `logs/<deployment id>.log` | deployment output, 0600 |
| `git/` | the empty repository used to export commits |

Records are in the store's KV space, namespaces `deploy.keys`,
`deploy.targets`, `deploy.deployments`, `deploy.audit`, `deploy.backup`.

Target, root only:

| Path | Content |
|---|---|
| `/var/lib/galactus-deploy/projects/<project>/src/<commit>/` | source of the deployed commit |
| `.../build/result` | link to the built system |
| `.../backup.sh`, `backup.env` | scheduled backup script and credentials |
| `.../backup.last_success`, `backup.last_error` | result of the last backup |
| `/run/galactus-deploy/<deployment>/` | revert script and markers of one activation |
| `/etc/systemd/system.control/galactus-backup.timer.d/` | the delivered backup schedule |

## Why not `nixos-rebuild --target-host`

Checked against the nixpkgs revision this repository locks
(`nixos-unstable`, 2026-12), by reading `pkgs/by-name/ni/nixos-rebuild`:

- The Python rewrite that was introduced as `nixos-rebuild-ng` is the only
  `nixos-rebuild` now; 25.11 made it the default and the old script and the
  `system.rebuild.enableNg` switch are gone.
- Privilege elevation is `--elevate {none,sudo,run0}` with
  `--ask-elevate-password` (`-S`). `--sudo` and `--ask-sudo-password` remain
  as aliases; `--use-remote-sudo` is deprecated.
- `--no-reexec` replaces the deprecated `--fast`. Setting
  `_NIXOS_REBUILD_REEXEC=1` in the environment has the same effect.
- `--target-host` activates remotely, `--build-host` builds remotely; with
  both set to the target the build happens there. A flake build is
  `nix build --print-out-paths <flake>#nixosConfigurations."<attr>".config.system.build.toplevel`.
- It activates with `systemd-run --collect --no-ask-password --quiet
  --service-type=exec --unit=nixos-rebuild-switch-to-configuration --wait
  ... <system>/bin/switch-to-configuration <action>` and sets the profile
  with `nix-env -p /nix/var/nix/profiles/system --set <system>`.

Galactus does not call `nixos-rebuild switch --target-host` for three
reasons. It manages its own SSH connection and would need the key and
options handed over through `NIX_SSHOPTS`. It has no step between "activated"
and "boot default", which the automatic revert needs. And evaluating the
flake on the control plane is the heavy part R10.2 keeps off it. What
Galactus uses is `nixos-rebuild build --flake` **on the target** (with
`_NIXOS_REBUILD_REEXEC=1`, so the installed `nixos-rebuild` is used as is),
followed by the same `switch-to-configuration` and `nix-env --set` calls
`nixos-rebuild` would make, in the order described above.
## Shutting down

`Service.Close()` is an extra method beside `core.Deployments`; galactusd
calls it when it stops. It ends background work without failing running
deployments, which the next start resolves as described above.


## Not implemented

- **Building on a node** (`BuildOn` = node name). `PutTarget` rejects it
  with a clear error. The closure would have to travel node -> control
  plane -> target (the node must not hold the target's key), as a
  `nix-store --export` stream through `core.Nodes.Run`; whether Nix is
  reachable inside a node's job container is not settled, and the path
  could not be tested. Until then the target builds, which needs the
  target to have the memory to evaluate and build its own system.
- **Separate backup repositories per target or per project.** The split is
  per kind (test, production), see Backups.
- **Restoring to a different target**, or a subset of a snapshot.
- **A total size limit for logs.** Each log is capped and old deployments
  are pruned by count, not by bytes.
- Targets whose login environment has no `bash` on `PATH` (NixOS always
  has).

## Tests

`nix develop -c go test -race ./internal/deploy/...` runs, without network
or root:

- key handling and secrecy, target validation, declaration parsing with its
  error messages, quoting (with fuzz targets `FuzzShellJoin` and
  `FuzzParseDeclaration`);
- the pipeline against a fake target: success, every failure branch (backup
  fails, build fails, activation fails, activation locks the control plane
  out and the timer reverts, target never returns, health check fails,
  commit fails, revert fails), restart at each stage, rollback, one
  operation per target, logs, audit;
- the real `ssh` client against an SSH server inside the test process:
  the exact options, host key pinning and mismatch, re-pinning, connection
  reuse, `Exec` end to end, source upload;
- real restic against a local repository (skipped unless `restic` is on
  `PATH`: `nix shell nixpkgs#restic -c nix develop -c go test ...`): backup,
  tags, wrong password, retention, restore of files and a database dump,
  the scheduled script, and the service's backup/restore cycle.

`nix/tests/deploy.nix` is a two-machine NixOS VM test that runs the same
code through a small driver (`internal/deploy/cmd/deploy-vmtest`) against a
real NixOS target: deploy, deploy with backup, a deploy that closes the
firewall and is reverted by the target's timer, a failing health check,
rollback, backup and restore, the scheduled job, brokered commands, deploy
through sudo, and a changed host key.

The VM test runs without network: the target evaluates the flake itself, and
the systems it evaluates to are prebuilt and placed in its store, so the
build step finds every output present. Run it with
`nix build .#checks.x86_64-linux.deploy -L` once the flake exposes it (it
needs KVM and takes about five minutes).
