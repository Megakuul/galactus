# go-service: decisions

| # | Decision | Reason | Rejected |
|---|---|---|---|
| D1 | SQLite through `modernc.org/sqlite` | Pure Go, so `CGO_ENABLED=0` and a static binary stay possible; a real database shows what persistent data means in a cluster | flat JSON file (no dependency, but nothing to show for databases); `mattn/go-sqlite3` (needs cgo) |
| D7 | Deployed as a cluster service, no NixOS module or server configuration of its own (replaces D2 to D5) | Galactus deploys to clusters only; the unit, the user and the proxy come from there | shipping a module nobody deploys |
| D8 | Backups are copies of the SQLite files, without a dump | SQLite recovers from a copy like from a power cut; nothing to write or schedule | a dump written by the service into its directory |
| D6 | nixpkgs `nixos-unstable`, locked | Same revision as the Galactus repository, so the store is shared | `nixos-26.11` (a stable release is a fine choice for servers; switch the input and relock) |
