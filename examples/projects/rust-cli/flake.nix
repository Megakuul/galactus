{
  description = "tally: a small cross-platform CLI in Rust";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs =
    { self, nixpkgs }:
    let
      lib = nixpkgs.lib;
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "aarch64-darwin"
      ];
      forAll = f: lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});

      cargoVersion = (lib.importTOML ./Cargo.toml).package.version;
      version = cargoVersion + "+" + (self.shortRev or self.dirtyShortRev or "dirty");

      tally =
        pkgs:
        pkgs.rustPlatform.buildRustPackage {
          pname = "tally";
          inherit version;
          src = lib.fileset.toSource {
            root = ./.;
            fileset = lib.fileset.unions [
              ./Cargo.toml
              ./Cargo.lock
              ./src
              ./tests
            ];
          };
          # Hashes come from Cargo.lock; no vendor hash to maintain.
          cargoLock.lockFile = ./Cargo.lock;
          env.TALLY_VERSION = version;
          # `cargo test` runs in checkPhase; a failing test fails the build.
          meta.mainProgram = "tally";
        };
    in
    {
      packages = forAll (pkgs: {
        default = tally pkgs;
      });

      devShells = forAll (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            cargo
            rustc
            clippy
            rustfmt
            rust-analyzer
          ];
          # rust-analyzer finds the standard library sources here.
          env.RUST_SRC_PATH = "${pkgs.rustPlatform.rustLibSrc}";
        };
      });

      checks = forAll (
        pkgs:
        let
          pkg = tally pkgs;
        in
        {
          package = pkg;
          clippy = pkg.overrideAttrs (old: {
            pname = "tally-clippy";
            nativeBuildInputs = old.nativeBuildInputs ++ [ pkgs.clippy ];
            buildPhase = "cargo clippy --offline --all-targets -- -D warnings";
            doCheck = false;
            installPhase = "touch $out";
          });
          fmt =
            pkgs.runCommand "tally-fmt"
              {
                nativeBuildInputs = [
                  pkgs.cargo
                  pkgs.rustfmt
                ];
              }
              ''
                cd ${pkg.src}
                cargo fmt --check
                touch $out
              '';
        }
      );

      formatter = forAll (pkgs: pkgs.nixfmt);
    };
}
