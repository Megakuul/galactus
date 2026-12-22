# `go vet` and `go test` over the whole module, run in the Nix build sandbox:
# no network, no bubblewrap/podman, no agent CLIs, no $HOME. The Go tests are
# written to skip what needs those (CONTRIBUTING.md), so a failure here is a
# real failure.
#
# Both start from the packages galactusd is made of (nix/go.nix): the standard
# library, the modules and Galactus's own packages are already compiled; only
# test files and test variants are compiled here. They do not depend on the
# version, so a commit that changes no Go input does not run them again.
{
  galactusd,
  git,
  jq,
  lib,
  openssh,
  stdenv,
  writeText,
}:

let
  parts = galactusd.goParts;

  goCheck =
    name: script:
    stdenv.mkDerivation {
      name = "galactus-${name}";
      src = parts.checkSrc;
      # git and ssh are real runtime dependencies of galactusd (project store,
      # GitHub sync, deployments) and the tests drive git on local repositories. bubblewrap is
      # deliberately absent: the sandbox tests must skip without it.
      nativeBuildInputs = [
        parts.goSet.hooks.goAppHook
        git
        openssh
      ];
      buildInputs = lib.attrValues parts.packages;
      inherit (parts) env;
      buildPhase = ''
        runHook preBuild
        ${parts.useCores}
        ${script}
        runHook postBuild
      '';
      installPhase = "touch $out";
      dontFixup = true;
    };
in
{
  # The imports in gobuild-nix.lock are those of the code. A missing one makes
  # rebuilds slower, not wrong; this is where it is noticed.
  go-lock = goCheck "go-lock" ''
    for os in linux darwin windows; do
      GOOS=$os GOARCH=amd64 go list -e -json=ImportPath,Imports ./cmd/... ./internal/...
    done | ${lib.getExe jq} -S -s '
      map(.ImportPath) as $own | group_by(.ImportPath)
      | map({key: .[0].ImportPath, value: (map(.Imports // []) | add | unique | map(select(IN($own[]))))})
      | from_entries' > want
    ${lib.getExe jq} -S . ${
      writeText "galactus-go-lock.json" (
        builtins.toJSON (lib.mapAttrs (_: p: lib.naturalSort (p.require or [ ])) parts.lock.package)
      )
    } | ${lib.getExe jq} -S 'map_values(sort)' > have
    if ! diff -u have want; then
      echo "gobuild-nix.lock is out of date; run: nix run path:.#update-go-lock" >&2
      exit 1
    fi
  '';
  go-vet = goCheck "go-vet" "go vet ./...";
  # -trimpath stays on (buildGoModule drops it for tests) so that the tests
  # reuse the compiled packages of the build caches. It does not affect
  # tests that read testdata by relative path; it would affect a test that
  # locates files through runtime.Caller, and there is none. -count=1 avoids
  # nothing here (test results are not in the caches) but documents that
  # results are never cached.
  go-test = goCheck "go-test" "go test -count=1 ./...";
}
