# A machine of a cluster (dataplane/cluster): a complete system
# with disk layout and login around cluster-base.nix. It follows the Galactus
# repository (machine-update.nix).
{ config, lib, ... }:
{
  imports = [
    ./machine.nix
    ./cluster-base.nix
  ];

  services.galactus-cluster-machine = {
    enable = true;
    authorizedKeys = config.galactus.machine.authorizedKeys;
  };
  galactus.machine.autoUpdate.enable = lib.mkDefault true;
}
