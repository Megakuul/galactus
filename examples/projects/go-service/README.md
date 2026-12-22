# go-service

A small notes API in Go (`GET /health`, `GET|POST /notes`,
`GET|DELETE /notes/{id}`) stored in SQLite, and the reference for a project
Galactus deploys: a NixOS system per target, a hardened systemd service with
its state under `/var/lib`, and a `galactus.json` that declares backups and
the health check.

## Layout

| Path | What |
|---|---|
| `main.go`, `server.go`, `store.go`, `server_test.go` | the service |
| `flake.nix` | package, devShell, NixOS module, one `nixosConfigurations` entry per target, checks |
| `nix/package.nix` | `buildGoModule`: static binary (`CGO_ENABLED=0`), version from git, tests in `checkPhase` |
| `nix/module.nix` | `services.go-service`: user, state directory, hardening |
| `nix/hosts/` | `common.nix` (every server), `test.nix`, `prod.nix`, a hardware placeholder |
| `nix/vm-test.nix` | boots the service in a VM and runs the health check, dump and restore commands of `galactus.json` |
| `galactus.json` | deploy declaration for the targets `test` and `prod` |
| `docs/` | project memory: IDEA, REQUIREMENTS, STATUS, DECISIONS |

## Commands

```sh
nix develop -c go test ./...          # tests
nix develop -c golangci-lint run      # lint
nix flake check -L                    # package + tests + VM test (needs KVM)
nix build                             # ./result/bin/go-service
nix eval .#nixosConfigurations.prod.config.system.build.toplevel.drvPath
```

Inside a Galactus session the same through a node: `galactus run -- go test ./...`,
`galactus run --kvm -- nix flake check -L`.

## Deploying

1. Register the servers in Galactus as targets named `test` (kind test) and
   `prod` (kind production).
2. Put the control plane's public key into `nix/hosts/common.nix`
   (`authorizedKeys`) and the server's real hardware configuration in place
   of `nix/hosts/hardware-placeholder.nix`.
3. Install the first generation by hand (`nixos-anywhere --flake .#prod root@host`
   or `nixos-rebuild switch --flake .#prod --target-host root@host`). From
   then on: `galactus deploy test`, `galactus deploy prod`.

A deploy builds on the server, activates, runs the health check
(`curl /health`, which also pings the database) and reverts by itself if the
server becomes unreachable or unhealthy. Production deploys take a backup
first.

## Why `galactus.json` declares a database and no directory

The only state is `/var/lib/go-service/notes.sqlite`. A file snapshot of a
live SQLite file is not guaranteed consistent, so it is declared as a
database: `sqlite3 .dump` writes a consistent SQL dump (WAL mode lets it read
while the service writes) and the restore replaces the file from that dump
while `go-service.service` is stopped. Listing `/var/lib/go-service` under
`state.directories` as well would back up the raw file a second time for
nothing. A service with files besides its database (uploads) lists their
directory there.

The commands use `runuser -u go-service` so restored files keep the
service's owner, and `test -f` so that a dump before the very first start
fails instead of creating an empty database.

## Using this as a starter

Copy the directory into its own repository, then change the `galactus`
input in `flake.nix` from `path:../../..` to `github:megakuul/galactus` and
run `nix flake lock`. The relative path only works inside the Galactus
repository.
