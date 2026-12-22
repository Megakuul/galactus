# go-service: status

## Works

- API with tests (`go test ./...`), lint clean (`golangci-lint run`).
- `nix build`: static binary, tests run in the build.
- `nixosConfigurations.test` and `.prod` evaluate; hardware is a placeholder.
- `nix flake check` runs the VM test: service starts, health check passes,
  notes survive a restart, dump/restore from `galactus.json` round-trips.

## In progress

## Next

- Replace `nix/hosts/hardware-placeholder.nix` and the placeholder key with a real server's.
- Reverse proxy with TLS on `prod`.

## Known problems

- Not yet deployed to a real target.
