# A server Galactus deploys a project to (dataplane/deployment). It starts
# out empty; a project's nixosConfigurations import this module too, next to
# the project's own, so that the machine still boots and lets Galactus in
# after a deployment. No node helper and no self-update: what runs here is
# decided by deployments alone.
{ config, ... }:
{
  imports = [
    ./machine.nix
    ./deploy-target.nix
  ];

  services.galactus-deploy-target = {
    enable = true;
    authorizedKeys = config.galactus.machine.authorizedKeys;
  };
}
