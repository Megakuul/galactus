# NixOS module for a server that Galactus deploys to (docs/deployments.md).
#
# Import it in the nixosConfigurations entry of the target:
#
#   imports = [ galactus.nixosModules.deploy-target ];
#   services.galactus-deploy-target = {
#     enable = true;
#     authorizedKeys = [ "ssh-ed25519 AAAA... galactus" ];   # from "galactus targets key"
#   };
#
# What it provides:
#
#   - restic, which Galactus runs on the target for every backup and restore;
#   - the scheduled backup: a timer that runs the backup script Galactus
#     installs under /var/lib/galactus-deploy/projects/<project>/backup.sh
#     after each deployment, with the repository credentials Galactus puts
#     next to it in backup.env (root only);
#   - the login for the control plane's key.
#
# The module contains no project data and no secrets. The backup script, the
# credentials and the schedule (the schedule of galactusd's backup section for this target's kind) are delivered by
# the control plane over SSH, because they are settings of the control plane
# and of the deployed commit, not of this system closure. `schedule` below is
# only what applies until the first deployment delivered one.
{
  config,
  lib,
  pkgs,
  ...
}:

let
  cfg = config.services.galactus-deploy-target;
  stateDir = "/var/lib/galactus-deploy";
in
{
  options.services.galactus-deploy-target = {
    enable = lib.mkEnableOption "being a Galactus deployment target";

    user = lib.mkOption {
      type = lib.types.str;
      default = "root";
      description = ''
        The user Galactus logs in as. Anything but root needs sudo without a
        password (for example `security.sudo.wheelNeedsPassword = false` and
        membership in wheel); the module does not create the user.
      '';
    };

    authorizedKeys = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      description = "Public keys of the control plane allowed to log in as `user`.";
    };

    schedule = lib.mkOption {
      type = lib.types.str;
      default = "daily";
      description = ''
        systemd OnCalendar expression of the scheduled backup until Galactus
        delivers its own (the `schedule` of galactusd's `backup` or `backup_production` section, by the kind of the target), which then wins.
      '';
    };

    package = lib.mkPackageOption pkgs "restic" { };
  };

  config = lib.mkIf cfg.enable {
    assertions = [
      {
        assertion = config.system.switch.enable;
        message = "services.galactus-deploy-target needs system.switch.enable: deployments activate with switch-to-configuration.";
      }
      {
        assertion = config.nix.enable;
        message = "services.galactus-deploy-target needs nix.enable: the system is built on the target.";
      }
    ];

    services.openssh.enable = lib.mkDefault true;
    users.users.${cfg.user}.openssh.authorizedKeys.keys = cfg.authorizedKeys;

    environment.systemPackages = [ cfg.package ];

    systemd.tmpfiles.rules = [
      "d ${stateDir} 0700 root root -"
      "d ${stateDir}/projects 0700 root root -"
      "d /var/cache/galactus-deploy 0700 root root -"
    ];

    systemd.services.galactus-backup = {
      description = "Galactus: scheduled backup of deployed projects";
      # Backups must reach the repository; a failed attempt is retried at the
      # next timer run, not in a loop.
      after = [ "network-online.target" ];
      wants = [ "network-online.target" ];
      path = [
        cfg.package
        pkgs.bash
        pkgs.coreutils
        pkgs.gnused
        pkgs.util-linux
        pkgs.openssh # restic sftp: repositories
      ];
      serviceConfig = {
        Type = "oneshot";
        UMask = "0077";
        # A backup must not make the service it backs up slow.
        Nice = 10;
        IOSchedulingClass = "idle";
      };
      # One script per deployed project. Each records its own result in
      # backup.last_success / backup.last_error, which Galactus reads.
      script = ''
        rc=0
        shopt -s nullglob
        for script in ${stateDir}/projects/*/backup.sh; do
          echo "running $script"
          bash "$script" scheduled || rc=1
        done
        exit "$rc"
      '';
    };

    systemd.timers.galactus-backup = {
      description = "Galactus: scheduled backup of deployed projects";
      wantedBy = [ "timers.target" ];
      timerConfig = {
        OnCalendar = cfg.schedule;
        # Catch up after downtime instead of skipping a day.
        Persistent = true;
        RandomizedDelaySec = "5m";
      };
    };
  };
}
