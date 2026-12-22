# What every server of this project has in common. Each target adds its own
# file (test.nix, prod.nix) with its host name and hardware.
{ lib, ... }:
{
  services.galactus-deploy-target = {
    enable = true;
    # The control plane's public key for this target, from the Galactus web
    # app (Targets). Replace the placeholder before the first install.
    authorizedKeys = [
      "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIPLACEHOLDERreplaceWithTheGalactusKey000000 galactus"
    ];
  };

  services.go-service.enable = true;

  services.openssh.settings = {
    PasswordAuthentication = false;
    KbdInteractiveAuthentication = false;
    PermitRootLogin = "prohibit-password";
  };

  # Galactus builds the system on the target from the flake.
  nix.settings.experimental-features = [
    "nix-command"
    "flakes"
  ];
  # Keep a few generations so `galactus rollback` has something to return to,
  # without filling the disk.
  nix.gc = {
    automatic = true;
    dates = "weekly";
    options = "--delete-older-than 30d";
  };

  networking.firewall.enable = true;
  time.timeZone = "UTC";
  system.stateVersion = "26.11"; # the release the server was installed with; do not bump
}
