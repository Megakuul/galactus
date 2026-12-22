# A fleet machine keeps itself up to date: it follows the Galactus
# repository named in its local flake (dataplane/fleet), and with it the
# nixpkgs revision in that repository's flake.lock. Changes to the local
# files are applied the same way.
#
# An update waits until the node has no jobs. It is taken back when the
# machine does not switch cleanly or the node loses its connection, and that
# version is then not tried again.
#
# The control plane has a self-update of its own (self-update.nix) with
# other rules: it has no jobs to wait for, and its health is a URL.
{
  config,
  lib,
  pkgs,
  ...
}:

let
  cfg = config.galactus.machine.autoUpdate;
  node = config.services.galactus-node;
  user = if node.user == null then node.dedicatedUser.name else node.user;

  script = pkgs.writeShellApplication {
    name = "galactus-machine-update";
    runtimeInputs = with pkgs; [
      config.nix.package
      config.systemd.package
      coreutils
      diffutils
      findutils
      git
      jq
      util-linux
    ];
    text = ''
      flake=${lib.escapeShellArg cfg.flake}
      attr=${lib.escapeShellArg cfg.attribute}
      user=${lib.escapeShellArg user}
      status=${lib.escapeShellArg "${config.users.users.${user}.home}/.local/state/galactus-node/status.json"}
      state=/var/lib/galactus-machine-update
      reboot=${lib.boolToString cfg.reboot}
      unit=etc/systemd/user/galactus-node.service

      mkdir -p "$state"
      exec 9>"$state/lock"
      flock -n 9 || exit 0

      # What the machine should be, as one word: all local files, the lock
      # file with the revision of Galactus among them.
      fingerprint() {
        find "$flake" -type f -not -path "$flake/.git/*" -print0 | sort -z | xargs -0 sha256sum | sha256sum | cut -d ' ' -f 1
      }
      is() { [ -f "$state/$1" ] && [ "$(cat "$state/$1")" = "$want" ]; }

      node_value() { jq -r "$1" "$status" 2>/dev/null || true; }
      connected() {
        local pid
        pid=$(node_value '.pid // empty')
        [ -n "$pid" ] && [ -d "/proc/$pid" ] && [ "$(node_value .connected)" = true ]
      }
      busy() { connected && [ "$(node_value '.running_jobs // 0')" -gt 0 ]; }

      # Not nix alone: for github: inputs it asks GitHub's API, which allows
      # 60 requests an hour for everything behind one address. A fleet uses
      # that up. git's protocol has no such limit.
      upstream_moved() {
        local input url ref have now
        input=$(jq -c '.nodes.galactus' "$flake/flake.lock" 2>/dev/null) || return 0
        [ "$(jq -r .original.type <<<"$input")" = github ] || return 0
        url=$(jq -r '"https://github.com/\(.original.owner)/\(.original.repo)"' <<<"$input")
        ref=$(jq -r '.original.ref // "HEAD"' <<<"$input")
        have=$(jq -r .locked.rev <<<"$input")
        now=$(git ls-remote "$url" "$ref" | head -n 1 | cut -f 1)
        [ "$now" != "$have" ]
      }

      # A new kernel runs after a restart only.
      restart_for_kernel() {
        [ "$reboot" = true ] || return 0
        local part
        for part in kernel initrd kernel-modules; do
          if [ "$(readlink -f "/run/booted-system/$part")" != "$(readlink -f "/run/current-system/$part")" ]; then
            if busy; then
              echo "a new kernel waits for the running jobs to end"
            else
              echo "restarting into the new kernel"
              systemctl reboot
            fi
            return 0
          fi
        done
      }

      restore_lock() {
        if [ -f "$state/flake.lock.before" ]; then cp "$state/flake.lock.before" "$flake/flake.lock"; fi
      }

      rm -f "$state/flake.lock.before"
      if [ -f "$flake/flake.lock" ]; then cp "$flake/flake.lock" "$state/flake.lock.before"; fi
      if upstream_moved && ! nix flake update galactus --flake "path:$flake" --refresh; then
        restore_lock
        echo "cannot ask for a new version" >&2
        exit 1
      fi

      want=$(fingerprint)
      if is applied; then
        restart_for_kernel
        exit 0
      fi
      if is failed; then
        echo "this version failed before; waiting for another one"
        restore_lock
        exit 0
      fi
      # A build can fail for reasons that pass (network, a full disk).
      if is failed-build && [ -n "$(find "$state/failed-build" -mmin -360)" ]; then
        restore_lock
        exit 0
      fi

      if ! next=$(nix build --no-link --print-out-paths "path:$flake#nixosConfigurations.$attr.config.system.build.toplevel"); then
        echo "the new version does not build; trying it again in six hours" >&2
        echo "$want" >"$state/failed-build"
        restore_lock
        exit 1
      fi
      previous=$(readlink -f /run/current-system)
      if [ "$next" = "$previous" ]; then
        echo "$want" >"$state/applied"
        restart_for_kernel
        exit 0
      fi

      if busy; then
        [ -f "$state/postponed" ] || touch "$state/postponed"
        if [ -z "$(find "$state/postponed" -mmin +$((${toString cfg.maxPostponeHours} * 60)))" ]; then
          echo "jobs are running; updating later"
          exit 0
        fi
        echo "jobs have been running for ${toString cfg.maxPostponeHours} hours; updating all the same"
      fi
      rm -f "$state/postponed"

      # switch SYSTEM: make it current and the boot default. A switch leaves
      # user services alone, so the helper is restarted here if it changed.
      switch() {
        local from
        from=$(readlink -f /run/current-system)
        nix-env --profile /nix/var/nix/profiles/system --set "$1"
        "$1/bin/switch-to-configuration" switch || return 1
        if ! cmp -s "$from/$unit" "$1/$unit"; then
          systemctl --user --machine="$user@" daemon-reload
          systemctl --user --machine="$user@" restart galactus-node.service
        fi
      }
      # A node that was connected has to connect again.
      healthy() {
        [ "$was_connected" = 1 ] || return 0
        for _ in $(seq ${toString cfg.healthSeconds}); do
          if connected; then
            # Not just the last word of a helper that is ending.
            sleep 5
            if connected; then return 0; fi
          fi
          sleep 1
        done
        return 1
      }

      was_connected=0
      if connected; then was_connected=1; fi
      echo "updating: $previous -> $next"
      if switch "$next" && healthy; then
        echo "$want" >"$state/applied"
        rm -f "$state"/failed*
        echo "updated"
        restart_for_kernel
        exit 0
      fi

      echo "the new version does not work here; going back" >&2
      switch "$previous" || true
      restore_lock
      if healthy; then
        echo "$want" >"$state/failed"
      else
        # The old system does not connect either: the control plane or the
        # network is away, which says nothing about the new one.
        echo "the previous version does not connect either; trying again later" >&2
      fi
      exit 1
    '';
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
    reboot = lib.mkOption {
      type = lib.types.bool;
      default = false;
      description = ''
        Restart the machine for a new kernel, when no jobs are running. Off by
        default: an update can be taken back while the machine runs, but not
        when it does not come up again.
      '';
    };
  };

  config = lib.mkIf cfg.enable {
    systemd.services.galactus-machine-update = {
      description = "Update this machine from the Galactus repository";
      after = [ "network-online.target" ];
      wants = [ "network-online.target" ];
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
    systemd.timers.galactus-machine-update = {
      description = "Look for a new version of Galactus";
      wantedBy = [ "timers.target" ];
      timerConfig = {
        OnCalendar = cfg.interval;
        RandomizedDelaySec = "5min";
        Persistent = true;
      };
    };
  };
}
