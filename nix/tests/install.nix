# NixOS VM test: the installation of a machine survives a restart of galactusd
# under the real units (nix/module.nix), and is seen as interrupted after a
# crash of this server. The installer is a stand-in that waits for a file;
# asking for one over the API needs a passkey, so the test writes what
# galactusd would: its record and the request. What is done with a real
# machine is TestClusterInstall in cmd/galactus-node.
{
  pkgs,
  modules,
  galactusd,
  galactus,
}:

let
  lib = pkgs.lib;
  installer = pkgs.writeShellScriptBin "install-fleet-machine" ''
    echo "installing with token $GALACTUS_ENROL_TOKEN"
    echo $$ > /var/lib/galactus/installer-pid
    while [ ! -e /var/lib/galactus/go ]; do sleep 0.2; done
    echo connected
  '';
  begin = pkgs.writeShellScript "begin" ''
    set -eu
    id=$1
    boot=$(cat /proc/sys/kernel/random/boot_id)
    now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
    sqlite3 /var/lib/galactus/galactus.db "insert into kv values ('deploy.machines', '$id', '{\"id\":\"$id\",\"host\":\"192.0.2.9\",\"name\":\"box\",\"disk\":\"/dev/sda\",\"key_id\":\"k\",\"state\":\"installing\",\"started_at\":\"$now\",\"boot_id\":\"$boot\"}')"
    d=/var/lib/galactus/deploy/install/$id
    r=/var/lib/galactus/deploy/install-requests
    mkdir -p $d $r
    echo "{\"program\":\"install-fleet-machine\",\"args\":[],\"token\":\"secret-token\",\"boot_id\":\"$boot\"}" > $r/$id.json.new
    mv $r/$id.json.new $r/$id.json
  '';
in
pkgs.testers.runNixOSTest {
  name = "galactus-install";

  nodes.server = {
    imports = [ modules.galactus ];
    virtualisation.memorySize = 1536;
    # Without KVM one core takes longer to boot than the driver waits.
    virtualisation.cores = 4;
    environment.systemPackages = [ pkgs.sqlite ];
    services.galactus = {
      enable = true;
      package = galactusd;
      cliPackage = galactus;
      machineInstaller = installer;
      clusterInstaller = lib.mkForce null;
      domain = "galactus.localhost";
      reverseProxy = "none";
      github.owner = "example";
      agents = lib.mkForce { };
    };
  };

  testScript = ''
    base = "/var/lib/galactus"

    def state(id):
        return server.succeed(f"sqlite3 {base}/galactus.db \"select value from kv where ns='deploy.machines' and key='{id}'\"")

    def begin(id):
        server.succeed("systemctl stop galactus.service")
        server.succeed(f"rm -f {base}/go {base}/installer-pid")
        server.succeed(f"runuser -u galactus -- ${begin} {id}")
        server.succeed("systemctl start galactus.service")
        server.wait_for_file(f"{base}/installer-pid", timeout=60)
        return server.succeed(f"cat {base}/installer-pid").strip()

    server.wait_for_unit("galactus.service")
    server.wait_for_unit("galactus-install.path")

    with subtest("a restart of galactusd leaves the installer alone"):
        pid = begin("m1")
        server.succeed(f"grep -q galactus-install.service /proc/{pid}/cgroup")
        server.fail(f"test -e {base}/deploy/install-requests/m1.json")
        server.succeed("systemctl restart galactus.service")
        server.succeed("systemctl kill -s KILL galactus.service")
        server.wait_until_succeeds("test $(systemctl show -p NRestarts --value galactus.service) -ge 1", timeout=60)
        server.wait_for_unit("galactus.service")
        server.succeed(f"kill -0 {pid}")
        assert '"installing"' in state("m1"), state("m1")
        server.succeed(f"touch {base}/go")
        server.wait_until_succeeds(f"grep -q 'done: box is a node' {base}/deploy/logs/m1.log", timeout=60)
        assert '"installed"' in state("m1"), state("m1")
        said = server.succeed(f"cat {base}/deploy/logs/m1.log")
        assert "connected" in said and "secret-token" not in said, said

    with subtest("a crash of this server leaves it interrupted"):
        begin("m2")
        server.succeed("sync")
        server.crash()
        server.start()
        server.wait_for_unit("galactus.service")
        server.wait_until_succeeds(f"grep -q INTERRUPTED {base}/deploy/logs/m2.log", timeout=60)
        assert '"interrupted"' in state("m2") and "restarted or crashed" in state("m2"), state("m2")
        server.fail("systemctl is-active galactus-install.service")
  '';
}
