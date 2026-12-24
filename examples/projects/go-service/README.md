# go-service

A small notes API in Go (`GET /health`, `GET|POST /notes`,
`GET|DELETE /notes/{id}`) stored in SQLite, and the reference for a project
Galactus deploys: a package of the flake that runs as a service in a
[cluster](../../../docs/cluster.md), and a `galactus.json` that declares its
memory, domain, health check and persistent data.

## Layout

| Path | What |
|---|---|
| `main.go`, `server.go`, `store.go`, `server_test.go` | the service |
| `flake.nix` | the package `go-service`, devShell, checks |
| `nix/package.nix` | `buildGoModule`: static binary (`CGO_ENABLED=0`), version from git, tests in `checkPhase` |
| `nix/vm-test.nix` | runs the package in a VM the way a cluster does, with what `galactus.json` declares |
| `galactus.json` | what a cluster runs of this project: the service `notes` |
| `docs/` | project memory: IDEA, REQUIREMENTS, STATUS, DECISIONS |

## Commands

```sh
nix develop -c go test ./...          # tests
nix develop -c golangci-lint run      # lint
nix flake check -L                    # package + tests + VM test (needs KVM)
nix build                             # ./result/bin/go-service
```

Inside a Galactus session the same through a node: `galactus run -- go test ./...`,
`galactus run --kvm -- nix flake check -L`.

## Deploying

1. Have a cluster in Galactus (**Deploy > Clusters**, `docs/cluster.md` in the
   Galactus repository) and a repository for backups.
2. `galactus deploy <cluster>`, or **Deploy** in the console. `galactus clusters`
   lists them, and the project's address, which Galactus gives it. For a host
   name of your own add `"domains"` in `galactus.json`.

There is nothing about a particular cluster in this repository: the same
declaration runs in each one you deploy to.

A deploy backs up the notes, builds the package on the server it will run on,
starts it and asks `/health`, which also pings the database. If that fails,
the version from before runs again.

## What the service does for the cluster

- It listens on `$HOST:$PORT`. Without them, by hand, on `127.0.0.1:8080`.
- It keeps its database in `$STATE_DIRECTORY`, the only place it can write to.
  `"persistent": true` in `galactus.json` asks for that directory; it is
  backed up and moves with the service.
- It logs to standard output and ends on SIGTERM.

A backup copies the files while the service runs. SQLite survives that like a
power cut, which is what the VM test checks. A database that does not has to
write its own dumps into the directory.

## Using this as a starter

Copy the directory into its own repository.
