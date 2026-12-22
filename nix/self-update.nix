# Self-update: the server follows a branch of the Galactus repository.
#
# The server keeps a small local flake (default /etc/nixos) holding only its
# own settings (domain, keys, disk layout) and taking Galactus as a flake
# input. On a timer this module updates that one input, builds the new system
# and switches to it. If the control plane does not answer its health check
# afterwards, it switches back to the system that ran before and remembers the
# failed revision so that it is not tried again.
#
# Nothing server-specific lives in the Galactus repository, and no other
# machine is needed to deploy.
{
  config,
  lib,
  pkgs,
  ...
}:

let
  cfg = config.services.galactus.selfUpdate;
  inherit (lib) mkEnableOption mkOption types;

  script = pkgs.writeShellApplication {
    name = "galactus-self-update";
    runtimeInputs = with pkgs; [
      nix
      git
      jq
      curl
      coreutils
      nixos-rebuild-ng
      systemd
    ];
    text = ''
      flake=${lib.escapeShellArg cfg.flake}
      input=${lib.escapeShellArg cfg.input}
      attr=${lib.escapeShellArg cfg.attribute}
      state=/var/lib/galactus-self-update
      mkdir -p "$state"

      locked_rev() {
        nix flake metadata --json "$flake" 2>/dev/null \
          | jq -r --arg i "$input" '.locks.nodes[$i].locked | (.rev // .narHash // empty)'
      }

      healthy() {
        # The unit must be running and the health endpoint must answer.
        for _ in $(seq 1 ${toString cfg.healthRetries}); do
          if systemctl is-active --quiet galactus.service \
            && curl -fsS -m 5 ${lib.escapeShellArg cfg.healthUrl} >/dev/null; then
            return 0
          fi
          sleep 5
        done
        return 1
      }

      before=$(locked_rev)
      cp "$flake/flake.lock" "$state/flake.lock.before"

      # --refresh: without it Nix reuses its cached answer for the branch for
      # up to an hour and reports "up to date" right after a push.
      nix flake update "$input" --flake "$flake" --refresh
      after=$(locked_rev)

      if [ "$before" = "$after" ]; then
        echo "up to date at ''${after:-unknown}"
        exit 0
      fi
      if [ -f "$state/failed" ] && [ "$(cat "$state/failed")" = "$after" ]; then
        echo "revision $after failed before; waiting for a newer one"
        cp "$state/flake.lock.before" "$flake/flake.lock"
        exit 0
      fi

      echo "updating $input: ''${before:-unknown} -> $after"
      previous=$(readlink -f /run/current-system)

      restore_lock() { cp "$state/flake.lock.before" "$flake/flake.lock"; }

      if ! nixos-rebuild build --flake "$flake#$attr"; then
        echo "build of $after failed; staying on $before"
        echo "$after" > "$state/failed"
        restore_lock
        exit 1
      fi

      if nixos-rebuild switch --flake "$flake#$attr" && healthy; then
        echo "now running $after"
        echo "$after" > "$state/current"
        rm -f "$state/failed"
        exit 0
      fi

      echo "revision $after is not healthy; switching back to $previous"
      echo "$after" > "$state/failed"
      restore_lock
      "$previous/bin/switch-to-configuration" switch || true
      nix-env --profile /nix/var/nix/profiles/system --set "$previous" || true
      if healthy; then
        echo "back on the previous system"
      else
        echo "the previous system is not healthy either; needs attention"
      fi
      exit 1
    '';
  };
in
{
  options.services.galactus.selfUpdate = {
    enable = mkEnableOption "following the Galactus repository and updating this server from it";

    flake = mkOption {
      type = types.str;
      default = "/etc/nixos";
      description = "Directory of the server's local flake. Its flake.lock is rewritten by updates.";
    };

    input = mkOption {
      type = types.str;
      default = "galactus";
      description = "Name of the flake input that points at the Galactus repository and branch to follow.";
    };

    attribute = mkOption {
      type = types.str;
      default = config.networking.hostName;
      defaultText = lib.literalExpression "config.networking.hostName";
      description = "nixosConfigurations attribute of the local flake to build.";
    };

    interval = mkOption {
      type = types.str;
      default = "*:0/10";
      description = "systemd OnCalendar expression: how often to look for a new revision.";
    };

    healthUrl = mkOption {
      type = types.str;
      default = "http://${config.services.galactus.listenAddress}:${toString config.services.galactus.port}/healthz";
      defaultText = lib.literalExpression "http://<listenAddress>:<port>/healthz";
      description = "URL that must answer after a switch, otherwise the update is rolled back.";
    };

    healthRetries = mkOption {
      type = types.ints.positive;
      default = 24;
      description = "Health check attempts, five seconds apart, before an update counts as failed.";
    };
  };

  config = lib.mkIf cfg.enable {
    # Keep what a rebuild starts from: the Go toolchain and the build caches
    # of the running version (nix/go.nix). They are build inputs, not runtime
    # dependencies, so without this the garbage collector (nix.gc, or
    # min-free during a build) deletes them and the next update compiles the
    # standard library and every dependency again, which takes minutes on a
    # small server. Costs about 1 GB of disk.
    system.extraDependencies =
      let
        parts = config.services.galactus.package.goParts or null;
      in
      lib.optionals (parts != null) [
        parts.go
        parts.modCache
        parts.depsCache
        parts.pkgsCache
      ];

    systemd.services.galactus-self-update = {
      description = "Update this server from the Galactus repository";
      after = [ "network-online.target" ];
      wants = [ "network-online.target" ];
      serviceConfig = {
        Type = "oneshot";
        ExecStart = lib.getExe script;
        # Building competes with running sessions on a small server.
        Nice = 15;
        IOSchedulingClass = "idle";
        CPUWeight = 20;
      };
      # A switch restarts units; it must not be killed by its own activation.
      restartIfChanged = false;
      stopIfChanged = false;
    };

    systemd.timers.galactus-self-update = {
      description = "Look for a new Galactus revision";
      wantedBy = [ "timers.target" ];
      timerConfig = {
        OnCalendar = cfg.interval;
        RandomizedDelaySec = "2min";
        Persistent = true;
      };
    };
  };
}
