# Runs the package as a server of a cluster runs it (docs/cluster.md in the
# Galactus repository): a systemd unit with a dynamic user, one writable
# directory, HOST and PORT in the environment, and the command, memory limit
# and health path of galactus.json.
{
  self,
  lib,
}:

let
  spec = (lib.importJSON ../galactus.json).cluster.services.notes;
  command = spec.command or [ "bin/${spec.package}" ];
  url = "http://127.0.0.1:20000";
in
{
  name = "go-service";

  nodes.server =
    { pkgs, ... }:
    {
      environment.systemPackages = [ pkgs.sqlite ];
      systemd.services.notes = {
        wantedBy = [ "multi-user.target" ];
        environment = {
          HOST = "127.0.0.1";
          PORT = "20000";
        }
        // (spec.env or { });
        serviceConfig = {
          ExecStart = "${
            self.packages.${pkgs.stdenv.hostPlatform.system}.${spec.package}
          }/${lib.concatStringsSep " " command}";
          StateDirectory = "notes";
          StateDirectoryMode = "0700";
          WorkingDirectory = "/var/lib/notes";
          Restart = "always";
          MemoryMax = "${toString (spec.memory_mb or 256)}M";
          DynamicUser = true;
          NoNewPrivileges = true;
          ProtectSystem = "strict";
          ProtectHome = true;
          PrivateTmp = true;
          PrivateDevices = true;
          CapabilityBoundingSet = "";
          RestrictAddressFamilies = "AF_INET AF_INET6 AF_UNIX";
        };
      };
    };

  testScript = ''
    server.wait_for_unit("notes.service")
    server.wait_until_succeeds("curl -fsS ${url}${spec.health_path}", timeout=30)
    print(server.succeed("curl -fsS ${url}${spec.health_path}"))

    with subtest("the database is in the service's own directory"):
        server.succeed("test -s /var/lib/private/notes/notes.sqlite")

    with subtest("notes persist across a restart"):
        server.succeed("curl -fsS -X POST -d '{\"text\":\"keep me\"}' ${url}/notes")
        server.systemctl("restart notes.service")
        server.wait_until_succeeds("curl -fsS ${url}${spec.health_path}", timeout=30)
        server.succeed("curl -fsS ${url}/notes/1 | grep -q 'keep me'")

    with subtest("a copy of the directory taken while it runs is a usable backup"):
        server.succeed("cp -a /var/lib/private/notes /root/copy")
        server.succeed("test \"$(sqlite3 /root/copy/notes.sqlite 'PRAGMA integrity_check')\" = ok")
        server.succeed("curl -fsS -X DELETE ${url}/notes/1")
        server.fail("curl -fsS ${url}/notes/1")
        server.systemctl("stop notes.service")
        server.succeed("rm -r /var/lib/private/notes && cp -a /root/copy /var/lib/private/notes")
        server.systemctl("start notes.service")
        server.wait_until_succeeds("curl -fsS ${url}${spec.health_path}", timeout=30)
        server.succeed("curl -fsS ${url}/notes/1 | grep -q 'keep me'")
  '';
}
