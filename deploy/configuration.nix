# NixOS configuration of the Galactus server. Values marked REPLACE-ME must
# be set before the first install.
{
  config,
  lib,
  pkgs,
  modulesPath,
  ...
}:

let
  # Secrets are plain files on the server, created once by hand (see
  # docs/deploy.md), never in this repository or the Nix store. To use
  # sops-nix or agenix instead, point the *File options at their decrypted
  # paths (e.g. config.sops.secrets.github-token.path) with owner galactus.
  secretsDir = "/var/lib/secrets/galactus";
in
{
  imports = [ (modulesPath + "/profiles/qemu-guest.nix") ];

  # REPLACE-ME if the server is ARM (e.g. Hetzner CAX): "aarch64-linux".
  nixpkgs.hostPlatform = "x86_64-linux";

  # The agent CLIs claude-code and antigravity-cli (agy) are unfree; allow
  # exactly these two.
  nixpkgs.config.allowUnfreePredicate =
    p:
    builtins.elem (lib.getName p) [
      "claude-code"
      "antigravity-cli"
    ];
  # Only if you add `gemini = pkgs.gemini-cli;` to services.galactus.agents:
  # nixpkgs marks it for removal (Google moved free and AI Pro/Ultra users to
  # antigravity-cli), it still works for paid API/Workspace tiers.
  # nixpkgs.config.problems.handlers.gemini-cli.removal = "ignore";

  # ---------------------------------------------------------------- Galactus
  services.galactus = {
    enable = true;
    domain = "galactus.example.org"; # REPLACE-ME: A/AAAA record to this server
    # Previews at <id>.preview.example.org: REPLACE-ME, needs the DNS record
    # *.preview.example.org (A/AAAA) to this server. null disables previews.
    previewDomain = "preview.example.org";
    acmeEmail = "admin@example.org"; # REPLACE-ME
    github = {
      owner = "REPLACE-ME"; # user or organisation that owns project repos
      tokenFile = "${secretsDir}/github-token";
    };
    git = {
      name = "Galactus"; # REPLACE-ME
      email = "REPLACE-ME@users.noreply.github.com";
    };
    # globalConfigRepo = "REPLACE-ME/galactus-config";
    discord = {
      # Leave tokenFile null to run without the Discord bot.
      tokenFile = null; # "${secretsDir}/discord-token";
      guildId = ""; # REPLACE-ME if the bot is used
      userId = ""; # REPLACE-ME: your Discord user ID
    };
    # 4 vCPU / 8 GB: several sessions at once, none can starve the others or
    # galactusd. Heavy work goes to nodes anyway (R6.3).
    sandbox = {
      cpuQuota = 2;
      memoryMax = "2G";
    };
    reverseProxy = "caddy";

    # Backups of the persistent services in the clusters (R10.6). Root on
    # their servers can read the credentials. Leave repository null to run
    # without backups; projects with persistent services cannot be deployed
    # then, unless you skip the backup.
    backup.production = {
      repository = null; # REPLACE-ME e.g. "s3:https://s3.example.org/galactus-production"
    };

    # Backup of this server's own state (/var/lib/galactus): node CA,
    # passkeys, deploy keys, agent logins. Another repository, read by root.
    stateBackup = {
      enable = false; # REPLACE-ME: true once the repository below exists
      repository = "REPLACE-ME e.g. s3:https://s3.example.org/galactus-state";
      passwordFile = "/var/lib/secrets/galactus-state/password";
      environmentFile = "/var/lib/secrets/galactus-state/env";
    };
  };

  # The nix daemon builds outside galactus.service's limits. Sessions only
  # reach it with services.galactus.sandbox.nixDaemon = true (off by
  # default), but cap it anyway so no build can starve the control plane.
  # (max-jobs and cores: in nix.settings below.)
  systemd.services.nix-daemon.serviceConfig = {
    MemoryHigh = "2G";
    MemoryMax = "3G";
    CPUWeight = 50;
  };

  # Keep the whole service (galactusd plus all sessions) below what would
  # push sshd and the proxy into the OOM killer.
  systemd.services.galactus.serviceConfig = {
    MemoryHigh = "6G";
    MemoryMax = "7G";
  };

  # The secrets directories: galactusd's, readable by the galactus group
  # only, and the state backup's, root only.
  systemd.tmpfiles.rules = [
    "d ${secretsDir} 0750 root ${config.services.galactus.group} -"
    "d /var/lib/secrets/galactus-state 0700 root root -"
  ];

  # ------------------------------------------------------------------- Boot
  boot.loader.grub = {
    enable = true;
    efiSupport = true;
    efiInstallAsRemovable = true; # many cloud firmwares have no NVRAM entries
    configurationLimit = 10; # small /boot
    # devices are set by disko from disk-config.nix.
  };
  boot.initrd.availableKernelModules = [
    "ahci"
    "xhci_pci"
    "virtio_pci"
    "virtio_scsi"
    "virtio_blk"
    "sd_mod"
    "sr_mod"
  ];

  # ---------------------------------------------------------------- Network
  networking.hostName = "galactus";
  # DHCP works for IPv4 on most providers. REPLACE-ME for static IPv6, e.g.
  # Hetzner: networking.interfaces.enp1s0.ipv6.addresses = [{ address = "2a01:...::1"; prefixLength = 64; }];
  #          networking.defaultGateway6 = { address = "fe80::1"; interface = "enp1s0"; };
  networking.useDHCP = true;
  # The galactus module opens 80, 443 (TCP and UDP) and the node port 8421.
  networking.firewall.enable = true;

  # -------------------------------------------------------------------- SSH
  services.openssh = {
    enable = true;
    settings = {
      PasswordAuthentication = false;
      KbdInteractiveAuthentication = false;
      # Root with keys only: nixos-anywhere and `nixos-rebuild --target-host
      # root@...` need it. There is no other login user.
      PermitRootLogin = "prohibit-password";
      X11Forwarding = false;
      AllowAgentForwarding = false;
      AllowTcpForwarding = false;
      MaxAuthTries = 3;
    };
  };
  users.users.root.openssh.authorizedKeys.keys = [
    "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIREPLACEMEREPLACEMEREPLACEMEREPLACEMEREPLA you@laptop" # REPLACE-ME
  ];
  users.mutableUsers = false;
  services.fail2ban = {
    enable = true;
    maxretry = 5;
    bantime-increment.enable = true;
  };

  # ------------------------------------------------------ Small-disk hygiene
  nix = {
    settings = {
      experimental-features = [
        "nix-command"
        "flakes"
      ];
      # Galactus has garbage collected by itself before space gets short. This
      # is for a single build that fills the disk faster: below 2 GiB free.
      min-free = 2 * 1024 * 1024 * 1024;
      max-free = 8 * 1024 * 1024 * 1024;
      auto-optimise-store = true;
      trusted-users = [ "root" ];
      # Builds on this small server: two at a time, two cores each.
      max-jobs = 2;
      cores = 2;
    };
    gc = {
      automatic = true;
      dates = "weekly";
      # No --delete-older-than: the self-update keeps the newest five versions
      # of the system, and a quiet fortnight must not take them.
      randomizedDelaySec = "1h";
    };
    # No channels on a flake-managed machine.
    channel.enable = false;
  };

  services.journald.settings.Journal = {
    SystemMaxUse = "500M";
    SystemKeepFree = "2G";
    MaxRetentionSec = "1month";
  };

  # ------------------------------------------------------- Memory and swap
  # zram first (fast, compressed in RAM), a small swapfile as overflow so a
  # burst of sessions degrades instead of OOM-killing.
  zramSwap = {
    enable = true;
    memoryPercent = 50;
    priority = 100;
  };
  swapDevices = [
    {
      device = "/var/lib/swapfile";
      size = 4 * 1024; # MiB
      priority = 0;
    }
  ];
  boot.kernel.sysctl = {
    # zram makes swapping cheap; prefer it over dropping page cache.
    "vm.swappiness" = 150;
    "vm.page-cluster" = 0;
  };
  # Kill the largest offender early instead of thrashing.
  systemd.oomd.enable = true;

  # ------------------------------------------------------------------- Misc
  time.timeZone = "UTC";
  environment.systemPackages = with pkgs; [
    git
    htop
    sqlite # inspecting /var/lib/galactus/galactus.db
  ];

  # Set once at first install, never change it afterwards.
  system.stateVersion = "27.05";
}
