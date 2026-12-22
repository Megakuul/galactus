# NixOS VM test of both modules, with Caddy in front of the control plane
# using its internal CA (the domains end in .localhost, so no ACME).
#
#   probe = true   No Go code needed. galactusd is replaced by a probe script
#                  that runs, under exactly the galactus.service unit
#                  configuration (user, hardening, Delegate=, PATH), what
#                  galactusd has to do: create a session cgroup with
#                  cpu/memory limits, start a bubblewrap sandbox with all
#                  namespaces, a fresh /proc, a hostname, a private network,
#                  the host's nix daemon socket and GALACTUS_SANDBOX_PATH, use
#                  git, and reach a deployment target over SSH (ssh and
#                  `nix store info --store ssh-ng://`) with a key under
#                  deploy/keys. A Python stand-in on galactusd's port checks
#                  the proxy: SSE unbuffered, WebSockets, Host passed on,
#                  /internal/ closed on the UI site, previews on their own
#                  hosts with on-demand certificates gated by the ask
#                  endpoint.
#   probe = false  The real galactusd behind Caddy: the UI answers through
#                  the proxy, the setup token is in the journal, the node
#                  port terminates its own mutual TLS, the preview wildcard
#                  site reaches galactusd and certificates for unknown
#                  preview hosts are refused by galactusd's ask endpoint, the
#                  service PATH has the agent tools, and the real sandbox
#                  code (internal/sandbox tests) runs under a copy of the
#                  hardened unit with delegated cgroups.
#
# Both also boot a node with services.galactus-node (dedicated user) and check
# the rootless podman setup: subuid/subgid, linger, cpu+memory delegated to
# the user manager, `podman info` working rootless.
{
  pkgs,
  modules,
  galactusd,
  galactus,
  galactus-node,
  probe ? false,
}:

let
  lib = pkgs.lib;

  # Agent CLIs are faked: the real ones are large, two are unfree, and none
  # can log in without network anyway.
  fakeAgent =
    name:
    pkgs.writeShellApplication {
      inherit name;
      text = ''echo "fake ${name} $*"'';
    };

  helpers = ./proxy-helpers.py;
  py = "${pkgs.python3}/bin/python3";

  domain = "galactus.localhost";
  previewDomain = "preview.localhost";
  askPort = 8429;

  # A store path the probe copies to the "deployment target".
  copied = pkgs.writeText "copied-over-ssh" "payload";

  probeScript = pkgs.writeShellScriptBin "galactusd" ''
    set -euo pipefail
    # ExecStartPre runs `galactusd -check-config`.
    if [ "''${1:-}" = -check-config ]; then echo "probe: configuration ok"; exit 0; fi
    exec > >(tee /var/lib/galactus/probe.log) 2>&1
    set -x
    cfgfile="$GALACTUS_CONFIG"
    grep -Eq '"node_listen": *":8421"' "$cfgfile"
    grep -Eq '"preview_domain": *"${previewDomain}"' "$cfgfile"
    grep -Eq '"trust_proxy": *true' "$cfgfile"
    # Sandboxes get a private network namespace and no nix daemon unless
    # asked for (the probe binds the socket below anyway, to prove that the
    # hardened unit allows it when sandbox.nixDaemon is on).
    test "$GALACTUS_SANDBOX_EGRESS" = open
    test "$GALACTUS_SANDBOX_NIX" = off

    # The service PATH: base tools, agent CLIs, galactus, bwrap.
    for t in git rg jq curl sed grep find bash ssh nix restic python3 claude codex agy galactus bwrap pasta; do
      command -v "$t"
    done
    # The sandbox PATH: the same minus galactusd's own helpers.
    for t in git rg jq curl ssh nix restic claude codex agy galactus; do
      PATH="$GALACTUS_SANDBOX_PATH" command -v "$t"
    done
    if PATH="$GALACTUS_SANDBOX_PATH" command -v bwrap; then exit 1; fi

    # The host's nix daemon, from the service.
    nix-store -q --hash ${copied}

    # cgroup delegation: we are in .../galactus.service/supervisor
    cg=$(cut -d: -f3 /proc/self/cgroup)
    root=/sys/fs/cgroup$(dirname "$cg")
    cat "$root/cgroup.controllers"
    echo "+cpu +memory +pids" > "$root/cgroup.subtree_control"
    mkdir "$root/session-probe"
    echo "50000 100000" > "$root/session-probe/cpu.max"
    echo 268435456 > "$root/session-probe/memory.max"

    # Device allowlist for a user-mode network (pasta/slirp4netns).
    test -c /dev/net/tun
    exec 3<>/dev/net/tun && exec 3>&- && echo "tun ok"

    mkdir -p /var/lib/galactus/projects/p
    git -C /var/lib/galactus/projects/p init -q
    sbpath="$GALACTUS_SANDBOX_PATH:${pkgs.iproute2}/bin"
    bash -c '
      echo $$ > "$1/session-probe/cgroup.procs"
      exec bwrap --unshare-all --die-with-parent --new-session \
        --ro-bind /nix/store /nix/store \
        --ro-bind /nix/var/nix/daemon-socket /nix/var/nix/daemon-socket \
        --proc /proc --dev /dev --tmpfs /tmp \
        --bind /var/lib/galactus/projects/p /work --chdir /work \
        --hostname sandbox \
        --setenv PATH "$2" --setenv HOME /work --setenv NIX_REMOTE daemon \
        -- bash -c "
          set -ex
          test \"\$(cat /proc/sys/kernel/hostname)\" = sandbox
          test \$(ls -d /proc/[0-9]* | wc -l) -le 6
          ip -o link | grep -q \"lo:\"
          if ip -o link | grep -v \"lo:\" | grep -q .; then exit 1; fi
          test ! -e /var/lib/galactus
          nix-store -q --hash ${copied}
          claude --version
          echo hi > file
          git -c user.name=a -c user.email=a@b add file
          git -c user.name=a -c user.email=a@b commit -qm probe
          cat /proc/self/cgroup
        "
    ' _ "$root" "$sbpath"

    grep -q 268435456 "$root/session-probe/memory.max"
    git -C /var/lib/galactus/projects/p log --oneline | grep -q probe

    # Deployments: an SSH key under deploy/keys, private to this user, and
    # outbound SSH plus nix over SSH to a target (here: root on this host).
    install -d -m 0700 /var/lib/galactus/deploy /var/lib/galactus/deploy/keys
    ssh-keygen -q -t ed25519 -N "" -C probe -f /var/lib/galactus/deploy/keys/probe
    cp /var/lib/galactus/deploy/keys/probe.pub /var/lib/galactus/probe-pubkey
    chmod 0644 /var/lib/galactus/probe-pubkey
    for _ in $(seq 120); do test -e /var/lib/galactus/authorized && break; sleep 1; done
    sshopts="-F none -i /var/lib/galactus/deploy/keys/probe -o BatchMode=yes -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null"
    # shellcheck disable=SC2086
    ssh $sshopts root@127.0.0.1 true
    NIX_SSHOPTS="$sshopts" nix --extra-experimental-features nix-command store info --store ssh-ng://root@127.0.0.1
    NIX_SSHOPTS="$sshopts" nix --extra-experimental-features nix-command copy --to ssh-ng://root@127.0.0.1 ${copied}

    # Link-local (cloud metadata) is denied to the unit and its sessions;
    # the test checks that root reaches the same address.
    if curl -s --max-time 5 -o /dev/null http://169.254.10.1:8080/; then
      echo "link-local address reachable from the unit" >&2
      exit 1
    fi

    echo PROBE-OK > /var/lib/galactus/probe-ok
    # Type=notify: readiness must come from the main process, so become a
    # process that sends READY=1 and then idles.
    exec ${py} -c 'import os, socket, time
    a = os.environ["NOTIFY_SOCKET"]
    a = "\0" + a[1:] if a.startswith("@") else a
    socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM).sendto(b"READY=1", a)
    time.sleep(1e9)'
  '';

  # internal/sandbox's tests as a binary, run under a copy of the hardened
  # unit (probe = false only: needs the package to compile).
  sandboxTests = galactusd.overrideAttrs (old: {
    pname = "galactus-sandbox-tests";
    subPackages = [ ];
    doCheck = false;
    buildPhase = ''
      runHook preBuild
      export HOME=$TMPDIR
      export GOFLAGS=''${GOFLAGS//-trimpath/}
      go test -c -o sandbox.test ./internal/sandbox
      runHook postBuild
    '';
    installPhase = "install -Dm755 sandbox.test $out/bin/sandbox.test";
    postInstall = "";
    postBuild = "";
    outputs = [ "out" ];
  });

  fakeNode = pkgs.writeShellScriptBin "galactus-node" ''
    test "$1" = run || { echo "expected 'galactus-node run', got: $*" >&2; exit 2; }
    exec sleep infinity
  '';
in
pkgs.testers.runNixOSTest {
  name = if probe then "galactus-sandbox-probe" else "galactus";

  nodes.server =
    { config, ... }:
    {
      imports = [ modules.galactus ];
      virtualisation.memorySize = 2048;
      services.galactus = {
        enable = true;
        package = if probe then probeScript else galactusd;
        cliPackage = if probe then fakeAgent "galactus" else galactus;
        # *.localhost makes Caddy use its internal CA instead of ACME.
        inherit domain previewDomain;
        reverseProxy = "caddy";
        # The ask stand-in: approves "allowed-*" hosts so routing can be
        # checked, forwards everything else to galactusd's real endpoint
        # (probe = false) and logs every question.
        previewTlsAskUrl = "http://127.0.0.1:${toString askPort}/internal/tls-check";
        github.owner = "example";
        agents = {
          claude = fakeAgent "claude";
          codex = fakeAgent "codex";
          antigravity = fakeAgent "agy";
        };
        sandbox = {
          cpuQuota = 1;
          memoryMax = "512M";
        };
      };

      # The probe reports READY=1 only at its end, after the test script
      # has authorised its key; the default 90 s start timeout is too short.
      systemd.services.galactus.serviceConfig.TimeoutStartSec = lib.mkIf probe "10min";

      # The SSH "deployment target" of the probe.
      services.openssh.enable = true;

      environment.systemPackages = [
        pkgs.curl
        pkgs.openssl
        pkgs.python3
      ];

      systemd.services.fake-ask = {
        wantedBy = [ "multi-user.target" ];
        before = [ "caddy.service" ];
        serviceConfig.ExecStart = lib.escapeShellArgs (
          [
            py
            helpers
            "ask"
            (toString askPort)
            "/run/fake-ask.log"
          ]
          ++ lib.optional (!probe) "http://127.0.0.1:8420/internal/tls-check"
        );
      };

      # A link-local "metadata service" the unit must not reach.
      systemd.services.fake-metadata = {
        wantedBy = [ "multi-user.target" ];
        path = [ pkgs.iproute2 ];
        preStart = "ip addr add 169.254.10.1/32 dev lo || true";
        serviceConfig.ExecStart = "${py} -m http.server --bind 169.254.10.1 --directory /var/empty 8080";
      };

      # In place of galactusd's listener while the probe runs.
      systemd.services.fake-ui = lib.mkIf probe {
        wantedBy = [ "multi-user.target" ];
        before = [ "caddy.service" ];
        serviceConfig.ExecStart = lib.escapeShellArgs [
          py
          helpers
          "ui"
          "8420"
          "/run/fake-ui.log"
        ];
      };

      # The real sandbox code under the same unit settings as galactusd.
      systemd.services.galactus-sandbox-check =
        let
          g = config.systemd.services.galactus;
        in
        lib.mkIf (!probe) {
          inherit (g) path;
          environment = removeAttrs g.environment [ "PATH" ];
          serviceConfig =
            removeAttrs g.serviceConfig [
              "ExecStartPre"
              "NotifyAccess"
            ]
            // {
              Type = "oneshot";
              Restart = "no";
              ExecStart = "${sandboxTests}/bin/sandbox.test -test.v -test.count=1 -test.run '^(TestSandbox|TestDisabled)'";
            };
        };
    };

  nodes.node =
    { ... }:
    {
      imports = [ modules.galactus-node ];
      virtualisation.memorySize = 1536;
      services.galactus-node = {
        enable = true;
        package = if probe then fakeNode else galactus-node;
      };
    };

  testScript = ''
    start_all()

    def curl(host, path, extra=""):
        return f"curl -sk --resolve {host}:443:127.0.0.1 {extra} https://{host}{path}"

    with subtest("node: rootless podman for the dedicated user"):
        node.wait_for_unit("multi-user.target")
        node.succeed("grep -q '^galactus-node:' /etc/subuid /etc/subgid")
        node.succeed("test -e /var/lib/systemd/linger/galactus-node")
        uid = node.succeed("id -u galactus-node").strip()
        node.wait_for_unit(f"user@{uid}.service")
        ctrl = node.succeed(f"cat /sys/fs/cgroup/user.slice/user-{uid}.slice/user@{uid}.service/cgroup.controllers")
        assert "cpu" in ctrl.split() and "memory" in ctrl.split(), ctrl
        node.succeed("id -nG galactus-node | grep -qw render")
        node.succeed("grep -E '^ExecStart=.*/galactus-node.? run' /etc/systemd/user/galactus-node.service")
        info = node.succeed("systemd-run -M galactus-node@ --user --pipe --wait --quiet /run/current-system/sw/bin/podman info --format '{{.Host.Security.Rootless}} {{.Host.CgroupsVersion}} {{.Host.CgroupControllers}}'")
        print(info)
        assert info.startswith("true v2"), info
        assert "cpu" in info and "memory" in info, info

    server.wait_for_unit("caddy.service")
    server.wait_for_open_port(443)
    server.wait_for_unit("fake-ask.service")
    server.wait_for_open_port(${toString askPort})

    with subtest("caddy: the admin API is a root/caddy-only unix socket"):
        server.fail("ss -ltnH | grep -E ':2019\\b'")
        server.fail("curl -s --max-time 3 http://127.0.0.1:2019/config/")
        server.succeed("test \"$(stat -c %a:%U /run/caddy)\" = 700:caddy")
        server.succeed("test \"$(stat -c %a:%U /run/caddy/admin.sock)\" = 600:caddy")
        # Alive for root, which is what makes `systemctl reload caddy` work ...
        server.succeed("curl -sf --unix-socket /run/caddy/admin.sock http://localhost/config/ | grep -q '\"apps\"'")
        server.succeed("systemctl reload caddy.service")
        server.wait_for_open_port(443)
        # ... and closed to the service user, and so to every session.
        server.fail("su -s /bin/sh galactus -c 'curl -s --max-time 3 --unix-socket /run/caddy/admin.sock http://localhost/config/'")
        server.fail("su -s /bin/sh galactus -c 'curl -s --max-time 3 http://127.0.0.1:2019/config/'")

    with subtest("previews: unknown hosts get no certificate"):
        # The handshake fails because the ask endpoint says no.
        status, out = server.execute(curl("denied-1.${previewDomain}", "/") + " -o /dev/null -w '%{http_code}'")
        assert status != 0, (status, out)
        server.wait_until_succeeds("grep -q 'ask domain=denied-1.${previewDomain}' /run/fake-ask.log", timeout=30)
        print(server.succeed("cat /run/fake-ask.log"))
  ''
  + (
    if probe then
      ''
        server.wait_for_unit("fake-ui.service")
        server.wait_for_open_port(8420)

        with subtest("server: bubblewrap, cgroups, nix, ssh, link-local under the hardened unit"):
            # Type=notify: the unit becomes active only when the probe is
            # done, so feed the probe first and wait for the unit last.
            server.wait_for_unit("sshd.service")
            server.wait_for_unit("fake-metadata.service")
            # Root reaches the link-local address the unit must not reach.
            server.wait_until_succeeds("curl -sf --max-time 3 http://169.254.10.1:8080/ > /dev/null", timeout=60)
            server.wait_for_file("/var/lib/galactus/probe-pubkey", timeout=120)
            server.succeed("install -d -m 700 /root/.ssh && cat /var/lib/galactus/probe-pubkey >> /root/.ssh/authorized_keys && touch /var/lib/galactus/authorized")
            server.wait_for_file("/var/lib/galactus/probe-ok", timeout=180)
            print(server.succeed("cat /var/lib/galactus/probe.log"))
            server.wait_for_unit("galactus.service")
            server.succeed("systemctl show galactus.service -p Type | grep -q notify")
            server.succeed("journalctl -u galactus.service | grep -q 'probe: configuration ok'")
            server.succeed("systemctl show galactus.service -p User | grep -q galactus")
            # Keys and state are private to the service user.
            server.succeed("test \"$(stat -c %a:%U /var/lib/galactus)\" = 700:galactus")
            server.succeed("test \"$(stat -c %a /var/lib/galactus/deploy/keys)\" = 700")
            server.succeed("test \"$(stat -c %a /var/lib/galactus/deploy/keys/probe)\" = 600")
            server.fail("su -s /bin/sh nobody -c 'cat /var/lib/galactus/deploy/keys/probe'")
            server.fail("su -s /bin/sh nobody -c 'ls /var/lib/galactus'")

        with subtest("UI site: proxied with Host and X-Forwarded-For"):
            out = server.succeed(curl("${domain}", "/hello"))
            assert out.strip() == "host=${domain} xff=127.0.0.1 path=/hello", out
            issuer = server.succeed("openssl s_client -connect 127.0.0.1:443 -servername ${domain} </dev/null 2>/dev/null | openssl x509 -noout -issuer")
            assert "Caddy Local Authority" in issuer, issuer

        with subtest("UI site: /internal/ never reaches galactusd"):
            for p in ["/internal/tls-check?domain=x.${previewDomain}", "/internal", "/INTERNAL/tls-check", "/%69nternal/tls-check"]:
                code = server.succeed(curl("${domain}", p) + " -o /dev/null -w '%{http_code}'")
                assert code == "404", (p, code)
            server.fail("grep -i 'internal' /run/fake-ui.log")

        with subtest("UI site: Server-Sent Events are not buffered"):
            # The backend sends one event and then waits 30 s: it must arrive
            # long before that.
            _, out = server.execute(curl("${domain}", "/sse", "-N --max-time 5"))
            assert "data: first" in out and "data: second" not in out, out

        with subtest("UI site: WebSockets"):
            server.succeed("${py} ${helpers} ws ${domain} /ws")

        with subtest("previews: own host, on-demand certificate, same proxying"):
            host = "allowed-1.${previewDomain}"
            out = server.succeed(curl(host, "/page"))
            assert out.strip() == f"host={host} xff=127.0.0.1 path=/page", out
            server.succeed(f"grep -q 'ask domain={host} approved' /run/fake-ask.log")
            # A certificate for exactly this host, not a wildcard, not the UI's.
            san = server.succeed(f"openssl s_client -connect 127.0.0.1:443 -servername {host} </dev/null 2>/dev/null | openssl x509 -noout -ext subjectAltName")
            assert f"DNS:{host}" in san and "*" not in san and "${domain}" not in san, san
            _, out = server.execute(curl(host, "/sse", "-N --max-time 5"))
            assert "data: first" in out and "data: second" not in out, out
            server.succeed(f"${py} ${helpers} ws {host} /ws")
            # /internal/ on a preview host belongs to the previewed app.
            out = server.succeed(curl(host, "/internal/x"))
            assert out.strip() == f"host={host} xff=127.0.0.1 path=/internal/x", out
            # The UI host is not served by the preview site and vice versa.
            server.fail(curl("${previewDomain}", "/") + " -f")
      ''
    else
      ''
        with subtest("server: galactusd up behind caddy"):
            server.wait_for_unit("galactus.service")
            server.wait_for_open_port(8420)
            server.wait_for_open_port(8421)
            server.succeed("curl -sf http://127.0.0.1:8420/api/v1/auth/state | grep -q setup_needed")
            server.succeed(curl("${domain}", "/api/v1/auth/state", "-f") + " | grep -q setup_needed")
            server.succeed("journalctl -u galactus.service | grep -qi 'setup token'")

        with subtest("server: /internal/ is loopback only"):
            code = server.succeed(curl("${domain}", "/internal/tls-check?domain=x.${previewDomain}") + " -o /dev/null -w '%{http_code}'")
            assert code == "404", code
            # galactusd itself refuses names that are not existing previews.
            for d in ["nope.${previewDomain}", "${domain}", "example.org"]:
                code = server.succeed(f"curl -s -o /dev/null -w '%{{http_code}}' 'http://127.0.0.1:8420/internal/tls-check?domain={d}'")
                assert not code.startswith("2"), (d, code)
            # ... and Caddy did ask galactusd about the denied host above.
            server.succeed("grep -q 'ask domain=denied-1.${previewDomain} forwarded' /run/fake-ask.log")

        with subtest("server: the preview wildcard site routes to galactusd"):
            host = "allowed-1.${previewDomain}"
            code = server.succeed(curl(host, "/") + " -o /dev/null -w '%{http_code}'")
            print("preview host answered", code)
            # Any answer of galactusd (redirect to the UI, 404 for an unknown
            # preview) proves the route; 502 would mean Caddy found nothing.
            assert code not in ("000", "502", "503", "504"), code
            san = server.succeed(f"openssl s_client -connect 127.0.0.1:443 -servername {host} </dev/null 2>/dev/null | openssl x509 -noout -ext subjectAltName")
            assert f"DNS:{host}" in san and "*" not in san, san

        with subtest("server: the node port is galactusd's own mutual TLS"):
            out = server.succeed("openssl s_client -connect 127.0.0.1:8421 -servername ${domain} -state </dev/null 2>&1 || true")
            print(out)
            assert "certificate request" in out.lower(), "no client certificate requested on the node port"
            issuer = server.succeed("openssl s_client -connect 127.0.0.1:8421 -servername ${domain} </dev/null 2>/dev/null | openssl x509 -noout -issuer")
            assert "Caddy" not in issuer, issuer
            server.succeed("ss -ltnp 'sport = :8421' | grep -q galactusd")
            server.fail("ss -ltnp 'sport = :8421' | grep -q caddy")

        with subtest("server: service and sandbox PATH have the agent tools"):
            pid = server.succeed("systemctl show -p MainPID --value galactus.service").strip()
            env = server.succeed(f"tr '\\0' '\\n' < /proc/{pid}/environ")
            path = next(l for l in env.splitlines() if l.startswith("PATH="))[5:]
            sbpath = next(l for l in env.splitlines() if l.startswith("GALACTUS_SANDBOX_PATH="))[22:]
            for t in ["git", "rg", "jq", "curl", "ssh", "nix", "restic", "claude", "codex", "agy", "galactus", "bwrap"]:
                server.succeed(f"PATH='{path}' command -v {t}")
            for t in ["git", "rg", "jq", "curl", "ssh", "nix", "restic", "claude", "codex", "agy", "galactus"]:
                server.succeed(f"PATH='{sbpath}' command -v {t}")

        with subtest("server: sandboxes under the hardened unit (internal/sandbox tests)"):
            status, out = server.execute("systemctl start galactus-sandbox-check.service; journalctl -u galactus-sandbox-check.service -o cat --no-pager")
            print(out)
            server.succeed("systemctl show galactus-sandbox-check.service -p Result | grep -q success")
            assert "--- FAIL" not in out, "sandbox tests failed"
            for t in ["TestSandboxVisibility", "TestSandboxLimits", "TestSandboxPTY"]:
                assert f"--- PASS: {t}" in out, f"{t} did not pass (skipped?)"
            assert "galactus-sandbox-check.service/" in out, "session cgroup not under the delegated unit"

        with subtest("node: the helper runs `galactus-node run` and waits for enrolment"):
            node.wait_until_succeeds("journalctl _SYSTEMD_USER_UNIT=galactus-node.service --no-pager | grep -q 'not enrolled'", timeout=60)
      ''
  );
}
