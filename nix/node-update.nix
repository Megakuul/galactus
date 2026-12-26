# services.galactus-node.autoUpdate: an opt-in timer that keeps the helper of
# a NixOS machine up to date. The helper itself only reports that there is
# something newer, as its program belongs to the machine's configuration.
#
# The timer builds that configuration with one difference: the Galactus input
# is the revision of the newest signed release. The files are not changed, so a
# `nixos-rebuild switch` goes back to what flake.lock says, until the timer
# runs again.
#
# Machines installed with dataplane/ follow the repository as a whole
# (machine-update.nix) and do not use this.
{
  config,
  lib,
  pkgs,
  ...
}:

let
  node = config.services.galactus-node;
  cfg = node.autoUpdate;
  user = if node.user == null then node.dedicatedUser.name else node.user;
  home = config.users.users.${user}.home;

  script = pkgs.writeShellApplication {
    name = "galactus-node-update";
    runtimeInputs = with pkgs; [
      config.nix.package
      config.systemd.package
      coreutils
      findutils
      git
      jq
      util-linux
    ];
    text = builtins.readFile ./node-update.sh;
  };
in
{
  options.services.galactus-node.autoUpdate = {
    enable = lib.mkEnableOption ''
      updating the helper by itself: a timer rebuilds this machine's
      configuration with the revision of the newest signed release and switches
      to it when no job runs. It goes back if the node does not connect again'';
    flake = lib.mkOption {
      type = lib.types.str;
      default = "/etc/nixos";
      description = "The flake this machine is configured with.";
    };
    attribute = lib.mkOption {
      type = lib.types.str;
      default = config.networking.hostName;
      defaultText = lib.literalExpression "config.networking.hostName";
      description = "This machine's name in the flake's nixosConfigurations.";
    };
    input = lib.mkOption {
      type = lib.types.str;
      default = "galactus";
      description = "The flake's input for Galactus.";
    };
    repository = lib.mkOption {
      type = lib.types.str;
      default = "github:megakuul/galactus";
      description = "Where to get the signed revision from, without the revision.";
    };
    interval = lib.mkOption {
      type = lib.types.str;
      default = "*-*-* 00/4:00:00";
      description = "systemd OnCalendar expression: how often to look.";
    };
    maxPostponeHours = lib.mkOption {
      type = lib.types.ints.positive;
      default = 24;
      description = "How long an update waits for running jobs before it interrupts them.";
    };
    healthSeconds = lib.mkOption {
      type = lib.types.ints.positive;
      default = 300;
      description = "How long the node may take to connect again before the update is taken back.";
    };
  };

  config = lib.mkMerge [
    (lib.mkIf node.enable {
      # What the helper tells the console about its updates.
      systemd.user.services.galactus-node.environment.GALACTUS_NODE_MANAGED =
        if cfg.enable || (config.galactus.machine.autoUpdate.enable or false) then
          "nixos-timer"
        else
          "nixos";
    })
    (lib.mkIf (node.enable && cfg.enable) {
      assertions = [
        {
          assertion = !(config.galactus.machine.autoUpdate.enable or false);
          message = "galactus.machine.autoUpdate already updates this machine as a whole; services.galactus-node.autoUpdate is for other machines.";
        }
      ];
      users.users.galactus-node-update = {
        isSystemUser = true;
        group = "galactus-node-update";
        description = "Looks for new versions of the Galactus node helper";
      };
      users.groups.galactus-node-update = { };
      systemd.services.galactus-node-update = {
        description = "Update the Galactus node helper";
        after = [ "network-online.target" ];
        wants = [ "network-online.target" ];
        environment = {
          FLAKE = cfg.flake;
          ATTRIBUTE = cfg.attribute;
          INPUT = cfg.input;
          REPOSITORY = cfg.repository;
          NODE_USER = user;
          CHECK_USER = "galactus-node-update";
          HELPER = lib.getExe node.package;
          STATUS = "${home}/.local/state/galactus-node/status.json";
          STATE = "/var/lib/galactus-node-update";
          CURRENT_SYSTEM = "/run/current-system";
          POSTPONE_MINUTES = toString (cfg.maxPostponeHours * 60);
          HEALTH_SECONDS = toString cfg.healthSeconds;
          GALACTUS_NODE_MANAGED = "nixos-timer";
        };
        serviceConfig = {
          Type = "oneshot";
          ExecStart = lib.getExe script;
          Nice = 15;
          IOSchedulingClass = "idle";
          CPUWeight = 20;
        };
        # It runs the switch and must survive it.
        restartIfChanged = false;
        stopIfChanged = false;
      };
      systemd.timers.galactus-node-update = {
        description = "Look for a new version of the Galactus node helper";
        wantedBy = [ "timers.target" ];
        timerConfig = {
          OnCalendar = cfg.interval;
          RandomizedDelaySec = "30min";
          Persistent = true;
        };
      };
    })
  ];
}
