# A laptop with a closed lid and services.galactus-node: it stays awake over
# every kind of restart of the helper, with nobody logged in and logind's own
# answer to the lid left as it is, and sleeps when the helper is gone.
#
# The lid is a virtual switch, and "sleeping" is a file, so that the machine
# can still be asked. The enrolment is made up: the helper finds no control
# plane, which does not matter for what is tested.
{
  pkgs,
  modules,
  galactus-node,
}:

let
  lid = pkgs.writers.writePython3Bin "lid" { libraries = [ pkgs.python3Packages.evdev ]; } ''
    import os
    import time
    from evdev import UInput, ecodes as e

    ui = UInput({e.EV_SW: [e.SW_LID]}, name="Virtual Lid")
    closed = None
    while True:
        now = os.path.exists("/run/lid-closed")
        if now != closed:
            ui.write(e.EV_SW, e.SW_LID, int(now))
            ui.syn()
            closed = now
        time.sleep(0.1)
  '';
in
pkgs.testers.runNixOSTest {
  name = "galactus-lid";

  nodes.laptop = {
    imports = [ modules.galactus-node ];
    virtualisation.memorySize = 1536;
    services.galactus-node = {
      enable = true;
      package = galactus-node;
      extraArgs = [ "--mode=native" ];
    };
    security.polkit.enable = true;
    environment.systemPackages = [ pkgs.openssl ];
    boot.kernelModules = [ "uinput" ];
    services.logind.settings.Login.HoldoffTimeoutSec = 0;
    systemd.services.lid = {
      wantedBy = [ "multi-user.target" ];
      serviceConfig.ExecStart = pkgs.lib.getExe lid;
    };
    systemd.services.systemd-suspend.serviceConfig.ExecStart = [
      ""
      "${pkgs.coreutils}/bin/touch /run/slept"
    ];
  };

  testScript = ''
    import time

    ctl = "systemctl --user -M galactus-node@"
    main = f"{ctl} show -P MainPID galactus-node"

    def locks():
        return laptop.succeed("systemd-inhibit --list --no-legend || true").count("handle-lid-switch:")

    def awake(what, seconds):
        for _ in range(seconds):
            laptop.succeed("test ! -e /run/slept || { echo 'fell asleep: " + what + "'; false; }")
            time.sleep(1)

    laptop.wait_for_unit("multi-user.target")
    laptop.wait_for_unit("lid.service")
    with subtest("the helper keeps the machine awake with nobody logged in"):
        laptop.succeed("""
          d=/var/lib/galactus-node/.local/state/galactus-node
          install -d -o galactus-node -g galactus-node /var/lib/galactus-node/.local /var/lib/galactus-node/.local/state $d
          openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -subj /CN=lid -days 30 -keyout $d/node.key -out $d/node.crt
          cp $d/node.crt $d/ca.crt
          echo '{"url": "https://127.0.0.1:1", "node_id": "lid", "name": "lid"}' > $d/node.json
          echo '{"keep_awake": true}' > $d/config.json
          chown -R galactus-node: $d; chmod 600 $d/*
        """)
        laptop.wait_until_succeeds("systemd-inhibit --list | grep -q handle-lid-switch", timeout=90)
        print(laptop.succeed("systemd-inhibit --list"))
        laptop.succeed("touch /run/lid-closed")
        laptop.wait_until_succeeds("busctl get-property org.freedesktop.login1 /org/freedesktop/login1 org.freedesktop.login1.Manager LidClosed | grep -q true", timeout=20)
        awake("lid closed", 5)

    with subtest("systemctl restart"):
        old = laptop.succeed(main)
        laptop.succeed(f"{ctl} restart galactus-node")
        assert laptop.succeed(main) != old
        awake("restart", 10)
        assert locks() == 2, "the old request runs out next to the new one"

    with subtest("a crash, 15 seconds without a helper"):
        old = laptop.succeed(main).strip()
        laptop.succeed(f"kill -9 {old}")
        awake("crash", 10)
        laptop.wait_until_succeeds(f"p=$({main}); test $p != 0 && test $p != {old}", timeout=30)
        awake("after the crash", 10)

    with subtest("stopped for good, the machine sleeps after the grace"):
        laptop.succeed(f"{ctl} stop galactus-node")
        awake("stopped", 60)
        laptop.wait_until_succeeds("test -e /run/slept", timeout=120)
        assert locks() == 0

    with subtest("switched off, it sleeps at once"):
        laptop.succeed("rm /run/lid-closed")
        laptop.wait_until_succeeds("busctl get-property org.freedesktop.login1 /org/freedesktop/login1 org.freedesktop.login1.Manager LidClosed | grep -q false", timeout=20)
        laptop.succeed(f"{ctl} start galactus-node")
        laptop.wait_until_succeeds("systemd-inhibit --list | grep -q handle-lid-switch", timeout=60)
        laptop.succeed("rm -f /run/slept; touch /run/lid-closed")
        awake("started again", 5)
        laptop.succeed("echo '{\"keep_awake\": false}' > /var/lib/galactus-node/.local/state/galactus-node/config.json")
        laptop.wait_until_succeeds("test -e /run/slept", timeout=20)
  '';
}
