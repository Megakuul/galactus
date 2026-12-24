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
  nix,
  openssh,
  runCommand,
  shellcheck-minimal,
  stdenv,
  util-linux,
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
  # What the self-update deletes, with the real nix-env on a made-up profile.
  prune-generations = runCommand "galactus-prune-generations" { nativeBuildInputs = [ nix ]; } ''
    export HOME=$TMPDIR NIX_REMOTE="local?root=$TMPDIR/root"
    mkdir -p system/bin bin
    printf '#!%s\necho "$@" >> %s/calls; exit "''${BOOT:-0}"\n' "$SHELL" "$PWD" > system/bin/switch-to-configuration
    printf '#!%s\necho garbage >> %s/calls\n' "$SHELL" "$PWD" > bin/nix-collect-garbage
    chmod +x system/bin/* bin/*
    PATH=$PWD/bin:$PATH
    for i in $(seq 1 44); do ln -s "$PWD/system" "profile-$i-link"; done
    ln -s profile-44-link profile
    set -euo pipefail
    source ${./prune-generations.sh}

    BOOT=1 prune_generations "$PWD/profile"
    [ "$(cat calls)" = boot ] # no garbage collection without a boot menu
    [ "$(ls -d profile-*-link | sort -V | tr '\n' ' ')" = "profile-40-link profile-41-link profile-42-link profile-43-link profile-44-link " ]
    prune_generations "$PWD/profile"
    [ "$(tail -n 2 calls | tr '\n' ' ')" = "boot garbage " ]
    [ "$(readlink profile)" = profile-44-link ]
    prune_generations "$PWD/missing/profile" # fails, and goes on
    touch $out
  '';

  # The self-update with stand-ins for Nix, systemd and the health check: what
  # it does and what it tells galactusd, for every way it can end.
  self-update =
    runCommand "galactus-self-update-test"
      {
        nativeBuildInputs = [
          jq
          shellcheck-minimal
        ];
      }
      ''
        # A complaint here would stop the build of the server's next system.
        cat ${./prune-generations.sh} ${./self-update.sh} > script
        shellcheck --shell bash --exclude SC2016,SC2329,SC2154 script
        bash ${./tests/self-update.sh} ${./self-update.sh}
        touch $out
      '';

  # The same for the update of fleet and cluster machines. How each kind is
  # judged is in checks.cluster and TestRollout.
  machine-update =
    runCommand "galactus-machine-update-test"
      {
        nativeBuildInputs = [
          jq
          util-linux
        ];
      }
      ''
        bash ${./tests/machine-update.sh} ${./machine-update.sh}
        touch $out
      '';

  # The imports in gobuild-nix.lock are those of the code. A missing one can
  # stop the build of the binaries; tools/golock notices it in `go test`, too.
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
