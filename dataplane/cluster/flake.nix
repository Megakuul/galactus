# A Galactus cluster machine: one of the servers that together run the
# services projects deploy to a cluster. It is written by
#   nix run github:megakuul/galactus#install-cluster-machine
# or by the control panel (docs/cluster.md).
#
# This describes the base system only: SSH, the private network between the
# machines, the reverse proxy. What runs on it is decided by the control
# plane and is not part of this system, so changing it leaves the services
# alone.
#
# Everything comes from the one input below, its version of nixpkgs included.
# The machine follows that input by itself at night (nix/machine-update.nix),
# and applies changes to the files in this directory the same way. Put settings
# of this one machine into machine.nix.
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
