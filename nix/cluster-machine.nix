# A machine of the production cluster (dataplane/cluster): a complete system
# with disk layout and login around cluster-base.nix.
{ config, ... }:
{
  imports = [
    ./machine.nix
    ./cluster-base.nix
  ];

  services.galactus-cluster-machine = {
    enable = true;
    authorizedKeys = config.galactus.machine.authorizedKeys;
  };
}
