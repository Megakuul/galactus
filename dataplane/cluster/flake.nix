# A Galactus cluster machine: one of the servers that together run the
# services projects deploy to the production cluster. It is written by
#   nix run github:megakuul/galactus#install-cluster-machine
# or by the control panel (docs/cluster.md).
#
# This describes the base system only: SSH, the private network between the
# machines, the reverse proxy. What runs on it is decided by the control
# plane and is not part of this system, so changing it here
#   nixos-rebuild switch --flake /etc/nixos#machine
# leaves the services alone.
{
  description = "Galactus cluster machine";

  inputs.galactus.url = "github:megakuul/galactus";

  outputs =
    { galactus, ... }:
    {
      nixosConfigurations.machine = galactus.lib.clusterMachine [
        ./hardware-configuration.nix
        ./machine.nix
      ];
    };
}
