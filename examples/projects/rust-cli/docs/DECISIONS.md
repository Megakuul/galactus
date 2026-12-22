# tally: decisions

| # | Decision | Reason | Rejected |
|---|---|---|---|
| D1 | `rustPlatform.buildRustPackage` with `cargoLock.lockFile` | No vendor hash to maintain; enough for a small crate | crane (worth it for big dependency trees) |
| D2 | No dependencies, hand-written argument parsing | Two flags do not justify clap's compile time | clap |
| D3 | Pin the toolchain in `rust-toolchain.toml` to nixpkgs' rustc version | Windows (rustup) and Nix test the same compiler | `stable` (drifts from Nix) |
| D4 | Windows toolchain through Scoop's `rustup` | Scoop is Galactus' Windows fallback (R8.2); rustup honours `rust-toolchain.toml` | a standalone Rust installer (ignores `rust-toolchain.toml`) |
| D5 | Output rows use `\n` on every OS | Predictable for scripts; tests accept both line endings | platform line endings |
