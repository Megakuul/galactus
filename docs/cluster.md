# The production cluster

A few servers that together run what your projects deploy, so that not every
project needs a server of its own. You rent the servers (Hetzner or anybody
else), Galactus installs NixOS on them, decides which service runs where,
moves services when a server is emptied or gone, and lets every server answer
for every domain.

It is not for Galactus itself and not for [fleet machines](machines.md),
which lend compute to agents. It is also not Kubernetes: no containers, no
overlay of controllers, nothing to operate on the servers. A service is a
systemd unit running a package of the project's flake. The orchestrator is a
part of galactusd (`internal/deploy/cluster*.go`).

The servers do not depend on the control plane to keep running: while it is
away, services stay up, restart after a crash or a reboot, and domains are
served. Only moving and deploying need it.

## Add servers

**Deploy > Cluster > Add a server.**

- **Install a new server.** It may run any Linux, for example the rescue
  system. Galactus logs in over SSH with a key from its key store, shows the
  host key and the disks, asks which disk to erase, installs `dataplane/cluster`
  with nixos-anywhere and adds the machine. The server compiles its own
  system; it needs 1.5 GB of memory. Several servers can be installed at the
  same time, each in its own dialog
  ([machines.md](machines.md#from-the-console)).
- **It is a cluster machine already.** Either installed by hand:

  ```sh
  nix run github:megakuul/galactus#install-cluster-machine -- root@192.0.2.10 \
    --ssh-key ~/.ssh/id_ed25519 \
    --authorized-key "ssh-ed25519 AAAA... galactus" --name node-1
  ```

  or a NixOS of your own that imports `galactus.nixosModules.cluster-base` and
  sets `services.galactus-cluster-machine = { enable = true; authorizedKeys = [ ... ]; }`.

If your provider has a firewall in front of the servers, open TCP 22, 80 and
443, and UDP 443 and 51871, between the servers and for the control plane.

One server is enough to start with; from two on, services can move.

Adding and removing servers asks for your passkey. Galactus holds a root key
to every server of the cluster.

## Declare services

In the project's `galactus.json`. A project may have `targets`, `cluster`, or
both.

```json
{
  "version": 1,
  "cluster": {
    "services": {
      "web": {
        "package": "web",
        "command": ["bin/web", "--production"],
        "memory_mb": 512,
        "domains": ["shop.example.org"],
        "health_path": "/healthz",
        "env": { "LOG_LEVEL": "info" }
      },
      "store": { "package": "store", "memory_mb": 1024, "persistent": true }
    }
  }
}
```

| Field | Meaning | Default |
|---|---|---|
| `package` | a package of the project's flake (`packages.<system>.<name>`) | the service's name |
| `command` | program inside the package, and its arguments | `bin/<package>` |
| `memory_mb` | reserved on the machine, and the hard limit | 256 |
| `domains` | host names requests arrive for | none: only other services reach it |
| `health_path` | must answer with 2xx or 3xx before a version counts as good. Without it any answer below 500 will do for a service with domains; one without either has to stay up for ten seconds | |
| `health_timeout_seconds` | how long to wait for that | 60 |
| `env` | environment variables. The file is in the repository: no secrets | |
| `persistent` | the service has a directory that is kept, backed up and moved with it | false |

What a service gets in its environment:

- `HOST` and `PORT`: **it must listen there.** `HOST` is the machine's address
  in the private network. The port stays the same when the service moves.
- `GALACTUS_<NAME>_ADDR`: `host:port` of each other service of the project
  (`GALACTUS_STORE_ADDR`). It changes when that service moves; services that
  use it are restarted then.
- `STATE_DIRECTORY` for persistent services: the directory to keep data in,
  also the working directory. Everything else is read-only, except `/tmp`.

Each service runs under a user of its own, without privileges, and cannot
read the machine's keys.

## Deploy

The cluster is a production target named `cluster`: `galactus deploy cluster`
in a session, **Deploy…** in the console, `/deploy` on Discord. History, logs,
`rollback`, and the automatic backup before each deployment work as for other
[targets](deployments.md). For a deployment, Galactus

1. checks the declaration, that domains are not taken by another project, and
   that every service has a place;
2. backs up the persistent services. A session cannot skip that. Without the
   `backup_production` storage a deployment with persistent services is refused,
   unless you skip the backup yourself;
3. builds every package on the machine it will run on;
4. starts the new versions and checks their health. If one fails, all services
   of the project go back to what ran before;
5. removes services the project no longer declares. Their data stays on the
   machine.

A stateless service that changes machines starts on the new one first, and
requests follow once it is healthy. Where a service stays, it is restarted, and
the proxy holds requests for up to 20 seconds meanwhile.

`galactus rollback cluster` returns to the version before. Data is not touched.

## Where services run

A service goes to the machine with the most memory not yet reserved. A machine
offers its memory minus 768 MB for the system and for builds. CPU is not
counted; it is shared fairly by the kernel. A service keeps its machine while
it fits; one with data only leaves it when it is moved.

**Moving.** The menu of a service moves it. The menu of a server empties it:
everything on it moves elsewhere, and nothing new is placed there. Do that
before you remove or reinstall a server. For a persistent service this means a
short outage: it is stopped, its data is copied, and it starts on the other
machine.

**A server that is gone.** Galactus looks at every server each 30 seconds.
After three minutes of silence

- its stateless services start on the remaining servers, as far as there is
  room. They are built there first, which takes as long as a build takes;
- its persistent services wait for you. Moving one by itself could start it
  twice, or with old data. If the server does not come back, move the service
  and confirm **Start from the backup**. What was written since that
  backup is lost.

If no server answers, the fault is more likely on the control plane's side,
and nothing is moved. When a silent server comes back, it is told what it
should run now, and stops the rest.

## Domains

Every server runs a reverse proxy (Caddy) that knows all domains and passes
requests on through the private network. So point the DNS records of your
domains to any one of the servers. That server fetches the certificates from
Let's Encrypt when the first request arrives.

If that server is gone, point the records to another one. **This is the one
step that is not automatic.** Keep the TTL of the records short, or use your
provider's load balancer or floating address in front of the servers (TCP
80 and 443, passed through).

## Limits

- **No store for secrets.** Do not put secrets in `galactus.json`. A persistent
  service can read them from a file you place in its directory.
- **The base system does not update itself.** On the server:
  `nix flake update --flake /etc/nixos && nixos-rebuild switch --flake /etc/nixos#machine`.
  It leaves the services alone. Empty the server first if it needs a restart.
- **One copy of each service.** There is no load balancing between copies.
- Services of different projects can reach each other's ports in the private
  network. Do not rely on the network alone for protection.
- A backup is taken while the service runs. A database has to survive being
  copied like after a power cut (SQLite and PostgreSQL do), or write its own
  dumps.
- Sessions can deploy and roll back, but cannot read a service's output other
  than what a failed health check puts into the deployment's log.

## How it works

| On a server | |
|---|---|
| `/etc/nixos` | the base system (`dataplane/cluster`), yours to edit |
| `/etc/systemd/system.control/galactus-app-<id>.service` | one unit per service, written by Galactus |
| `/var/lib/private/galactus-app-<id>` | data of a persistent service |
| `/var/lib/galactus-cluster` | the private key of the network, peers, Caddyfile, and links that keep the packages from being garbage-collected |
| `galactus-cluster-net.service` | WireGuard, interface `galactus0`, 10.87.0.0/24 |
| `galactus-cluster-proxy.service` | Caddy |

The control plane keeps the machines and the services as records. After every
change, and every 30 seconds, it derives from them what each server should
have and writes it as a whole. A server that missed a change is right again
after the next look; nothing has to be repaired by hand. Files that did not
change restart nothing.

The commits that run are kept as archives in `<data>/deploy/cluster`, so a
service can be built on another server even when the branch it came from is
gone.

To look at a server: `journalctl -u galactus-app-<id>`,
`systemctl status galactus-cluster-proxy`, `wg show`. The id is in the unit
names; `systemctl list-units 'galactus-app-*'` shows project and service.

## Tests

- `go test ./internal/deploy -run Cluster`: placement, deployments that fail
  halfway, moves, failover, emptying and restarts of galactusd, against fake
  servers; the scripts themselves run in a real shell.
- `nix build -L .#checks.x86_64-linux.cluster`: three virtual servers with real
  WireGuard, Caddy, systemd and restic, one of which dies. Needs KVM.
- `just test-rollout`: among others `TestClusterInstall` and
  `TestServerInstallOddKeys`, which install a virtual server, from a rescue
  system and from a running one with its SSH keys in an unusual place, and add
  it to the cluster. Needs KVM.
