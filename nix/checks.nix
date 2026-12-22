# `go vet` and `go test` over the whole module, run in the Nix build sandbox:
# no network, no bubblewrap/podman, no agent CLIs, no $HOME. The Go tests are
# written to skip what needs those (CONTRIBUTING.md), so a failure here is a
# real failure.
#
# Both start from the build caches of the galactusd package (nix/go.nix):
# the standard library, the dependencies and Galactus's own packages are
# already compiled; only test files and test variants are compiled here.
# They do not depend on the version, so a commit that changes no Go input
# does not run them again.
{
  galactusd,
  git,
  stdenv,
}:

let
  parts = galactusd.goParts;

  goCheck =
    name: script:
    stdenv.mkDerivation {
      name = "galactus-${name}";
      src = parts.checkSrc;
      # git is a real runtime dependency of galactusd (project store, GitHub
      # sync) and the tests drive it on local repositories. bubblewrap is
      # deliberately absent: the sandbox tests must skip without it.
      nativeBuildInputs = [
        parts.go
        parts.lndir
        git
      ];
      inherit (parts) env;
      dontConfigure = true;
      buildPhase = ''
        runHook preBuild
        ${parts.useCaches [
          parts.depsCache
          parts.pkgsCache
        ]}
        ${script}
        runHook postBuild
      '';
      installPhase = "touch $out";
      dontFixup = true;
    };
in
{
  go-vet = goCheck "go-vet" "go vet ./...";
  # -trimpath stays on (buildGoModule drops it for tests) so that the tests
  # reuse the compiled packages of the build caches. It does not affect
  # tests that read testdata by relative path; it would affect a test that
  # locates files through runtime.Caller, and there is none. -count=1 avoids
  # nothing here (test results are not in the caches) but documents that
  # results are never cached.
  go-test = goCheck "go-test" "go test -count=1 ./...";
}
