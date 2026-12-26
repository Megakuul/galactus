# NixOS VM test of servers that take over from each other
# (internal/clusteragent, docs/cluster.md "When a server dies"), with the real
# agent, systemd, WireGuard and Caddy.
#
# Galactus is the test driver on "control". It runs only while a command of it
# does, so between two commands Galactus is away.
#
# What is proven:
#   1. the agent reaches the servers, and a service with data gets a copy;
#   2. its server loses power while Galactus is away: another one goes on with
#      the copy, and every server that is left leads there;
#   3. the dead server comes back, still without Galactus: it starts nothing of
#      its old data, saves none of it, and leads requests to the new place;
#   4. Galactus comes back, records that, and restarts nothing;
#   5. a server that is only cut off from the others stops the service before
#      another one starts it;
#   6. a service stops when its agent does not come back.
{
  pkgs,
  driver,
  agent,
}:

let
  inherit (pkgs) lib;
  system = pkgs.stdenv.hostPlatform.system;
  sw = "/run/current-system/sw/bin";
  drv = "${driver}/bin/deploy-vmtest --prod-backup-repo sftp:root@control.test:/var/lib/restic --prod-backup-password-file /etc/restic-pw --agent ${agent}";

  # Counts up a file with every "/add" and says what it is at.
  app = pkgs.writeText "app.py" ''
    #!${sw}/python3
    import http.server, os, socket, threading
    p = os.environ.get("STATE_DIRECTORY", "/nonexistent") + "/count"
    lock = threading.Lock()
    class H(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            with lock:
                n = int(open(p).read()) if os.path.exists(p) else 0
                if self.path == "/add":
                    n += 1
                    open(p, "w").write(str(n))
            self.send_response(200)
            self.end_headers()
            self.wfile.write(f"{socket.gethostname()} {n}".encode())
    http.server.ThreadingHTTPServer((os.environ["HOST"], int(os.environ["PORT"])), H).serve_forever()
  '';
  flake = pkgs.writeText "flake.nix" ''
    {
      outputs = { self }: {
        packages.${system}.app = derivation {
          name = "app";
          system = "${system}";
          builder = "/tools/sh";
          PATH = "/tools";
          args = [ "-c" "mkdir -p $out/bin; cp ''${./app.py} $out/bin/app; chmod 755 $out/bin/app" ];
        };
      };
    }
  '';
  declaration = pkgs.writeText "galactus.json" (
    builtins.toJSON {
      version = 1;
      cluster.services = {
        web = {
          package = "app";
          domains = [ "web.test" ];
          health_path = "/";
        };
        data = {
          package = "app";
          domains = [ "data.test" ];
          persistent = true;
          health_path = "/";
        };
      };
    }
  );
  machine =
    { nodes, ... }:
    {
      imports = [ ../cluster-base.nix ];
      virtualisation.memorySize = 1536;
      virtualisation.writableStore = true;
      virtualisation.writableStoreUseTmpfs = false;
      services.galactus-cluster-machine = {
        enable = true;
        proxyGlobalConfig = "local_certs";
      };
      nix.settings = {
        extra-sandbox-paths = [ "/tools=${pkgs.pkgsStatic.busybox}/bin" ];
        substituters = lib.mkForce [ ];
      };
      environment.systemPackages = [ pkgs.python3 ];
      networking.hosts.${nodes.control.networking.primaryIPAddress} = [ "control.test" ];
    };
in
pkgs.testers.runNixOSTest {
  name = "galactus-failover";
  globalTimeout = 60 * 60;

  nodes = {
    control = {
      environment.systemPackages = [
        pkgs.git
        pkgs.restic
        pkgs.openssh
      ];
      services.openssh.enable = true;
      environment.etc."restic-pw".text = "production-password";
    };
    m1 = machine;
    m2 = machine;
    m3 = machine;
  };

  testScript = ''
    import json, time

    DRV = "${drv}"
    start_all()
    servers = {"m1": m1, "m2": m2, "m3": m3}
    for m in [control, *servers.values()]:
        m.wait_for_unit("sshd.service")

    def cluster():
        return json.loads(control.succeed(f"{DRV} cluster main"))

    def where(name):
        c = cluster()
        at = next(s["machine_id"] for s in c["services"] if s["name"] == name)
        return next(m["name"] for m in c["machines"] if m["id"] == at)

    def ask(server, path="/", name="data"):
        return f"curl -skf --max-time 5 --connect-to {name}.test:443:{server}:443 https://{name}.test{path}"

    def active(m):
        return m.execute(f"systemctl is-active {UNIT}")[1].strip()

    with subtest("a cluster with a service that keeps data"):
        control.succeed("mkdir -p /root/repo /var/lib/restic && cd /root/repo && git init -q -b main . && git config user.email t@t && git config user.name t")
        control.succeed("cp ${flake} /root/repo/flake.nix; cp ${declaration} /root/repo/galactus.json; cp ${app} /root/repo/app.py; cd /root/repo && git add -A && git commit -qm one")
        control.succeed("mkdir -p /var/lib/galactus/projects/demo && git clone -q --bare /root/repo /var/lib/galactus/projects/demo/repo.git")
        key = control.succeed(f"{DRV} keygen k").strip()
        control.succeed("ssh-keygen -q -t ed25519 -N ''' -f /root/.ssh/id_ed25519; cat /root/.ssh/id_ed25519.pub >> /root/.ssh/authorized_keys")
        private = control.succeed("cat /root/.ssh/id_ed25519")
        for m in servers.values():
            m.succeed(f"mkdir -p -m 700 /root/.ssh; echo '{key}' >> /root/.ssh/authorized_keys; cat > /root/.ssh/id_ed25519 <<'E'\n{private}E\nchmod 600 /root/.ssh/id_ed25519; ssh-keyscan control.test > /root/.ssh/known_hosts 2>/dev/null")
        control.succeed(f"{DRV} create main")
        for n in servers:
            control.succeed(f"{DRV} join main {n} {n} >&2")
        control.succeed("""echo '{"KEY": "it needs this"}' > /root/secrets.json""", f"{DRV} secrets main /root/secrets.json; rm /root/secrets.json")
        print(control.succeed(f"{DRV} --skip-backup deploy main 2>&1", timeout=600))
        print(control.succeed(f"{DRV} copy main data 1 2>&1", timeout=400))
        UNIT = "galactus-app-" + next(s["id"] for s in cluster()["services"] if s["name"] == "data")
        first = where("data")
        for m in servers.values():
            m.succeed("systemctl is-active galactus-cluster-agent")
            assert m.succeed("stat -c %a /var/lib/galactus-cluster/agent/config.json").strip() == "600"

    with subtest("its server loses power while Galactus is away"):
        # Written all the time, so that the copy is made of something that changes.
        control.succeed(f"systemd-run --unit adding ${sw}/bash -c 'while :; do PATH=${sw} {ask(first, '/add')}; ${sw}/sleep 0.05; done'")
        time.sleep(75)
        control.succeed("systemctl stop adding")
        had = int(control.succeed(ask(first)).split()[1])
        assert had > 100, had
        servers[first].crash()
        died = time.time()
        left = [n for n in servers if n != first]
        for n in left:
            control.wait_until_succeeds(ask(n), timeout=330)
        print(f"it was down for {time.time() - died:.0f} seconds")
        second, got = control.succeed(ask(left[0])).split()
        print(f"{got} of {had} on {second}")
        assert second in left and 0 < int(got) <= had, (second, got)
        for n in left:
            assert control.succeed(ask(n)).split()[0] == second
            control.succeed(ask(n, name="web"))
        assert sum(active(servers[n]) == "active" for n in left) == 1
        control.succeed(ask(second, "/add"))
        now = int(control.succeed(ask(second)).split()[1])
        pid = servers[second].succeed(f"systemctl show -P MainPID {UNIT}")
        servers[second].succeed(f"tr '\\0' '\\n' < /proc/{pid.strip()}/environ | grep -Fx 'KEY=it needs this'")
        assert set(servers[second].succeed("stat -c %a:%U /var/lib/galactus-cluster/secrets/*").split()) == {"600:root"}

    with subtest("it comes back, still without Galactus"):
        servers[first].start()
        servers[first].wait_until_succeeds(f"test -e /var/lib/galactus-cluster/agent/lost/{UNIT.removeprefix('galactus-app-')}", timeout=120)
        time.sleep(100)
        assert active(servers[first]) != "active"
        servers[first].fail(f"journalctl -b -o cat -u {UNIT} | grep Started")
        assert control.succeed(ask(first)).split() == [second, str(now)]
        assert "copy" not in servers[first].succeed("ls /var/lib/galactus-deploy/projects/*/ 2>/dev/null || true")
        servers[first].fail(f"ls /var/lib/galactus-deploy/projects/{UNIT.removeprefix('galactus-app-')}/backup.env")

    with subtest("Galactus comes back"):
        print(control.succeed(f"{DRV} watch main data 2>&1", timeout=300))
        assert where("data") == second
        print(control.succeed(f"{DRV} copy main data 1 2>&1", timeout=400))
        assert servers[second].succeed(f"systemctl show -P MainPID {UNIT}") == pid, "it was restarted"
        servers[first].fail(f"ls /etc/systemd/system.control/{UNIT}.service")
        assert int(control.succeed(ask(first)).split()[1]) == now
        restored = next(s for s in cluster()["services"] if s["name"] == "data")["restored"]
        assert restored["copy"] and restored["machine"] == first, restored

    with subtest("a server that is cut off stops before another one starts"):
        servers[second].succeed("systemd-run --unit cut ${sw}/bash -c '${sw}/ip link set galactus0 down'")
        others = [n for n in servers if n != second]
        both = 0
        for _ in range(330):
            on = [n for n in servers if active(servers[n]) == "active"]
            assert len(on) < 2, on
            if on and on[0] != second:
                break
            time.sleep(1)
        else:
            raise Exception("nobody went on with it")
        third = on[0]
        control.wait_until_succeeds(ask(third), timeout=60)
        assert int(control.succeed(ask(third)).split()[1]) == now
        servers[second].succeed("systemctl restart galactus-cluster-net")
        servers[second].wait_until_succeeds(f"test -e /var/lib/galactus-cluster/agent/lost/{UNIT.removeprefix('galactus-app-')}", timeout=60)
        assert active(servers[second]) != "active"
        print(control.succeed(f"{DRV} watch main data 2>&1", timeout=300))
        print(control.succeed(f"{DRV} copy main data 1 2>&1", timeout=400))

    with subtest("an agent that does not come back"):
        m = servers[third]
        m.succeed("systemctl kill -s KILL galactus-cluster-agent; sleep 3; systemctl is-active galactus-cluster-agent")
        assert active(m) == "active", "it stopped although the agent came back"
        m.succeed("chmod -x /var/lib/galactus-cluster/agent/bin/*; systemctl kill -s KILL galactus-cluster-agent")
        m.wait_until_succeeds(f"! systemctl is-active {UNIT}", timeout=125)
        last = [n for n in servers if n != third]
        control.wait_until_succeeds(ask(last[0]), timeout=300)
        assert active(m) != "active"
        assert int(control.succeed(ask(last[0])).split()[1]) == now
  '';
}
