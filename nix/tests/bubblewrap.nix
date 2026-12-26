# Isolation on a machine where podman cannot work: none installed, no
# newuidmap, no subordinate ids. The helper is the one for download, which
# brings no podman, only bubblewrap and pasta (internal/node/tools).
{
  pkgs,
  galactus-node,
  download,
}:

let
  runnerTest = import ./runner-test.nix { inherit pkgs galactus-node; };
in
pkgs.testers.runNixOSTest {
  name = "galactus-bubblewrap";

  nodes.machine =
    { lib, ... }:
    {
      virtualisation.memorySize = 2048;
      virtualisation.cores = 2;
      # For the job that asks for /dev/kvm; whichever the processor has.
      boot.kernelModules = [
        "kvm-intel"
        "kvm-amd"
      ];
      users.users.alice = {
        isNormalUser = true;
        autoSubUidGidRange = false;
      };
      security.wrappers.newuidmap.enable = lib.mkForce false;
      security.wrappers.newgidmap.enable = lib.mkForce false;
      environment.etc."nixos/secret.nix".text = "token";
    };

  testScript = ''
    import json

    helper = "${download}/bin/galactus-node"

    def as_user(command, delegate="yes"):
        return f"systemd-run -M alice@ --user --pipe --wait --quiet -p Delegate={delegate} -E PATH=/run/wrappers/bin:/run/current-system/sw/bin {command}"

    machine.wait_for_unit("multi-user.target")
    machine.succeed("loginctl enable-linger alice")
    machine.wait_for_unit("user@1000.service")

    with subtest("the machine has nothing podman needs"):
        machine.fail("which podman")
        machine.fail("test -e /run/wrappers/bin/newuidmap")
        machine.fail("grep alice /etc/subuid")

    with subtest("the helper uses its own bubblewrap and says so"):
        caps = json.loads(machine.succeed(as_user(f"{helper} probe")))
        print(caps["notes"])
        assert caps["isolation"] == "container", caps
        assert caps["container_rt"].startswith("bubblewrap "), caps
        assert list(caps["isolation_unavailable"]) == ["strong"], caps
        assert "needs podman" in caps["isolation_unavailable"]["strong"], caps

    # Test machines panic when any process runs out of memory, also in a job
    # that is meant to.
    machine.succeed("sysctl -w vm.panic_on_oom=0")

    with subtest("the runner's container tests"):
        out = machine.succeed(as_user("${runnerTest}/bin/runner-test -test.v -test.run 'TestContainer|TestBwrap|TestLiveLimits|TestMemoryLowered|TestOOM|TestGuardEndsJobHere|TestArtifactCommands/bubblewrap' -test.timeout 15m 2>&1"))
        print(out)
        for name in ["TestContainerEndToEnd/bubblewrap", "TestContainerTTYAndGPU/bubblewrap", "TestContainerCancelPauseTunnel/bubblewrap", "TestContainerResize/bubblewrap", "TestContainerDisplay/bubblewrap",
                     "TestLiveLimits/bubblewrap", "TestOOMIsReported/bubblewrap", "TestArtifactCommands/bubblewrap", "TestMemoryLoweredBelowUsage/bubblewrap", "TestGuardEndsJobHere/bubblewrap",
                     "TestBwrapWalls", "TestBwrapOutsideEnvironment", "TestBwrapRefusesStrong", "TestBwrapRefusals"]:
            assert f"--- PASS: {name}" in out, f"{name} did not run"
        if machine.execute("test -e /dev/kvm")[0] == 0:
            assert "KVM passthrough tested" in out

    with subtest("no user namespaces: no isolation is promised"):
        machine.succeed("sysctl -w user.max_user_namespaces=0")
        caps = json.loads(machine.succeed(as_user(f"{helper} probe")))
        print(caps["notes"])
        assert caps["isolation"] == "none", caps
        assert set(caps["isolation_unavailable"]) == {"standard", "strong"}, caps
        assert "max_user_namespaces" in caps["isolation_unavailable"]["standard"], caps
  '';
}
