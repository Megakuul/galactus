# Isolation levels with real rootless podman, which the machines the Go tests
# usually run on do not offer.
#
#   node  set up by services.galactus-node: the runner's container tests, run
#         as the node's own user inside its user manager
#   bare  a NixOS machine without podman and an ordinary user: the podman the
#         helper brings along is enough for standard and strong isolation
{
  pkgs,
  modules,
  galactus-node,
}:

let
  parts = galactus-node.goParts;
  runnerTest = pkgs.stdenv.mkDerivation {
    name = "galactus-runner-test";
    src = parts.checkSrc;
    nativeBuildInputs = [ parts.goSet.hooks.goAppHook ];
    buildInputs = pkgs.lib.attrValues parts.packages;
    inherit (parts) env;
    buildPhase = ''
      ${parts.useCores}
      mkdir -p $out/bin
      go test -c -o $out/bin/runner-test ./internal/node/runner
    '';
    dontInstall = true;
    dontFixup = true;
  };
in
pkgs.testers.runNixOSTest {
  name = "galactus-isolation";

  nodes.node = {
    imports = [ modules.galactus-node ];
    virtualisation.memorySize = 2048;
    virtualisation.cores = 2;
    services.galactus-node = {
      enable = true;
      package = galactus-node;
    };
    networking.firewall.enable = false;
    environment.etc."nixos/secret.nix".text = "token";
  };

  nodes.bare = {
    virtualisation.memorySize = 2048;
    virtualisation.cores = 2;
    users.users.alice.isNormalUser = true;
    environment.systemPackages = [ galactus-node ];
    nix.settings.experimental-features = [
      "nix-command"
      "flakes"
    ];
  };

  testScript = ''
    import json

    start_all()

    def as_user(user, command):
        return f"systemd-run -M {user}@ --user --pipe --wait --quiet -p Delegate=yes -E PATH=/run/wrappers/bin:/run/current-system/sw/bin {command}"

    with subtest("bare: the helper brings its own podman"):
        bare.wait_for_unit("multi-user.target")
        bare.fail("which podman")
        bare.succeed("loginctl enable-linger alice")
        bare.wait_for_unit("user@1000.service")
        # Read from the disk of an emulated machine, a first start can take long.
        bare.succeed(as_user("alice", "${pkgs.lib.getExe pkgs.podman} info"))
        caps = json.loads(bare.succeed(as_user("alice", "${pkgs.lib.getExe galactus-node} probe")))
        print(caps["notes"])
        assert caps["isolation"] == "container", caps
        assert caps.get("isolation_unavailable", {}) == {}, caps["isolation_unavailable"]

    with subtest("bare: a user Nix trusts does not get strong isolation"):
        bare.succeed("mkdir -p /home/alice/.config/nix; echo 'trusted-users = root alice' > /home/alice/.config/nix/nix.conf; chown -R alice /home/alice/.config")
        caps = json.loads(bare.succeed(as_user("alice", "${pkgs.lib.getExe galactus-node} probe")))
        assert "trusted user" in caps["isolation_unavailable"]["strong"], caps

    with subtest("node: the runner's container tests"):
        node.wait_for_unit("multi-user.target")
        uid = node.succeed("id -u galactus-node").strip()
        node.wait_for_unit(f"user@{uid}.service")
        out = node.succeed(as_user("galactus-node", "${runnerTest}/bin/runner-test -test.v -test.run 'TestContainer|TestStrong|TestGuard' -test.timeout 20m 2>&1"))
        print(out)
        for name in ["TestContainerEndToEnd", "TestContainerStrong", "TestStrongWalls", "TestGuardEndsJobHere/container", "TestGuardEndsJobHere/cgroup", "TestGuardEndsJobHere/scope"]:
            assert f"--- PASS: {name}" in out, f"{name} did not run"
  '';
}
