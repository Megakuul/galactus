{
  description = "go-service: a small notes API in Go, deployed to NixOS servers by Galactus";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

    # Galactus provides the NixOS module every deployment target imports
    # (nixosModules.deploy-target). A real project references the Galactus
    # repository directly:
    #
    #   galactus.url = "github:megakuul/galactus";
    #
    # This example lives inside the Galactus repository, so it points at it
    # by relative path and always uses the module of the same checkout.
    # Change this line when you copy the example into its own repository.
    galactus.url = "path:../../..";
    galactus.inputs.nixpkgs.follows = "nixpkgs";
  };

  outputs =
    {
      self,
      nixpkgs,
      galactus,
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

      # One NixOS system per Galactus target. The names are the target names
      # in galactus.json, so no flake_attr is needed there.
      mkHost =
        hostModule:
        lib.nixosSystem {
          modules = [
            galactus.nixosModules.deploy-target
            self.nixosModules.default
            ./nix/hosts/common.nix
            hostModule
          ];
        };
    in
    {
      packages = forAll (pkgs: {
        default = pkgs.callPackage ./nix/package.nix { inherit version; };
      });

      devShells = forAll (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            go
            gopls
            golangci-lint
            sqlite # sqlite3, also what the backup's dump/restore commands use
            curl
          ];
          env.CGO_ENABLED = "0";
        };
      });

      # services.go-service, with the package of this flake as default.
      nixosModules.default =
        { pkgs, lib, ... }:
        {
          imports = [ ./nix/module.nix ];
          services.go-service.package =
            lib.mkDefault
              self.packages.${pkgs.stdenv.hostPlatform.system}.default;
        };

      nixosConfigurations = {
        test = mkHost ./nix/hosts/test.nix;
        prod = mkHost ./nix/hosts/prod.nix;
      };

      checks = forAll (
        pkgs:
        {
          package = self.packages.${pkgs.stdenv.hostPlatform.system}.default;
        }
        // lib.optionalAttrs pkgs.stdenv.hostPlatform.isLinux {
          # Boots the service in a VM and runs the commands of galactus.json
          # (health check, database dump and restore) against it. Needs KVM.
          vm = pkgs.testers.runNixOSTest (
            import ./nix/vm-test.nix {
              inherit self lib;
              deployTarget = galactus.nixosModules.deploy-target;
            }
          );
        }
      );

      formatter = forAll (pkgs: pkgs.nixfmt);
    };
}
