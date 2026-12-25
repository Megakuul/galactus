# A machine that is only a Galactus node (dataplane/fleet): it runs jobs in
# rootless containers under an account of its own, never sleeps, and follows
# the Galactus repository.
{ config, lib, ... }:
let
  node = config.services.galactus-node;
  user = if node.user == null then node.dedicatedUser.name else node.user;
in
{
  imports = [
    ./machine.nix
    ./machine-update.nix
    ./node-module.nix
  ];

  services.galactus-node = {
    enable = true;
    keepAwake = lib.mkDefault true;
  };
  galactus.machine.autoUpdate = {
    enable = lib.mkDefault true;
    # An update waits for jobs, and a node that was connected has to connect
    # again.
    checks = ''
      user=${lib.escapeShellArg user}
      status=${lib.escapeShellArg "${config.users.users.${user}.home}/.local/state/galactus-node/status.json"}
      unit=etc/systemd/user/galactus-node.service
      work="jobs are"
      was_connected=0
      node_value() { jq -r "$1" "$status" 2>/dev/null || true; }
      connected() {
        local pid
        pid=$(node_value '.pid // empty')
        [ -n "$pid" ] && [ -d "/proc/$pid" ] && [ "$(node_value .connected)" = true ]
      }
      busy() { connected && [ "$(node_value '.running_jobs // 0')" -gt 0 ]; }
      before_switch() { if connected; then was_connected=1; fi; }
      # A switch leaves user services alone.
      switched() {
        if ! cmp -s "$1/$unit" "$2/$unit"; then
          systemctl --user --machine="$user@" daemon-reload
          systemctl --user --machine="$user@" restart galactus-node.service
        fi
      }
      well() { [ "$was_connected" = 0 ] || connected; }
      may_restart() { :; }
    '';
  };

  # GPU jobs: Mesa's drivers for the render nodes jobs are given.
  hardware.graphics.enable = lib.mkDefault true;
}
