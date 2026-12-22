{
  # Rename: this file is copied unchanged into every new project.
  description = "A Galactus project";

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

      version = "0.1.0+" + (self.shortRev or self.dirtyShortRev or "dirty");

      # The project's build. Replace the placeholder with the builder for the
      # language (see the owner's guides):
      #   Go          pkgs.buildGoModule { pname; version; src; vendorHash; env.CGO_ENABLED = "0"; ldflags; }
      #   Rust        pkgs.rustPlatform.buildRustPackage { pname; version; src; cargoLock.lockFile = ./Cargo.lock; }
      #   TypeScript  pkgs.buildNpmPackage { pname; version; src; npmDepsHash; }
      #   Python      pkgs.python3Packages.buildPythonApplication { pname; version; src; pyproject = true; }
      package =
        pkgs:
        pkgs.writeShellApplication {
          name = "app";
          text = ''echo "app ${version}: replace the package in flake.nix"'';
        };
    in
    {
      packages = forAll (pkgs: {
        default = package pkgs;
      });

      # Everything needed to build, test and lint. Nodes build their
      # environment from this; never install tools any other way.
      devShells = forAll (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [ ];
        };
      });

      # `nix flake check` runs these; CI runs nothing else.
      checks = forAll (pkgs: {
        package = package pkgs;
      });

      formatter = forAll (pkgs: pkgs.nixfmt);
    };
}
