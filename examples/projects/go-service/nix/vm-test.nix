# Boots the service as the targets run it and exercises exactly the commands
# galactus.json declares for "prod": the health check, then a backup-style
# database dump, data loss, and the restore with the service stopped, as
# Galactus does it (docs/deployments.md, "Restore").
{
  self,
  lib,
  deployTarget,
}:

let
  decl = (lib.importJSON ../galactus.json).targets.prod;
  db = builtins.head decl.state.databases;
  # JSON strings are valid Python string literals.
  py = builtins.toJSON;
in
{
  name = "go-service";

  nodes.server = {
    imports = [
      deployTarget
      self.nixosModules.default
    ];
    services.galactus-deploy-target.enable = true;
    services.go-service.enable = true;
    # Test VMs turn switching off; the deploy-target module requires it.
    system.switch.enable = true;
  };

  testScript = ''
    import shlex

    def sh(cmd):
        # Galactus runs every declared command as root through bash -c.
        return "bash -c " + shlex.quote(cmd)

    server.wait_for_unit("go-service.service")
    server.wait_until_succeeds(sh(${py decl.health_check.command}), timeout=30)
    print(server.succeed("curl -fsS http://127.0.0.1:8080/health"))

    with subtest("notes persist across a restart"):
        server.succeed("curl -fsS -X POST -d '{\"text\":\"keep me\"}' http://127.0.0.1:8080/notes")
        server.systemctl("restart go-service.service")
        server.wait_until_succeeds(sh(${py decl.health_check.command}), timeout=30)
        server.succeed("curl -fsS http://127.0.0.1:8080/notes/1 | grep -q 'keep me'")

    with subtest("the service runs as its own user with state in /var/lib"):
        server.succeed("test \"$(stat -c %U /var/lib/go-service/notes.sqlite)\" = go-service")
        server.succeed("test \"$(stat -c %a /var/lib/go-service)\" = 700")

    with subtest("dump, lose the data, restore with the service stopped"):
        server.succeed(sh(${py db.dump}) + " > /root/notes.dump")
        server.succeed("test -s /root/notes.dump")
        server.succeed("curl -fsS -X DELETE http://127.0.0.1:8080/notes/1")
        server.fail("curl -fsS http://127.0.0.1:8080/notes/1")
        server.systemctl("stop go-service.service")
        server.succeed(sh(${py db.restore}) + " < /root/notes.dump")
        server.systemctl("start go-service.service")
        server.wait_until_succeeds(sh(${py decl.health_check.command}), timeout=30)
        server.succeed("curl -fsS http://127.0.0.1:8080/notes/1 | grep -q 'keep me'")
  '';
}
