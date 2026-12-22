# A machine that is only a Galactus node (dataplane/fleet): it runs jobs in
# rootless containers under an account of its own, never sleeps, and follows
# the Galactus repository.
{ lib, ... }:
{
  imports = [
    ./machine.nix
    ./machine-update.nix
    ./node-module.nix
  ];

  services.galactus-node = {
    enable = true;
    keepAwake = lib.mkDefault true;
  };
  galactus.machine.autoUpdate.enable = lib.mkDefault true;

  # GPU jobs: Mesa's drivers for the render nodes jobs are given.
  hardware.graphics.enable = lib.mkDefault true;
}
