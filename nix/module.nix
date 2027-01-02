# services.galactus: the control plane (galactusd) on NixOS.
#
# The flake wraps this module and sets the package defaults (see flake.nix),
# so it can also be imported on its own with `package` set explicitly.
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
    mkMerge
    mkDefault
    types
    literalExpression
    ;

  cfg = config.services.galactus;
  json = pkgs.formats.json { };

  # Secrets are given as strings, never as Nix paths: a Nix path would be
  # copied into the world-readable store.
  secretPath = types.nullOr (
    types.strMatching "/.+"
    // {
      description = "absolute path to a file (not a Nix path literal)";
    }
  );

  # "3G" -> bytes; config.Sandbox.MemoryMax wants bytes.
  toBytes =
    v:
    if builtins.isInt v then
      v
    else
      let
        m = builtins.match "([0-9]+)([KMGT]?)" v;
        n = lib.toInt (builtins.elemAt m 0);
        unit = builtins.elemAt m 1;
        mult = {
          "" = 1;
          K = 1024;
          M = 1024 * 1024;
          G = 1024 * 1024 * 1024;
          T = 1024 * 1024 * 1024 * 1024;
        };
      in
      n * mult.${unit};

  listen = "${cfg.listenAddress}:${toString cfg.port}";

  nullStr = v: if v == null then "" else v;

  previewsEnabled = cfg.previewDomain != null;
  # toString: the name is computed even when previews are off.
  previewSite = "*.${toString cfg.previewDomain}";

  # Caddy's admin API, see the Caddy section below.
  caddyAdminSocket = "/run/caddy/admin.sock";

  # What galactusd, and through GALACTUS_SANDBOX_PATH every session sandbox,
  # finds on PATH. All of it is in /nix/store, which sandboxes see read-only.
  sandboxPackages = [
    cfg.cliPackage
  ]
  ++ (with pkgs; [
    git
    coreutils
    gnused
    gnugrep
    findutils
    ripgrep
    curl
    jq
    bash
    openssh
    restic
  ])
  ++ [ config.nix.package ]
  ++ lib.attrValues cfg.agents
  ++ cfg.agentPackages
  ++ cfg.extraPackages;

  # galactusd only: bubblewrap itself and the user-mode network stacks for
  # the experimental egress allowlist.
  servicePackages = [
    cfg.package
    pkgs.bubblewrap
    pkgs.passt # pasta
    pkgs.slirp4netns
    # The guard reads PDF files and archives with them, in a sandbox.
    pkgs.poppler-utils
    pkgs.libarchive
  ]
  ++ lib.optional (cfg.machineInstaller != null) cfg.machineInstaller
  ++ lib.optional (cfg.clusterInstaller != null) cfg.clusterInstaller
  ++ sandboxPackages;

  # Reverse proxy settings shared by the UI site and the preview sites.
  # Caddy has no read/idle timeout on proxied streams by default, so SSE and
  # WebSockets stay open indefinitely, and request bodies are streamed, not
  # buffered. It passes the Host header on as the client sent it, which is
  # how galactusd tells the UI from a preview.
  caddyProxy = ''
    reverse_proxy ${listen} {
      # Flush every write immediately: Server-Sent Events (/api/v1/events)
      # and streamed responses must not be buffered.
      flush_interval -1
      # While galactusd restarts nobody listens: requests wait for the next
      # one instead of failing. Caddy sends one again only when it did not
      # get through, or when it merely reads.
      lb_try_duration 60s
      lb_try_interval 250ms
      # WebSockets (terminal attach, previews) are long-lived; on a config
      # reload keep them open for a while instead of cutting them.
      stream_close_delay 1h
    }
  '';

  nginxProxy = {
    proxyPass = "http://${listen}";
    # Upgrade/Connection headers and HTTP/1.1 for WebSockets.
    proxyWebsockets = true;
    # Host $host, and X-Forwarded-For with the client address appended last.
    recommendedProxySettings = true;
    extraConfig = ''
      # Server-Sent Events and streamed responses: no buffering, no cache.
      proxy_buffering off;
      proxy_cache off;
      proxy_request_buffering off;
      # Long-lived SSE and WebSocket connections.
      proxy_read_timeout 1d;
      proxy_send_timeout 1d;
      # galactusd limits each route itself; an imported project may be this
      # large.
      client_max_body_size 8g;
    '';
  };

  # name is parent or a subdomain of it.
  within = name: parent: name == parent || lib.hasSuffix ".${parent}" name;

  # The state backup does not copy the database file under a running
  # service; an online SQLite backup of it is written here and backed up.
  stateDump = "/var/backup/galactus-state";

  # Where further disks are mounted. Not below dataDir: that belongs to the
  # service, which could then make root mount them somewhere else.
  disksDir = "/var/lib/galactus-disks";

  takeDisks = pkgs.writeShellApplication {
    name = "galactus-disks";
    runtimeInputs = with pkgs; [
      coreutils
      cloud-utils.guest # growpart
      diffutils
      e2fsprogs
      findutils
      gnugrep
      gnused
      jq
      config.systemd.package
      util-linux
      xfsprogs
    ];
    text = builtins.readFile ./disks.sh;
  };

  # The repository for the backups of services in clusters (config.Backup).
  backupOptions = {
    repository = mkOption {
      type = types.nullOr types.str;
      default = null;
      example = "s3:https://s3.example.org/galactus-production";
      description = ''
        restic repository for the backups of persistent services in all
        clusters (R10.6). restic runs on the servers and writes there
        directly, so they must reach it. null: no backups.

        Root on every server that runs a persistent service can read this
        repository's password and credentials (docs/cluster.md). Use
        append-only credentials where the storage offers them, and never
        share the repository with
        {option}`services.galactus.stateBackup`.
      '';
    };
    passwordFile = mkOption {
      type = secretPath;
      default = null;
      example = "/var/lib/secrets/galactus/backup-production-password";
      description = "File with the repository's encryption password, readable by the galactus user.";
    };
    envFile = mkOption {
      type = secretPath;
      default = null;
      example = "/var/lib/secrets/galactus/backup-production-env";
      description = ''
        File with `KEY=VALUE` lines of storage credentials for restic
        (`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, ...), readable by the
        galactus user. galactusd hands them to the servers of the clusters.
      '';
    };
    schedule = mkOption {
      type = types.str;
      default = "daily";
      example = "*-*-* 03:00:00";
      description = "systemd OnCalendar expression of the scheduled backups.";
    };
  };

  # The root service that makes the backup of the state set up in the console
  # (internal/backup): its own directory, and what it is told.
  stateBackupDir = "/var/lib/galactus-backup";
  stateBackupUnit = "restic-backups-galactus-state.service";
  stateBackupOptions = json.generate "galactus-state-backup.json" {
    data_dir = cfg.dataDir;
    dir = stateBackupDir;
    paths = lib.optional cfg.storage.useAllDisks disksDir;
    exclude = cfg.stateBackup.exclude;
    prune_opts = cfg.stateBackup.pruneOpts;
    job =
      if cfg.stateBackup.enable then
        {
          unit = stateBackupUnit;
          repository = nullStr cfg.stateBackup.repository;
          password_file = nullStr cfg.stateBackup.passwordFile;
          env_file = nullStr cfg.stateBackup.environmentFile;
          inherit (cfg.stateBackup) schedule;
        }
      else
        null;
  };
  stateBackupPackages = [
    config.systemd.package
    pkgs.bash
    pkgs.coreutils
    pkgs.openssh
    pkgs.restic
    pkgs.sqlite
  ];
  # restic with the settings of that backup, to look and to restore.
  stateRestic = pkgs.writeShellScriptBin "galactus-state-restic" ''
    export PATH=${lib.makeBinPath stateBackupPackages}:$PATH
    exec ${lib.getExe cfg.package} state-backup ${stateBackupOptions} restic "$@"
  '';

  # For an owner who cannot log in any more (docs/USER-GUIDE.md): galactusd with
  # the configuration of the service. Root or the service's user.
  ownerCommand = pkgs.writeShellScriptBin "galactus-owner" ''
    case "''${1-}" in
      passkey-link) exec env GALACTUS_CONFIG=${cfg.configFile} ${lib.getExe cfg.package} -passkey-link "''${2-}" ;;
      project) exec env GALACTUS_CONFIG=${cfg.configFile} ${lib.getExe cfg.package} -project-owner "''${2-}" ;;
    esac
    echo "usage: galactus-owner passkey-link USER | galactus-owner project PROJECT=USER" >&2
    exit 2
  '';

  backupJSON = b: {
    repository = nullStr b.repository;
    password_file = nullStr b.passwordFile;
    env_file = nullStr b.envFile;
    inherit (b) schedule;
  };

  # An access log in Caddy's own rotation: 5 old files of 20 MB, for 30 days.
  # Without limits of its own Caddy keeps 1 GB of each for 90 days.
  caddyLog = name: ''
    output file ${config.services.caddy.logDir}/access-${name}.log {
      roll_size 20MiB
      roll_keep 5
      roll_keep_for 720h
    }
  '';

  # What of the system is cleaned by itself (core.CleanLimit), for the console:
  # read from the configuration, because the owner's can differ from ours.
  systemLimits =
    let
      # "1month" -> "1 month", "500M" -> "500 MB"
      human =
        v:
        let
          size = builtins.match "([0-9]+)([KMGT])" (toString v);
          time = builtins.match "([0-9]+) ?([a-z]+)" (toString v);
        in
        if size != null then
          "${builtins.elemAt size 0} ${builtins.elemAt size 1}B"
        else if time != null then
          "${builtins.elemAt time 0} ${builtins.elemAt time 1}"
        else
          toString v;
      journal = config.services.journald.settings.Journal or { };
      limit = name: limit: { inherit name limit; };
      # The owner's weekly nix.gc may also delete versions by age.
      age = builtins.match ".*--delete-older-than ([0-9]+)d.*" (toString config.nix.gc.options);
      versions =
        "the newest 5 stay, to go back to"
        + lib.optionalString (
          config.nix.gc.automatic && age != null
        ) ", for up to ${builtins.elemAt age 0} days";
    in
    [
      (limit "The system's log" (
        lib.concatStringsSep ", and " (
          lib.optional (journal ? MaxRetentionSec) "after ${human journal.MaxRetentionSec}"
          ++ [
            (
              if journal ? SystemMaxUse then
                "the oldest above ${human journal.SystemMaxUse}"
              else
                "the oldest above a tenth of the disk, 4 GB at most"
            )
          ]
        )
      ))
    ]
    ++ lib.optional (cfg.reverseProxy == "caddy") (
      limit "Access logs of the web server" "after 30 days, and the oldest above 120 MB for each site"
    )
    ++ lib.optional (cfg.reverseProxy == "nginx") (
      limit "Access logs of the web server" "after 26 weeks, or 26 files of 100 MB"
    )
    ++ [
      (limit "Logs of Nix builds" "after 30 days")
      (limit "Temporary files, and what interrupted builds left" "after 7 to 30 days")
      (limit "Memory images of crashed programs" "after 14 days")
    ]
    ++ lib.optionals (cfg.selfUpdate.enable or false) [
      (limit "Earlier versions of this server" versions)
      (limit "What updates downloaded" "above 2 GB")
    ];

  # Mirrors internal/config/config.go (Config). Keep field names in sync.
  generated = {
    data_dir = cfg.dataDir;
    disks_dir = lib.optionalString cfg.storage.useAllDisks disksDir;
    inherit listen;
    node_listen = ":${toString cfg.nodePort}";
    public_url = cfg.publicUrl;
    node_url = cfg.nodeUrl;
    github_token_file = nullStr cfg.github.tokenFile;
    github_owner = cfg.github.owner;
    github_api_url = nullStr cfg.github.apiUrl;
    github_git_url = nullStr cfg.github.gitUrl;
    preview_domain = nullStr cfg.previewDomain;
    trust_proxy = cfg.trustProxy;
    git_name = cfg.git.name;
    git_email = cfg.git.email;
    global_config_repo = lib.optionalString (cfg.globalConfigRepo != null) cfg.globalConfigRepo;
    discord = {
      token_file = lib.optionalString (cfg.discord.tokenFile != null) cfg.discord.tokenFile;
      guild_id = cfg.discord.guildId;
      user_id = cfg.discord.userId;
    };
    agents = lib.mapAttrs (_: lib.getExe) cfg.agents;
    galactus_bin = lib.getExe cfg.cliPackage;
    install_unit = installsMachines;
    system_limits = systemLimits;
    cluster_agents = cfg.clusterAgents;
    sandbox = {
      disabled = !cfg.sandbox.enable;
      extra_ro_paths = cfg.sandbox.extraReadOnlyPaths;
    }
    # galactusd works out what is not named here for the machine it runs on.
    // lib.optionalAttrs (cfg.sandbox.cpuQuota != "auto") { cpu_quota = cfg.sandbox.cpuQuota; }
    // lib.optionalAttrs (cfg.sandbox.memoryMax != "auto") {
      memory_max = if cfg.sandbox.memoryMax == null then 0 else toBytes cfg.sandbox.memoryMax;
    };
    backup_production = backupJSON cfg.backup.production;
    state_backup = {
      dir = stateBackupDir;
      repository = lib.optionalString cfg.stateBackup.enable (nullStr cfg.stateBackup.repository);
      schedule = lib.optionalString cfg.stateBackup.enable cfg.stateBackup.schedule;
    };
  };

  configFile = json.generate "galactus.json" (lib.recursiveUpdate generated cfg.settings);

  proxyEnabled = cfg.reverseProxy != "none";

  installsMachines = cfg.machineInstaller != null || cfg.clusterInstaller != null;
in
{
  imports = [
    (lib.mkRemovedOptionModule
      [
        "services"
        "galactus"
        "sandbox"
        "egressAllowlist"
      ]
      "Use services.galactus.sandbox.egress = \"allowlist\"; the default is now \"open\" (a private network namespace per session)."
    )
  ];

  options.services.galactus = {
    enable = mkEnableOption "Galactus, the self-hosted control plane for coding agents";

    package = mkOption {
      type = types.package;
      description = "The galactusd package.";
    };

    cliPackage = mkOption {
      type = types.package;
      description = ''
        The `galactus` CLI that agents use inside their sandboxes
        (`galactus run`, `galactus ask`, ...). Written to `galactus_bin`.
      '';
    };

    machineInstaller = mkOption {
      type = types.nullOr types.package;
      default = null;
      description = ''
        The program with which the console installs whole machines as nodes
        (`install-fleet-machine` of this flake). null: the console only shows
        the command. Sessions never get it.
      '';
    };

    clusterInstaller = mkOption {
      type = types.nullOr types.package;
      default = null;
      description = ''
        The program with which the console installs machines of a
        cluster (`install-cluster-machine` of this flake). null: they can only
        be joined once they are installed. Sessions never get it.
      '';
    };

    clusterAgents = mkOption {
      type = types.attrsOf types.str;
      default = { };
      description = ''
        The failover agent (`galactus-cluster-agent`) for each system that the
        servers of clusters have. Galactus brings it to them, so that they take
        over from each other also while Galactus is away. Without it Galactus
        alone moves services off a server that died.
      '';
    };

    user = mkOption {
      type = types.str;
      default = "galactus";
      description = "System user galactusd and all sessions run as.";
    };

    group = mkOption {
      type = types.str;
      default = "galactus";
      description = "Group of {option}`services.galactus.user`.";
    };

    dataDir = mkOption {
      type = types.path;
      default = "/var/lib/galactus";
      readOnly = true;
      description = ''
        All state: galactus.db, projects/, accounts/ (agent subscription
        logins), ca/ (the node CA key). Back this directory up. Fixed because
        it is managed by systemd's StateDirectory=.
      '';
    };

    storage = {
      useAllDisks = mkOption {
        type = types.bool;
        default = true;
        description = ''
          Whether Galactus takes the disks of this server nobody uses, and
          spreads sessions, working trees and artifacts over them. A blank disk
          is formatted; one with an ext4 or xfs file system without files is
          used as it is. Disks with anything on them are left alone and
          listed under Fleet in the console. They are mounted below
          /var/lib/galactus-disks.
        '';
      };
      ignoreDisks = mkOption {
        type = types.listOf types.str;
        default = [ ];
        example = [ "/dev/disk/by-id/scsi-0HC_Volume_12345678" ];
        description = "Disks Galactus must not take although they are empty.";
      };
    };

    domain = mkOption {
      type = types.str;
      example = "galactus.example.org";
      description = ''
        Public DNS name of the server. Used for the reverse proxy virtual host
        and the TLS certificate, and to derive the public and node URLs.
      '';
    };

    publicUrl = mkOption {
      type = types.str;
      default = "https://${cfg.domain}";
      defaultText = literalExpression ''"https://''${config.services.galactus.domain}"'';
      description = ''
        URL browsers use to reach the web UI. It is the WebAuthn (passkey)
        relying party origin, so it must match exactly what is in the
        address bar; changing it later invalidates registered passkeys.
      '';
    };

    listenAddress = mkOption {
      type = types.str;
      default = "127.0.0.1";
      description = ''
        Address of the plain HTTP listener for the web UI and API. Keep it on
        loopback: browsers reach it through the reverse proxy.

        Loopback is reachable by everything on the host that shares its
        network. Session sandboxes do not in the default egress modes
        (`open`, `allowlist`: a private network namespace per session,
        whose loopback is its own); with `sandbox.egress = "shared"` they
        reach this listener directly and can forge `X-Forwarded-For`. A
        unix socket readable only by the proxy would close that too;
        galactusd listens on TCP only so far.
      '';
    };

    port = mkOption {
      type = types.port;
      default = 8420;
      description = "Port of the plain HTTP listener behind the reverse proxy.";
    };

    nodePort = mkOption {
      type = types.port;
      default = 8421;
      description = ''
        Port of the mutual-TLS listener for nodes, on all interfaces.
        galactusd terminates TLS here itself with its own CA (client
        certificates), so nothing may proxy or terminate TLS in front of it.
      '';
    };

    nodeUrl = mkOption {
      type = types.str;
      default = "https://${cfg.domain}:${toString cfg.nodePort}";
      defaultText = literalExpression ''"https://''${domain}:''${toString nodePort}"'';
      description = "URL nodes use to reach the node port.";
    };

    openFirewall = mkOption {
      type = types.bool;
      default = true;
      description = ''
        Open the node port, and 80/443 (TCP, plus 443/UDP for HTTP/3 with
        Caddy) when a reverse proxy is enabled.
      '';
    };

    github = {
      owner = mkOption {
        type = types.str;
        example = "megakuul";
        description = "GitHub user or organisation new project repositories are created under.";
      };
      tokenFile = mkOption {
        type = secretPath;
        default = null;
        example = "/run/secrets/galactus-github-token";
        description = ''
          File holding a fine-grained GitHub personal access token, readable
          by the galactus user (see docs/deploy.md for the permissions).
          Only galactusd reads it; sessions cannot. Compatible with sops-nix
          and agenix: point it at the decrypted secret's path.
        '';
      };
      apiUrl = mkOption {
        type = types.nullOr types.str;
        default = null;
        example = "https://github.example.org/api/v3";
        description = ''
          GitHub REST API base URL (GitHub Enterprise Server, tests).
          null means https://api.github.com.
        '';
      };
      gitUrl = mkOption {
        type = types.nullOr types.str;
        default = null;
        example = "https://github.example.org";
        description = ''
          Base URL repositories are cloned from and pushed to (GitHub
          Enterprise Server, tests). null means https://github.com.
        '';
      };
    };

    previewDomain = mkOption {
      type = types.nullOr (types.strMatching "[a-z0-9]([a-z0-9.-]*[a-z0-9])?");
      default = null;
      example = "preview.example.org";
      description = ''
        Domain under which previews of web apps are served, each preview on
        its own subdomain `<id>.<previewDomain>`, so a previewed page never
        shares an origin (or host-only cookies) with the UI. galactusd serves
        them on the same loopback listener as the UI and routes by the Host
        header. Needs one wildcard DNS record `*.<previewDomain>` pointing
        at this server. It must be neither the UI host nor a parent or
        subdomain of it; a sibling such as `preview.example.org` next to
        `galactus.example.org`, or a separate registrable domain, works.
        null disables previews.

        With Caddy, certificates are obtained on demand per preview host
        (HTTP-01/TLS-ALPN, no DNS API key) after galactusd confirms the name
        through {option}`services.galactus.previewTlsAskUrl`. With nginx a
        wildcard certificate must be supplied, see
        {option}`services.galactus.nginx.previewCertificateFile`.
      '';
    };

    previewTlsAskUrl = mkOption {
      type = types.str;
      default = "http://${listen}/internal/tls-check";
      defaultText = literalExpression ''"http://''${listenAddress}:''${toString port}/internal/tls-check"'';
      description = ''
        Caddy's `on_demand_tls` `ask` endpoint: Caddy requests
        `<url>?domain=<host>` before obtaining a certificate for a preview
        host and only proceeds on a 2xx answer. galactusd answers it on its
        loopback listener for existing previews only. Change it only for
        tests or to put a filter in front of it.
      '';
    };

    trustProxy = mkOption {
      type = types.bool;
      default = proxyEnabled;
      defaultText = literalExpression ''config.services.galactus.reverseProxy != "none"'';
      description = ''
        Take the client address from the last `X-Forwarded-For` element
        (rate limits, audit). Only correct behind a reverse proxy that
        appends the real client address; both proxies this module configures
        do. Set it yourself when you run your own proxy with
        `reverseProxy = "none"`.
      '';
    };

    backup = {
      production = backupOptions;
      # Test targets are gone. Kept so that configurations from before still
      # evaluate; setting it only warns.
      test = mkOption {
        type = types.attrsOf types.anything;
        default = { };
        visible = false;
        description = "Has no effect any more.";
      };
    };

    stateBackup = {
      enable = mkEnableOption ''
        a scheduled restic backup of the control plane's own state directory
        (database, node CA, passkeys, deploy keys, agent logins, project
        repositories). Losing it means re-enrolling every node, registering
        new passkeys and new deploy keys on every server of the clusters'';
      repository = mkOption {
        type = types.nullOr types.str;
        default = null;
        example = "sftp:u123456@u123456.your-storagebox.de:/galactus-state";
        description = ''
          restic repository for the state backup, another one than
          {option}`services.galactus.backup.production.repository`: the
          servers of the clusters can read that one's credentials, and this
          backup contains the SSH keys of all of them.
        '';
      };
      passwordFile = mkOption {
        type = secretPath;
        default = null;
        example = "/var/lib/secrets/galactus/state-backup-password";
        description = "File with the state repository's password (read by root).";
      };
      environmentFile = mkOption {
        type = secretPath;
        default = null;
        example = "/var/lib/secrets/galactus/state-backup-env";
        description = "File with `KEY=VALUE` storage credentials for restic (read by root).";
      };
      schedule = mkOption {
        type = types.str;
        default = "daily";
        description = "systemd OnCalendar expression.";
      };
      exclude = mkOption {
        type = types.listOf types.str;
        default = [
          "${cfg.dataDir}/.cache"
          "${cfg.dataDir}/caches"
          "${cfg.dataDir}/.reserve"
          "${disksDir}/*/galactus/caches-*"
          "${cfg.dataDir}/deploy/cm"
          "node_modules"
          ".direnv"
        ];
        defaultText = literalExpression ''
          [
            "''${dataDir}/.cache" "''${dataDir}/caches" "''${dataDir}/.reserve" "/var/lib/galactus-disks/*/galactus/caches-*"
            "''${dataDir}/deploy/cm" "node_modules" ".direnv"
          ]
        '';
        description = ''
          restic exclude patterns: caches and sockets. The live database
          files are always excluded; their online copy is backed up instead.
        '';
      };
      pruneOpts = mkOption {
        type = types.listOf types.str;
        default = [
          "--keep-daily 7"
          "--keep-weekly 5"
          "--keep-monthly 12"
        ];
        description = "restic forget options applied after each backup.";
      };
    };

    git = {
      name = mkOption {
        type = types.str;
        default = "galactus";
        description = "Author name of commits made by agents.";
      };
      email = mkOption {
        type = types.str;
        default = "galactus@localhost";
        example = "galactus@users.noreply.github.com";
        description = "Author email of commits made by agents.";
      };
    };

    globalConfigRepo = mkOption {
      type = types.nullOr (types.strMatching "[^/]+/[^/]+");
      default = null;
      example = "megakuul/galactus-config";
      description = ''"owner/name" of the repository with defaults for all projects (R5). It can also be chosen in the console, under Settings > Rules; this one goes first.'';
    };

    discord = {
      tokenFile = mkOption {
        type = secretPath;
        default = null;
        example = "/run/secrets/galactus-discord-token";
        description = "File holding the Discord bot token. null disables the bot.";
      };
      guildId = mkOption {
        type = types.str;
        default = "";
        description = "Discord server (guild) ID the bot works in.";
      };
      userId = mkOption {
        type = types.str;
        default = "";
        description = "The only Discord user ID the bot obeys.";
      };
    };

    agents = mkOption {
      type = types.attrsOf types.package;
      default = {
        claude = pkgs.claude-code;
        codex = pkgs.codex;
      }
      // lib.optionalAttrs (pkgs ? antigravity-cli) {
        antigravity = pkgs.antigravity-cli;
      };
      defaultText = literalExpression ''
        {
          claude = pkgs.claude-code; # unfree
          codex = pkgs.codex;
          antigravity = pkgs.antigravity-cli; # unfree, main program "agy"
        }
      '';
      example = literalExpression ''
        {
          claude = pkgs.claude-code;
          # Still works for paid API/Workspace tiers; nixpkgs marks it for
          # removal, see nixpkgs.config.problems.handlers in deploy/.
          gemini = pkgs.gemini-cli;
        }
      '';
      description = ''
        Agent CLIs by kind (claude, codex, antigravity, gemini). Each
        package's main program is written to the config's `agents` map and
        its bin/ is put on the service and sandbox PATH. Being store paths,
        they are inside /nix/store, which every sandbox sees read-only.
        Remove an entry to disable that agent. `claude-code` and
        `antigravity-cli` are unfree: allow exactly these two with
        `nixpkgs.config.allowUnfreePredicate` (see deploy/configuration.nix).
      '';
    };

    agentPackages = mkOption {
      type = types.listOf types.package;
      default = with pkgs; [
        gawk
        diffutils
        patch
        gnutar
        gzip
        bzip2
        xz
        zstd
        unzip
        zip
        file
        which
        less
        tree
        procps
        gnumake
        fd
        python3
        sqlite
        openssl
      ];
      defaultText = literalExpression ''
        with pkgs; [ gawk diffutils patch gnutar gzip bzip2 xz zstd unzip zip file
          which less tree procps gnumake fd python3 sqlite openssl ]
      '';
      description = ''
        Tools for agents in addition to the fixed base set (git, coreutils,
        gnused, gnugrep, findutils, ripgrep, curl, jq, bash, nix, openssh,
        restic), the agent CLIs and the `galactus` CLI. All of these form
        the service PATH and `GALACTUS_SANDBOX_PATH`, the PATH inside
        session sandboxes. Project toolchains do not belong here: projects
        declare them as flakes and agents enter them with `nix develop`.
      '';
    };

    sandbox = {
      enable = mkOption {
        type = types.bool;
        default = true;
        description = "Run agent CLIs inside bubblewrap. Disable for development only.";
      };
      cpuQuota = mkOption {
        type = types.either (types.enum [ "auto" ]) types.numbers.nonnegative;
        default = "auto";
        example = 2;
        description = ''
          CPU cores per session (cgroup cpu.max). `"auto"`: all of the
          machine but an eighth, at least a quarter of a core and at most
          one, which stays for galactusd. 0 means unlimited. At the limit a
          session gets slower; nothing is ended.
        '';
      };
      memoryMax = mkOption {
        type = types.nullOr (types.either types.ints.unsigned (types.strMatching "auto|[0-9]+[KMGT]?"));
        default = "auto";
        example = "3G";
        description = ''
          Memory per session (cgroup memory.max), bytes or with K/M/G/T
          suffix; its files in /tmp count as well. `"auto"`: half of the
          machine, but on a small one 2 GiB, or three quarters of it if that
          is less. Sessions together may exceed the machine. null means
          unlimited.

          At the limit the kernel first drops cached files and uses swap;
          when that is not enough it ends a process of this session, as a
          rule the largest one, such as a test or a compiler. The agent sees
          that command fail. If the agent itself is ended, its turn fails and
          can be continued. Other sessions and galactusd are not affected.
        '';
      };
      extraReadOnlyPaths = mkOption {
        type = types.listOf types.str;
        default = [ ];
        example = [ "/etc/ssl/certs" ];
        description = "Host paths visible read-only inside sandboxes in addition to /nix/store.";
      };
      egress = mkOption {
        type = types.enum [
          "open"
          "allowlist"
          "shared"
        ];
        default = "open";
        description = ''
          Network of session sandboxes (`GALACTUS_SANDBOX_EGRESS`, R6.2).

          - `open`: each session has its own network namespace, connected
            through a user-mode network stack (pasta or slirp4netns, on
            galactusd's PATH, through /dev/net/tun) to public destinations
            only. The host's loopback (galactusd, Caddy, anything else
            bound there), private and link-local addresses (cloud metadata)
            are out of reach.
          - `allowlist`: as `open`, but only the hosts of the outbound
            allowlist plus {option}`services.galactus.sandbox.egressAllow`
            are reachable, through a local proxy. Not an exfiltration
            control while {option}`services.galactus.sandbox.nixDaemon` is
            on: the nix daemon fetches on the host network.
          - `shared`: **insecure opt-out.** Sessions share the host's
            network, including every loopback service on the control plane
            (galactusd's listener with forgeable forwarding headers, any
            database or exporter bound to 127.0.0.1). For development only.
        '';
      };
      egressAllow = mkOption {
        type = types.listOf types.str;
        default = [ ];
        example = [
          "registry.npmjs.org"
          "proxy.golang.org"
        ];
        description = ''
          Extra hosts allowed with `egress = "allowlist"`, in addition to
          the built-in list (`GALACTUS_SANDBOX_EGRESS_ALLOW`).
        '';
      };
      nixDaemon = mkOption {
        type = types.bool;
        default = false;
        description = ''
          Bind the host's nix daemon socket into sandboxes
          (`GALACTUS_SANDBOX_NIX=on`), so agents can `nix build` and
          `nix develop` against the host store. Off by default: builds
          requested over the socket run in the daemon's cgroup, outside the
          session's CPU and memory limits, fixed-output fetches bypass the
          egress allowlist, and the whole store is readable. Heavy work
          belongs on nodes (R6.3). If you turn it on, limit the daemon on
          this host (`nix.settings.max-jobs`, `cores`, and `MemoryMax`/
          `CPUQuota` on `nix-daemon.service`; see deploy/configuration.nix).
        '';
      };
    };

    extraPackages = mkOption {
      type = types.listOf types.package;
      default = [ ];
      example = literalExpression "[ pkgs.gh ]";
      description = ''
        Extra packages on galactusd's PATH and in sandboxes; the same as
        {option}`services.galactus.agentPackages` without replacing its
        default.
      '';
    };

    settings = mkOption {
      type = json.type;
      default = { };
      example = {
        sandbox.extra_ro_paths = [ "/etc/ssl/certs" ];
      };
      description = ''
        Raw JSON merged over the generated config (internal/config/config.go)
        for fields this module has no option for yet.
      '';
    };

    configFile = mkOption {
      type = types.path;
      readOnly = true;
      default = configFile;
      defaultText = "generated";
      description = "The generated JSON config, for inspection and tests.";
    };

    reverseProxy = mkOption {
      type = types.enum [
        "caddy"
        "nginx"
        "none"
      ];
      default = "caddy";
      description = ''
        Reverse proxy terminating HTTPS for the web UI (and the previews,
        see {option}`services.galactus.previewDomain`) on 443 with automatic
        ACME certificates. Both are configured for Server-Sent Events and
        WebSockets (no buffering, no idle timeouts). Caddy is the
        recommended one: only Caddy can get preview certificates on demand.
        With nginx you must also set {option}`security.acme.acceptTerms`.
        The node port is never proxied.
      '';
    };

    acmeEmail = mkOption {
      type = types.nullOr types.str;
      default = null;
      example = "admin@example.org";
      description = "Contact email for the ACME account (expiry warnings).";
    };

    nginx = {
      previewCertificateFile = mkOption {
        type = types.nullOr types.str;
        default = null;
        example = "/var/lib/acme/preview.example.org/fullchain.pem";
        description = ''
          nginx only, required with previews: a certificate for
          `*.<previewDomain>`. nginx cannot obtain certificates on demand,
          so this has to be a wildcard certificate, which ACME only issues
          through the DNS-01 challenge (for example a
          {option}`security.acme.certs` entry with `dnsProvider` and an API
          key of your DNS provider) or that you buy. Readable by nginx.
        '';
      };
      previewCertificateKeyFile = mkOption {
        type = secretPath;
        default = null;
        example = "/var/lib/acme/preview.example.org/key.pem";
        description = "Private key of {option}`services.galactus.nginx.previewCertificateFile`, readable by nginx.";
      };
    };
  };

  config = mkIf cfg.enable (mkMerge [
    {
      warnings =
        lib.optional (cfg.backup.test != { })
          "services.galactus.backup.test has no effect any more: single servers as deployment targets are gone, and clusters use services.galactus.backup.production. Remove it.";

      assertions = [
        {
          assertion = cfg.listenAddress == "127.0.0.1" || cfg.listenAddress == "::1" || !proxyEnabled;
          message = "services.galactus.listenAddress should stay on loopback when a reverse proxy is used; the plain HTTP listener has no TLS.";
        }
        {
          assertion = cfg.port != cfg.nodePort;
          message = "services.galactus.port and nodePort must differ.";
        }
        {
          # A preview host inside the UI's domain or the other way round
          # would let one match the other's site and share cookies scoped to
          # the parent; the wildcard must never cover the UI host.
          assertion =
            !previewsEnabled || !(within cfg.domain cfg.previewDomain || within cfg.previewDomain cfg.domain);
          message = "services.galactus.previewDomain (${toString cfg.previewDomain}) must be neither the UI domain (${cfg.domain}) nor a parent or subdomain of it. Use a sibling such as preview.<parent domain> or a separate domain.";
        }
        {
          assertion =
            !(previewsEnabled && cfg.reverseProxy == "nginx")
            || (cfg.nginx.previewCertificateFile != null && cfg.nginx.previewCertificateKeyFile != null);
          message = "services.galactus: previews with nginx need a wildcard certificate (services.galactus.nginx.previewCertificateFile and previewCertificateKeyFile); nginx cannot get certificates on demand. Caddy can.";
        }
        {
          assertion = cfg.backup.production.repository == null || cfg.backup.production.passwordFile != null;
          message = "services.galactus.backup.production.repository needs the passwordFile next to it.";
        }
        {
          assertion =
            !cfg.stateBackup.enable
            || (cfg.stateBackup.repository != null && cfg.stateBackup.passwordFile != null);
          message = "services.galactus.stateBackup needs repository and passwordFile.";
        }
        {
          assertion =
            !cfg.stateBackup.enable || cfg.stateBackup.repository != cfg.backup.production.repository;
          message = "services.galactus.stateBackup.repository must differ from services.galactus.backup.production.repository: the servers of the clusters can read that one's credentials, and the state backup holds the SSH keys of all of them.";
        }
        {
          # Sandboxes with nixDaemon use the host's Nix through its socket.
          assertion =
            !cfg.sandbox.nixDaemon
            || (
              config.nix.enable
              && lib.any (u: u == "*" || u == cfg.user || u == "@${cfg.group}") config.nix.settings.allowed-users
            );
          message = "services.galactus.sandbox.nixDaemon needs nix.enable and the galactus user in nix.settings.allowed-users (the default \"*\" is fine).";
        }
        {
          # A private network namespace is built by bubblewrap.
          assertion = cfg.sandbox.enable || cfg.sandbox.egress == "shared";
          message = "services.galactus.sandbox.egress = \"${cfg.sandbox.egress}\" needs sandbox.enable; without the sandbox only \"shared\" is possible.";
        }
      ];

      users.users.${cfg.user} = {
        isSystemUser = true;
        group = cfg.group;
        home = cfg.dataDir;
        description = "Galactus control plane";
      };
      users.groups.${cfg.group} = { };

      networking.firewall = mkIf cfg.openFirewall {
        allowedTCPPorts = [
          cfg.nodePort
        ]
        ++ lib.optionals proxyEnabled [
          80
          443
        ];
        allowedUDPPorts = lib.optionals (cfg.reverseProxy == "caddy") [ 443 ];
      };

      systemd.services.galactus = {
        description = "Galactus control plane";
        wantedBy = [ "multi-user.target" ];
        wants = [ "network-online.target" ];
        after = [ "network-online.target" ];
        restartTriggers = [ configFile ];

        # ssh and nix are also what deployments shell out to
        # (docs/cluster.md): ssh to the servers with keys from
        # <dataDir>/deploy/keys; the build runs on the server, so the
        # service needs no trusted-users entry on this machine.
        path = servicePackages;

        environment = {
          GALACTUS_CONFIG = "${configFile}";
          # PATH inside session sandboxes: the same tools minus galactusd,
          # bubblewrap and the network helpers.
          GALACTUS_SANDBOX_PATH = lib.makeBinPath sandboxPackages;
          HOME = cfg.dataDir;
          # Always go through the daemon (the store is not writable for this
          # user).
          NIX_REMOTE = "daemon";
          # Both set explicitly, so a change of galactusd's built-in
          # defaults cannot widen what sandboxes get.
          GALACTUS_SANDBOX_EGRESS = cfg.sandbox.egress;
          GALACTUS_SANDBOX_NIX = if cfg.sandbox.nixDaemon then "on" else "off";
          # The agent CLIs must never try to update themselves in the store.
          DISABLE_AUTOUPDATER = "1";
        }
        // lib.optionalAttrs (cfg.sandbox.egressAllow != [ ]) {
          GALACTUS_SANDBOX_EGRESS_ALLOW = lib.concatStringsSep "," cfg.sandbox.egressAllow;
        };

        serviceConfig = {
          # galactusd reports READY=1 once both listeners are up and
          # STOPPING=1 on shutdown (internal/app); it unsets NOTIFY_SOCKET
          # so no child can speak for the service, and NotifyAccess=main
          # enforces that.
          Type = "notify";
          NotifyAccess = "main";
          # A broken configuration (missing secret, bad repository settings)
          # fails here with galactusd's own explanation in the journal.
          ExecStartPre = "${lib.getExe cfg.package} -check-config";
          ExecStart = "${lib.getExe cfg.package}";
          User = cfg.user;
          Group = cfg.group;
          StateDirectory = "galactus";
          # Holds the node CA key, deploy SSH keys (deploy/keys, 0700/0600),
          # agent logins and passkeys: nobody but the service user may even
          # list it. systemd re-applies the mode on every start, and UMask
          # keeps everything created inside private as well.
          StateDirectoryMode = "0700";
          # Disks that are mounted there while the service runs reach it too.
          ReadWritePaths = lib.optional cfg.storage.useAllDisks "-${disksDir}";
          WorkingDirectory = cfg.dataDir;
          UMask = "0077";
          Restart = "on-failure";
          RestartSec = 5;
          LimitNOFILE = 65536;

          # --- cgroups -----------------------------------------------------
          # galactusd puts every session in its own cgroup with cpu.max and
          # memory.max (R6.2). Delegate=yes hands the unit's cgroup subtree to
          # it. DelegateSubgroup= moves the main process into a leaf
          # "supervisor" child at start, because cgroup v2 forbids enabling
          # controllers in a cgroup that itself contains processes. Session
          # cgroups are therefore created as siblings of it:
          #   /sys/fs/cgroup/system.slice/galactus.service/supervisor   galactusd
          #   /sys/fs/cgroup/system.slice/galactus.service/<session>    sandboxes
          # i.e. under the parent of the path in /proc/self/cgroup.
          Delegate = "yes";
          DelegateSubgroup = "supervisor";
          # A session at its memory limit loses a process, not the service.
          OOMPolicy = "continue";
          # On stop, SIGTERM goes to galactusd only so it can stop sessions
          # itself; whatever is left after the timeout is killed.
          KillMode = "mixed";
          TimeoutStopSec = 30;

          # --- hardening ---------------------------------------------------
          # The service runs as an unprivileged user and creates bubblewrap
          # sandboxes with unprivileged user namespaces. Everything set below
          # is inherited by the sandboxes and therefore by the agents and the
          # tools they run, so options that would limit an agent's toolchain
          # are deliberately off (IDEA.md: never reduce what the raw agent
          # can do). Verified by the VM test (nix/tests/galactus.nix), which
          # runs bubblewrap and cgroup operations under exactly this unit
          # configuration.

          # No capabilities at all. bwrap does not need any in the initial
          # namespace: it gets a full set inside the user namespace it
          # creates, which the bounding set does not restrict.
          CapabilityBoundingSet = "";
          AmbientCapabilities = "";
          # Safe: nixpkgs' bubblewrap is not setuid (NixOS does not wrap it),
          # it uses user namespaces, which no_new_privs does not affect, and
          # it sets no_new_privs on its children anyway.
          NoNewPrivileges = true;

          # Read-only /usr, /etc, /boot, ...; writable is only the state
          # directory. bwrap builds its new root on a tmpfs inside its own
          # namespace, so a read-only parent tree is fine. /proc, /sys and
          # /dev stay governed by the options below.
          ProtectSystem = "strict";
          ProtectHome = true;
          PrivateTmp = true;

          # A new procfs mount inside a user namespace (bwrap --proc) is only
          # allowed when the parent's /proc is "fully visible", i.e. nothing
          # is mounted over parts of it. ProtectKernelTunables (read-only
          # bind mounts over /proc/sys and friends) and ProtectKernelLogs
          # (masks /proc/kmsg) both overmount /proc and make bwrap fail with
          # "Can't mount proc on /proc: Operation not permitted" (reproduced
          # in the VM test). ProtectProc/ProcSubset stay at their defaults
          # for the same reason.
          ProtectKernelTunables = false;
          ProtectKernelLogs = false;
          # Makes /sys/fs/cgroup read-only, which breaks writing to the
          # delegated subtree.
          ProtectControlGroups = false;
          # Only masks /usr/lib/modules and drops CAP_SYS_MODULE.
          ProtectKernelModules = true;
          # Only forbids setting the clock.
          ProtectClock = true;
          # Its seccomp filter blocks sethostname(), which `bwrap --hostname`
          # needs inside the sandbox's UTS namespace.
          ProtectHostname = false;

          # PrivateDevices=yes would hide /dev/net/tun and /dev/fuse, which a
          # user-mode network for the egress allowlist (pasta/slirp4netns)
          # and FUSE tools need. Instead: only pseudo devices (null, zero,
          # random, tty, ptmx, ...) plus these two.
          PrivateDevices = false;
          DevicePolicy = "closed";
          DeviceAllow = [
            "/dev/net/tun rw"
            "/dev/fuse rw"
          ];

          # bwrap --unshare-all needs user, mnt, pid, net, ipc, uts and
          # cgroup namespaces, i.e. all but time. Listing them documents that
          # namespaces are the point of this service.
          # No RestrictNamespaces: even with every namespace type allowed, the
          # setting installs a seccomp filter that makes clone3() fail with
          # ENOSYS, and galactusd starts sandboxed processes directly into
          # their cgroup with clone3 (CLONE_INTO_CGROUP).
          # A private user namespace for the whole service would work (bwrap
          # nests), but it maps every other uid to nobody, including the
          # owners of /nix/store paths shown to agents, and adds nothing: the
          # service is already unprivileged.
          PrivateUsers = false;

          # Netlink: bwrap brings up loopback in new network namespaces.
          # INET/INET6 cover outbound SSH to the servers; UNIX the nix
          # daemon socket and ssh's ControlMaster sockets.
          RestrictAddressFamilies = [
            "AF_UNIX"
            "AF_INET"
            "AF_INET6"
            "AF_NETLINK"
          ];
          # Link-local: the cloud metadata service (169.254.169.254 and its
          # IPv6 forms) hands out instance credentials. The cgroup filter
          # also covers the sessions and their pasta/slirp4netns, which run
          # in this unit's cgroup. Routing via a link-local gateway is
          # unaffected (packets carry the real destination).
          IPAddressDeny = [
            "169.254.0.0/16"
            "fe80::/10"
          ];
          # Node (gemini-cli, claude-code) and every other JIT need W+X memory.
          MemoryDenyWriteExecute = false;
          # No @system-service style SystemCallFilter: bwrap needs mount(),
          # pivot_root(), unshare() and setns(), and agents run arbitrary
          # toolchains (debuggers need ptrace, etc.).
          SystemCallArchitectures = "native";
          RestrictRealtime = true;
          RestrictSUIDSGID = true;
          LockPersonality = true;
          RemoveIPC = true;
        };
      };
    }

    # What grows in the system and has no limit of its own, or a generous one
    # (decision D208). The server's own configuration wins. Only options are
    # set that its nixpkgs has: an update that cannot be built never arrives.
    {
      # One log for each build, kept for ever. Nix has no limit for them, and
      # the garbage collector leaves them.
      systemd.tmpfiles.rules = [ "e /nix/var/log/nix/drvs - - - mM:30d" ];
    }
    (lib.optionalAttrs (options.services.journald ? settings) {
      services.journald.settings.Journal = {
        SystemMaxUse = mkDefault "500M";
        MaxRetentionSec = mkDefault "1month";
      };
    })
    (lib.optionalAttrs (options.systemd.coredump ? settings) {
      # systemd deletes them after two weeks; until then up to a tenth of the disk.
      systemd.coredump.settings.Coredump.MaxUse = mkDefault "500M";
    })

    (mkIf cfg.storage.useAllDisks {
      systemd.tmpfiles.rules = [ "d ${disksDir} 0755 root root -" ];
      systemd.services.galactus-disks = {
        description = "Take unused disks for Galactus";
        # The sessions of a disk are there before galactusd looks for them. If
        # this fails, galactusd starts without the disks.
        wantedBy = [ "galactus.service" ];
        before = [ "galactus.service" ];
        after = [
          "local-fs.target"
          "systemd-tmpfiles-setup.service"
        ];
        # Nothing that gives it a mount namespace of its own: what it mounts is
        # for the whole system.
        serviceConfig = {
          Type = "oneshot";
          ExecStart = lib.escapeShellArgs (
            [
              (lib.getExe takeDisks)
              disksDir
              cfg.user
              cfg.group
            ]
            ++ cfg.storage.ignoreDisks
          );
          Environment = "DATA_DIR=${cfg.dataDir}";
          TimeoutStartSec = "15min";
        };
      };
      systemd.timers.galactus-disks = {
        description = "Look for new disks for Galactus";
        wantedBy = [ "timers.target" ];
        timerConfig.OnUnitInactiveSec = "5min";
        timerConfig.OnBootSec = "5min";
      };
    })

    # The installation of a machine (docs/machines.md) runs in a unit of its
    # own: a restart or update of galactusd must not cut it off, because the
    # machine would be left without a system. galactusd writes the request, the
    # path unit sees it, and neither needs a privilege for that.
    (mkIf installsMachines {
      systemd.paths.galactus-install = {
        description = "Installations of machines asked for by Galactus";
        wantedBy = [ "multi-user.target" ];
        pathConfig.PathExistsGlob = "${cfg.dataDir}/deploy/install-requests/*.json";
      };
      systemd.services.galactus-install = {
        description = "Install machines for Galactus";
        # An update of this server leaves a running installation alone.
        restartIfChanged = false;
        stopIfChanged = false;
        path = servicePackages;
        environment = {
          HOME = cfg.dataDir;
          NIX_REMOTE = "daemon";
        };
        serviceConfig = {
          Type = "exec";
          ExecStart = "${lib.getExe cfg.package} run-install ${cfg.dataDir}";
          User = cfg.user;
          Group = cfg.group;
          WorkingDirectory = cfg.dataDir;
          UMask = "0077";
          # On stop only the runner is told; it ends the installer.
          KillMode = "mixed";
          TimeoutStopSec = 30;
          # When the evaluation runs out of memory the runner still has to
          # say so.
          OOMPolicy = "continue";

          CapabilityBoundingSet = "";
          NoNewPrivileges = true;
          ProtectSystem = "strict";
          ReadWritePaths = [ cfg.dataDir ];
          ProtectHome = true;
          PrivateTmp = true;
          PrivateDevices = true;
          ProtectKernelModules = true;
          ProtectKernelLogs = true;
          ProtectControlGroups = true;
          ProtectClock = true;
          IPAddressDeny = [
            "169.254.0.0/16"
            "fe80::/10"
          ];
          SystemCallArchitectures = "native";
          RestrictRealtime = true;
          RestrictSUIDSGID = true;
          LockPersonality = true;
        };
      };
    })

    (mkIf (cfg.reverseProxy == "caddy") {
      # Directory of the admin socket: caddy only. Recreated on every start.
      systemd.services.caddy.serviceConfig = {
        RuntimeDirectory = "caddy";
        RuntimeDirectoryMode = "0700";
      };

      services.caddy = {
        enable = true;
        email = mkIf (cfg.acmeEmail != null) cfg.acmeEmail;

        # Before Caddy obtains a certificate for a preview host it asks
        # galactusd, which approves only hosts of existing previews. That
        # is the limit on how many certificates can be requested: Caddy
        # 2.8 deprecated and 2.10 removed the `interval`/`burst` rate
        # limits of on_demand_tls (the version here rejects them), leaving
        # admission to the ask endpoint. Certificates are only requested
        # when a browser first opens a preview, not when it is created.
        globalConfig = lib.mkMerge [
          # Caddy's admin API accepts configuration changes from anyone who
          # reaches it, and listens on TCP localhost:2019 by default. Move
          # it to a unix socket that only the caddy user (and root) can
          # open. Chosen over `admin off` because NixOS reloads Caddy
          # through this API (`caddy reload`, services.caddy.enableReload):
          # a configuration change then keeps open SSE streams, terminals
          # and preview WebSockets instead of restarting Caddy and cutting
          # them.
          ''
            admin "unix/${caddyAdminSocket}|0600"
          ''
          (mkIf previewsEnabled ''
            on_demand_tls {
              ask ${cfg.previewTlsAskUrl}
            }
          '')
        ];

        virtualHosts = {
          # The UI. /internal/ is galactusd's loopback-only API (the TLS ask
          # endpoint); every proxied request also arrives from loopback, so
          # it is cut off here and never reaches galactusd from outside.
          ${cfg.domain} = {
            logFormat = mkDefault (caddyLog cfg.domain);
            extraConfig = ''
              @internal path /internal /internal/*
              respond @internal 404
              ${caddyProxy}
            '';
          };
        }
        // lib.optionalAttrs previewsEnabled {
          # The previews: a separate site, so the UI host never matches it
          # (a wildcard covers exactly one label, and the assertions keep
          # the UI host out of previewDomain). Each <id>.<previewDomain>
          # gets its own certificate on demand: no wildcard certificate, no
          # DNS API key. galactusd routes by Host, so /internal/ here
          # belongs to the previewed app and is not filtered.
          ${previewSite} = {
            # One log for all previews instead of a file named "access-*...".
            logFormat = caddyLog "previews";
            extraConfig = ''
              tls {
                on_demand
              }
              ${caddyProxy}
            '';
          };
        };
      };
    })

    (mkIf (cfg.reverseProxy == "nginx") {
      security.acme.defaults.email = mkIf (cfg.acmeEmail != null) (mkDefault cfg.acmeEmail);
      # By age alone (26 weeks) a busy site could fill the disk.
      services.logrotate.settings.nginx.maxsize = mkDefault "100M";
      services.nginx = {
        enable = true;
        recommendedTlsSettings = mkDefault true;
        recommendedOptimisation = mkDefault true;
        virtualHosts = {
          ${cfg.domain} = {
            forceSSL = true;
            enableACME = true;
            locations."/" = nginxProxy;
            # galactusd's loopback-only API, see the Caddy site above.
            locations."= /internal".return = "404";
            locations."^~ /internal/".return = "404";
          };
        }
        # Without both files the assertion above explains what is missing.
        //
          lib.optionalAttrs
            (
              previewsEnabled
              && cfg.nginx.previewCertificateFile != null
              && cfg.nginx.previewCertificateKeyFile != null
            )
            {
              # nginx cannot obtain certificates per host on demand, so the
              # previews need a wildcard certificate (DNS-01 or bought).
              ${previewSite} = {
                forceSSL = true;
                sslCertificate = cfg.nginx.previewCertificateFile;
                sslCertificateKey = cfg.nginx.previewCertificateKeyFile;
                locations."/" = nginxProxy;
              };
            };
      };
    })

    # The backup of the state reads everything, so it takes root, which
    # galactusd is not. It asks this service in the way installations are asked
    # for above: a request file, a path unit, no privilege. What may be asked
    # is little, and checked there (internal/backup/runner.go).
    {
      environment.systemPackages = [
        stateRestic
        ownerCommand
      ];
      systemd.tmpfiles.rules = [ "d ${stateBackupDir} 0750 root ${cfg.group} -" ];
      systemd.paths.galactus-state-backup = {
        description = "Requests of Galactus about the backup of its state";
        wantedBy = [ "multi-user.target" ];
        pathConfig.PathExistsGlob = "${cfg.dataDir}/backup/requests/*.json";
      };
      systemd.timers.galactus-state-backup = {
        description = "Look whether the backup of Galactus' state is due";
        wantedBy = [ "timers.target" ];
        timerConfig = {
          OnBootSec = "2m";
          OnUnitInactiveSec = "5m";
        };
      };
      systemd.services.galactus-state-backup = {
        description = "Back up the state of Galactus";
        # An update of this server leaves a running backup alone.
        restartIfChanged = false;
        stopIfChanged = false;
        wants = [ "network-online.target" ];
        after = [ "network-online.target" ];
        path = stateBackupPackages;
        # Several requests in a row are normal.
        startLimitIntervalSec = 0;
        environment.HOME = "/root"; # ssh keys for sftp repositories
        serviceConfig = {
          Type = "exec";
          ExecStart = "${lib.getExe cfg.package} state-backup ${stateBackupOptions}";
          # Its group may delete requests and read the status.
          Group = cfg.group;
          StateDirectory = "galactus-backup";
          StateDirectoryMode = "0750";
          UMask = "0077";
          Nice = 10;
          IOSchedulingPriority = 7;
          KillMode = "mixed";
          TimeoutStopSec = 60;

          # Reading everything, and becoming galactusd's user to copy the
          # database. Not writing: nothing of galactusd's is changed by root.
          CapabilityBoundingSet = [
            "CAP_DAC_READ_SEARCH"
            "CAP_SETUID"
            "CAP_SETGID"
          ];
          NoNewPrivileges = true;
          ProtectSystem = "strict";
          ReadWritePaths = [ cfg.dataDir ];
          ProtectHome = "read-only";
          PrivateTmp = true;
          PrivateDevices = true;
          ProtectKernelModules = true;
          ProtectKernelLogs = true;
          ProtectKernelTunables = true;
          ProtectControlGroups = true;
          ProtectClock = true;
          ProtectHostname = true;
          RestrictNamespaces = true;
          RestrictAddressFamilies = [
            "AF_UNIX"
            "AF_INET"
            "AF_INET6"
          ];
          IPAddressDeny = [
            "169.254.0.0/16"
            "fe80::/10"
          ];
          MemoryDenyWriteExecute = true;
          SystemCallArchitectures = "native";
          SystemCallFilter = [ "@system-service" ];
          RestrictRealtime = true;
          RestrictSUIDSGID = true;
          LockPersonality = true;
        };
      };
    }

    (mkIf cfg.stateBackup.enable {
      # How it ended, for the console.
      systemd.services.restic-backups-galactus-state.serviceConfig.ExecStopPost = [
        "-${lib.getExe cfg.package} state-backup ${stateBackupOptions} note"
      ];
      services.restic.backups.galactus-state = {
        inherit (cfg.stateBackup)
          repository
          passwordFile
          ;
        # Waits for a lock in use. The job itself removes stale ones before
        # this, and backupPrepareCommand before the backup.
        pruneOpts = lib.optionals (cfg.stateBackup.pruneOpts != [ ]) (
          cfg.stateBackup.pruneOpts ++ [ "--retry-lock 10m" ]
        );
        # The live database is taken from the online copy in stateDump.
        exclude = cfg.stateBackup.exclude ++ [
          "${cfg.dataDir}/galactus.db"
          "${cfg.dataDir}/galactus.db-*"
        ];
        environmentFile = cfg.stateBackup.environmentFile;
        initialize = true;
        paths = [
          cfg.dataDir
          stateDump
        ]
        ++ lib.optional cfg.storage.useAllDisks disksDir;
        extraBackupArgs = [
          "--tag galactus-state"
          "--retry-lock 35m" # a lock is stale after 30 minutes
        ];
        # A consistent copy while galactusd keeps running; root only.
        backupPrepareCommand = ''
          set -eu
          # Left by a restic that was interrupted; a lock in use stays. There
          # may be no repository yet.
          ${lib.getExe config.services.restic.backups.galactus-state.package} unlock --quiet || true
          install -d -m 0700 ${stateDump}
          rm -f ${stateDump}/galactus.db
          if [ -e ${cfg.dataDir}/galactus.db ]; then
            ${pkgs.sqlite}/bin/sqlite3 ${cfg.dataDir}/galactus.db ".backup '${stateDump}/galactus.db'"
          fi
        '';
        backupCleanupCommand = ''
          rm -f ${stateDump}/galactus.db
        '';
        timerConfig = {
          OnCalendar = cfg.stateBackup.schedule;
          Persistent = true;
          RandomizedDelaySec = "15m";
        };
      };
    })
  ]);
}
