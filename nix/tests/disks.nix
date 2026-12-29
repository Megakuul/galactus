# NixOS VM test of nix/disks.sh and the units around it (nix/module.nix): which
# disks Galactus takes, that it leaves every disk with something on it exactly
# as it was, that a disk added or enlarged later reaches the running service, and that all
# is found again after a restart.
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
  name = "galactus-disks";

  nodes.server = {
    imports = [ modules.galactus ];
    virtualisation.memorySize = 1536;
    # Without KVM one core takes longer to boot than the driver waits.
    virtualisation.cores = 4;
    virtualisation.emptyDiskImages = lib.genList (_: 400) 9;
    environment.systemPackages = [
      pkgs.jq
      pkgs.xfsprogs
      pkgs.parted
      pkgs.lvm2
    ];
    # Started by the test, once the disks hold what they should.
    systemd.services.galactus.wantedBy = lib.mkForce [ ];
    systemd.timers.galactus-disks.wantedBy = lib.mkForce [ ];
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
      storage.ignoreDisks = [ "/dev/vdi" ];
    };
  };

  testScript = ''
    import json

    base = "/var/lib/galactus-disks"

    def report():
        return {d["device"]: d for d in json.loads(server.succeed(f"cat {base}/report.json"))}

    def digest(dev):
        return server.succeed(f"sha256sum < {dev}")

    server.wait_for_unit("multi-user.target")
    server.succeed(
        "mkdir -p /mnt",
        # b blank, c ext4 and i blank but ignored need nothing or this:
        "mkfs.ext4 -q /dev/vdc",
        # d: a file system with a file.
        "mkfs.ext4 -q /dev/vdd && mount /dev/vdd /mnt && echo precious > /mnt/file && umount /mnt",
        # e: data without a format, as an encrypted disk.
        "head -c 50M /dev/urandom > /dev/vde",
        # f: partitions.
        "parted -s /dev/vdf mklabel gpt mkpart a 1MiB 100MiB",
        # g: LVM.
        "pvcreate /dev/vdg",
        # h: xfs, empty.
        "mkfs.xfs -q /dev/vdh",
        # j: the database's, a partition that is smaller than its disk.
        "parted -s /dev/vdj mklabel gpt mkpart a 1MiB 150MiB && udevadm settle && mkfs.ext4 -q /dev/vdj1",
        "mkdir -p /var/lib/galactus && mount /dev/vdj1 /var/lib/galactus",
        "udevadm settle; sync",
    )
    foreign = ["/dev/vdd", "/dev/vde", "/dev/vdf", "/dev/vdg", "/dev/vdi"]
    before = {d: digest(d) for d in foreign}

    with subtest("empty disks are taken, the others are not touched"):
        server.succeed("systemctl start galactus.service")
        server.wait_for_unit("galactus.service")
        r = report()
        print(json.dumps(r, indent=1))
        assert r["/dev/vda"]["state"] == "system", r
        for d in ["/dev/vdb", "/dev/vdc", "/dev/vdh"]:
            assert r[d]["state"] == "used", (d, r[d])
            m = r[d]["mount"]
            server.succeed(f"mountpoint {m} && test $(stat -c %U:%a {m}/galactus) = galactus:700")
        for d in foreign:
            assert r[d]["state"] == "unused" and r[d]["note"], (d, r[d])
            assert digest(d) == before[d], f"{d} was changed"
        assert "files" in r["/dev/vdd"]["note"] and "configuration" in r["/dev/vdi"]["note"], r
        assert r["/dev/vdd"]["erase"] and not r["/dev/vdi"]["erase"], r

    pid = server.succeed("systemctl show -p MainPID --value galactus.service").strip()
    def write(m):
        server.succeed(f"nsenter -t {pid} -m -- runuser -u galactus -- sh -c 'echo x > {m}/galactus/probe'")

    with subtest("the service can write there, also on a disk that is added while it runs"):
        write(r["/dev/vdb"]["mount"])
        server.succeed("sh -c '" + r["/dev/vdd"]["erase"] + "'")
        server.succeed("sh -c '" + r["/dev/vdf"]["erase"] + "'")
        server.succeed("udevadm settle; systemctl start galactus-disks.service")
        r = report()
        for d in ["/dev/vdd", "/dev/vdf"]:
            assert r[d]["state"] == "used", (d, r[d])
            write(r[d]["mount"])
        assert pid == server.succeed("systemctl show -p MainPID --value galactus.service").strip()

    with subtest("a disk that is enlarged gives its space while it is in use"):
        blocks = server.send_monitor_command("info block")
        for dev, image in [("/dev/vdb", "empty0"), ("/dev/vdh", "empty6")]:
            drive = next(line.split(" ")[0].rstrip(":") for line in blocks.splitlines() if image + ".qcow2" in line)
            m = r[dev]["mount"]
            kib = f"df --output=size {m} | tail -n 1"
            old = int(server.succeed(kib))
            server.succeed(f"sleep 600 > {m}/galactus/open & echo $! > /run/open-{image}")
            print(server.send_monitor_command(f"block_resize {drive} 900M"))
            server.wait_until_succeeds(f"test $(blockdev --getsize64 {dev}) = {900 << 20}", timeout=30)
            server.succeed("systemctl start galactus-disks.service")
            new = int(server.succeed(kib))
            assert new > old + 400 * 1024, (dev, old, new)
            now = report()[dev]
            assert now["size"] == 900 << 20 and now["grown_to"] > now["grown_from"] + (400 << 20), now
            server.succeed(f"kill $(cat /run/open-{image})")
        assert pid == server.succeed("systemctl show -p MainPID --value galactus.service").strip()
        # The data directory is in a partition that ended before its disk.
        assert report()["/dev/vdj"]["grown_to"] > 300 << 20, report()["/dev/vdj"]
        again = report()
        server.succeed("systemctl start galactus-disks.service")
        assert report() == again, "said again although nothing grew"

    with subtest("after a restart everything is where it was"):
        server.succeed("sync")
        server.shutdown()
        server.start()
        server.wait_for_unit("multi-user.target")
        server.succeed("systemctl start galactus.service")
        server.wait_for_unit("galactus.service")
        again = report()
        for d in ["/dev/vdb", "/dev/vdd", "/dev/vdf"]:
            assert again[d]["mount"] == r[d]["mount"], (d, again[d])
            server.succeed(f"grep -q x {again[d]['mount']}/galactus/probe")
        assert digest("/dev/vde") == before["/dev/vde"]

    with subtest("the disk of another installation is left alone"):
        server.succeed("systemctl stop galactus.service")
        server.succeed(f"umount {again['/dev/vdb']['mount']} && mount /dev/vdb /mnt && echo other > /mnt/.galactus-disk && umount /mnt")
        server.succeed("systemctl start galactus-disks.service")
        r = report()["/dev/vdb"]
        assert r["state"] == "unused" and "another" in r["note"], r
        server.fail(f"test -e {again['/dev/vdb']['mount']}")
  '';
}
