# go-service: status

## Works

- API with tests (`go test ./...`), lint clean (`golangci-lint run`).
- `nix build`: static binary, tests run in the build.
- `nix flake check` runs the VM test: the service starts as in a cluster, the
  health check passes, notes survive a restart and come back from a copy.

## In progress

## Next

- Put a real host name into `galactus.json` and deploy.

## Known problems

- Not yet deployed to a real cluster.
