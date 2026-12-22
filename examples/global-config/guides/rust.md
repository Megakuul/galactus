# Rust (projects with a Cargo.toml)

- Layout: logic in `src/lib.rs` (unit tests next to it), a thin `src/main.rs`, binary tests in `tests/` using `env!("CARGO_BIN_EXE_<name>")`. A workspace only when there is more than one crate.
- devShell: `cargo`, `rustc`, `clippy`, `rustfmt`, `rust-analyzer`; `env.RUST_SRC_PATH = "${pkgs.rustPlatform.rustLibSrc}"`.
- Commands, all must pass:
  - `cargo fmt --check`
  - `cargo clippy --all-targets -- -D warnings`
  - `cargo test`
- Package: `rustPlatform.buildRustPackage` with `cargoLock.lockFile = ./Cargo.lock` (no vendor hash). Git dependencies additionally need `cargoLock.outputHashes`.
- `checks` contain the package (tests run in `checkPhase`), a clippy derivation and a fmt derivation, so `nix flake check` equals the commands above.
- Commit `Cargo.lock`, also for libraries.
- Edition 2024.
- Native libraries: `pkg-config` in `nativeBuildInputs`, the library in `buildInputs`; the devShell gets them through `inputsFrom = [ package ]`.
- Windows targets: add `rust-toolchain.toml` with `channel` equal to nixpkgs' `rustc` version (rustup on Windows reads it, Nix ignores it) and `rustup` in `scoopfile.json`.
- Cross-platform code: build paths with `Path::join`, never with `/`; tests compare output with `.lines()`, which accepts `\r\n`.
