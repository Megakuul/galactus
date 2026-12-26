# What makes a NixOS server a machine of a cluster (docs/cluster.md): the
# private network between the machines, the reverse proxy, and what Galactus
# needs to deploy and back up over SSH.
#
# Nothing here says which services run. The control plane writes that to
# /var/lib/galactus-cluster (addresses, peers, Caddyfile) and
# /etc/systemd/system.control (one unit per service); both units below wait
# until it has.
{
  config,
  lib,
  pkgs,
  ...
}:

let
  cfg = config.services.galactus-cluster-machine;
  # The names and numbers below are those of internal/deploy/cluster*.go.
  base = "/var/lib/galactus-cluster";
  interface = "galactus0";
  netPort = 51871;
  caddy = lib.getExe cfg.caddyPackage;
  # Sources and the scheduled backups, written by the control plane.
  deployDir = "/var/lib/galactus-deploy";
in
{
  imports = [ ./machine-update.nix ];

  options.services.galactus-cluster-machine = {
    enable = lib.mkEnableOption "being a machine of a Galactus cluster";

    authorizedKeys = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      description = "Public keys of the control plane, which logs in as root.";
    };

    caddyPackage = lib.mkPackageOption pkgs "caddy" { };

    proxyGlobalConfig = lib.mkOption {
      type = lib.types.str;
      default = "";
      example = "email admin@example.org";
      description = "One more line for the global options of the reverse proxy's Caddyfile.";
    };
  };

  config = lib.mkIf cfg.enable {
    assertions = [
      {
        assertion = config.nix.enable;
        message = "services.galactus-cluster-machine needs nix.enable: services are built on the machine.";
      }
    ];

    services.openssh.enable = lib.mkDefault true;
    users.users.root.openssh.authorizedKeys.keys = cfg.authorizedKeys;

    environment.etc."galactus-cluster-machine".text = "1\n";
    environment.systemPackages = [
      pkgs.curl
      pkgs.restic # run by Galactus for every backup and restore
      pkgs.wireguard-tools
    ];

    networking.firewall = {
      allowedTCPPorts = [
        80
        443
      ];
      allowedUDPPorts = [
        443 # HTTP/3
        netPort
      ];
      # Services listen on the private address; only the other machines reach
      # them, through the tunnel.
      interfaces.${interface}.allowedTCPPortRanges = [
        {
          from = 20000;
          to = 29999;
        }
      ];
    };

    # Off unless it is a machine that is nothing else (cluster-machine.nix).
    # An update is a switch of the base system and leaves the services running;
    # only the network and the proxy blink when they changed themselves. So it
    # happens at night, and not on all servers at the same time.
    galactus.machine.autoUpdate = {
      interval = lib.mkDefault "*-*-* 01..05:00:00";
      randomDelay = lib.mkDefault "50min";
      # The owner chose this (D125). Nothing takes a kernel back that does not
      # start, so only one machine finds out: see may_restart.
      reboot = lib.mkDefault true;
      # Back before the control plane takes the machine for dead and moves its
      # services, which is after three minutes.
      healthSeconds = lib.mkDefault 120;
      # An update waits for deployments, builds and backups. Afterwards
      # everything that ran has to run, SSH has to answer, and a control plane
      # that looked at the machine (internal/deploy, clusterSync) has to come
      # by again: nobody else could repair it.
      checks = ''
        seen=${base}/seen
        ssh_port=${toString (lib.head config.services.openssh.ports)}
        work="a deployment, a build or a backup is"
        ran=() had_ssh=0 was_seen=0
        busy() {
          case "$(systemctl show -P ActiveState galactus-backup.service)" in activating | active) return 0 ;; esac
          pgrep -u root -x 'nix|nix-build|nix-store|restic' >/dev/null && return 0
          # Of root's processes only: a service may call its own what it likes.
          [ -n "$(pgrep -u root . | sed 's|.*|/proc/&/environ|' | xargs -r grep -lzs '^GALACTUS_DEPLOYMENT=')" ]
        }
        ssh_answers() { [ -n "$(ssh-keyscan -T 5 -p "$ssh_port" 127.0.0.1 2>/dev/null)" ]; }
        before_switch() {
          mapfile -t ran < <(systemctl list-units --plain --no-legend --state=active 'galactus-app-*.service' \
            galactus-cluster-net.service galactus-cluster-proxy.service | cut -d ' ' -f 1)
          if ssh_answers; then had_ssh=1; fi
          if [ -n "$(find "$seen" -mmin -3 2>/dev/null)" ]; then was_seen=1; fi
        }
        switched() { touch "$state/switched"; }
        well() {
          local u
          for u in "''${ran[@]}"; do
            systemctl -q is-active "$u" && continue
            # The control plane may have moved it away meanwhile.
            [[ $u == galactus-app-* && "$(systemctl show -P LoadState "$u")" = not-found ]] || { why="$u does not run"; return 1; }
          done
          [ "$had_ssh" = 0 ] || ssh_answers || { why="SSH does not answer"; return 1; }
          [ "$was_seen" = 0 ] || [ "$seen" -nt "$state/switched" ] || { why="Galactus does not reach the server"; return 1; }
        }
        # All other machines of the cluster have to be there.
        may_restart() {
          local a others
          mapfile -t others < <(sed -n 's|^AllowedIPs = \(.*\)/32$|\1|p' ${base}/peers.conf 2>/dev/null)
          for a in "''${others[@]}"; do
            ping -q -c 3 -W 3 "$a" >/dev/null || { echo "$a, another server of the cluster, does not answer"; return 1; }
          done
        }
      '';
    };

    # A run that was missed waits for the next night: it may end in a restart.
    systemd.timers.galactus-machine-update = lib.mkIf config.galactus.machine.autoUpdate.enable {
      timerConfig.Persistent = false;
    };

    systemd.tmpfiles.rules = [
      "d ${base} 0755 root root -"
      "d ${deployDir} 0700 root root -"
      "d ${deployDir}/projects 0700 root root -"
      "d /var/cache/galactus-deploy 0700 root root -"
    ];

    # The script and the repository's credentials (backup.env, root only) of
    # each service with data are delivered over SSH after a deployment, and so
    # is the schedule, as a drop-in of the timer.
    systemd.services.galactus-backup = {
      description = "Galactus: scheduled backup of deployed services";
      # Backups must reach the repository; a failed attempt is retried at the
      # next timer run, not in a loop.
      after = [ "network-online.target" ];
      wants = [ "network-online.target" ];
      path = [
        pkgs.restic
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
      # Each script records its own result in backup.last_success or
      # backup.last_error, which Galactus reads.
      script = ''
        rc=0
        shopt -s nullglob
        for script in ${deployDir}/projects/*/backup.sh; do
          echo "running $script"
          bash "$script" scheduled || rc=1
        done
        exit "$rc"
      '';
    };

    systemd.timers.galactus-backup = {
      description = "Galactus: scheduled backup of deployed services";
      wantedBy = [ "timers.target" ];
      timerConfig = {
        OnCalendar = "daily"; # until the control plane delivered its own
        # Catch up after downtime instead of skipping a day.
        Persistent = true;
        RandomizedDelaySec = "5m";
      };
    };

    # Restarting this changes the peers in place: tunnels that stay keep
    # their connections.
    systemd.services.galactus-cluster-net = {
      description = "Galactus: private network of the cluster";
      wantedBy = [ "multi-user.target" ];
      wants = [ "network-online.target" ];
      after = [ "network-online.target" ];
      unitConfig = {
        ConditionPathExists = "${base}/net.env";
        StartLimitIntervalSec = 0;
      };
      path = [
        pkgs.iproute2
        pkgs.wireguard-tools
      ];
      serviceConfig = {
        Type = "oneshot";
        RemainAfterExit = true;
        EnvironmentFile = "${base}/net.env"; # ADDRESS=10.87.0.x/24
        # A peer given by name cannot be resolved while DNS is away.
        Restart = "on-failure";
        RestartSec = 10;
      };
      script = ''
        ip link show ${interface} >/dev/null 2>&1 || ip link add ${interface} type wireguard
        case "$(ip -o -4 addr show dev ${interface})" in
          *" $ADDRESS "*) ;;
          *)
            ip addr flush dev ${interface}
            ip addr add "$ADDRESS" dev ${interface}
            ;;
        esac
        ip link set ${interface} up mtu 1420
        # peers.conf starts with its [Interface] section. The key goes in
        # with the rest: left out, syncconf would clear it.
        {
          echo "[Interface]"
          echo "PrivateKey = $(cat ${base}/net.key)"
          tail -n +2 ${base}/peers.conf
        } | wg syncconf ${interface} /dev/stdin
      '';
    };

    systemd.services.galactus-cluster-proxy = {
      description = "Galactus: reverse proxy of the cluster";
      wantedBy = [ "multi-user.target" ];
      wants = [ "network-online.target" ];
      after = [
        "network-online.target"
        "galactus-cluster-net.service"
      ];
      unitConfig = {
        ConditionPathExists = "${base}/Caddyfile";
        StartLimitIntervalSec = 0;
      };
      environment = {
        XDG_DATA_HOME = "/var/lib/galactus-cluster-proxy";
        XDG_CONFIG_HOME = "/var/lib/galactus-cluster-proxy";
        GALACTUS_PROXY_GLOBAL = cfg.proxyGlobalConfig;
      };
      serviceConfig = {
        Type = "notify";
        ExecStart = "${caddy} run --adapter caddyfile --config ${base}/Caddyfile";
        ExecReload = "${caddy} reload --adapter caddyfile --config ${base}/Caddyfile --address unix//run/galactus-cluster-proxy/admin.sock";
        Restart = "always";
        RestartSec = 5;
        TimeoutStopSec = 10;
        DynamicUser = true;
        StateDirectory = "galactus-cluster-proxy";
        StateDirectoryMode = "0700";
        RuntimeDirectory = "galactus-cluster-proxy";
        RuntimeDirectoryMode = "0700";
        AmbientCapabilities = [ "CAP_NET_BIND_SERVICE" ];
        CapabilityBoundingSet = [ "CAP_NET_BIND_SERVICE" ];
        LimitNOFILE = 1048576;
        PrivateDevices = true;
        ProtectHome = true;
        ProtectKernelModules = true;
        ProtectKernelTunables = true;
        ProtectControlGroups = true;
      };
    };
  };
}
