# NixOS VM test of deployments (requirement R10), with real components end to
# end: the system ssh client, sshd, nixos-rebuild, switch-to-configuration,
# systemd timers and restic.
#
#   control  runs internal/deploy through its test driver (deploy-vmtest) and
#            holds the project repository and the SSH key
#   target   a NixOS server importing nix/deploy-target.nix
#
# What is proven:
#   1. a deploy of a flake-based system (first production deploy);
#   2. a second deploy, preceded by a backup;
#   3. a deploy that closes the firewall for SSH: the control plane cannot
#      confirm it, the timer on the target reverts it, SSH works again;
#   4. a deploy whose health check fails: reverted by the control plane;
#   5. a rollback;
#   6. backup, data loss, restore (files and a "database"), the scheduled job;
#   7. brokered commands (refused for sessions on production), audit log;
#   8. a deploy through a non-root user with passwordless sudo;
#   9. separate backup repositories for production and test targets: a
#      session cannot skip the production backup, and a target whose kind
#      changes gets the other repository's credentials with nothing of the
#      first left on it;
#  10. canceling: a command that still runs on the target is ended, through
#      sudo too, and a system that is active already is taken back;
#  11. a changed host key stops every operation.
#
# The VMs have no network beyond each other. The target evaluates the flake
# itself (nixos-rebuild build --flake), which needs nixpkgs: it is a `path:`
# input pointing at the same store path this test is built from. The systems
# it evaluates to are built here, on the host, from the same modules and put
# into the target's store, so the "build" on the target finds every output
# already present and compiles nothing. The test asserts that the deployed
# store paths are the prebuilt ones, i.e. that both evaluations agree.
#
# Arguments:
#   pkgs     nixpkgs package set of the host
#   nixpkgs  the nixpkgs flake input (its outPath is used as source)
#   driver   package with bin/deploy-vmtest (internal/deploy/cmd/deploy-vmtest)
{
  pkgs,
  nixpkgs,
  driver,
}:

let
  lib = pkgs.lib;
  nixpkgsSrc = nixpkgs.outPath;
  system = pkgs.stdenv.hostPlatform.system;

  # The target's configuration as the project's repository holds it. It is a
  # complete system on its own: the deployed closures are evaluated from it
  # by plain eval-config, on the host (below) and on the target (flake.nix).
  configuration = builtins.toFile "configuration.nix" ''
    { lib, modulesPath, pkgs, ... }:
    {
      imports = [
        (modulesPath + "/virtualisation/qemu-vm.nix")
        (modulesPath + "/testing/test-instrumentation.nix")
      ];
      system.stateVersion = lib.trivial.release;
      documentation.enable = false;

      networking.hostName = "target";
      networking.interfaces.eth1.ipv4.addresses = lib.mkForce [
        { address = "192.168.1.2"; prefixLength = 24; }
      ];
      networking.firewall.enable = true;

      services.galactus-deploy-target.enable = true;
      services.openssh.enable = true;
      system.switch.enable = true;

      # As in nixpkgs' own nixos-rebuild tests: the VM disk has no partition
      # table, and making a system the boot default installs GRUB.
      boot.loader.grub = { enable = true; device = "/dev/vda"; forceInstall = true; };

      # A second way in: a user with passwordless sudo.
      users.users.deploy = { isNormalUser = true; extraGroups = [ "wheel" ]; };
      security.sudo.wheelNeedsPassword = false;

      # No network: never wait for a binary cache.
      nix.settings.substituters = lib.mkForce [ ];
      nix.settings.connect-timeout = 1;

      # The "application": it owns a state directory and a database file.
      systemd.services.demo-app = {
        wantedBy = [ "multi-user.target" ];
        serviceConfig = { Type = "oneshot"; RemainAfterExit = true; StateDirectory = "demo-app"; };
        script = "mkdir -p /var/lib/demo-db; touch /var/lib/demo-app/started";
      };
    }
  '';

  variants = {
    v0 = ''{ environment.etc."galactus-version".text = "v0"; }'';
    v1 = ''{ environment.etc."galactus-version".text = "v1"; }'';
    v2 = ''{ environment.etc."galactus-version".text = "v2"; }'';
    # Locks the control plane out: sshd keeps running, but the firewall no
    # longer admits new connections to it. Connections that exist survive,
    # which is why the confirmation has to use a new one.
    broken = ''
      {
        environment.etc."galactus-version".text = "broken";
        services.openssh.openFirewall = false;
      }
    '';
  };
  variantFile = name: builtins.toFile "variant-${name}.nix" variants.${name};

  modulesFor = name: [
    configuration
    ../deploy-target.nix
    (variantFile name)
  ];

  # Exactly what flake.nix below evaluates on the target.
  toplevel =
    name:
    (import (nixpkgsSrc + "/nixos/lib/eval-config.nix") {
      system = null;
      modules = modulesFor name ++ [ { nixpkgs.hostPlatform = system; } ];
    }).config.system.build.toplevel;

  flakeNix = builtins.toFile "flake.nix" ''
    {
      inputs.nixpkgs = { url = "path:${nixpkgsSrc}"; flake = false; };
      outputs = { self, nixpkgs }: {
        nixosConfigurations.target = import (nixpkgs + "/nixos/lib/eval-config.nix") {
          system = null;
          modules = [ ./configuration.nix ./deploy-target.nix ./variant.nix { nixpkgs.hostPlatform = "${system}"; } ];
        };
      };
    }
  '';

  declaration = declarationWith { };
  declarationWith =
    extra: health:
    builtins.toFile "galactus.json" (
      builtins.toJSON {
        version = 1;
        targets =
          let
            common = {
              flake_attr = "target";
              confirm_timeout_seconds = 90;
              health_check = {
                command = health;
                timeout_seconds = 10;
                retries = 3;
                interval_seconds = 2;
              };
            };
          in
          {
            target = common // {
              state = {
                directories = [ "/var/lib/demo-app" ];
                databases = [
                  {
                    name = "demo";
                    dump = "cat /var/lib/demo-db/db.txt";
                    restore = "cat > /var/lib/demo-db/db.txt";
                  }
                ];
                services = [ "demo-app" ];
              };
              backup.retention.keep_last = 20;
            };
            target-sudo = common // extra;
          };
      }
    );
  healthy = declaration "systemctl is-active --quiet demo-app && test -s /etc/galactus-version";
  slowBefore = declarationWith {
    pre_activate = [ "touch /run/pre-started; sleep 1234; touch /run/pre-went-on" ];
  } "true";
  slowHealth = declaration "sleep 9; false";
  unhealthy = declaration "echo the application does not answer >&2; exit 1";

  # Production and test targets have separate repositories and passwords.
  drv = "deploy-vmtest --data /var/lib/galactus --prod-backup-repo /var/backup/galactus-restic --prod-backup-password-file /root/restic-password --backup-repo /var/backup/galactus-restic-test --backup-password-file /root/restic-password-test --backup-schedule hourly";
in
pkgs.testers.runNixOSTest {
  name = "galactus-deploy";

  nodes.control =
    { ... }:
    {
      virtualisation.memorySize = 2048;
      # `nix flake lock` for the project needs the nixpkgs source.
      virtualisation.additionalPaths = [ nixpkgsSrc ];
      environment.systemPackages = [
        driver
        pkgs.git
        pkgs.openssh
        pkgs.jq
      ];
      nix.settings.substituters = lib.mkForce [ ];
    };

  nodes.target =
    { ... }:
    {
      imports = modulesFor "v0";
      virtualisation.memorySize = 4096;
      virtualisation.cores = 2;
      virtualisation.writableStore = true;
      # Everything the target needs to evaluate the flake and to "build"
      # the three systems without building anything.
      virtualisation.additionalPaths = [
        nixpkgsSrc
        (toplevel "v1")
        (toplevel "v2")
        (toplevel "broken")
      ];
    };

  testScript = ''
    import json

    V1 = "${toplevel "v1"}"
    V2 = "${toplevel "v2"}"
    BROKEN = "${toplevel "broken"}"
    DRV = "${drv}"
    REPO = "/var/lib/galactus/projects/demo/repo.git"

    def version():
        return target.succeed("cat /etc/galactus-version").strip()

    def running():
        return target.succeed("readlink -f /run/current-system").strip()

    def boot_default():
        return target.succeed("readlink -f /nix/var/nix/profiles/system").strip()

    def commit(variant, declaration, msg):
        control.succeed(
            f"cd /root/work && cp /root/variants/{variant}.nix variant.nix && cp {declaration} galactus.json && chmod u+w *"
            f" && git add -A && git commit -q -m {msg} && git push -q {REPO} main:main"
        )
        return control.succeed("git -C /root/work rev-parse HEAD").strip()

    def snapshots():
        return json.loads(control.succeed(f"{DRV} snapshots target"))

    start_all()
    target.wait_for_unit("multi-user.target")
    target.wait_for_open_port(22)
    control.wait_for_unit("multi-user.target")
    assert version() == "v0"
    base = running()

    with subtest("register key and target, pin the host key"):
        control.succeed("echo vm-test-repository-password > /root/restic-password; echo test-kind-password > /root/restic-password-test; chmod 600 /root/restic-password*")
        pub = control.succeed(f"{DRV} keygen deploy").strip()
        assert pub.startswith("ssh-ed25519 "), pub
        target.succeed(f"install -d -m 700 /root/.ssh && echo '{pub}' > /root/.ssh/authorized_keys")
        target.succeed(f"install -d -m 700 -o deploy /home/deploy/.ssh && echo '{pub}' > /home/deploy/.ssh/authorized_keys && chown deploy /home/deploy/.ssh/authorized_keys")
        control.succeed(f"{DRV} target target production 192.168.1.2 root")
        control.succeed(f"{DRV} target target-sudo test 192.168.1.2 deploy")
        # Before the check nothing is pinned and a deploy is refused.
        info = json.loads(control.succeed(f"{DRV} check target"))
        assert info["reachable"] and info["current_system"] == base and info["system"] == "${system}", info
        assert info["host_key"].startswith("ssh-"), info
        info = json.loads(control.succeed(f"{DRV} check target-sudo"))
        assert info["reachable"] and not info.get("error"), info
        # The private key is where it belongs and nowhere else.
        control.succeed("test \"$(stat -c %a /var/lib/galactus/deploy/keys)\" = 700")
        control.succeed("test \"$(stat -c %a /var/lib/galactus/deploy/keys/*)\" = 600")
        control.fail("grep -rl 'OPENSSH PRIVATE KEY' /var/lib/galactus --exclude-dir=keys")

    with subtest("project repository"):
        control.succeed(
            "mkdir -p /root/work /var/lib/galactus/projects/demo && cd /root/work && git init -q -b main"
            " && git config user.name t && git config user.email t@t"
            " && cp ${flakeNix} flake.nix && cp ${configuration} configuration.nix && cp ${../deploy-target.nix} deploy-target.nix"
            " && cp ${variantFile "v1"} variant.nix && chmod u+w *"
            " && nix --extra-experimental-features 'nix-command flakes' flake lock path:/root/work"
            f" && git init -q --bare -b main {REPO}"
        )
        control.succeed("mkdir /root/variants && cp ${variantFile "v1"} /root/variants/v1.nix && cp ${variantFile "v2"} /root/variants/v2.nix && cp ${variantFile "broken"} /root/variants/broken.nix")

    with subtest("first deploy"):
        c1 = commit("v1", "${healthy}", "v1")
        # Uncommitted work in the tree the commit came from must not travel.
        control.succeed("echo dirty > /root/work/uncommitted.txt")
        out = control.succeed(f"{DRV} deploy target 2>&1")
        target.succeed("test -e /var/lib/galactus-deploy/projects/demo/src/*/flake.nix")
        target.fail("ls /var/lib/galactus-deploy/projects/demo/src/*/uncommitted.txt")
        control.succeed("rm /root/work/uncommitted.txt")
        print(out)
        assert version() == "v1"
        assert running() == V1 and boot_default() == V1, (running(), boot_default(), V1)
        target.succeed("systemctl is-active demo-app")
        # Nothing of the revert machinery is left armed.
        target.fail("systemctl list-timers --all | grep galactus-revert")
        # The scheduled backup is in place, with the control plane's schedule.
        target.succeed("systemctl is-active galactus-backup.timer")
        print(target.succeed("systemctl cat galactus-backup.timer; systemctl show galactus-backup.timer -p TimersCalendar"))
        target.succeed("systemctl show galactus-backup.timer -p TimersCalendar | grep -qF 'OnCalendar=*-*-* *:00:00'")
        target.succeed("test \"$(stat -c %a:%U /var/lib/galactus-deploy/projects/demo/backup.env)\" = 600:root")
        # A production target holds the production repository's credentials and
        # nothing of the test repository.
        target.succeed("grep -q \"galactus-restic'\" /var/lib/galactus-deploy/projects/demo/backup.env")
        target.fail("grep -r -e test-kind-password -e galactus-restic-test /var/lib/galactus-deploy")
        target.fail("test -e /var/backup/galactus-restic-test")

    with subtest("second deploy backs up first"):
        target.succeed("echo precious-1 > /var/lib/demo-app/data.txt; echo db-1 > /var/lib/demo-db/db.txt")
        commit("v2", "${healthy}", "v2")
        print(control.succeed(f"{DRV} deploy target 2>&1"))
        assert version() == "v2" and running() == V2 and boot_default() == V2
        snaps = snapshots()
        # Newest first: the one just taken holds the data written under c1; the
        # one before the first deploy predates any Galactus deployment.
        assert len(snaps) == 2 and snaps[0]["commit"] == c1 and snaps[0]["size_bytes"] > 0 and snaps[1]["commit"] == "", snaps
        first_data = snaps[0]["id"]
        target.fail("test -e /var/lib/galactus-deploy/projects/demo/dumps")

    with subtest("a deploy that locks the control plane out is reverted by the target"):
        commit("broken", "${healthy}", "broken")
        status, out = control.execute(f"{DRV} deploy target 2>&1")
        print(out)
        assert status != 0, "the broken deploy was reported as live"
        assert "could not be confirmed within the confirm window" in out, out
        assert "runs the previous system" in out, out
        assert version() == "v2", version()
        assert running() == V2 and boot_default() == V2, (running(), boot_default())
        # The broken system really was active in between, and it was the
        # timer on the target that undid it.
        print(target.succeed("cat /run/galactus-deploy/*/revert.log || true"))
        target.succeed("ls -d /run/galactus-deploy/*/reverted")
        # SSH works again.
        control.succeed(f"{DRV} exec target -- true < /dev/null")
        deps = json.loads(control.succeed(f"{DRV} list"))
        assert deps[0]["state"] == "failed" and deps[0]["system"] == BROKEN and deps[0]["previous_system"] == V2, deps[0]
        assert deps[0]["outcome"] == "reverted" and not deps[0]["rollback"], deps[0]

    with subtest("a deploy whose health check fails is reverted at once"):
        commit("v1", "${unhealthy}", "unhealthy")
        status, out = control.execute(f"{DRV} deploy target 2>&1")
        print(out)
        assert status != 0 and "health check failed" in out and "runs the previous system" in out, out
        assert "the application does not answer" in out, out
        assert json.loads(control.succeed(f"{DRV} list"))[0]["outcome"] == "reverted"
        assert version() == "v2" and running() == V2 and boot_default() == V2

    with subtest("rollback"):
        out = control.succeed(f"{DRV} rollback target 2>&1")
        print(out)
        assert version() == "v1" and running() == V1 and boot_default() == V1
        deps = json.loads(control.succeed(f"{DRV} list"))
        assert deps[0]["state"] == "rolled_back" and deps[0]["commit"] == c1 and deps[0]["rollback"] and deps[0]["outcome"] == "", deps[0]
        status, out = control.execute(f"{DRV} rollback target 2>&1")
        assert status != 0 and "already was a rollback" in out, out

    with subtest("backup and restore"):
        target.succeed("echo precious-2 > /var/lib/demo-app/data.txt; echo db-2 > /var/lib/demo-db/db.txt")
        snap = json.loads(control.succeed(f"{DRV} backup target"))
        assert snap["commit"] == c1, snap
        target.succeed("echo garbage > /var/lib/demo-app/data.txt; echo junk > /var/lib/demo-app/extra.txt; echo garbage > /var/lib/demo-db/db.txt")
        before = target.succeed("systemctl show demo-app -p ActiveEnterTimestampMonotonic")
        control.succeed(f"{DRV} restore target {snap['id']} 2>&1")
        assert target.succeed("cat /var/lib/demo-app/data.txt").strip() == "precious-2"
        assert target.succeed("cat /var/lib/demo-db/db.txt").strip() == "db-2"
        target.fail("test -e /var/lib/demo-app/extra.txt")
        target.succeed("systemctl is-active demo-app")
        after = target.succeed("systemctl show demo-app -p ActiveEnterTimestampMonotonic")
        assert before != after, "the service was not stopped for the restore"
        # The snapshot taken before the second deploy still holds the first data set.
        control.succeed(f"{DRV} restore target {first_data}")
        assert target.succeed("cat /var/lib/demo-app/data.txt").strip() == "precious-1"
        assert target.succeed("cat /var/lib/demo-db/db.txt").strip() == "db-1"
        # No credentials were left in the process list or in argv.
        target.fail("ps axww -o args | grep -v grep | grep vm-test-repository-password")
        # The repository is encrypted.
        target.fail("grep -r precious /var/backup/galactus-restic")

    with subtest("scheduled backup job"):
        n = len(snapshots())
        target.succeed("systemctl start galactus-backup.service")
        assert len(snapshots()) == n + 1
        st = json.loads(control.succeed(f"{DRV} status target"))
        assert st["configured"] and st["snapshots"] == n + 1 and not st["last_error"] and not st["last_success"].startswith("0001"), st
        target.succeed("restic version")

    with subtest("brokered commands and audit"):
        # The test shell's stdin is the VM console, which the driver would pass
        # on to the remote command; commands that take no input get /dev/null.
        assert control.succeed(f"{DRV} exec target -- cat /etc/galactus-version < /dev/null").strip() == "v1"
        status, out = control.execute(f"{DRV} --session s1 exec target -- cat /etc/galactus-version < /dev/null 2>&1")
        assert status != 0 and "forbidden" in out and "v1" not in out, out
        assert control.succeed(f"{DRV} --session s1 exec target-sudo -- sh -c 'id -un; echo \"$1\"' sh \"it's \\$HOME\" < /dev/null").split("\n")[:2] == ["deploy", "it's $HOME"]
        assert control.succeed(f"echo from-stdin | {DRV} exec target -- cat").strip() == "from-stdin"
        status, _ = control.execute(f"{DRV} exec target -- sh -c 'exit 9' < /dev/null")
        assert status == 9, status
        audit = json.loads(control.succeed(f"{DRV} audit target"))
        actions = {e["action"] for e in audit}
        assert actions == {"deploy", "rollback", "backup", "restore", "exec"}, actions
        assert not any("precious" in json.dumps(e) or "vm-test-repository-password" in json.dumps(e) for e in audit)
        assert any(e["action"] == "exec" and e["session_id"] == "s1" and e["result"].startswith("refused") for e in audit), audit

    with subtest("a session cannot skip the production backup"):
        status, out = control.execute(f"{DRV} --session s1 --skip-backup deploy target 2>&1")
        assert status != 0 and "forbidden" in out and "may not skip the backup" in out, out

    with subtest("changing a target's kind replaces the delivered credentials"):
        target.succeed("grep -q vm-test-repository-password /var/lib/galactus-deploy/projects/demo/backup.env")
        control.succeed(f"{DRV} kind target test")
        commit("v2", "${healthy}", "v2-again")
        out = control.succeed(f"{DRV} deploy target 2>&1")
        print(out)
        assert "backing up before the production deploy" not in out, out
        assert version() == "v2" and running() == V2 and boot_default() == V2
        # The scheduled job now has the test repository; nothing of the
        # production one is left on the server.
        target.succeed("grep -q test-kind-password /var/lib/galactus-deploy/projects/demo/backup.env")
        target.succeed("grep -q galactus-restic-test /var/lib/galactus-deploy/projects/demo/backup.env")
        target.fail("grep -r vm-test-repository-password /var/lib/galactus-deploy")
        target.succeed("systemctl start galactus-backup.service")
        target.succeed("test -e /var/backup/galactus-restic-test/config")
        # Snapshots of the production repository are not listed for a test target.
        assert len(snapshots()) == 1, snapshots()

    with subtest("deploy through sudo"):
        # The same server registered a second time, as a test target without
        # declared state: deploying through it also takes the delivered
        # backup files away again.
        print(control.succeed(f"{DRV} deploy target-sudo 2>&1"))
        target.fail("test -e /var/lib/galactus-deploy/projects/demo/backup.env")
        assert version() == "v2" and running() == V2 and boot_default() == V2

    with subtest("cancel before the activation"):
        commit("v1", "${slowBefore}", "slow-before")
        status, out = control.execute(f"{DRV} --cancel-on 'pre_activate: ' deploy target-sudo 2>&1")
        print(out)
        assert status != 0 and "deployment ended canceled: canceled while building; nothing was changed\n" in out, out
        target.fail("pgrep -f 'sleep 123[4]'")
        target.fail("test -e /run/pre-went-on")
        assert version() == "v2" and running() == V2 and boot_default() == V2

    with subtest("cancel once it is active"):
        commit("v1", "${slowHealth}", "slow-health")
        status, out = control.execute(f"{DRV} --cancel-on 'answers on a new connection' deploy target-sudo 2>&1")
        print(out)
        assert status != 0 and "deployment ended canceled: canceled; the target runs the previous system" in out, out
        assert json.loads(control.succeed(f"{DRV} list"))[0]["outcome"] == "reverted"
        assert version() == "v2" and running() == V2 and boot_default() == V2
        target.fail("systemctl list-timers --all | grep galactus-revert")

    with subtest("a changed host key stops everything"):
        target.succeed("rm /etc/ssh/ssh_host_*; systemctl restart sshd-keygen.service 2>/dev/null || ssh-keygen -A; systemctl restart sshd.service 2>/dev/null || systemctl restart sshd.socket")
        target.wait_for_open_port(22)
        control.succeed("pkill -f '[s]sh: /var/lib/galactus' || true")
        status, out = control.execute(f"{DRV} exec target -- true < /dev/null 2>&1")
        assert status != 0 and "host key changed" in out and "pinned to SHA256" in out, out
        status, out = control.execute(f"{DRV} deploy target 2>&1")
        assert status != 0 and "host key changed" in out, out
        assert version() == "v2"
  '';
}
