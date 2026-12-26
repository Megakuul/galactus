# Clusters

Requirement R10, decisions D66 and D92. Implemented by `internal/deploy`.

A cluster is a few servers that together run what your projects deploy, so
that not every project needs a server of its own. You rent the servers
(Hetzner or anybody else), Galactus installs NixOS on them, decides which
service runs where, moves services when a server is emptied or gone, and lets
every server answer for every domain. Clusters are the only place projects are
deployed to.

You can have several, for example one per provider, or one to try things on.
They share nothing: a server is in one cluster, and each cluster has its own
private network, proxies, ports and placement. A service never moves to
another cluster, and changing one does not hold up another. The keys and the
backup repository are shared.

It is not for Galactus itself and not for [fleet machines](machines.md),
which lend compute to agents. It is also not Kubernetes: no containers, no
overlay of controllers, nothing to operate on the servers. A service is a
systemd unit running a package of the project's flake. The orchestrator is a
part of galactusd (`internal/deploy/cluster*.go`).

The servers do not depend on the control plane to keep running: while it is
away, services stay up, restart after a crash or a reboot, and domains are
served. Only moving and deploying need it.

## Create a cluster

**Deploy > Clusters > New cluster**, with a name (lowercase letters, digits,
dashes) that no other has. Sessions deploy to it by that name. You can rename
it at any time; what runs there and its history stay. A cluster can be deleted
once it has no servers.

An installation from before there could be several has its servers in a cluster
named `hetzer`, with all history and backups. Rename it if you like.

## Add servers

**Deploy > Clusters > Add a server**, on the cluster it is for.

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
to every server.

### Keys and host keys

**Deploy > SSH keys** generates an Ed25519 key or imports an unencrypted one
(Ed25519, ECDSA, RSA from 2048 bits). It is stored as
`<data_dir>/deploy/keys/<id>` (0600) and nowhere else. No session, log or API
answer contains the private half, and a key cannot be deleted while a server
uses it.

A server's host key is pinned when it joins: the one you confirmed during the
installation, or the first one seen when it was a cluster machine already
(compare it if you do not trust the network between). From then on another key
is an error for everything that needs the server, and nothing is sent to it.
Galactus never replaces a pin by itself. If you reinstalled the server, it is a
new one: move its services away, remove it and add it again. If you did not,
find out who answers there.

## Declare services

You need not write this yourself. **Deploy** on a project whose default branch
has no `galactus.json`, or one that is refused, starts a session that writes it
with the packages it needs, ships it and deploys. The session is told not to
ask you about it. Started again while it works, you get to the same session.
From a session, **Deploy this branch** gives the task to that session. A commit
you name is deployed as it is, or refused.

The declaration is in `galactus.json` at the root of the project's repository. It names no
cluster: the same declaration is used for whichever one you deploy to. The file
is read from the commit being deployed. Agents write it, so unknown fields,
wrong types and unsafe values are errors that name the place and are reported
all at once. `targets`, from before there were clusters, is refused.

```json
{
  "version": 1,
  "cluster": {
    "services": {
      "web": {
        "package": "web",
        "command": ["bin/web", "--production"],
        "memory_mb": 512,
        "public": true,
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
| `public` | the project's [address](#the-address-of-a-project) leads to this service. One per project | false; without any, the only service with `domains` |
| `domains` | host names of your own requests arrive for | none |
| `health_path` | must answer with 2xx or 3xx before a version counts as good. Without it any answer below 500 will do for a service that is public or has domains; one without any of these has to stay up for ten seconds | |
| `health_timeout_seconds` | how long to wait for that | 60 |
| `env` | environment variables. The file is in the repository: no secrets | |
| `secrets` | names of the [secrets](#secrets) the service needs, such as `["STRIPE_KEY"]`. A deployment is refused while one has no value. `[]`: it gets none | every secret of the project |
| `persistent` | the service has a directory that is kept, backed up and moved with it | false |

What a service gets in its environment:

- `HOST` and `PORT`: **it must listen there.** `HOST` is the machine's address
  in the private network. The port stays the same when the service moves.
- `GALACTUS_<NAME>_ADDR`: `host:port` of each other service of the project
  (`GALACTUS_STORE_ADDR`). It changes when that service moves; services that
  use it are restarted then.
- `STATE_DIRECTORY` for persistent services: the directory to keep data in,
  also the working directory. Everything else is read-only, except `/tmp`.

- The project's [secrets](#secrets).

Each service runs under a user of its own, without privileges, and cannot
read the machine's keys.

## Secrets

API keys and passwords of an app do not belong into the repository. Enter them
in the console: **Secrets** on the project in **Deploy > Clusters**, in the project's
**Deployments** tab or in the Deploy dialog. They hold for one project in one
cluster, so a test cluster can have a test key. The services read them as
environment variables. Entering and deleting them needs the right to deploy and
your passkey.

- **A service that lists `secrets`** gets those and no others. Agents write the
  list for what the app cannot run without. While a listed one has no value,
  nothing is deployed or rolled back: the refusal names it, and the console asks for
  the value and then deploys. An [update of the default branch](#updates-of-a-project) that was
  refused is deployed by itself once you have entered it.
- **A service without a list** gets every secret of the project.
- **A new value** restarts the running services that get it, without a new
  deployment. Deleting one restarts them without it. Whether they are healthy
  with the new value is not checked: look at the service.
- **A value** is kept exactly as entered, line breaks included, up to 64 KiB. Only spaces
  around a value of one line, which slip in when copying, are dropped by the console.
  A project can have 100 in a cluster, 256 KiB together.
- Names consist of letters, digits and `_`. `PORT`, `HOST`, `STATE_DIRECTORY` and
  names that begin with `GALACTUS_` are taken.

**Who sees a value.** Nobody can read it again in the console, and neither the API, the audit
log nor a session has it; sessions see the names. In the log of a
deployment and in what a service prints, it is replaced by `[secret NAME]`. It is kept
on the control plane and on the servers where a service gets it, readable by root
or galactusd only, and not encrypted, like the SSH keys. The backup of Galactus itself
contains it; the backups of services do not.

What this does not do:

- **The app has the value and can send it anywhere.** Agents write the app and can
  deploy it, so enter only keys you trust the project's code with, limited to what it needs.
- Values shorter than 6 characters are not hidden in logs, nor is a value that the app
  prints changed (as base64, for example), or an old one that was replaced since.
- Only deployed services get them, no sessions, jobs or previews.
- A server that cannot be reached when a secret is deleted keeps its copy until it answers again.
  One that is taken out of the cluster while it does not answer keeps it for good: replace the keys then.

## Deploy

`galactus deploy CLUSTER` in a session, **Deploy…** in the console, `/deploy`
on Discord. `galactus clusters` lists the clusters and what of the project runs
there. Only committed content is deployed: the given commit, else the tip of the
session's branch, else the tip of the default branch. For a deployment,
Galactus

1. checks the declaration (see [above](#declare-services) for what happens
   without one), that no other project in this cluster has the domains, and
   that every service has a place;
2. backs up the persistent services. A session cannot skip that (D22). Without a
   [backup repository](#backups) a deployment with persistent services is
   refused, unless you skip the backup yourself;
3. builds every package on the machine it will run on;
4. starts the new versions and checks their health. If one fails, all services
   of the project go back to what ran before;
5. removes services the project no longer declares. Their data is
   [kept](#data-of-removed-services).

A cluster without servers refuses at once, and no session is started for it.

A stateless service that changes machines starts on the new one first, and
requests follow once it is healthy. Where a service stays, it is restarted, and
the proxy holds requests for up to 20 seconds meanwhile.

One deployment of a project runs per cluster at a time. Its states are
`pending`, `backing_up`, `building`, `activating`, then `live`, `failed` or
`canceled`. When it did not go live, the outcome says what the cluster runs now:

| Outcome | Meaning |
|---|---|
| `unchanged` | nothing was started; what ran before still runs |
| `reverted` | new versions were started and then taken back |
| `unknown` | not every server could be put back yet: have a look |

### Data of removed services

The data and backups of a service belong to its name in the project. When a service
with data is renamed, left out of `galactus.json`, no longer `persistent`, or
removed in the console, it stops, and its data stays on its server. **Data of
removed services** on the page of the cluster lists it. The next persistent
service of the project with that name gets the data back, on that server, and
its backups; so does a rollback. If the server does not answer or has no room
for it then, the deployment is refused instead of starting empty.

- **A session cannot leave data behind.** Its deployment is refused if a service with
  data would go. It keeps the name, or you remove the service on the page of the
  cluster first. A deployment you start yourself and a rollback are not refused.
- It is no longer backed up. The backups that exist stay in the repository.
- **Delete** there removes it from the servers for good, with your passkey. The backups
  stay in the repository, but the console does not list them any more. While its server does
  not answer this is refused.
- When you remove its server from the cluster, only the backups are left. A service of the
  name then starts empty, and you restore a backup from its menu.
- A project can only be deleted once its data here is.
- What was removed before 2026-12-25 is not listed. It is still on its server, under
  `/var/lib/private/galactus-app-<id>`.

**Rolling back.** `galactus rollback CLUSTER`, the project's **Deployments**
tab, or `/rollback` on Discord return to the version before. Data is
not touched: if the newer version changed the format of its data, restore a
backup as well. Two rollbacks in a row are refused; deploy a commit instead.

**Canceling.** The **Cancel** button stops a deployment or rollback until its
new versions are confirmed. What it still runs on the servers is ended too: it
outlives the SSH connection, so everything a deployment starts carries
`GALACTUS_DEPLOYMENT=<id>` in its environment and is interrupted, after 10
seconds with TERM and after 20 with KILL. Only you can cancel, not a session;
the agent is told so and not to deploy again.

**If galactusd restarts meanwhile**, the deployment goes on: what still runs of it
on the servers is stopped, and it starts again from the same commit. What is built
is not built twice, and the backup before it is made once. The log says so. Moves
and backups go on in the same way. A deployment that you canceled ends, and the
servers go back to what ran before. **If a server cannot be reached**, a
deployment, move, backup or restore is tried again for about nine minutes before it
fails.

History keeps the newest 50 deployments per project and cluster with their logs
(16 MiB each at most).

## Updates of a project

Every update of a project's default branch is deployed by itself in each cluster the project
runs in (`internal/deploy/follow.go`, D159). Galactus looks after each delivery, when the
project's services stop being busy, and every two minutes. If the branch moved several times
meanwhile, only its newest commit is deployed.

- A commit is tried once after it arrived on the default branch; what a session tried from its own
  branch before that does not count. If it fails, is canceled or is rolled back, the next commit is the
  next try. Only when servers could not be reached is the same one tried again, ten minutes
  later at the earliest and once all of them answer.
- One that needs a [secret](#secrets) nobody has entered is deployed once it is entered.
- What cannot begin (a `galactus.json` that is not valid, a service with data that is not
  declared any more, no room) is listed and announced as a failed deployment.
- A session may deploy its own branch. That stays while it is ahead of the default branch.
- The first deployment to a cluster, and archived projects, are left to you.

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

**If its server dies**, next to each persistent service on the page of the cluster, changes the second
point for that service. Instead of **Wait for me** choose **Start from the latest backup** after
5 minutes to 12 hours of silence. It takes an administrator or maintainer and a passkey confirmation; sessions
can only read it (`failover_minutes` in `galactus clusters --json`). Then

- the service starts on another server with its latest backup, and you are told. What was written since
  that backup is lost, so back up often (Settings > Backups);
- if there is no backup, no room, or no other server that answers, it goes on waiting. The page and the
  notice say why, and it is tried again every ten minutes;
- if the server answers again before the service has started elsewhere, nothing moves;
- when the server comes back later, it stops its copy within about 30 seconds and makes no more
  backups of it. After a boot it waits up to 90 seconds for word from Galactus before it starts such a service. A backup it made
  in the meantime is marked **old server** in the list and is never used by itself;
- a server that is only cut off from Galactus keeps running its copy until it is reached again.
  Visitors who still get to it write data that is lost. Choose a longer time if that is worse
  for you than an outage. A restart of Galactus does not start the time anew.

**Is there room for that?** The card of a server says **cannot be replaced** when the
others have no room for all it runs, and the log of a deployment names the
services. Then add a server or reserve less memory. With a single server nothing is said.

If no server of a cluster answers, the fault is more likely in between, and
nothing of it is moved, even if another cluster answers. When a silent server comes back, it is told what it
should run now, and stops the rest.

## The address of a project

Every deployed project is reachable at a name of its own. You choose the name in
the Deploy dialog; otherwise it is made from the project's name, with the
cluster's name or a number behind it if that is taken. The project keeps it,
whoever deploys next, until you change it there; the name before stops then. A
project has an address of its own in each cluster, and no name exists twice.

Which domain the name is under depends on the cluster:

| The cluster | Address | Who answers |
|---|---|---|
| has a [domain](#the-domain-of-a-cluster) | `<name>.<its domain>` | its servers, any of them |
| has none | `<name>.<preview domain>` ([deploy.md](deploy.md)) | the control plane, which passes everything on over SSH; nothing works while it is away |

**It needs a Galactus login** with access to the project (D18),
until you [open it to everyone](#open-it-to-everyone). The app sees its public
name in `Host`, and `X-Forwarded-Proto`, but none of Galactus' cookies. Cookies it
sets are for its own name only.

### The domain of a cluster

Set it with **Domain** next to the cluster's name (Deploy > Clusters), for
example `apps.example.org`. It takes an administrator or maintainer and a
passkey confirmation. Then create the wildcard record `*.apps.example.org` with the addresses of
**all** servers of the cluster; **DNS records** on the same page lists them and
says which are missing. Whichever server gets a request passes it on to the one
the service runs on, through the private network. With several addresses in the
DNS, browsers try the next one when a server is gone. When you add or remove a server, change
the records too.

- **Addresses move by themselves.** Galactus gives out the new one at once; it opens
  when its certificate is there, about a minute after the DNS is right. Old links under the
  preview domain go on working and lead to the new address from then on. If something is
  wrong, the service says what.
- Take the domain away, and the addresses are under the preview domain again.
  Change it, and those under the old one stop.
- It may not be the host of the console or the preview domain, nor above or
  below one of them, nor the domain of another cluster. Names directly under it cannot be used in `domains`.

**Certificates.** This holds for [domains of your own](#domains) too, with the difference
described there. The certificate authority's check can reach any server, so
none of them asks for a certificate. The control plane does; every server
passes the check (`http://<name>/.well-known/acme-challenge/`) on to it, and it
gives the finished certificate to all servers. It first makes the check itself
and orders nothing while the name does not lead to the cluster. There is one
certificate per project and one per domain of your own, however many servers you have; Let's Encrypt gives out
50 new ones per week for a registered domain. They are renewed when a third of
their life is left. After an order that failed, it waits between 15 minutes and three hours. Port 80 has to be open.

**When an address does not work**, open **Check** or **Fix** next to it, on the
service or on the page of a deployment. Galactus looks at it from outside, one step after the other: the DNS record, whether requests
arrive at the cluster, and the certificate visitors get. Each step says what is
wrong and what to do, with the records to create. When the address only waited for the DNS, its
certificate is ordered right after the check.

- **Order certificate now** and **Reissue certificate** do not wait for the next
  attempt. To stay within what the certificate authority allows, a certificate younger than
  36 hours is not replaced, and after four refusals within an hour you have to wait.
  The old certificate stays in use until there is a new one.
- **A proxy or load balancer in front** (Cloudflare, for example) is fine as long as requests
  over plain HTTP, port 80, arrive at the servers. One that sends visitors
  on to HTTPS itself has to leave out `/.well-known/acme-challenge/`, or there is never a first certificate.

**The login.** A server sends the headers of each request to the control plane
(`public_url`), which says whether the browser is logged in. Bodies and answers
do not go there. So the servers must reach the control plane, and while it is
away only addresses that are open to everyone work. A WebSocket is checked when it
opens and is ended after an hour at the latest; after a logout it can live that long.

The servers need no update for this: all of it is in the proxy's configuration.

### Open it to everyone

The switch **Public** is on the service that the address leads to, on the page
of its cluster. Switched on, everyone on the internet can open the address
without a Galactus login. Only an administrator can do it, with a passkey
confirmation, and never a session. It is something else than `"public": true` in `galactus.json`,
which only says which service the address leads to.

- It stays on for later deployments, rollbacks and another name of the
  address, so whatever is deployed to that service is public too.
- It goes off by itself when a deployment leads the address to a service of
  another name, when the service is removed, and when another project gets the
  name. The log of the deployment says so.
- Switched off, open connections of visitors end as well.
- If a server does not answer when you switch it off, you are told: until it
  answers again, it still lets everyone in.
- The app decides who may do what: requests from other sites reach it. If it
  does not answer, visitors are not told why.
- Nothing limits the rate of requests. Without a domain of the cluster, all traffic
  goes through the control plane, and the app is not told the address of the visitor.
  Give the cluster a domain for a site with many visitors.

## Updates of the servers

The base system of a server (NixOS, sshd, the reverse proxy, restic) follows
the flake it was installed from: this repository, and the nixpkgs revision in
its `flake.lock`. Every hour between 1 and 6 at night, in the server's time zone
(UTC unless you change it) and up to 50 minutes later so that the servers do not
all do it at once, `galactus-machine-update` looks for a new revision. It

- builds first, at low priority. A version that does not build is tried again
  the next night;
- waits for the next hour while a deployment, a build or a backup runs, for a
  day at most;
- switches. Your services are not touched. The private network and the proxy
  restart only when they changed themselves, for a moment;
- checks: the services that ran still run, SSH answers, and the control plane
  has been able to look at the server again. If not within two minutes, it goes
  back, and does not try that version again. If the server is no better with the
  old version, the fault is elsewhere, and it tries again later.

**A new kernel** runs only after a restart. The server restarts for it by itself,
in one of these runs and never by day, when nothing is deployed, built or backed
up **and all other servers of the cluster answer** in the private network. Its
services are away for that minute or two. A kernel that does not start is not
taken back by itself: the server stays away, the others then do not restart, and
at your provider's console you choose the generation before in the boot menu.
A server that is gone for good holds up the restarts too, until you remove it from
the cluster.

Changes to the files in `/etc/nixos` are applied the same way.

A server's card in the console says when there is something to do:

| It says | Meaning |
|---|---|
| nothing | it updates itself, and that works |
| **updates not set up yet** | the server is older than updates, and its turn has not come, see below |
| **setting up updates** | Galactus is turning them on |
| **updates not set up** | that failed. The card says why, when it is tried again, and has a button to try now |
| **updates switched off by you** | its configuration says so |
| **does not update itself** | a NixOS of your own, which Galactus does not change |
| **update failed** | the version from before runs. `journalctl -u galactus-machine-update` on the server says why |
| **restart due** | a new kernel is installed and waits for the night, or for a server that does not answer |

### Servers from before there were updates

Galactus turns updates on there by itself; you have nothing to do. It takes one
server at a time, over all clusters, and starts at any hour, but not while
something is deployed, moved or backed up in the cluster. On the server
`galactus-machine-setup` then

- builds the newest version from a copy of `/etc/nixos`, at low priority. What
  you changed there is part of it;
- waits for deployments, builds and backups, switches, and checks what every
  update checks. If something does not work, it goes back. It does all this on the
  server, so it also goes back when the update cuts off SSH;
- keeps your files. Only the revision of Galactus in `flake.lock` changes, and
  only when the new version works.

It does not restart the server: a new kernel waits for the night, as above.

If the new version was taken back, or the server went down in the middle of the
switch, **no other server is touched** until it works on that one, whatever a later
attempt fails with. Galactus looks for a newer version every six hours and does not try the
same one again, unless you change `/etc/nixos` or press **Try again**. After
anything else, such as no network, no space or too little memory, it tries again
after an hour to a day, and goes on with the other servers meanwhile. The log is
in `journalctl -u galactus-machine-setup` on the server.

A server where `galactus.machine.autoUpdate.enable = false` is left alone, and so
is one whose `/etc/nixos/flake.nix` is not the one Galactus installs.

Should it not work at all, this does the same by hand, without the checks:

```sh
nix flake update --flake /etc/nixos && nixos-rebuild switch --flake /etc/nixos#machine
```

### Settings

In `machine.nix`, `galactus.machine.autoUpdate` changes it: `enable = false`
stops it, `interval` is another time (a systemd calendar expression), and with
`reboot = false` you restart the server yourself. To apply an update now:
`systemctl start galactus-machine-update`; that too restarts the server if a new
kernel waits.

For a NixOS of your own with the `cluster-base` module this is off. If the input
of its flake is called `galactus`, set `galactus.machine.autoUpdate` with
`enable = true`, `flake` (default `/etc/nixos`) and `attribute` (the name in
`nixosConfigurations`). Only that input is updated; your own nixpkgs is not,
unless it follows Galactus'.

**Whoever can push to the branch the flake names controls every server of the
cluster**, as they do the control plane that follows it.

## Domains

For host names of your own, next to the address. Put one, or several with
commas, into **Another domain** in the Deploy dialog. It leads to the service
that the address leads to. The project keeps it for later deployments, also by agents, and for
rollbacks, until you change or empty the field. A domain that belongs to a certain service
can be declared in `galactus.json` instead (`domains`). **Everyone can open a
domain of your own**: the servers answer for it themselves, without the
Galactus login, so it also works while the control plane is away. It does not
depend on the [domain of the cluster](#the-domain-of-a-cluster) and cannot be a name under it.

Every server runs a reverse proxy (Caddy) that knows all domains of its cluster and passes
requests on through the private network. So point the DNS records of your
domains to **all** servers of the cluster: browsers try the next one when a server is gone.

Galactus orders one certificate per domain and gives it to all servers, as it does for the
[domain of the cluster](#the-domain-of-a-cluster); **Check** and **Reissue certificate** work the same.
It needs `public_url`, because the servers ask Galactus there. As long as there is no such certificate,
the server that somebody opens the domain on asks Let's Encrypt for one itself. That
works reliably only while the DNS names one server, so with several the first minute
after a deployment can show a certificate error. A domain that worked before Galactus did this
stays reachable while the certificate changes.

**DNS records** on the page of the cluster (Deploy > Clusters) lists the records
to create, with name, type and value to copy, as soon as the cluster has a
server. You can create them before the first deployment. For each domain that
a service has it also says where the domain points now:

| Shown | Meaning |
|---|---|
| points here | the certificate check arrives at this cluster, at every address |
| leads here | the same, through a proxy, load balancer or floating address |
| partly here | the check arrives at some of the addresses only, or a server is missing |
| not reachable | it points to servers of this cluster, but the check does not arrive, for example because port 80 is closed |
| server down | it points only to servers of the cluster that do not answer |
| points elsewhere | the check does not arrive, and no address is a server of this cluster |
| no record | the name has no address |
| not known | the lookup failed, or the domain has only IPv6 addresses and the Galactus server has no IPv6 |

The server that runs Galactus checks this when you open the page, when servers or
domains change, and with **Check again**. It looks the name up and then does what
Let's Encrypt does before it gives out a certificate (HTTP-01): at each address
it asks port 80 for a file below `/.well-known/acme-challenge/` and follows
redirects. The servers of the cluster have an answer that only they give. Whose
addresses the domain has does not matter. No certificate is ordered for the check.

**Behind a proxy such as Cloudflare's**, have it connect to the server with
HTTPS (Cloudflare: SSL/TLS mode **Full**). With **Flexible** it uses HTTP, the
server redirects to HTTPS, and pages redirect forever, although the check
arrives. If the proxy redirects everything to HTTPS (Cloudflare: **Always Use
HTTPS**) and the check fails, exempt `/.well-known/acme-challenge/` from that:
over HTTPS the server cannot answer before it has its first certificate.

**Changing the records is the one step that is not automatic.** With all servers listed, a
domain goes on working when one is gone; take its address out if it does not come back. Where that is not enough, use
your provider's load balancer or floating address in front of the servers (TCP
80 and 443, passed through).

## Backups

Persistent services are backed up with restic: every day (or as `schedule`
says), before each deployment, and when you or a session ask for it
(`galactus backup CLUSTER`). One repository serves all clusters. Set it up in
**Settings > Backups** ([deploy.md](deploy.md#80-in-the-console)), or in the NixOS
configuration:

```nix
services.galactus.backup.production = {
  repository = "s3:https://s3.example.org/galactus-production";
  passwordFile = "/var/lib/secrets/galactus/backup-production-password";
  envFile = "/var/lib/secrets/galactus/backup-production-env"; # storage credentials
};
```

restic runs on the servers and writes to the repository directly, so backups go
on while the control plane is away. For backups you ask for, the credentials
are sent over the SSH connection and are in no file. For the scheduled ones they
are stored on each server that runs a persistent service, for root only.

**So root on such a server can read the repository's password**, and with it
the backups of all persistent services, and could delete them. Services do not
run as root and cannot read it. If that is not enough, use storage that only
lets these credentials add (`rest-server --append-only`, object lock on S3).
Galactus' own state must be backed up elsewhere, and Galactus insists on it.

A backup is one snapshot of the service's directory, taken while it runs.
What is kept: the latest 5, and 7 daily, 4 weekly and 6 monthly ones.

**Locks.** All servers share one repository, and while old backups are removed
from it nobody else can write. Galactus deals with that; do not run
`restic unlock` by hand. A lock left by a restic that was interrupted is removed:
at once on the same server, 30 minutes after its last sign of life from another
one. For a lock in use a scheduled backup waits up to 35 minutes, other backups and
restores up to 10. A restore waits before it stops the service. If it is still
locked then, the message names the server and process that hold it and says
whether anything was saved. A backup that is saved while old ones could not be
removed shows a warning until a later one has removed them. Never use
`restic unlock --remove-all`: it also takes the lock of a restic at work.

**The access keys must be allowed to delete**, on S3 `s3:DeleteObject` for the
objects of the bucket. Without it restic cannot remove its own locks, and the lock
of a cleanup then keeps every backup out. Galactus names this as the cause, in
**Test connection** too, and begins no cleanup when it sees it. Once deleting is
allowed the next backup clears up by itself.

**Restoring** replaces live data, so only you can do it, from the menu of a
service. Galactus backs up the current data first if it can, stops the service,
puts the directory back exactly as in the snapshot, starts the service and
checks its health. The console shows the step it is at. It does not depend on the
page: closing it changes nothing, and after a restart of galactusd the restore is
begun again from the same snapshot. If it stops while copying, also because the
connection to the server is lost or 3 hours are over, the data may be a mixture of
old and restored files; the console says so, why, and names the backup made just
before.

## What sessions may do

Any session can deploy its project to any cluster, roll back and back up, without approval (D15). Agents are told to do it only when the
task calls for it. They cannot skip the backup before a deployment, restore, see
or change servers and keys, read or enter [secrets](#secrets) (they see the names), run commands on a server, or cancel.

A service that an agent wrote runs without privileges, but its package is
built on the server and it can reach the ports of its neighbours. Run only
projects together that may be neighbours; otherwise make a second cluster.

Every action in a cluster, by you or by a session, is in its **audit log**, also
if it was refused. It keeps the newest 5000 entries per cluster.

## Limits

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
| `/var/lib/galactus-cluster/secrets/<id>.env` | the secrets of a service, for root only; systemd hands them to it |
| `galactus-cluster-net.service` | WireGuard, interface `galactus0`, 10.87.0.0/24 |
| `galactus-cluster-proxy.service` | Caddy |
| `/var/lib/private/galactus-cluster-proxy/certs` | certificates that Galactus ordered, for the proxy only |
| `/var/lib/galactus-deploy/projects/<project>/src/<commit>` | the source that was built |
| `/var/lib/galactus-deploy/projects/<service id>` | script, credentials and result of the scheduled backup |
| `galactus-machine-update.timer` | updates of the base system; its state is in `/var/lib/galactus-machine-update` |
| `galactus-backup.timer` | runs those backups; its schedule is a drop-in Galactus writes |

Every cluster uses the same addresses and names; they never meet.

The control plane keeps the clusters, the machines and the services as records. After every
change, and every 30 seconds, it derives from them what each server should
have and writes it as a whole. A server that missed a change is right again
after the next look; nothing has to be repaired by hand. Files that did not
change restart nothing.

The commits that run are kept as archives in `<data>/deploy/cluster`, so a
service can be built on another server even when the branch it came from is
gone.

On the control plane, under `<data_dir>/deploy` (0700):

| Path | |
|---|---|
| `keys/<id>` | private keys |
| `known_hosts/<machine id>` | generated from the pinned host key |
| `cm/` | sockets of shared SSH connections |
| `logs/<deployment id>.log` | output of deployments |
| `secrets/<cluster id>-<project id>.json` | secrets of a project in a cluster (0600) |
| `cluster/` | source of the commits that run |
| `certs/` | certificates and keys for addresses under the domains of clusters and for domains of the user's own, and the account at the certificate authority |
| `git/` | empty repository used to export commits, so that nothing in a session's own git configuration runs here |

Snapshots carry the tags `galactus`, `project=<service id>`,
`target=<cluster id>`, `commit=...` and `reason=manual|pre-deploy|pre-restore|scheduled`;
the restic host is the cluster's id. A cluster keeps its id when it is renamed.

To look at a server: `journalctl -u galactus-app-<id>`,
`systemctl status galactus-cluster-proxy`, `wg show`. The id is in the unit
names; `systemctl list-units 'galactus-app-*'` shows project and service.

### How the control plane connects

With the system `ssh`, started with exactly these properties:

| Option | Why |
|---|---|
| `-F none` | no ssh configuration takes part |
| `BatchMode=yes`, public key only | never prompts, never falls back to passwords |
| `StrictHostKeyChecking=yes`, `UserKnownHostsFile=<per machine>`, `GlobalKnownHostsFile=/dev/null`, `HostKeyAlias=galactus-<id>`, `HostKeyAlgorithms=<type of the pin>` | only the pinned host key is accepted |
| `IdentitiesOnly=yes`, `IdentityAgent=none`, `-i <key file>` | exactly one key, no agent |
| `ForwardAgent=no`, `ForwardX11=no`, `ClearAllForwardings=yes` | nothing is forwarded |
| `ControlMaster=auto`, `ControlPath`, `ControlPersist=60` | one connection is reused |
| `ConnectTimeout=15`, `ServerAliveInterval=15`, `ServerAliveCountMax=3` | a dead server is noticed within a minute |

Requests to the address of a project under the preview domain are the exception: galactusd carries them
over one SSH connection per machine that it opens itself, with the same key and
the same pinned host key, instead of a process per connection.

The remote command is always the fixed words `bash -s`. What should run travels
as a script on standard input, so nothing a project says is parsed by a login
shell, and secrets are in no process list.

## Tests

- `go test ./internal/deploy -run Cluster`: placement, deployments that fail
  halfway, moves, failover, emptying and restarts of galactusd, against fake
  servers; the scripts themselves run in a real shell.
- `nix build -L .#checks.x86_64-linux.cluster`: three virtual servers with real
  WireGuard, Caddy, systemd and restic, one of which dies, a second, empty
  cluster, and a certificate authority (Pebble) for the domain of the cluster.
  One of them updates its base system and takes a broken version back. Needs KVM.
- `just test-rollout`: among others `TestClusterInstall` and
  `TestServerInstallOddKeys`, which install a virtual server, from a rescue
  system and from a running one with its SSH keys in an unusual place, and add
  it to the cluster. Needs KVM.
