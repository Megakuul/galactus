# Machines: rolling out nodes and deployment servers

Galactus uses three kinds of machine. They have nothing in common but their
base, and each has its own flake in `dataplane/`. This page is about two of
them; the third, `dataplane/cluster`, is a server of the
[production cluster](cluster.md), installed from **Deploy > Cluster** or with
`install-cluster-machine`.

| | Fleet machine | Deployment machine |
|---|---|---|
| Purpose | lends compute to agents | runs a project for weeks or months |
| Flake | `dataplane/fleet` | `dataplane/deployment` |
| Module | `nixosModules.fleet-machine` | `nixosModules.deployment-machine` |
| What runs on it | the node helper, jobs in rootless containers | sshd, restic, whatever the project deploys |
| Who changes it | itself: it follows this repository | deployments only |
| How Galactus reaches it | the machine dials out, no open port but SSH | Galactus logs in over SSH |
| Command | `install-fleet-machine` | `install-deployment-machine` |

A machine that keeps its own operating system needs neither: see
[the other ways](#a-machine-that-keeps-its-system) below.

## Install a fleet machine

You need a computer with Nix (Linux or macOS), and the machine reachable over
SSH as root, or as a user with sudo without a password: in a provider's
rescue system, in the NixOS installer, or in whatever Linux it runs now with
1.5 GB of memory or more. In the console, **Fleet > Add a node > Whole
machine** shows the command with the token filled in:

```sh
nix run github:megakuul/galactus#install-fleet-machine -- root@192.0.2.10 \
  --ssh-key ~/.ssh/id_ed25519 \
  --url https://galactus.example.org:8421 --token <token>
```

The SSH key is the only thing to decide. It logs in now, and it is the only
login afterwards. With a public key file your SSH agent does the first login.
The command:

1. looks at the machine and shows its host key, its disks and the disk it
   will **erase**. With several disks it stops until you choose one with
   `--disk`. You type the machine's name to go on, or pass `--yes`;
2. writes the machine's own flake (below) and installs it with
   [nixos-anywhere](https://github.com/nix-community/nixos-anywhere). The
   token travels along, readable by root only, and is deleted when it is used;
3. waits until the machine is back and connected as a node.

Compare the host key with the one your provider shows if you do not trust the
network in between: nixos-anywhere does not check it.

`--help` lists the other options: `--name`, `--port`, `--authorized-key` for
more keys, `--save` to keep the configuration, and `--` for options of
nixos-anywhere. The machine must have one disk for the system and get its
address by DHCP on a cable. Wi-Fi, disk encryption, RAID and NVIDIA's driver
are not set up; add what you need to `machine.nix` afterwards.

### When it fails

Unless the machine runs a NixOS installer already, nixos-anywhere first starts
one in place of the running system, from memory. That installer lets in only
the keys of `~/.ssh/authorized_keys` and `/etc/ssh/authorized_keys.d`, and it
listens on port 22, whatever the system before did. So before anything else the
command puts its key into `~/.ssh/authorized_keys` of the user it logs in as,
if it is in neither place, and stops if it cannot. Keys that are there stay.

Afterwards it waits five minutes for the installer and ten for the installed
system (`--wait` changes that), says in the output why it cannot log in yet, and
ends with the last reason and with what became of the disk:

- **not erased**: a restart, at your provider or with the power button, brings
  back the system the machine had;
- **erased**: only another installation helps, from a rescue system if the
  installer does not answer any more.

If the machine sits behind a router that forwards another port to its port 22,
name that port with `--port-after` (on the command line only).

### From the console

**Fleet > Add a node > Whole machine > Let this server install it** does the
same without another computer. It is for administrators and asks for the
passkey again. You choose one of the keys of **Deploy > Keys** (or have one
made), put its public half on the machine and enter the address. The console
shows the host key and the disks, you choose the disk and type the machine's
name, and the output of the installation is shown as it runs.

**Several at once.** Every installation has a dialog of its own. Close it, or
choose **Install another machine**, and add the next one; those under way are
listed above the nodes and lead back to their output. As many run side by side
as the server's memory carries (1 GB each, at most eight). The others wait and
start by themselves; the cross takes one out again.

The server runs the program above. It evaluates the
new system, which takes about 700 MB of its memory; the
machine builds it. When the server runs out of memory the installation ends
first.

**A restart or update of Galactus does not stop it.** The installer runs in a
unit of its own, `galactus-install.service`. The Galactus that starts again
follows it on, shows the same log, and does what is left at the end: a cluster
machine joins even if its installer ended while Galactus was away.

| What happens | What you see |
|---|---|
| galactusd restarts, crashes or is updated | what is being installed goes on. Machines that were still waiting are unchanged, but have to be added again |
| galactusd runs as a systemd service of your own, without `install_unit` | a stop waits until the installation is over; Deploy > Cluster, Fleet and `systemctl status` say for what. galactusd asks systemd for the time, so the unit needs `Type=notify` |
| this server itself restarts or crashes | **interrupted**, with the reason and **Try again**, in Deploy > Cluster or Fleet. If the new system was on the disk already, Galactus first waits ten minutes for the machine and finishes the rest |
| galactusd is the first process of a container, or a service without `Type=notify` | a stop cuts it off: interrupted, as above |

**Try again** asks for the login, the disk and your confirmation again: the
machine may show another host key by now, and needs its rescue system if it no
longer starts.

Without the NixOS module, set `"install_unit": true` and have a unit outside
galactusd's run `galactusd run-install <data_dir>` as the same user whenever
`<data_dir>/deploy/install-requests/*.json` exists, with the installers on its
PATH (`nix/module.nix` shows both units).

**The server keeps a root login on every machine it installs**, with that key.
To take it away, remove the key from `machine.nix` on the machine; add your
own first (the dialog has a field for it).

The NixOS module brings the program along
(`services.galactus.machineInstaller`; `null` turns this off).

### What is on it

A minimal NixOS with the node helper under an account of its own. Jobs run in
rootless containers with enforced limits, and nowhere else: the node is
enrolled with isolation `standard`; it can be raised to `strong`. The machine never sleeps, also with its
lid closed. Mesa's GPU drivers are installed.

Its configuration is in `/etc/nixos` on the machine:

| File | Contents |
|---|---|
| `flake.nix` | one input, this repository; it brings its own nixpkgs |
| `flake.lock` | the revision the machine runs |
| `hardware-configuration.nix` | what the installer found |
| `machine.nix` | name, disk, keys, and your own settings |

### How it updates itself

Every 15 minutes `galactus-machine-update` looks for a new revision of this
repository. A new version of Galactus and a new nixpkgs in this repository's
`flake.lock` both arrive that way. Changes to the files in `/etc/nixos` are
applied by the same service (`systemctl start galactus-machine-update` applies
them now). It

- builds first, at low priority. A version that does not build is tried again
  after six hours;
- waits while jobs are running, for a day at most;
- switches, and goes back if the switch fails or a node that was connected
  does not connect again within five minutes. That version is not tried again.
  If the old version cannot connect either, the control plane is away and the
  update is tried again later;
- does not restart the machine. A new kernel runs from the next restart on,
  or by itself with `galactus.machine.autoUpdate.reboot = true`.

The machine compiles the helper itself, which takes a few minutes.

```sh
journalctl -u galactus-machine-update        # what happened
cat /var/lib/galactus-machine-update/failed  # present: a version was taken back
```

To stop following, set `galactus.machine.autoUpdate.enable = false;` in
`machine.nix`. To follow another branch, change the URL in `flake.nix`
(`github:megakuul/galactus/<branch>`).

**Whoever can push to that branch controls every fleet machine**, as they do
the control plane that follows it.

## Install a deployment machine

```sh
nix run github:megakuul/galactus#install-deployment-machine -- root@192.0.2.20 \
  --ssh-key ~/.ssh/id_ed25519 \
  --authorized-key "ssh-ed25519 AAAA... galactus" \
  --name shop-prod --save nix/hosts/shop-prod
```

`--authorized-key` is the public key of the control plane (**Deploy > Keys**).
Then add the machine under **Deploy > Targets** and press **Check**.

The first deployment replaces the whole system with the one in the project's
flake. For the machine to boot and to let Galactus in afterwards, the project
has to contain what the installer found out, which `--save` writes into the
project:

```nix
nixosConfigurations.shop-prod = nixpkgs.lib.nixosSystem {
  modules = [
    galactus.nixosModules.deployment-machine
    ./nix/hosts/shop-prod/hardware-configuration.nix
    ./nix/hosts/shop-prod/machine.nix
    ./nix/modules/shop.nix          # the project itself
  ];
};
```

The saved `flake.nix` and `flake.lock` are not needed there. A deployment
machine does not update itself: it would put the empty system back over the
project. It gets a new nixpkgs when the project is deployed with one.

## A machine that keeps its system

One command each, shown by **Fleet > Add a node**; details in
[node-install.md](node-install.md):

| Machine | Command |
|---|---|
| Linux or macOS with Nix | `nix run github:megakuul/galactus#galactus-node -- setup --url ... --token ...` |
| Linux or macOS without Nix | `curl -fsSL .../packaging/get.sh \| sh -s -- --url ... --token ...` |
| Windows | `galactus-node-windows-amd64.exe setup --url ... --token ...`, or a double click |
| NixOS you manage yourself | the module `services.galactus-node` |

All of them install a background service and a tray icon and keep the machine
awake with its lid closed. They do not update themselves.
