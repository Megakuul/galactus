# rust-cli: tally

A small command-line tool in Rust that counts lines, words, bytes and CRLF
line endings, with no dependencies. It is the starter for a cross-platform
CLI: built with Nix on Linux and macOS, with Scoop and rustup on Windows,
and tested on all three.

```sh
$ printf 'a b\r\nc\n' | tally
2 3 7 1 -
```

## Layout

| Path | What |
|---|---|
| `src/lib.rs` | the counting, with unit tests; no I/O |
| `src/main.rs` | argument handling and output |
| `tests/cli.rs` | runs the built binary; OS-neutral paths and line endings |
| `flake.nix` | package (`rustPlatform.buildRustPackage`), devShell, checks: tests, clippy, rustfmt |
| `rust-toolchain.toml` | the toolchain for rustup users (Windows); equal to nixpkgs' rustc |
| `scoopfile.json` | Windows toolchain: Scoop installs rustup from the main bucket |

## Commands

```sh
nix develop -c cargo test
nix develop -c cargo clippy --all-targets -- -D warnings
nix flake check -L        # tests, clippy, fmt
nix build                 # ./result/bin/tally
```

## Three operating systems

Linux and macOS nodes build the devShell from `flake.nix`; Windows nodes
read `scoopfile.json` and install rustup, which then installs the toolchain
named in `rust-toolchain.toml` on first use. One command runs the tests on
one machine per OS, in parallel:

```sh
galactus matrix --os linux,darwin,windows -- cargo test
```

`cargo test` is the same command everywhere because platform differences
live in the code and tests, not in the command line. The GitHub workflow
runs `nix flake check` on Linux and `cargo test` on Windows and macOS
runners.

Notes for Windows: the scoopfile is written by hand without versions, so
Scoop installs the bucket's current rustup; `scoop export > scoopfile.json`
on a working machine pins versions. rustup's default host on Windows is
`x86_64-pc-windows-msvc`, which needs the Visual Studio Build Tools (a
`.vsconfig` in the repository declares them for Galactus); with no MSVC on
the node, use the GNU host (`rustup set default-host x86_64-pc-windows-gnu`).
Neither path has been run on a real Windows node yet.

## Why buildRustPackage and not crane

`buildRustPackage` with `cargoLock.lockFile` reads the hashes from
`Cargo.lock`, so there is no vendor hash to update and nothing extra to
lock. crane's advantage, caching the dependency build separately, matters
for large dependency trees and frequent CI builds; switch when that is the
case.
