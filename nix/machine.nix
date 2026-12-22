# What fleet machines and deployment machines have in common: a minimal
# NixOS on one disk, reachable by SSH key only. The machine's own values
# (disk, keys, name) are in the machine.nix the installer writes.
{
  config,
  lib,
  modulesPath,
  ...
}:

let
  cfg = config.galactus.machine;
in
{
  imports = [ (modulesPath + "/profiles/minimal.nix") ];

  options.galactus.machine = {
    disk = lib.mkOption {
      type = lib.types.str;
      example = "/dev/disk/by-id/nvme-Samsung_SSD_980_1TB_S649NX0R123456";
      description = "The disk the system is on. Installing erases it.";
    };
    authorizedKeys = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      example = [ "ssh-ed25519 AAAA... you@laptop" ];
      description = "SSH public keys that may log in as root. There is no other login.";
    };
  };

  config = {
    assertions = [
      {
        assertion = cfg.authorizedKeys != [ ];
        message = "galactus.machine.authorizedKeys is empty: nobody could log in to this machine.";
      }
    ];

    # One disk that boots with BIOS and with UEFI, as deploy/disk-config.nix.
    disko.devices.disk.main = {
      type = "disk";
      device = cfg.disk;
      content = {
        type = "gpt";
        partitions = {
          bios = {
            size = "1M";
            type = "EF02";
          };
          esp = {
            size = "1G";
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
    boot.loader.grub = {
      enable = true;
      efiSupport = true;
      efiInstallAsRemovable = true; # many firmwares forget their boot entries
      configurationLimit = 10;
    };
    zramSwap.enable = lib.mkDefault true;

    networking.firewall.enable = lib.mkDefault true;
    services.openssh = {
      enable = true;
      settings = {
        PasswordAuthentication = false;
        KbdInteractiveAuthentication = false;
        PermitRootLogin = "prohibit-password";
      };
    };
    users.mutableUsers = false;
    users.users.root.openssh.authorizedKeys.keys = cfg.authorizedKeys;

    nix = {
      channel.enable = false;
      settings = {
        experimental-features = [
          "nix-command"
          "flakes"
        ];
        auto-optimise-store = lib.mkDefault true;
        min-free = lib.mkDefault (2 * 1024 * 1024 * 1024);
        max-free = lib.mkDefault (10 * 1024 * 1024 * 1024);
      };
      gc = {
        automatic = lib.mkDefault true;
        dates = lib.mkDefault "weekly";
        options = lib.mkDefault "--delete-older-than 14d";
      };
    };
    services.journald.settings.Journal.SystemMaxUse = lib.mkDefault "500M";
    time.timeZone = lib.mkDefault "UTC";
  };
}
