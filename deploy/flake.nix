# Example deployment of Galactus to one small cloud VPS (4 vCPU / 8 GB).
# Copy this directory into its own repository (or use it in place) and
# replace every value marked REPLACE-ME. docs/deploy.md walks through it.
#
# First install (wipes the target disk, the machine must be booted into any
# Linux with root SSH, e.g. the provider's rescue system):
#   nix run github:nix-community/nixos-anywhere -- --flake .#galactus --target-host root@<server-ip>
# Updates:
#   nixos-rebuild switch --flake .#galactus --target-host root@<server> --build-host root@<server>
# (Drop --build-host to build locally when your machine is x86_64-linux.)
{
  description = "Galactus control plane server";

  inputs = {
    # This repository. In a separate deployment repository use
    #   galactus.url = "github:megakuul/galactus";
    # and `nix flake update galactus` to pick up new versions.
    galactus.url = "path:..";
    # One nixpkgs for the system and for Galactus, so the binaries and the
    # agent CLIs are the ones Galactus was tested with.
    nixpkgs.follows = "galactus/nixpkgs";
    disko = {
      url = "github:nix-community/disko";
      inputs.nixpkgs.follows = "nixpkgs";
    };
  };

  outputs =
    {
      self,
      nixpkgs,
      galactus,
      disko,
    }:
    {
      nixosConfigurations.galactus = nixpkgs.lib.nixosSystem {
        modules = [
          disko.nixosModules.disko
          galactus.nixosModules.galactus
          ./disk-config.nix
          ./configuration.nix
        ];
      };

      # `nix flake check` builds nothing heavy but evaluates the whole system.
      checks.x86_64-linux.toplevel = self.nixosConfigurations.galactus.config.system.build.toplevel;
    };
}
