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
#  10. with a domain of its own, every machine answers for the project's
#      address with one certificate, whichever of them the certificate
#      authority's check reached; the login is asked for at the control plane,
#      and what is open to everyone needs neither it nor the control plane;
#      a domain of the user's own goes from the certificate of each machine to
#      one for all of them, and stays reachable;
#  11. a machine updates its base system by itself: not during a deployment,
#      without restarting services, and back if SSH is gone afterwards; it
#      restarts for a new kernel only while the other machines answer;
#  12. a persistent service starts from its backup by itself if the user chose
#      so; the machines that come back run no second copy and make no backups;
#  13. a server from before there were updates gets them from the control plane:
#      not during a deployment, back if SSH is gone afterwards and then not on
#      the next server, by hand once it works, and not where they are off;
#  14. a secret reaches exactly the service that lists it, as it was entered,
#      and nothing else: no unit, no log, no other user of the machine; a new
#      value restarts the service, and it comes with it to another machine;
#  15. another cluster has nothing of all this, and an empty one can go.
#
# There is no network: the project's flake has no inputs and builds with a
# busybox that the build sandbox of the machines has under /tools.
{ pkgs, driver }:

let
  lib = pkgs.lib;
  sw = "/run/current-system/sw/bin";

  # Answers with its version and the machine it runs on. "/data" asks the
  # sibling; with a state directory, "/add" counts up a file in it; "/key" is
  # its secret. As careless apps do, it prints that.
  app = pkgs.writeText "app.py" ''
    #!${sw}/python3
    import base64, http.server, os, socket, sys, urllib.request
    VERSION = "@version@"
    key = os.environ.get("APP_KEY", "")
    print("the key is", key, flush=True)
    state = os.environ.get("STATE_DIRECTORY")
    if VERSION == "broken" and not state:
        sys.exit("cannot start")
    class H(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            out = VERSION + " " + socket.gethostname()
            if self.path == "/key":
                out = base64.b64encode(key.encode()).decode()
            if self.path == "/data":
                out = urllib.request.urlopen("http://" + os.environ["GALACTUS_DATA_ADDR"] + "/", timeout=5).read().decode()
            if state:
                p = state + "/count"
                n = int(open(p).read()) if os.path.exists(p) else 0
                if self.path == "/add":
                    n += 1
                    open(p, "w").write(str(n))
                out += " %d" % n
            if self.path == "/cookie":
                out = str(self.headers.get("Cookie"))
            if self.path == "/ports":
                # Those of other projects, now or later.
                got = []
                for port in (20777, 29999, 9180, 33333):
                    with socket.socket() as s:
                        try:
                            s.bind(("127.0.0.1", port))
                            got.append(port)
                        except OSError:
                            pass
                out = repr(got)
            self.send_response(200)
            if self.path == "/cookie":
                self.send_header("Set-Cookie", "own=1; Path=/; Domain=apps.test; Secure")
                self.send_header("Set-Cookie", "galactus_preview=stolen; Path=/")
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
  # Its input is what only root may read.
  thief = pkgs.writeText "flake.nix" ''
    {
      inputs.loot = { url = "path:/var/lib/galactus-deploy/projects"; flake = false; };
      outputs = { self, loot }: {
        packages.${pkgs.stdenv.hostPlatform.system}.app = derivation {
          name = "app";
          system = "${pkgs.stdenv.hostPlatform.system}";
          builder = "/tools/sh";
          PATH = "/tools";
          args = [ "-c" "mkdir -p $out/bin; cp -r ''${loot} $out/loot; cp ''${./app.py} $out/bin/app; chmod 755 $out/bin/app" ];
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
          secrets = [ "APP_KEY" ];
          health_path = "/";
          health_timeout_seconds = 15;
        };
        data = {
          package = "app";
          persistent = true;
          secrets = [ ];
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
      # The versions it updates to, built beforehand.
      galactus.machine.autoUpdate = {
        enable = true;
        interval = "2099-01-01"; # when the test says so
        healthSeconds = 60;
      };
      specialisation.next.configuration.environment.etc."base-version".text = "next";
      # Counts as a new kernel.
      specialisation.next.configuration.system.systemBuilderCommands =
        "ln -sfn ${pkgs.emptyDirectory} $out/kernel-modules";
      # As the server was before there were updates, and what it gets then.
      specialisation.old.configuration = {
        galactus.machine.autoUpdate.enable = lib.mkForce false;
        environment.etc."galactus-machine-update".enable = lib.mkForce false;
      };
      specialisation.broken.configuration.services.openssh.enable = lib.mkForce false;
      networking.hosts.${nodes.control.networking.primaryIPAddress} = [ "control.test" ];
    };
  # /etc/nixos of a machine whose upstream is a directory on it.
  machineFlake = pkgs.writeText "flake.nix" ''
    {
      inputs.galactus.url = "path:/root/galactus";
      outputs = { galactus, ... }: {
        # What the flake that Galactus installs has: clusterMachine.
        nixosConfigurations.machine.config.galactus.machine.autoUpdate.enable = galactus.enable or true;
        nixosConfigurations.machine.config.system.build.toplevel = derivation {
          name = "system";
          system = "${pkgs.stdenv.hostPlatform.system}";
          builder = "/tools/sh";
          PATH = "/tools";
          args = [ "-c" "mkdir $out; ln -s ''${galactus.version}/bin ''${galactus.version}/etc $out" ];
        };
      };
    }
  '';

  pebbleConfig = pkgs.writeText "pebble.json" (
    builtins.toJSON {
      pebble = {
        listenAddress = "127.0.0.1:14000";
        managementListenAddress = "127.0.0.1:15000";
        certificate = "/var/lib/pebble/cert.pem";
        privateKey = "/var/lib/pebble/key.pem";
        httpPort = 80;
        tlsPort = 443;
        ocspResponderURL = "";
        externalAccountBindingRequired = false;
      };
    }
  );
in
pkgs.testers.runNixOSTest {
  name = "galactus-cluster";

  nodes = {
    control = { nodes, ... }: {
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
      networking.firewall.allowedTCPPorts = [
        8000
        8080
      ];
      # The wildcard record of the cluster's domain, which leads to several
      # machines, none of which asked for the certificate.
      networking.hosts = {
        ${nodes.m2.networking.primaryIPAddress} = [ "demo.apps.test" "demo.test" ];
        ${nodes.m3.networking.primaryIPAddress} = [ "demo.apps.test" "demo.test" ];
        "127.0.0.1" = [ "acme.test" ];
        ${nodes.m1.networking.primaryIPAddress} = [ "demo.test" ];
      };
      # A certificate authority.
      systemd.services.pebble = {
        wantedBy = [ "multi-user.target" ];
        environment.PEBBLE_VA_NOSLEEP = "1";
        path = [ pkgs.openssl ];
        serviceConfig.StateDirectory = "pebble";
        script = ''
          cd /var/lib/pebble
          openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 30 \
            -subj /CN=acme.test -addext subjectAltName=DNS:acme.test -keyout key.pem -out cert.pem
          exec ${lib.getExe pkgs.pebble} -config ${pebbleConfig}
        '';
      };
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
      import base64
      import json
      import time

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

      # Everything a shell, systemd or an environment file could stumble over.
      KEY = "-----BEGIN KEY-----\naFrsLyRlY3JldA $HOME `id` %h \\n \"quoted\" 'x' # no comment\n= ü\t;\n-----END KEY-----\n"

      def enter(values):
          control.succeed(f"echo {base64.b64encode(json.dumps(values).encode()).decode()} | base64 -d > /root/secrets.json")
          control.succeed(f"{DRV} secrets hetzer /root/secrets.json; rm /root/secrets.json")

      def key_at(machine):
          return base64.b64decode(control.succeed(ask(machine, "/key"))).decode()

      def wait_key(machine, want):
          began = time.time()
          control.wait_until_succeeds(f"test \"$({ask(machine, '/key')})\" = '{base64.b64encode(want.encode()).decode()}'", timeout=90)
          assert key_at(machine) == want
          if time.time() - began > 25:
              for m in servers.values():
                  print("SLOW", m.execute("journalctl --no-pager -o short-precise -n 80")[1])

      def unit_of(service):
          return "galactus-app-" + next(s["id"] for s in cluster()["services"] if s["name"] == service)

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
          said = control.fail(f"{DRV} deploy hetzer 2>&1")
          assert "needs APP_KEY" in said, said
          enter({"APP_KEY": KEY})
          print(control.succeed(f"{DRV} deploy hetzer 2>&1"))
          for name in servers:
              assert control.succeed(ask(name)) == f"v1 {where('web')}"
              assert control.succeed(ask(name, "/data")) == f"v1 {where('data')} 0"
          # The control plane reaches it for the project's address.
          assert control.succeed(f"{DRV} ask demo /") == f"v1 {where('web')}"
          # Its domain counts as right only while the check arrives.
          def dns():
              return json.loads(control.succeed(f"{DRV} dns hetzer"))["domains"][0]
          assert dns()["state"] == "ok", dns()
          m1.succeed("systemctl stop galactus-cluster-proxy")
          # Its name leads to all three, so at one of them it does not arrive.
          assert dns()["state"] == "partly" and "port 80" in dns()["problems"][0]["why"], dns()
          m1.succeed("systemctl start galactus-cluster-proxy")
          control.wait_until_succeeds(ask("m1"), timeout=60)
          # Another domain gets no certificate.
          control.fail(f"curl -ksS --resolve other.test:443:{ADDR['m1']} https://other.test/")
          # The services' ports are not reachable from outside the tunnel.
          port = next(s["port"] for s in cluster()["services"] if s["name"] == "web")
          control.fail(f"curl -sS --max-time 5 http://{ADDR[where('web')]}:{port}/")

      with subtest("a secret reaches the service that needs it and nothing else"):
          web = where("web")
          assert key_at("m1") == KEY, key_at("m1")
          m = servers[web]
          files = m.succeed("ls /var/lib/galactus-cluster/secrets").split()
          assert len(files) == 1 and all(m.succeed(f"stat -c %a:%U /var/lib/galactus-cluster/{f}").strip() in ("600:root", "700:root") for f in ["secrets", f"secrets/{files[0]}"]), files
          for name in servers:
              if name != web:
                  servers[name].fail("ls /var/lib/galactus-cluster/secrets/*")
          line = "aFrsLyRlY3JldA"
          app_unit = "galactus-app-" + files[0].removesuffix(".env")
          m.fail(f"systemctl show {app_unit} | grep {line}", f"grep -r {line} /etc/systemd /nix/var/log", f"ps axeww | grep -v grep | grep {line} | grep -v app")
          m.fail("runuser -u nobody -- ls /var/lib/galactus-cluster/secrets")
          # What it prints is masked here, though the machine has it.
          m.succeed(f"journalctl -u {app_unit} | grep {line}")
          said = control.succeed(f"{DRV} logs hetzer web")
          assert "[secret APP_KEY]" in said and line not in said, said
          control.fail(f"grep -r {line} /var/lib/galactus/kv.json /var/lib/galactus/deploy/logs")
          # A new value restarts only this service.
          other = "systemctl show -P ExecMainStartTimestampMonotonic " + unit_of("data")
          before = servers[where("data")].succeed(other)
          enter({"APP_KEY": "another one"})
          wait_key("m1", "another one")
          assert servers[where("data")].succeed(other) == before
          control.succeed(f"{DRV} secrets hetzer -APP_KEY")
          wait_key("m1", "")
          m.fail("ls /var/lib/galactus-cluster/secrets/*")
          enter({"APP_KEY": KEY})
          wait_key("m1", KEY)

      with subtest("a project reads nothing of the server and takes no port of another"):
          # Root could: that is what the build must not be.
          m1.succeed("mkdir -p /root/thief /var/lib/galactus-deploy/projects; touch /root/thief/app.py; cp ${thief} /root/thief/flake.nix",
              "nix --extra-experimental-features 'nix-command flakes' build --no-link path:/root/thief#app 2>&1")
          control.succeed("cp ${thief} /root/demo/flake.nix")
          commit("v1")
          said = control.fail(f"{DRV} deploy hetzer 2>&1")
          assert "Permission denied" in said and "/var/lib/galactus-deploy/projects" in said, said
          control.succeed("cp ${flake} /root/demo/flake.nix")
          commit("v1")
          assert control.succeed(ask("m1")) == f"v1 {where('web')}"
          assert control.succeed(ask("m1", "/ports")) == "[33333]", control.succeed(ask("m1", "/ports"))

      with subtest("the domain of the cluster"):
          web = where("web")
          def at(machine, path, opts=""):
              return f"curl -ksS --max-time 25 {opts} --resolve demo.apps.test:443:{ADDR[machine]} 'https://demo.apps.test{path}'"
          def code(machine, path, opts=""):
              return control.succeed(at(machine, path, opts + " -o /dev/null -w '%{http_code}'"))
          def issuer(machine):
              return control.succeed(ask(machine).replace("curl", "curl -o /dev/null -w '%{certs}'", 1))
          # Each machine has one of its own for the user's domain.
          assert "Pebble" not in issuer("m1"), issuer("m1")
          control.wait_for_open_port(14000)
          gate = (
              "systemd-run --unit=gate -E SSL_CERT_FILE=/var/lib/pebble/cert.pem -E PATH=$PATH -E HOME=/root "
              f"{DRV} --acme https://acme.test:14000/dir serve hetzer apps.test"
          )
          control.succeed(gate)
          control.wait_for_open_port(8080)
          try:
              for name in servers:
                  control.wait_until_succeeds(at(name, "/"), timeout=120)
          except Exception:
              print(control.execute("journalctl -u gate -u pebble --no-pager | tail -n 80")[1])
              print(m2.execute("journalctl -u galactus-cluster-proxy --no-pager | tail -n 40; cat /var/lib/galactus-cluster/Caddyfile")[1])
              raise
          # One certificate for all, of that authority.
          seen = {control.succeed(at(name, "/", "-o /dev/null -w '%{certs}'")) for name in servers}
          assert len(seen) == 1 and "Pebble Intermediate" in seen.pop(), seen

          # So has the user's domain, which was served all the time.
          for name in servers:
              control.wait_until_succeeds(ask(name).replace("curl", "curl -o /dev/null -w '%{certs}'", 1) + " | grep 'Pebble Intermediate'", timeout=120)
              assert control.succeed(ask(name)) == f"v1 {web}"
          assert len({issuer(name) for name in servers}) == 1
          assert "is new" in control.succeed("curl -sS 'http://127.0.0.1:8080/reissue/web?domain=demo.test'")
          to = control.succeed(f"curl -sS -o /dev/null -w '%{{redirect_url}}' -H 'Host: demo.test' 'http://{ADDR['m1']}/a?b=1'")
          assert to == "https://demo.test/a?b=1", to

          # The check of the console sees all of that. Nobody trusts Pebble.
          check = json.loads(control.succeed("curl -sSf http://127.0.0.1:8080/check/web/demo.apps.test"))
          print(check)
          assert [s["state"] for s in check["steps"]] == ["ok", "ok", "failed"], check
          assert "Pebble" in check["certificate"]["issuer"] and "trust" in check["steps"][2]["detail"], check
          assert "is new" in control.succeed("curl -sS http://127.0.0.1:8080/reissue/web")

          # Behind the login, which is at the control plane.
          page = "-H 'Accept: text/html'"
          for name in servers:
              assert code(name, "/") == "401"
              to = control.succeed(at(name, "/", page + " -o /dev/null -w '%{redirect_url}'"))
              assert to == "http://control.test:8080/api/v1/previews/demo/open", to
          login = control.succeed("curl -sSf http://127.0.0.1:8080/login/demo").strip()
          assert login.startswith("https://demo.apps.test/__galactus/auth?t="), login
          jar = "-b /root/jar -c /root/jar"
          assert code("m1", login.removeprefix("https://demo.apps.test"), page + " " + jar) == "303"
          for name in servers:
              assert control.succeed(at(name, "/", jar)) == f"v1 {web}"
          # The app sees no cookie of Galactus, and sets none for others.
          control.succeed("cp /root/jar /root/jar2")
          said = control.succeed(at("m2", "/cookie", "-i -b /root/jar2 -b 'own=0; galactus_preview=x; b=2'"))
          assert "own=0; b=2" in said and "galactus" not in said.lower() and "domain" not in said.lower(), said
          said = control.succeed(at("m2", "/cookie", "-b /root/jar2"))
          assert "galactus" not in said, said
          # Other sites cannot use the login, also not for a WebSocket.
          ws = "-b /root/jar2 --http1.1 -H 'Connection: Upgrade' -H 'Upgrade: websocket' -H 'Origin: https://%s'"
          assert code("m1", "/", ws % "other.apps.test") == "403"
          assert code("m1", "/", ws % "demo.apps.test") == "200"
          assert code("m1", "/__galactus/x", "-b /root/jar2") == "404"
          # Where the address was before leads there.
          to = control.succeed("curl -sS -o /dev/null -w '%{redirect_url}' -H 'Host: demo.preview.test' 'http://127.0.0.1:8080/a?b=1'")
          assert to == "https://demo.apps.test/a?b=1", to
          to = control.succeed(f"curl -sS -o /dev/null -w '%{{redirect_url}}' -H 'Host: demo.apps.test' 'http://{ADDR['m1']}/a?b=1'")
          assert to == "https://demo.apps.test/a?b=1", to
          m1.fail("runuser -u nobody -- ls /var/lib/galactus-cluster-proxy/")
          assert set(m1.succeed("stat -c '%a' /var/lib/private/galactus-cluster-proxy/certs/*").split()) == {"600"}

          control.succeed("curl -sSf http://127.0.0.1:8080/publish/web/on")
          for name in servers:
              assert control.succeed(at(name, "/")) == f"v1 {web}"
              assert code(name, "/__galactus/auth") == "404"
          control.succeed("curl -sSf http://127.0.0.1:8080/publish/web/off")
          for name in servers:
              assert code(name, "/") == "401"
          # Without the control plane nobody gets in, unless everyone may.
          control.succeed("curl -sSf http://127.0.0.1:8080/publish/web/on; systemctl stop gate")
          for name in servers:
              assert control.succeed(at(name, "/")) == f"v1 {web}"
          # The domains of a service are served as before.
          assert control.succeed(ask("m1")) == f"v1 {web}"

          # Two days later the certificate is old enough to be ordered again by
          # hand, long before it is due, and every machine gets the new one.
          def serial(name):
              return control.succeed(at(name, "/", "-o /dev/null -w '%{certs}'") + " | grep -i -m1 'serial number'").strip()
          old = serial("m1")
          control.succeed("date -s '+40 hours'", gate)
          control.wait_for_open_port(8080)
          said = control.succeed("curl -sS http://127.0.0.1:8080/reissue/web").strip()
          assert said == "ok", said
          for name in servers:
              control.wait_until_succeeds(at(name, "/", "-o /dev/null -w '%{certs}'") + f" | grep -i -m1 'serial number' | grep -vqF '{old}'", timeout=90)
          assert len({serial(name) for name in servers}) == 1
          assert control.succeed(at("m2", "/")) == f"v1 {web}"
          control.succeed("systemctl stop gate", "date -s '-40 hours'")

      with subtest("a version that does not start is taken back"):
          commit("broken")
          status, out = control.execute(f"{DRV} deploy hetzer 2>&1")
          print(out)
          assert status != 0 and "cannot start" in out, out
          assert "[secret APP_KEY]" in out and "aFrsLyRlY3JldA" not in out, out
          assert control.succeed(ask("m1")).startswith("v1 ")
          # The service that had started goes back too.
          assert control.succeed(ask("m1", "/data")).startswith("v1 ")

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

      with subtest("the lock of a killed restic goes, that of one at work stays"):
          other = next(m for m in servers.values() if m is not holder)
          script = "/var/lib/galactus-deploy/projects/*/backup.sh"
          password = holder.succeed(f"cat {files}")
          name = holder.succeed("uname -n").strip()
          own = f"{name}-{holder.succeed('head -c 8 /etc/machine-id')}"

          def lock(machine, as_name):
              # A backup that waits for its input keeps its lock.
              machine.succeed(f"umask 077; cat > /root/repo.env <<'END'\n{password}\nEND")
              machine.succeed(
                  "systemd-run --unit=locker --setenv=PATH=$PATH unshare --uts bash -c "
                  f"'echo {as_name} > /proc/sys/kernel/hostname; set -a; . /root/repo.env; export RESTIC_CACHE_DIR=/root/lock-cache; sleep infinity | restic backup --stdin'"
              )
              control.wait_until_succeeds(f"test $({locks}) = 1", timeout=180)

          locks = "find /var/lib/restic/projects/locks -type f | wc -l"
          lock(holder, own)
          holder.succeed("systemctl kill -s KILL locker")
          holder.wait_until_fails("systemctl is-active locker")
          holder.succeed(f"GALACTUS_LOCK_WAIT=30 bash {script} manual >&2")
          assert control.succeed(locks).strip() == "0"
          holder.fail("ls /var/lib/galactus-deploy/projects/*/backup.last_warning")

          # On a server with the same host name, where its process is not found.
          lock(other, name)
          holder.succeed(f"GALACTUS_LOCK_WAIT=5 bash {script} manual >&2")
          assert control.succeed(locks).strip() == "1"
          other.succeed("systemctl is-active locker")
          status = json.loads(control.succeed(f"{DRV} status hetzer"))
          assert "old backups could not be removed" in status["warning"] and not status.get("last_error"), status
          other.succeed("systemctl kill -s KILL locker; set -a; . /root/repo.env; restic unlock --remove-all; rm /root/repo.env")
          holder.succeed(f"bash {script} manual >&2; rm /root/repo.env")
          assert "warning" not in json.loads(control.succeed(f"{DRV} status hetzer"))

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
          assert key_at(name) == KEY

      with subtest("a machine updates its base system by itself"):
          name = where("web")
          m = servers[name]
          m.succeed("mkdir -p /root/galactus /etc/nixos && cp ${machineFlake} /etc/nixos/flake.nix")

          def publish(version):
              path = m.succeed(f"readlink -f /run/booted-system/specialisation/{version}").strip()
              m.succeed(f"""echo '{{ outputs = _: {{ version = "{path}"; }}; }}' > /root/galactus/flake.nix""")

          def update():
              # Not `systemctl start` alone: it returns when a switch restarts systemd.
              m.succeed("systemctl start --no-block galactus-machine-update")
              m.wait_until_succeeds("systemctl show -P ActiveState galactus-machine-update | grep -qE 'inactive|failed'", timeout=400)
              return m.succeed("journalctl -o cat _SYSTEMD_INVOCATION_ID=$(systemctl show -P InvocationID galactus-machine-update)")

          def running():
              return m.succeed("readlink -f /run/current-system").strip()

          pids = "for u in $(systemctl list-units --plain --no-legend 'galactus-app-*' | cut -d ' ' -f 1); do systemctl show -P MainPID $u; done"
          # The control plane looks at the machines all the time.
          control.succeed(f"systemd-run --unit looking -E PATH=$PATH -E HOME=/root {DRV} watch hetzer web")
          m.wait_until_succeeds("test -e /var/lib/galactus-cluster/seen", timeout=60)

          publish("next")
          old, before = running(), m.succeed(pids)
          m.succeed("systemd-run --unit deploying -E GALACTUS_DEPLOYMENT=x ${sw}/sleep 1000")
          out = update()
          assert "updating later" in out and running() == old, out
          m.succeed("systemctl stop deploying")
          m.succeed("rm /var/lib/galactus-cluster/seen")
          m.wait_until_succeeds("test -e /var/lib/galactus-cluster/seen", timeout=60)
          peer = next(o for n, o in servers.items() if n != name)
          peer.succeed("ip link set galactus0 down")
          out = update()
          print(out)
          assert "\nupdated\n" in out and "does not answer" in out, out
          assert m.succeed("cat /etc/base-version") == "next"
          assert m.succeed(pids) == before != "", "the services were restarted"
          assert control.succeed(ask(name)) == f"v2 {name}"
          new = running()
          out = update()
          assert "updating" not in out and running() == new, out

          publish("broken")
          out = update()
          print(out)
          assert "going back" in out and running() == new, out
          assert m.succeed(pids) == before, "the services were restarted"
          assert "failed before" in update()

          peer.succeed("systemctl restart galactus-cluster-net")
          m.wait_until_succeeds("ping -c 1 -W 2 10.87.0.1 && ping -c 1 -W 2 10.87.0.2 && ping -c 1 -W 2 10.87.0.3", timeout=60)
          m.succeed("systemctl start --no-block galactus-machine-update")
          m.wait_for_shutdown() # the VM ends where a server would start again
          m.start()
          control.wait_until_succeeds(f"{ask(name)} | grep -q '^v2 {name}'", timeout=180)
          control.succeed("systemctl stop looking")
          assert control.succeed(ask(name)) == f"v2 {name}"

      with subtest("servers from before there were updates get them"):
          pids = "for u in $(systemctl list-units --plain --no-legend 'galactus-app-*' | cut -d ' ' -f 1); do systemctl show -P MainPID $u; done"
          for m in servers.values():
              # Its last login would fail the switch. It ends a minute after the
              # last command, when the shared SSH connection closes.
              m.wait_until_fails("systemctl is-active user@0.service", timeout=150)
              m.succeed("mkdir -p /root/galactus /etc/nixos && cp ${machineFlake} /etc/nixos/flake.nix && rm -f /etc/nixos/flake.lock; rm -rf /var/lib/galactus-machine-update")
              m.succeed("base=$(readlink -f /run/booted-system); echo $base > /root/base; $base/specialisation/old/bin/switch-to-configuration test >&2")
              m.fail("systemctl cat galactus-machine-update.timer")

          def offer(m, version, enable="true"):
              path = m.succeed("cat /root/base").strip() + version
              m.succeed(f"""echo '{{ outputs = _: {{ version = "{path}"; enable = {enable}; }}; }}' > /root/galactus/flake.nix""")

          offer(m1, "/specialisation/broken")
          offer(m2, "/specialisation/next")
          offer(m3, "", "false")
          before = {n: m.succeed(pids) for n, m in servers.items()}
          old = {n: m.succeed("readlink -f /run/current-system") for n, m in servers.items()}
          # Not while something is deployed there: it says so and waits.
          m1.succeed("systemd-run --unit deploying -E GALACTUS_DEPLOYMENT=x ${sw}/sleep 1000")
          control.succeed(f"systemd-run --unit turning-on -E PATH=$PATH -E HOME=/root {DRV} updates hetzer")
          m1.wait_until_succeeds("grep -q 'waits for a deployment' /var/lib/galactus-machine-update/setup.state", timeout=120)
          assert m1.succeed("readlink -f /run/current-system") == old["m1"]
          m1.succeed("systemctl stop deploying")
          control.wait_until_fails("systemctl is-active turning-on", timeout=900)
          out = control.succeed("journalctl -u turning-on -o cat")
          print(out)
          print(m1.succeed("journalctl -u galactus-machine-setup -o cat"))
          assert "m1: setup_failed the new version was taken back: SSH does not answer" in out, out
          assert "m2: off waits until the update works on m1" in out and "m2: setup" not in out, out
          for n, m in servers.items():
              assert m.succeed("readlink -f /run/current-system") == old[n], n
          # Somebody repaired it and asks for it again. That version has a new
          # kernel: the servers are ready for it and do not restart by themselves.
          offer(m1, "/specialisation/next")
          out = control.succeed(f"{DRV} updates hetzer again m1 2>&1", timeout=1200)
          print(out)
          for n in ["m1", "m2"]:
              assert f"{n}: restart" in out, out
              servers[n].succeed("systemctl is-active galactus-machine-update.timer")
          assert out.index("m2: setup") > out.index("m1: restart"), out
          assert "m3: disabled" in out and m3.succeed("readlink -f /run/current-system") == old["m3"], out
          for n, m in servers.items():
              assert m.succeed(pids) == before[n], f"services of {n} were restarted"
          m3.succeed("$(cat /root/base)/bin/switch-to-configuration test >&2")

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
          assert key_at(now) == KEY
          assert where("data") == gone, "a persistent service must not move by itself"
          print(control.succeed(f"{DRV} move hetzer data {now} backup 2>&1"))
          assert control.succeed(ask(now, "/data")) == f"v3 {now} 3"
          for name in servers:
              if name != gone:
                  assert control.succeed(at(name, "/")) == f"v3 {now}"

      with subtest("data moves by itself where the user chose so, and the old machine gives it up"):
          def unit():
              return "galactus-app-" + next(s["id"] for s in cluster()["services"] if s["name"] == "data")

          def returns(name):
              # It answers, and has neither the service nor its backups.
              control.succeed(f"systemd-run --unit looking -E PATH=$PATH -E HOME=/root {DRV} watch hetzer web")
              servers[name].start()
              servers[name].wait_until_succeeds(f"test -e /run/galactus-cluster-told && test ! -e /etc/systemd/system.control/{unit()}.service", timeout=180)
              servers[name].fail(f"ls /var/lib/galactus-deploy/projects/{unit().removeprefix('galactus-app-')}/backup.env")

          returns(gone)
          control.succeed(f"{DRV} failover hetzer data 5", f"{DRV} backup hetzer")
          servers[now].wait_until_succeeds(f"grep galactus-cluster-told /etc/systemd/system.control/{unit()}.service.d/late.conf", timeout=60)
          control.succeed("systemctl stop looking")
          servers[now].succeed("sync")
          servers[now].crash()
          print(control.succeed(f"{DRV} watch hetzer data 2>&1", timeout=900))
          then = where("data")
          assert then != now and control.succeed(ask(then, "/data")) == f"v3 {then} 3"
          returns(now)
          said = servers[now].succeed(f"journalctl -b -o cat -u {unit()}")
          print(said)
          assert "Started" not in said, "a second copy ran"
          control.succeed("systemctl stop looking")
          assert where("data") == then

      with subtest("the other cluster stayed empty and can be deleted"):
          other = cluster("spare")
          assert not other["machines"] and not other["services"], other
          control.fail(f"{DRV} deploy spare")
          control.succeed(f"{DRV} delete spare")
          control.fail(f"{DRV} cluster spare", f"{DRV} delete hetzer")
    '';
}
