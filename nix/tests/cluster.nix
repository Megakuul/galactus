# NixOS VM test of clusters (docs/cluster.md) with real
# components: WireGuard, Caddy, systemd, nix, restic, and internal/deploy
# through its test driver.
#
#   control     holds the project, the SSH key and the backup repository
#   m1 m2 m3    servers with nix/cluster-base.nix
#
# What is proven:
#   1. machines join, and a deploy places both services of a project;
#   2. every machine answers for the domain, wherever the service runs;
#   3. a service reaches its sibling over the private network;
#   4. a version that does not start is taken back;
#   5. a persistent service moves with its data;
#   6. a reboot brings a machine's services back without the control plane;
#   7. a machine that dies loses its stateless service to another one, and
#      its persistent service is started elsewhere from the backup;
#   8. backups set up in the console reach the servers without a deployment,
#      run there on their own, and leave them when they are switched off;
#   9. the control plane passes requests for the project's address on over SSH;
#  10. another cluster has nothing of all this, and an empty one can go.
#
# There is no network: the project's flake has no inputs and builds with a
# busybox that the build sandbox of the machines has under /tools.
{ pkgs, driver }:

let
  lib = pkgs.lib;
  sw = "/run/current-system/sw/bin";

  # Answers with its version and the machine it runs on. "/data" asks the
  # sibling; with a state directory, "/add" counts up a file in it.
  app = pkgs.writeText "app.py" ''
    #!${sw}/python3
    import http.server, os, socket, sys, urllib.request
    VERSION = "@version@"
    if VERSION == "broken":
        sys.exit("cannot start")
    state = os.environ.get("STATE_DIRECTORY")
    class H(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            out = VERSION + " " + socket.gethostname()
            if self.path == "/data":
                out = urllib.request.urlopen("http://" + os.environ["GALACTUS_DATA_ADDR"] + "/", timeout=5).read().decode()
            if state:
                p = state + "/count"
                n = int(open(p).read()) if os.path.exists(p) else 0
                if self.path == "/add":
                    n += 1
                    open(p, "w").write(str(n))
                out += " %d" % n
            self.send_response(200)
            self.end_headers()
            self.wfile.write(out.encode())
    http.server.ThreadingHTTPServer((os.environ["HOST"], int(os.environ["PORT"])), H).serve_forever()
  '';
  flake = pkgs.writeText "flake.nix" ''
    {
      outputs = { self }: {
        packages.${pkgs.stdenv.hostPlatform.system}.app = derivation {
          name = "app";
          system = "${pkgs.stdenv.hostPlatform.system}";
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
          domains = [ "demo.test" ];
          health_path = "/";
          health_timeout_seconds = 15;
        };
        data = {
          package = "app";
          persistent = true;
          health_path = "/";
          health_timeout_seconds = 15;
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
      virtualisation.writableStoreUseTmpfs = false; # what is built survives the reboot
      system.switch.enable = true; # off in test nodes, on everywhere else
      services.galactus-cluster-machine = {
        enable = true;
        proxyGlobalConfig = "local_certs";
      };
      nix.settings = {
        extra-sandbox-paths = [ "/tools=${pkgs.pkgsStatic.busybox}/bin" ];
        substituters = lib.mkForce [ ];
      };
      environment.systemPackages = [ pkgs.python3 ];
    };
in
pkgs.testers.runNixOSTest {
  name = "galactus-cluster";

  nodes = {
    control = {
      environment.systemPackages = [
        driver
        pkgs.git
        pkgs.openssh
      ];
      # One repository all machines reach.
      services.restic.server = {
        enable = true;
        listenAddress = "8000";
        extraFlags = [ "--no-auth" ];
      };
      networking.firewall.allowedTCPPorts = [ 8000 ];
    };
    m1 = machine;
    m2 = machine;
    m3 = machine;
  };

  testScript =
    { nodes, ... }:
    let
      ip = n: nodes.${n}.networking.primaryIPAddress;
    in
    ''
      import json

      DRV = "deploy-vmtest --data /var/lib/galactus"
      ADDR = {"m1": "${ip "m1"}", "m2": "${ip "m2"}", "m3": "${ip "m3"}"}
      servers = {"m1": m1, "m2": m2, "m3": m3}

      def cluster(name="hetzer"):
          return json.loads(control.succeed(f"{DRV} cluster {name}"))

      def where(service):
          v = cluster()
          names = {m["id"]: m["name"] for m in v["machines"]}
          return next(names[s["machine_id"]] for s in v["services"] if s["name"] == service)

      def ask(machine, path="/"):
          return f"curl -ksS --max-time 25 --resolve demo.test:443:{ADDR[machine]} https://demo.test{path}"

      def commit(version):
          control.succeed(
              f"cd /root/demo && sed 's/@version@/{version}/' ${app} > app.py && git add -A && git commit -qm {version} && git push -q origin HEAD:main"
          )

      start_all()
      for m in servers.values():
          m.wait_for_unit("sshd.service")
      control.wait_for_unit("multi-user.target")
      control.succeed(
          "git config --global user.email test@example.org; git config --global user.name test",
          "git init -q --bare /var/lib/galactus/projects/demo/repo.git",
          "git init -q -b main /root/demo && git -C /root/demo remote add origin /var/lib/galactus/projects/demo/repo.git",
          "cp ${flake} /root/demo/flake.nix; cp ${declaration} /root/demo/galactus.json",
      )
      key = control.succeed(f"{DRV} keygen servers").strip()
      for m in servers.values():
          m.succeed(f"mkdir -p /root/.ssh && echo '{key}' >> /root/.ssh/authorized_keys")

      with subtest("machines join and find each other"):
          control.succeed(f"{DRV} create hetzer", f"{DRV} create spare")
          for name in servers:
              control.succeed(f"{DRV} join hetzer {name} {ADDR[name]}")
          m1.wait_until_succeeds("ping -c 1 -W 2 10.87.0.2 && ping -c 1 -W 2 10.87.0.3", timeout=60)

      with subtest("a deploy runs the services, and every machine answers for them"):
          commit("v1")
          # It keeps data, so there have to be backups first.
          assert "backup" in control.fail(f"{DRV} deploy hetzer 2>&1")
          repo = "rest:http://${ip "control"}:8000/projects"
          print(control.succeed(f"{DRV} set-backups {repo} 04:30 2>&1"))
          print(control.succeed(f"{DRV} deploy hetzer 2>&1"))
          for name in servers:
              assert control.succeed(ask(name)) == f"v1 {where('web')}"
              assert control.succeed(ask(name, "/data")) == f"v1 {where('data')} 0"
          # The control plane reaches it for the project's address.
          assert control.succeed(f"{DRV} ask demo /") == f"v1 {where('web')}"
          # Another domain gets no certificate.
          control.fail(f"curl -ksS --resolve other.test:443:{ADDR['m1']} https://other.test/")
          # The services' ports are not reachable from outside the tunnel.
          port = next(s["port"] for s in cluster()["services"] if s["name"] == "web")
          control.fail(f"curl -sS --max-time 5 http://{ADDR[where('web')]}:{port}/")

      with subtest("a version that does not start is taken back"):
          commit("broken")
          status, out = control.execute(f"{DRV} deploy hetzer 2>&1")
          print(out)
          assert status != 0 and "cannot start" in out, out
          assert control.succeed(ask("m1")).startswith("v1 ")

      with subtest("a persistent service moves with its data"):
          holder, port = where("data"), next(s["port"] for s in cluster()["services"] if s["name"] == "data")
          address = next(m["address"] for m in cluster()["machines"] if m["name"] == holder)
          for _ in range(3):
              m1.succeed(f"curl -sSf http://{address}:{port}/add")
          to = next(n for n in servers if n not in (holder, where("web")))
          print(control.succeed(f"{DRV} move hetzer data {to} 2>&1"))
          assert control.succeed(ask("m1", "/data")) == f"v1 {to} 3"
          assert control.succeed(f"{DRV} ask demo /data") == f"v1 {to} 3"

      with subtest("changed backup settings reach the servers without a deployment"):
          holder = servers[where("data")]
          holder.succeed("systemctl show -p TimersCalendar galactus-backup.timer | grep -q 04:30")
          # The run of the timer, which needs nobody.
          before = len(json.loads(control.succeed(f"{DRV} snapshots hetzer")))
          holder.succeed("systemctl start galactus-backup.service")
          assert len(json.loads(control.succeed(f"{DRV} snapshots hetzer"))) == before + 1
          status = json.loads(control.succeed(f"{DRV} status hetzer"))
          assert status["configured"] and not status.get("last_error"), status
          # Off, the server has the password no more; what is there stays.
          files = "/var/lib/galactus-deploy/projects/*/backup.env"
          holder.succeed(f"ls {files}")
          control.succeed(f"{DRV} set-backups {repo} off")
          holder.fail(f"ls {files}")
          assert len(json.loads(control.succeed(f"{DRV} snapshots hetzer"))) == before + 1
          control.fail(f"{DRV} backup hetzer")
          print(control.succeed(f"{DRV} set-backups {repo} 05:45 2>&1"))
          holder.succeed(f"ls {files}")
          holder.succeed("systemctl show -p TimersCalendar galactus-backup.timer | grep -q 05:45")

      with subtest("a second deploy backs up first"):
          commit("v2")
          out = control.succeed(f"{DRV} deploy hetzer 2>&1")
          print(out)
          assert control.succeed(ask("m2", "/data")) == f"v2 {where('data')} 3"

      with subtest("a reboot brings the services back on its own"):
          name = where("web")
          servers[name].shutdown()
          servers[name].start()
          control.wait_until_succeeds(f"{ask(name)} | grep -q '^v2 {name}'", timeout=180)

      with subtest("a machine that dies"):
          # Both services on one machine, the one that is going to die.
          gone = where("web")
          if where("data") != gone:
              print(control.succeed(f"{DRV} move hetzer data {gone} 2>&1"))
          commit("v3")
          control.succeed(f"{DRV} deploy hetzer 2>&1")
          servers[gone].crash()
          print(control.succeed(f"{DRV} watch hetzer web 2>&1", timeout=900))
          now = where("web")
          assert now != gone
          assert control.succeed(ask(now)) == f"v3 {now}"
          assert where("data") == gone, "a persistent service must not move by itself"
          print(control.succeed(f"{DRV} move hetzer data {now} backup 2>&1"))
          assert control.succeed(ask(now, "/data")) == f"v3 {now} 3"

      with subtest("the other cluster stayed empty and can be deleted"):
          other = cluster("spare")
          assert not other["machines"] and not other["services"], other
          control.fail(f"{DRV} deploy spare")
          control.succeed(f"{DRV} delete spare")
          control.fail(f"{DRV} cluster spare", f"{DRV} delete hetzer")
    '';
}
