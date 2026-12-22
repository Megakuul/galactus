# Stand-in for the hardware-configuration.nix that `nixos-generate-config`
# (or nixos-anywhere with disko) writes on the real server. Replace it per
# host; it only exists so that the configurations evaluate.
{ lib, ... }:
{
  nixpkgs.hostPlatform = lib.mkDefault "x86_64-linux";
  boot.loader.grub.device = lib.mkDefault "/dev/sda";
  fileSystems."/" = lib.mkDefault {
    device = "/dev/disk/by-label/nixos";
    fsType = "ext4";
  };
}
