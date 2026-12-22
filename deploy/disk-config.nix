# Disk layout for nixos-anywhere/disko: one disk, GPT, bootable by both BIOS
# and UEFI (cloud providers use either), ext4 root. Swap is zram plus a
# swapfile (configuration.nix), so no swap partition is needed.
{
  disko.devices.disk.main = {
    type = "disk";
    # REPLACE-ME: /dev/sda on Hetzner Cloud, /dev/vda on most KVM providers.
    # Check with `lsblk` in the rescue system.
    device = "/dev/sda";
    content = {
      type = "gpt";
      partitions = {
        bios = {
          size = "1M";
          type = "EF02"; # GRUB core image for BIOS boot
        };
        esp = {
          size = "512M";
          type = "EF00";
          content = {
            type = "filesystem";
            format = "vfat";
            mountpoint = "/boot";
            mountOptions = [ "umask=0077" ];
          };
        };
        root = {
          size = "100%";
          content = {
            type = "filesystem";
            format = "ext4";
            mountpoint = "/";
          };
        };
      };
    };
  };
}
