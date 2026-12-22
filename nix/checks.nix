# `go vet` and `go test` over the whole module, run in the Nix build sandbox:
# no network, no bubblewrap/podman, no agent CLIs, no $HOME. The Go tests are
# written to skip what needs those (CONTRIBUTING.md), so a failure here is a
# real failure.
#
# Both reuse the galactusd derivation so they share its source filter and
# its vendored modules (the single vendorHash in nix/package.nix).
{ galactusd, git }:

let
  goCheck =
    name: script:
    galactusd.overrideAttrs (old: {
      pname = "galactus-${name}";
      # git is a real runtime dependency of galactusd (project store, GitHub
      # sync) and the tests drive it on local repositories. bubblewrap is
      # deliberately absent: the sandbox tests must skip without it.
      nativeBuildInputs = old.nativeBuildInputs ++ [ git ];
      subPackages = [ ];
      doCheck = false;
      buildPhase = ''
        runHook preBuild
        export HOME=$TMPDIR
        ${script}
        runHook postBuild
      '';
      installPhase = "touch $out";
      postInstall = "";
      outputs = [ "out" ];
    });
in
{
  go-vet = goCheck "go-vet" "go vet ./...";
  # -trimpath is dropped like buildGoModule does for tests, so tests that read
  # testdata by relative path keep working. -count=1 avoids nothing here (the
  # cache is per build) but documents that results are never cached.
  go-test = goCheck "go-test" ''
    export GOFLAGS=''${GOFLAGS//-trimpath/}
    go test -count=1 ./...
  '';
}
