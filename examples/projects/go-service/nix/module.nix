# services.go-service: runs the notes API as a hardened systemd service with
# its database under /var/lib/go-service.
{
  config,
  lib,
  pkgs,
  ...
}:

let
  cfg = config.services.go-service;
in
{
  options.services.go-service = {
    enable = lib.mkEnableOption "the go-service notes API";
    package = lib.mkOption {
      type = lib.types.package;
      description = "The go-service package.";
    };
    address = lib.mkOption {
      type = lib.types.str;
      default = "127.0.0.1";
      description = "Address to listen on.";
    };
    port = lib.mkOption {
      type = lib.types.port;
      default = 8080;
    };
    openFirewall = lib.mkOption {
      type = lib.types.bool;
      default = false;
    };
  };

  config = lib.mkIf cfg.enable {
    # A fixed user, not DynamicUser: the backup's dump and restore commands
    # in galactus.json run as this user with runuser, also while the service
    # is stopped, and the state stays at /var/lib/go-service (DynamicUser
    # would move it to /var/lib/private).
    users.users.go-service = {
      isSystemUser = true;
      group = "go-service";
    };
    users.groups.go-service = { };

    # galactus.json uses sqlite3 (dump, restore) and curl (health check).
    environment.systemPackages = [
      pkgs.sqlite
      pkgs.curl
    ];

    networking.firewall.allowedTCPPorts = lib.mkIf cfg.openFirewall [ cfg.port ];

    systemd.services.go-service = {
      description = "go-service notes API";
      wantedBy = [ "multi-user.target" ];
      after = [ "network.target" ];
      serviceConfig = {
        ExecStart = "${lib.getExe cfg.package} -addr ${cfg.address}:${toString cfg.port} -db /var/lib/go-service/notes.sqlite";
        User = "go-service";
        Group = "go-service";
        StateDirectory = "go-service";
        StateDirectoryMode = "0700";
        Restart = "on-failure";
        RestartSec = 2;

        # Hardening: the service needs its state directory and the network,
        # nothing else.
        UMask = "0077";
        NoNewPrivileges = true;
        CapabilityBoundingSet = "";
        AmbientCapabilities = "";
        ProtectSystem = "strict";
        ProtectHome = true;
        PrivateTmp = true;
        PrivateDevices = true;
        PrivateUsers = true;
        ProtectHostname = true;
        ProtectClock = true;
        ProtectKernelTunables = true;
        ProtectKernelModules = true;
        ProtectKernelLogs = true;
        ProtectControlGroups = true;
        ProtectProc = "invisible";
        ProcSubset = "pid";
        RestrictAddressFamilies = [
          "AF_INET"
          "AF_INET6"
          "AF_UNIX"
        ];
        RestrictNamespaces = true;
        RestrictRealtime = true;
        RestrictSUIDSGID = true;
        LockPersonality = true;
        MemoryDenyWriteExecute = true;
        RemoveIPC = true;
        SystemCallArchitectures = "native";
        SystemCallFilter = [
          "@system-service"
          "~@privileged"
          "~@resources"
        ];
      };
    };
  };
}
