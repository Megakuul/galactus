{
  description = "go-service: a small notes API in Go, deployed to a Galactus cluster";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  };

  outputs =
    {
      self,
      nixpkgs,
    }:
    let
      lib = nixpkgs.lib;
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "aarch64-darwin"
      ];
      forAll = f: lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});

      # The version comes from git: a release tag is not needed to tell
      # builds apart, and a dirty tree is visible in /health.
      version = "0.1.0+" + (self.shortRev or self.dirtyShortRev or "dirty");
    in
    {
      packages = forAll (pkgs: rec {
        # The name galactus.json refers to.
        go-service = pkgs.callPackage ./nix/package.nix { inherit version; };
        default = go-service;
      });

      devShells = forAll (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            go
            gopls
            golangci-lint
            sqlite # sqlite3, to look into the database
            curl
          ];
          env.CGO_ENABLED = "0";
        };
      });

      checks = forAll (
        pkgs:
        {
          package = self.packages.${pkgs.stdenv.hostPlatform.system}.default;
        }
        // lib.optionalAttrs pkgs.stdenv.hostPlatform.isLinux {
          # Runs the package in a VM the way a cluster does, with what
          # galactus.json declares. Needs KVM.
          vm = pkgs.testers.runNixOSTest (import ./nix/vm-test.nix { inherit self lib; });
        }
      );

      formatter = forAll (pkgs: pkgs.nixfmt);
    };
}
