# Global defaults for Galactus projects

This repository holds the defaults every Galactus project starts from: what
agents are told in every session, and the files a new project gets. Fork it,
edit it, and point Galactus at your fork:

```nix
services.galactus.globalConfigRepo = "you/galactus-defaults";   # NixOS module
```

or `"global_config_repo": "you/galactus-defaults"` in galactusd's config
file. Galactus mirrors the default branch and re-reads it at most once a
minute; a change is picked up by the next session that starts. Running
sessions keep what they started with.

This README is not shown to agents.

## What agents read

Every session gets, after Galactus' own rules, a block "User defaults"
assembled from this repository in this order:

| Order | Source | For |
|---|---|---|
| 1 | `DEFAULTS.md` | every agent |
| 2 | every other `*.md` at the top level, by name (not `README.md`) | every agent |
| 3 | the files listed in `galactus.json` under `include`, in list order | every agent |
| 4 | `agents/<kind>.md` (`claude`, `codex`, `gemini`, `antigravity`) | that agent only |

Each file is capped at 64 KiB. Files elsewhere (here: `guides/`) are read
only through `include`. A project's own instruction file (`CLAUDE.md`,
`AGENTS.md`, `GEMINI.md`) comes after this block and wins where they differ.
That is how a project overrides a default: it says so in its own file.

Keep these files short. Agents follow a few specific rules better than a
long style guide, and every line here is read at the start of every session
of every project. Write what differs from what an agent does anyway: exact
commands, conventions, the reasons that prevent a mistake.

## Layout

| Path | What |
|---|---|
| `DEFAULTS.md` | cross-project rules: toolchain, builds, checks before a PR, commits, memory files, when to ask, deployments, secrets, dependencies |
| `guides/*.md` | one per language: layout, the exact lint/test/build commands, the flake's devShell and package |
| `galactus.json` | `{"include": [...], "checks": {...}}`: which guides are read, and commands that must pass on a machine before any project delivers |
| `agents/*.md` | notes for one agent CLI |
| `templates/` | copied into every new project |

All guides are included for every project, whatever its language; each says
which language it covers, so an agent applies the one that fits. Remove the
guides for languages you do not use.

## Checks

```json
"checks": {
  "go-test": { "if": "go.mod",    "run": "go test ./..." },
  "build":   { "if": "flake.nix", "run": "nix build" }
}
```

in `galactus.json`: each runs on one of your machines before a project that has the
file under `if` delivers. A project changes them by name in its own
`galactus.json` (`false` switches one off). There are none in this example: once
they are there, every project has to pass them. More in Galactus'
`docs/USER-GUIDE.md`, section 11.

## Templates

`templates/` is copied into a project that Galactus creates empty (not into
a project imported from an existing GitHub repository). Files replace
Galactus' built-in starter files at the same path, and are copied byte for
byte: there is no placeholder substitution, so `templates/flake.nix` cannot
contain the project's name. The built-in memory files
(`docs/IDEA.md`, `docs/REQUIREMENTS.md`, `docs/STATUS.md`,
`docs/DECISIONS.md`) do carry the project name; do not add a `docs/`
directory here unless you want to replace them.

| File | What |
|---|---|
| `flake.nix` | devShell, a placeholder package (replace it), checks, formatter |
| `flake.lock` | pins nixpkgs for new projects. Run `nix flake update` in `templates/` now and then, or new projects start on an old nixpkgs |
| `.gitignore`, `.editorconfig`, `.envrc` | `.envrc` is `use flake` for direnv on your own machine |
| `.github/workflows/ci.yml` | `nix flake check` and `nix build`, with the Nix store cached in the GitHub Actions cache. Actions are pinned by major tag; pin SHAs before relying on it |
| `.github/pull_request_template.md` | what, verification, deployment, open points |
| `scoopfile.json` | the Windows toolchain in Scoop's export format, empty. A Windows node installs Scoop for any project that has this file, so delete it in projects without a Windows target, and fill `apps` in those with one (`scoop export > scoopfile.json` on a working Windows machine pins versions) |

Note that the `galactus.json` of this repository (the include list) and the
one of a project (its deploy declaration, `docs/cluster.md` in the Galactus
repository) are different formats that share a name. There is no template for
the latter: a project gets one when it has something to deploy.
