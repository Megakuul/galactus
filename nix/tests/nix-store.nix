# The Nix store that the sessions of a project share, attacked from inside
# their sandbox with the real nix. Elsewhere these tests are skipped: they
# need bubblewrap and a nix that may build in a sandbox of its own.
{ pkgs, galactus-node }:

let
  parts = galactus-node.goParts;
  tests = pkgs.stdenv.mkDerivation {
    name = "galactus-nix-store-tests";
    src = parts.checkSrc;
    nativeBuildInputs = [ parts.goSet.hooks.goAppHook ];
    buildInputs = pkgs.lib.attrValues parts.packages;
    inherit (parts) env;
    buildPhase = ''
      ${parts.useCores}
      mkdir -p $out/bin
      go test -c -o $out/bin/session-test ./internal/session
      go test -c -o $out/bin/sandbox-test ./internal/sandbox
    '';
    dontInstall = true;
    dontFixup = true;
  };
in
pkgs.testers.runNixOSTest {
  name = "galactus-nix-store";

  nodes.machine = {
    virtualisation.memorySize = 3072;
    virtualisation.cores = 2;
    # A test wants 5 GB free to take a directory for a disk.
    virtualisation.diskSize = 10240;
    environment.systemPackages = with pkgs; [
      bubblewrap
      git
      passt
    ];
    users.users.alice.isNormalUser = true;
  };

  testScript = ''
    machine.wait_for_unit("multi-user.target")
    machine.wait_for_unit("nix-daemon.socket")
    machine.succeed("install -d -o alice /var/t")

    def run(program, names):
        out = machine.succeed(
            "cd /var/t && systemd-run --uid=alice --pipe --wait --quiet -p Delegate=yes --working-directory=/var/t"
            " -E HOME=/home/alice -E TMPDIR=/var/t -E PATH=/run/current-system/sw/bin"
            f" ${tests}/bin/{program} -test.v -test.run '^({'|'.join(names)})$' -test.timeout 10m 2>&1 || true"
        )
        print(out)
        for name in names:
            assert f"--- PASS: {name}" in out, f"{name} did not pass"

    with subtest("a session cannot get past its project's own nix daemon"):
        run("session-test", ["TestSharedNixStore", "TestNixStoreOnDisk"])

    with subtest("the machine's nix daemon is hidden unless switched on"):
        run("sandbox-test", ["TestSandboxNixDaemon"])
  '';
}
