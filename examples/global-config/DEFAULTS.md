# Owner defaults

Rules for every project. The project's own instructions win where they differ.
The language guides below give the exact commands per language.

## Toolchain

- Every tool comes from the devShell in `flake.nix`. Never `go install`, `cargo install`, `npm install -g`, `pip install`, `nix profile install` or a system package manager: nodes build their environment from the flake, so anything else works only on the machine you happened to use.
- Commit `flake.lock`. Update inputs (`nix flake update`) only in a PR of its own.
- Flake outputs: `packages.default`, `devShells.default`, `checks`, `formatter`, for `x86_64-linux`, `aarch64-linux`, `aarch64-darwin` unless the project says otherwise.
- Windows toolchains go in `scoopfile.json` (Scoop's export format). Delete that file in projects that do not target Windows.
- When the language is open, use Go.

## Builds

- `nix build` produces the release artifact. It must work from a clean checkout.
- Tests run in the package's `checkPhase`, so a failing test fails `nix build`.
- Version string: `<version>+<git short rev>` from the flake (`self.shortRev or self.dirtyShortRev`), injected at build time. Never hard-code a revision.
- Go binaries are static: `CGO_ENABLED=0`. Turn cgo on only for a dependency that cannot work without it, and record why in `docs/DECISIONS.md`.
- `src` lists only what the build reads (`lib.fileset.toSource`), so docs edits do not rebuild.

## Before opening or updating a PR

1. Format, lint and run the tests the project's profile asks for (the Galactus rules say how much), then `nix build`. In a project in production also `galactus run -- nix flake check -L`, once on what you deliver.
2. If the project targets several OSes (it has a `scoopfile.json` or says so): `galactus matrix --os linux,darwin,windows -- <test command>`. Name every OS that had no machine in the PR; do not drop it silently.
3. New tests are as many as the project's profile asks for. A bug that was real gets one that fails without the fix.
4. Anything CI runs must also run in `nix flake check`; CI only calls the flake.

## Commits and pull requests

- Commit subject: Conventional Commits (`feat: add note deletion`, `fix(api): reject empty titles`), imperative, at most 72 characters. Body: why, when it is not obvious.
- Each commit builds. One topic per PR; unrelated fixes go in their own PR.
- PR body follows `.github/pull_request_template.md`: what and why, how it was verified (commands, node, result), what is left open.
- Never commit build output (`result`, `dist/`, `target/`, `node_modules/`), editor files or anything from `.env`.

## Project memory

- `docs/STATUS.md` is the current state: rewrite it, do not append a log.
- `docs/DECISIONS.md`: one row per decision with the reason and the rejected alternative.
- `docs/REQUIREMENTS.md`: keep IDs stable; mark dropped requirements instead of renumbering.
- Delete what is no longer true. Each file should be readable in a minute.

## When to ask the owner

Ask with `galactus ask --no-wait` and keep working on the rest before you:
add a paid or external service or account; add a dependency with a copyleft or unknown licence;
change a public API, file format or database schema that existing data or clients rely on;
delete or irreversibly migrate data; deploy when nobody asked for it.
A deployment that was asked for needs no further question: write `galactus.json` if it is missing. The address comes from Galactus.
Decide yourself and record it in `docs/DECISIONS.md`: choosing between comparable small libraries, internal structure, names, test layout.

## Deployments

- A deployable service is a package of the flake and an entry under `cluster.services` in `galactus.json`. The one people open has `"public": true`. It listens on `$HOST:$PORT`, logs to standard output and ends on SIGTERM.
- Every service with a port has a `health_path` that proves it works (an endpoint that touches its database), not only that the process runs.
- Persistent data goes into `$STATE_DIRECTORY` (`"persistent": true`) and nowhere else. It is copied while the service runs: use a database that survives a power cut, or write dumps there.
- `checks.<system>.vm`: a NixOS VM test that runs the package as a cluster would (dynamic user, `StateDirectory`, `HOST` and `PORT`) and asks the declared health path.
- Order: VM test, then `galactus deploy <cluster>`, only when the task asks for it. A cluster holds real data.
- A deploy can be reverted and rolled back, data cannot. Schema changes must keep working with the previous release's code.

## Secrets

- Never in the repository, the flake, `galactus.json` or logs. Anything in the Nix store is world-readable.
- Services read secrets at run time from files outside the store (systemd `LoadCredential=`). Ask the owner to place them on the server; tests use generated dummy values.

## Dependencies

- Prefer the standard library. A new dependency must be maintained, permissively licensed (MIT, BSD, Apache-2.0, MPL-2.0) and worth its size; note it in `docs/DECISIONS.md`.
- Lock files (`go.sum`, `Cargo.lock`, `package-lock.json`) are committed. Update dependencies deliberately, in their own commit, then refresh the Nix hash (`vendorHash`, `npmDepsHash`).
