# go-service: decisions

| # | Decision | Reason | Rejected |
|---|---|---|---|
| D1 | SQLite through `modernc.org/sqlite` | Pure Go, so `CGO_ENABLED=0` and a static binary stay possible; a real database shows the dump/restore part of `galactus.json` | flat JSON file (no dependency, but nothing to show for databases); `mattn/go-sqlite3` (needs cgo) |
| D2 | Back up the database by `sqlite3 .dump`, not by listing `/var/lib/go-service` | A file snapshot of a live SQLite file can be inconsistent; the dump is consistent and Galactus restores it with the service stopped | snapshotting the directory |
| D3 | Fixed system user `go-service` instead of `DynamicUser` | dump/restore run as that user while the service is stopped; the state path stays `/var/lib/go-service` | `DynamicUser` (state moves to `/var/lib/private`, no user while stopped) |
| D4 | Target names equal `nixosConfigurations` names | No `flake_attr` needed in `galactus.json`; one name everywhere | separate names mapped by `flake_attr` |
| D5 | Health check by `command` (curl on the target), not `url` | Works behind a proxy and on a localhost-only service | `url` (must address the target's own registered host) |
| D6 | nixpkgs `nixos-unstable`, locked | Same revision as the Galactus repository, so the store is shared | `nixos-26.11` (a stable release is a fine choice for servers; switch the input and relock) |
