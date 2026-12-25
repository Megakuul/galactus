# Fleet machines and cluster machines keep themselves up to date: each follows
# the Galactus repository named in its local flake (dataplane/), and with it
# the nixpkgs revision in that repository's flake.lock. Changes to the local
# files are applied the same way.
#
# An update waits until the machine has nothing to do that it would disturb. It
# is taken back when the machine does not switch cleanly or does not do
# afterwards what it did before, and that version is then not tried again. What
# this means for each kind is in `checks` (fleet-machine.nix, cluster-base.nix).
#
# The control plane has a self-update of its own (self-update.nix) with
# other rules: it has nothing to wait for, and its health is a URL.
{
  config,
  lib,
  pkgs,
  ...
}:

let
  cfg = config.galactus.machine.autoUpdate;

  script = pkgs.writeShellApplication {
    name = "galactus-machine-update";
    runtimeInputs = with pkgs; [
      config.nix.package
      config.systemd.package
      coreutils
      diffutils
      findutils
      git
      gnugrep
      gnused
      jq
      openssh
      iputils
      procps
      util-linux
    ];
    text = ''
      flake=${lib.escapeShellArg cfg.flake}
      attr=${lib.escapeShellArg cfg.attribute}
      state=/var/lib/galactus-machine-update
      reboot=${lib.boolToString cfg.reboot}
      max_postpone_hours=${toString cfg.maxPostponeHours}
      health_seconds=${toString cfg.healthSeconds}
      ${cfg.checks}
    ''
    + builtins.readFile ./machine-update.sh;
  };
in
{
  options.galactus.machine.autoUpdate = {
    enable = lib.mkEnableOption "following the Galactus repository";
    flake = lib.mkOption {
      type = lib.types.str;
      default = "/etc/nixos";
      description = "Directory of the machine's local flake. Updates rewrite its flake.lock.";
    };
    attribute = lib.mkOption {
      type = lib.types.str;
      default = "machine";
      description = "nixosConfigurations attribute of the local flake to build.";
    };
    interval = lib.mkOption {
      type = lib.types.str;
      default = "*:0/15";
      description = "systemd OnCalendar expression: how often to look for a new version.";
    };
    randomDelay = lib.mkOption {
      type = lib.types.str;
      default = "5min";
      description = "Up to this much later than `interval`, a different time on every machine.";
    };
    checks = lib.mkOption {
      type = lib.types.lines;
      internal = true;
      description = "What an update waits for and how it is judged, as shell functions (machine-update.sh).";
    };
    maxPostponeHours = lib.mkOption {
      type = lib.types.ints.positive;
      default = 24;
      description = "How long an update waits for running work before it interrupts it.";
    };
    healthSeconds = lib.mkOption {
      type = lib.types.ints.positive;
      default = 300;
      description = "How long the machine may take to do what it did before, until the update is taken back.";
    };
    reboot = lib.mkOption {
      type = lib.types.bool;
      default = false;
      description = ''
        Restart the machine for a new kernel, when nothing is running that it waits for. Off by
        default on fleet machines: an update can be taken back while the machine runs, but not
        when it does not come up again.
      '';
    };
  };

  config = lib.mkMerge [
    {
      # Tells Galactus that updates are off because the configuration says so, and
      # not because the system is older than they are.
      environment.etc."galactus-machine-update".text = if cfg.enable then "on\n" else "off\n";
    }
    (lib.mkIf cfg.enable {
      systemd.services.galactus-machine-update = {
        description = "Update this machine from the Galactus repository";
        after = [ "network-online.target" ];
        wants = [ "network-online.target" ];
        environment.NIX_CONFIG = "extra-experimental-features = nix-command flakes";
        serviceConfig = {
          Type = "oneshot";
          ExecStart = lib.getExe script;
          Nice = 15;
          IOSchedulingClass = "idle";
          CPUWeight = 20;
          # When memory runs out, only the evaluation ends (choom), and what it
          # leaves is put right.
          OOMPolicy = "continue";
        };
        # It runs the switch and must survive it.
        restartIfChanged = false;
        stopIfChanged = false;
      };
      systemd.timers.galactus-machine-update = {
        description = "Look for a new version of Galactus";
        wantedBy = [ "timers.target" ];
        timerConfig = {
          OnCalendar = cfg.interval;
          RandomizedDelaySec = cfg.randomDelay;
          Persistent = lib.mkDefault true;
        };
      };
    })
  ];
}
