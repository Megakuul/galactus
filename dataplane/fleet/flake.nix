# A Galactus fleet machine: a minimal NixOS that is only a node. It lives in
# /etc/nixos of the machine and is written there by
#   nix run github:megakuul/galactus#install-fleet-machine
# (docs/machines.md).
#
# Everything the machine is made of comes from the one input below, its
# version of nixpkgs included. The machine follows that input by itself
# (nix/machine-update.nix), and applies changes to the files in this
# directory the same way. Put settings of this one machine into machine.nix.
{
  description = "Galactus fleet machine";

  inputs.galactus.url = "github:megakuul/galactus";

  outputs =
    { galactus, ... }:
    {
      nixosConfigurations.machine = galactus.lib.fleetMachine [
        ./hardware-configuration.nix
        ./machine.nix
      ];
    };
}
