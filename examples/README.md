# Examples

Starting points for using Galactus, and fixtures that exercise it.

| Directory | What it is for |
|---|---|
| [`global-config/`](global-config/) | A complete global defaults repository (requirement R5): the rules every agent session gets, one guide per language, per-agent notes, and the files every new project starts with. Fork it. |
| [`projects/go-service/`](projects/go-service/) | The reference for a deployable project: Go HTTP service with SQLite, static binary, NixOS module with a hardened systemd unit, one `nixosConfigurations` entry per target, `galactus.json` with database backup and health check, and a VM test that runs those declared commands. |
| [`projects/rust-cli/`](projects/rust-cli/) | A cross-platform Rust CLI: Nix build on Linux and macOS, `scoopfile.json` and `rust-toolchain.toml` for Windows nodes, tests meant for `galactus matrix --os linux,darwin,windows -- cargo test`. |
| [`projects/web-app/`](projects/web-app/) | A TypeScript web app with a dev server for `galactus run --detach` plus `galactus preview`, built reproducibly with `buildNpmPackage`. |
| [`projects/gpu-demo/`](projects/gpu-demo/) | A headless Vulkan compute render checked pixel by pixel, for `galactus run --gpu --gpu-api vulkan -- make test`. |

Every project has a `flake.nix` with a committed `flake.lock`, tests that
run inside `nix build`, a README, the memory files (`docs/IDEA.md`,
`REQUIREMENTS.md`, `STATUS.md`, `DECISIONS.md`) and a GitHub Actions
workflow. All lock the same nixpkgs revision as the Galactus repository.

## Setting up your defaults

1. Create a repository on GitHub from the contents of `global-config/`
   (it must be the root of its own repository, e.g. `you/galactus-defaults`,
   readable with the GitHub token Galactus uses).
2. Edit `DEFAULTS.md` and the guides to taste. Keep them short.
3. Point Galactus at it: `services.galactus.globalConfigRepo =
   "you/galactus-defaults";` in the NixOS module, or `global_config_repo` in
   galactusd's config file.

From the next session on, every agent gets the defaults, and every project
Galactus creates empty gets the files in `templates/`.

## Starting a project from a starter

Galactus creates a project either empty (with your templates) or from an
existing GitHub repository. To start from one of the starters:

1. Copy the starter directory into a new GitHub repository, as its root.
2. For `go-service` only: change the `galactus` input in `flake.nix` from
   `path:../../..` to `github:megakuul/galactus` and run `nix flake lock`.
   The relative path works only inside this repository.
3. Rename what needs renaming (`description`, `pname`, module and binary
   names), rewrite `docs/IDEA.md`, and push.
4. Add the repository to Galactus as a project.

Templates from `global-config/` are not applied to imported repositories;
the starters already contain the same CI workflow, `.gitignore` and
conventions.

## Checking the examples

From each project directory (inside a git checkout, files must be tracked
or staged for Nix to see them):

```sh
nix flake check -L     # go-service includes a NixOS VM test (needs KVM)
nix build
```

The project CI workflows run only when a starter is the root of its own
repository; inside the Galactus repository nothing runs them.
