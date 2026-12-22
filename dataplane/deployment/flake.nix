# A Galactus deployment machine: a minimal NixOS server that waits for a
# project. It is written by
#   nix run github:megakuul/galactus#install-deployment-machine
# (docs/machines.md).
#
# This is only what the machine starts with. The first deployment replaces
# the whole system with the one the project's own flake describes, so
# hardware-configuration.nix and machine.nix belong into the project next to
# its modules, imported together with galactus.nixosModules.deployment-machine.
# That is also why this machine, unlike a fleet machine, never updates
# itself: it would put this empty system back over the project.
{
  description = "Galactus deployment machine";

  inputs.galactus.url = "github:megakuul/galactus";

  outputs =
    { galactus, ... }:
    {
      nixosConfigurations.machine = galactus.lib.deploymentMachine [
        ./hardware-configuration.nix
        ./machine.nix
      ];
    };
}
