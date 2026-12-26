# services.galactus-node: the helper that lends this machine's compute to a
# Galactus control plane (R7). Linux only; on macOS and other distributions
# use `nix run github:megakuul/galactus#galactus-node` (docs/deploy.md).
#
# The helper runs jobs in rootless podman containers with live cgroup v2
# limits. Rootless podman only gets working cpu/memory limits when it runs
# inside the user's systemd manager (user@UID.service), whose cgroup is
# delegated to the user. A system service with User= is not, so the helper
# runs as a *user* service of the chosen account, started at boot through
# lingering.
{
  config,
  lib,
  options,
  pkgs,
  ...
}:

let
  inherit (lib)
    mkOption
    mkEnableOption
    mkIf
    mkDefault
    types
    ;

  cfg = config.services.galactus-node;
  dedicated = cfg.user == null;
  userName = if dedicated then cfg.dedicatedUser.name else cfg.user;
  homeDir = if dedicated then cfg.dedicatedUser.home else config.users.users.${userName}.home;
in
{
  imports = [ ./node-update.nix ];

  options.services.galactus-node = {
    enable = mkEnableOption "the Galactus node helper";

    package = mkOption {
      type = types.package;
      description = "The galactus-node package.";
    };

    user = mkOption {
      type = types.nullOr types.str;
      default = null;
      example = "alice";
      description = ''
        Existing account the helper runs as, normally the machine's real user
        (jobs then see that user's caches and GPU session). null creates and
        uses a dedicated account instead
        ({option}`services.galactus-node.dedicatedUser`).
      '';
    };

    dedicatedUser = {
      name = mkOption {
        type = types.str;
        default = "galactus-node";
        description = "Name of the dedicated account used when `user` is null.";
      };
      home = mkOption {
        type = types.str;
        default = "/var/lib/galactus-node";
        description = ''
          Home of the dedicated account. Enrolment state (client certificate,
          key, pinned CA) and build caches live under it, so it persists.
        '';
      };
    };

    extraArgs = mkOption {
      type = types.listOf types.str;
      default = [ ];
      example = [
        "--mode"
        "native"
      ];
      description = "Extra arguments for `galactus-node run` (see `galactus-node run -h`).";
    };

    environment = mkOption {
      type = types.attrsOf types.str;
      default = { };
      description = "Extra environment variables for the helper.";
    };

    extraPackages = mkOption {
      type = types.listOf types.package;
      default = [ ];
      example = lib.literalExpression "[ pkgs.vulkan-tools pkgs.pciutils ]";
      description = ''
        Extra packages on the helper's PATH (for instance tools its
        capability probe can use).
      '';
    };

    windowsVm = {
      enable = mkEnableOption ''
        (experimental, optional) the runtime for a Windows VM split off from
        this node (R7.6, x86_64 only): QEMU/KVM, UEFI firmware with secure
        boot keys, swtpm and the virtio drivers on the helper's PATH and
        environment, and /dev/kvm access. The Windows ISO is supplied by the
        owner. Not covered by the VM tests; expect rough edges'';
      package = mkOption {
        type = types.package;
        default = pkgs.callPackage ./winvm.nix { };
        defaultText = lib.literalExpression "pkgs.callPackage ./nix/winvm.nix { }";
        description = "The Windows VM runtime (nix/winvm.nix).";
      };
    };

    nixDaemon = {
      cores = mkOption {
        type = types.nullOr types.ints.positive;
        default = null;
        example = 8;
        description = ''
          Hard limit, in cores, for everything the nix daemon builds. Builds
          that jobs start run in the daemon and not in the job, so the limits
          set in the console do not reach them; the helper only tells nix how
          many cores to use. This limit also slows your own builds. null: none.
        '';
      };
      memory = mkOption {
        type = types.nullOr types.str;
        default = "90%";
        example = "8G";
        description = ''
          Hard memory limit (systemd's MemoryMax) for the same builds, as a size
          or a share of the machine's memory. The default leaves the system
          enough to go on when a build takes all it can get. null: none.
        '';
      };
      allowVMs = mkOption {
        type = types.bool;
        default = false;
        description = ''
          Let nix builds on this machine start virtual machines (KVM), as
          NixOS tests do. Off by default, because they take cores and memory
          that no limit of the console holds. Applies to your own builds too.
        '';
      };
    };

    allowScreenshots = mkOption {
      type = types.bool;
      default = false;
      description = ''
        Pass `--allow-screenshots` to `galactus-node run`: the control
        plane, and through it any agent session that targets this node, may
        capture this machine's real screen. Leave it off on a machine
        someone works at; turn it on for dedicated test machines (GUI tests,
        R9.3).
      '';
    };

    liveScreen = mkOption {
      type = types.nullOr (
        types.enum [
          "off"
          "view"
          "control"
        ]
      );
      default = null;
      description = ''
        What the people who manage this node in the console may do with its
        real screen, live: `view` it, or `control` it (pointer and keyboard)
        too. Null leaves what `galactus-node config --live-screen` stored,
        which is `off` at first. Displays made for a job are not covered: they
        show only what that job draws.
      '';
    };

    keepAwake = mkOption {
      type = types.bool;
      default = false;
      description = ''
        Never let this machine sleep: not when idle, not when its lid is
        closed. A node that sleeps is offline.
      '';
    };

    tray = mkOption {
      type = types.bool;
      default = cfg.user != null;
      defaultText = lib.literalExpression "config.services.galactus-node.user != null";
      description = ''
        Show the node in the notification area of `user`'s desktop: whether it
        is connected and how many jobs run.
      '';
    };

    enrolment = {
      url = mkOption {
        type = types.nullOr types.str;
        default = null;
        example = "https://galactus.example.org:8421";
        description = ''
          Node URL of the control plane to enrol with at boot, with the
          one-time token in `tokenFile`. null: enrol by hand
          (`galactus-node enrol`). An enrolment that exists is never replaced.
        '';
      };
      tokenFile = mkOption {
        type = types.str;
        default = "/var/lib/galactus-node-enrolment/token";
        description = "File with the one-time token. It is deleted once it is used.";
      };
      name = mkOption {
        type = types.str;
        default = config.networking.hostName;
        defaultText = lib.literalExpression "config.networking.hostName";
        description = "Name of the node.";
      };
    };

    gpu = mkOption {
      type = types.bool;
      default = true;
      description = ''
        Add the account to the video and render groups so jobs can use the
        GPU render nodes (/dev/dri/renderD*) shared with the host (R7.4).
      '';
    };
  };

  config = mkIf cfg.enable {
    assertions = [
      {
        assertion = dedicated || config.users.users ? ${cfg.user};
        message = "services.galactus-node.user = \"${toString cfg.user}\" is not a user defined in users.users.";
      }
    ];

    users.users.${userName} = lib.mkMerge [
      (mkIf dedicated {
        isSystemUser = true;
        group = userName;
        home = homeDir;
        createHome = true;
        # podman's user-mode tooling and `machinectl shell` want a real shell.
        shell = pkgs.bashInteractive;
        description = "Galactus node helper";
      })
      {
        # Rootless podman: subordinate uid/gid ranges for the containers'
        # user namespaces (/etc/subuid, /etc/subgid).
        autoSubUidGidRange = mkDefault true;
        # Start the user's systemd manager, and with it the helper, at boot
        # without anyone logging in, and keep it after logout.
        linger = true;
        extraGroups =
          lib.optionals cfg.gpu [
            "video"
            "render"
          ]
          ++ lib.optional cfg.windowsVm.enable "kvm";
      }
    ];
    users.groups = mkIf dedicated { ${userName} = { }; };

    virtualisation.podman.enable = true;
    virtualisation.containers.enable = true;

    # The user manager's cgroup gets only memory and pids by default in some
    # systemd versions; cpu (cpu.max for core limits), cpuset and io must be
    # delegated too, or podman --cpus and live updates fail.
    systemd.services."user@".serviceConfig.Delegate = "cpu cpuset io memory pids";

    # Jobs build each project's toolchain from its flake (R8.1).
    nix.settings.experimental-features = [
      "nix-command"
      "flakes"
    ];

    # NixOS sets its default (which includes kvm and nixos-test) at normal
    # priority, so a plain definition would only add to it.
    nix.settings.system-features = mkIf (!cfg.nixDaemon.allowVMs) (
      lib.mkOverride 90 (
        lib.subtractLists [
          "kvm"
          "nixos-test"
        ] (options.nix.settings.type.getSubOptions [ ]).system-features.default
      )
    );
    systemd.services.nix-daemon.serviceConfig =
      lib.optionalAttrs (cfg.nixDaemon.cores != null) {
        CPUQuota = "${toString (cfg.nixDaemon.cores * 100)}%";
      }
      // lib.optionalAttrs (cfg.nixDaemon.memory != null) {
        MemoryMax = lib.mkDefault cfg.nixDaemon.memory;
        # A build that needs too much dies, not the daemon.
        OOMPolicy = lib.mkDefault "continue";
      };

    services.logind.settings.Login = mkIf cfg.keepAwake {
      HandleLidSwitch = "ignore";
      HandleLidSwitchExternalPower = "ignore";
      HandleLidSwitchDocked = "ignore";
      IdleAction = "ignore";
    };
    systemd.targets = mkIf cfg.keepAwake (
      lib.genAttrs [ "sleep" "suspend" "hibernate" "hybrid-sleep" "suspend-then-hibernate" ] (_: {
        enable = false;
      })
    );

    # The helper asks logind not to sleep (`galactus-node config --keep-awake`).
    # logind grants that to who is logged in; the helper starts at boot, when
    # nobody is, and a laptop with a closed lid would be asleep again before.
    security.polkit.extraConfig = ''
      polkit.addRule(function(action, subject) {
        if (subject.user == "${userName}" && [
          "org.freedesktop.login1.inhibit-handle-lid-switch",
          "org.freedesktop.login1.inhibit-block-sleep",
          "org.freedesktop.login1.inhibit-block-idle"
        ].indexOf(action.id) >= 0) {
          return polkit.Result.YES;
        }
      });
    '';

    environment.etc."xdg/autostart/galactus-node-tray.desktop" = mkIf cfg.tray {
      # Ends at once for users who have no node.
      text = ''
        [Desktop Entry]
        Type=Application
        Name=Galactus node
        Comment=Shows whether this machine is connected to Galactus
        Exec=${lib.getExe cfg.package} tray --autostart
        NoDisplay=true
      '';
    };

    systemd.services.galactus-node-enrol = mkIf (cfg.enrolment.url != null) {
      description = "Enrol this machine as a Galactus node";
      wantedBy = [ "multi-user.target" ];
      after = [ "network-online.target" ];
      wants = [ "network-online.target" ];
      unitConfig.ConditionPathExists = cfg.enrolment.tokenFile;
      startLimitIntervalSec = 0;
      serviceConfig = {
        Type = "oneshot";
        User = userName;
        LoadCredential = "token:${cfg.enrolment.tokenFile}";
        ExecStart = pkgs.writeShellScript "galactus-node-enrol" ''
          test -e "$HOME/.local/state/galactus-node/node.json" || exec ${lib.getExe cfg.package} enrol \
            --url ${lib.escapeShellArg cfg.enrolment.url} --name ${lib.escapeShellArg cfg.enrolment.name} \
            --require-isolation --token "$(cat "$CREDENTIALS_DIRECTORY/token")"
        '';
        # The user service looks for the enrolment every 15 seconds.
        ExecStartPost = "+${pkgs.coreutils}/bin/rm -f ${lib.escapeShellArg cfg.enrolment.tokenFile}";
        Restart = "on-failure";
        RestartSec = 30;
      };
    };

    systemd.user.services.galactus-node = {
      description = "Galactus node helper";
      wantedBy = [ "default.target" ];
      # This unit is defined for every user; only run it for ours.
      unitConfig.ConditionUser = userName;

      # /run/wrappers/bin first: rootless podman needs the setuid
      # newuidmap/newgidmap wrappers.
      path = [
        "/run/wrappers"
        cfg.package
        config.virtualisation.podman.package
        config.nix.package
        pkgs.git
        pkgs.coreutils
        pkgs.bash
        pkgs.util-linux
        pkgs.pciutils
      ]
      # systemd-run/systemctl for the VM units must match the running systemd.
      ++ lib.optionals cfg.windowsVm.enable (cfg.windowsVm.package.tools ++ [ config.systemd.package ])
      ++ cfg.extraPackages;

      environment = lib.optionalAttrs cfg.windowsVm.enable cfg.windowsVm.package.env // cfg.environment;

      serviceConfig = {
        ExecStart = lib.escapeShellArgs (
          [
            (lib.getExe cfg.package)
            "run"
          ]
          ++ lib.optional cfg.allowScreenshots "--allow-screenshots"
          ++ lib.optional (cfg.liveScreen != null) "--live-screen=${cfg.liveScreen}"
          ++ cfg.extraArgs
        );
        # Before enrolment (`galactus-node enrol --url ... --token ...`, once,
        # as this user) the helper has no certificate and exits; retry
        # slowly instead of hitting the start limit, so enrolling later is
        # enough without touching the service.
        Restart = "always";
        RestartSec = 15;
        # The network may not be up when the user manager starts at boot
        # (user units cannot wait for network-online.target); the helper
        # reconnects by itself and Restart= covers early exits.
        KillMode = "mixed";
      };
      # Hardening is intentionally minimal: on Linux nodes isolation comes
      # from rootless containers, and the helper must start podman, run nix,
      # and read hardware information for the capability report (R7.2).
    };
  };
}
