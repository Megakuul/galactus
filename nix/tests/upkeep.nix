# NixOS VM test of what keeps the server's disk clean by itself (D208), with
# the real galactusd, nix and nix-daemon: garbage in the Nix store goes before
# space is short, without a root service and without touching what is in use,
# and the limits for what else grows in the system are in force.
{
  pkgs,
  modules,
  galactusd,
  galactus,
}:

let
  lib = pkgs.lib;
in
pkgs.testers.runNixOSTest {
  name = "galactus-upkeep";

  nodes.server = {
    imports = [ modules.galactus ];
    virtualisation.memorySize = 2048;
    virtualisation.cores = 4;
    # The store is on the disk, as on a server. With 20 GB and the limits 6 and
    # 3 garbage is collected below 10.
    virtualisation.diskSize = 20 * 1024;
    virtualisation.writableStore = true;
    virtualisation.writableStoreUseTmpfs = false;
    environment.systemPackages = [ pkgs.sqlite ];
    specialisation.next.configuration.environment.etc."next".text = "yes";
    services.galactus = {
      enable = true;
      package = galactusd;
      cliPackage = galactus;
      machineInstaller = lib.mkForce null;
      clusterInstaller = lib.mkForce null;
      domain = "galactus.localhost";
      reverseProxy = "none";
      github.owner = "example";
      agents = lib.mkForce { };
      storage.useAllDisks = false;
    };
  };

  testScript = ''
    import json

    profile = "/nix/var/nix/profiles/system"

    def free():
        return int(server.succeed("df --output=avail -B1M /nix/store | tail -n 1"))

    def collections():
        return int(server.succeed("journalctl -u galactus -o cat | grep -c 'collecting garbage in the Nix store' || true"))

    def add(name, mib):
        server.succeed(f"head -c {mib}M /dev/zero > /root/{name}")
        path = server.succeed(f"nix-store --add /root/{name}").strip()
        server.succeed(f"rm /root/{name}")
        return path

    server.wait_for_unit("multi-user.target")
    server.wait_for_unit("galactus.service")

    with subtest("the limits of the system are in force"):
        server.succeed(
            "grep -q SystemMaxUse=500M /etc/systemd/journald.conf",
            "grep -q MaxUse=500M /etc/systemd/coredump.conf",
            "mkdir -p /nix/var/log/nix/drvs/ab && touch /nix/var/log/nix/drvs/ab/new",
            "touch -d '40 days ago' /nix/var/log/nix/drvs/ab/old",
            "systemd-tmpfiles --clean",
            "test -e /nix/var/log/nix/drvs/ab/new && test ! -e /nix/var/log/nix/drvs/ab/old",
        )
        config = json.loads(server.succeed("cat $(systemctl show galactus -p Environment --value | grep -o 'GALACTUS_CONFIG=[^ ]*' | cut -d= -f2)"))
        limits = {l["name"]: l["limit"] for l in config["system_limits"]}
        assert limits["The system's log"] == "after 1 month, and the oldest above 500 MB", limits

    with subtest("leftovers of interrupted work go with the next start"):
        server.succeed("runuser -u galactus -- sh -c 'mkdir /var/lib/galactus/.sync-123 && touch /var/lib/galactus/.sync-123/p.pack /var/lib/galactus/keep'")
        server.succeed("systemctl restart galactus")
        server.succeed("test ! -e /var/lib/galactus/.sync-123 && test -e /var/lib/galactus/keep")

    with subtest("two versions of the system, and a program without a root that runs"):
        first = server.succeed("readlink -f /run/current-system").strip()
        server.succeed(f"nix-env -p {profile} --set {first}")
        server.succeed(f"nix-env -p {profile} --set {first}/specialisation/next && {first}/specialisation/next/bin/switch-to-configuration test")
        server.succeed("test -e /etc/next")
        server.succeed("cp ${pkgs.pkgsStatic.busybox}/bin/busybox /root/busybox")
        used = server.succeed("nix-store --add /root/busybox").strip()
        server.succeed(f"systemd-run --uid=galactus --unit=at-work {used} sleep 100000")

    with subtest("with room enough nothing is collected"):
        garbage = [add(f"garbage{i}", 800) for i in range(3)]
        server.sleep(70)
        assert free() > 10 * 1024 and collections() == 0, (free(), collections())

    with subtest("garbage goes by itself before anybody is warned"):
        server.succeed(f"fallocate -l {free() - 9 * 1024}M /var/filler")
        before = free()
        assert 8 * 1024 < before < 10 * 1024, before
        server.wait_until_succeeds("journalctl -u galactus -o cat | grep 'collected garbage in the Nix store'", timeout=240)
        for g in garbage:
            server.fail(f"test -e {g}")
        assert free() > before + 2200, (before, free())
        server.fail("journalctl -u galactus -o cat | grep -E 'level=(low|full)'")

    with subtest("what is in use stays"):
        server.succeed(f"systemctl is-active at-work && test -e {used}")
        server.succeed(f"{profile}-1-link/bin/switch-to-configuration test && test ! -e /etc/next")
        server.succeed("systemctl is-active galactus && curl -fsS http://127.0.0.1:8420/healthz")

    with subtest("it is not repeated while it frees nothing"):
        noted = json.loads(server.succeed("sqlite3 -readonly /var/lib/galactus/galactus.db \"select value from kv where key='nix-store'\""))
        assert noted["freed_bytes"] > 2200 << 20 and "error" not in noted, noted
        ran = collections()
        # Below the warning level once more, and then no further, also not
        # after a restart.
        server.succeed(f"fallocate -l {free() - 5 * 1024}M /var/filler2")
        server.wait_until_succeeds(f"test $(journalctl -u galactus -o cat | grep -c 'collected garbage in the Nix store') -gt {ran}", timeout=240)
        server.succeed("systemctl restart galactus")
        server.sleep(130)
        assert collections() == ran + 1, (ran, collections())
  '';
}
