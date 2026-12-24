# The compiled parts of every Galactus Go build for one target (GOOS/GOARCH),
# split with gobuild.nix (https://github.com/adisbladis/gobuild.nix) so that a
# change rebuilds what it touches and nothing else:
#
#   std                 the Go standard library, one derivation
#   modules             one derivation per third-party module of go.mod
#   packages            one derivation per Go package of this repository
#
# nix/package.nix builds the main packages on top of them (a binary is the
# derivation of its main package) and nix/checks.nix runs
# `go vet` and `go test` on top of them.
#
# What rebuilds when:
#
#   a third-party module is bumped: that module, the modules that require it,
#       and Galactus's own packages (all of them carry go.mod).
#   a non-test file or an embedded file of a package changes: that package
#       and the packages that import it, then each binary made of them.
#   only the commit changes (docs, tests, nix/, ...): each binary is linked
#       again, because it carries the revision in its version string.
#       Nothing but its main package is compiled.
#
# Each derivation holds the Go build cache entries of what it compiled, and
# the ones above it read them (GOCACHEPROG). That cache is content-addressed:
# an entry that is missing or does not match is compiled where it is needed.
# The derivation of a binary (nix/package.nix) has the sources of the whole
# repository, so a package or import that gobuild-nix.lock does not name yet
# is compiled there: it costs time, never the build (tools/golock reports it).
# Module versions are different (the lock decides which version is built),
# therefore they are compared with go.mod below.
#
# The lock is written by `nix run .#update-go-lock` (`just go-lock`).
{
  lib,
  callPackage,
  stdenv,
  go,
  gobuild-nix,
  goos ? null,
  goarch ? null,
}:

let
  host = stdenv.hostPlatform.go;
  GOOS = if goos != null then goos else host.GOOS;
  GOARCH = if goarch != null then goarch else host.GOARCH;

  root = ../.;
  modulePath = "github.com/megakuul/galactus";

  lock =
    let
      read = fromTOML (builtins.readFile ../gobuild-nix.lock);
      # "path version" of the require lines of go.mod.
      required = lib.concatMap (
        line:
        let
          m = builtins.match "[[:space:]]*(require[[:space:]]+)?([^[:space:]]+)[[:space:]]+(v[^[:space:]]+)([[:space:]]*//.*)?" line;
        in
        lib.optional (m != null) {
          path = lib.elemAt m 1;
          version = lib.elemAt m 2;
        }
      ) (lib.splitString "\n" (builtins.readFile ../go.mod));
      stale = lib.filter (r: (read.locked.${r.path}.version or null) != r.version) required;
    in
    lib.throwIf (stale != [ ]) "gobuild-nix.lock does not match go.mod (${
      lib.concatMapStringsSep ", " (r: "${r.path} ${r.version}") stale
    }); run: nix run path:.#update-go-lock" read;

  # The environment of every `go` command. Compile steps are cached by their
  # flags and environment, so a difference here between two derivations turns
  # cache hits into recompiles.
  env = {
    inherit GOOS GOARCH;
    CGO_ENABLED = "0";
    GOFLAGS = "-trimpath";
    GOTOOLCHAIN = "local";
    GOWORK = "off";
  };
  withEnv =
    extra: drv:
    drv.overrideAttrs (old: {
      env = (old.env or { }) // env // extra;
    });

  # What a package is made of: every file in its directory and below it, up
  # to the next package, except tests. "Every file" rather than "*.go"
  # because of //go:embed (the web UI, SQL migrations, templates, ...): a new
  # embedded file must not need a change here.
  dirOf = path: lib.removePrefix "/" lock.package.${path}.dir;
  packageFiles = lib.mapAttrs (
    path: _:
    let
      dir = dirOf path;
      nested = lib.filter (lib.hasPrefix "${dir}/") (map dirOf (lib.attrNames lock.package));
      at = d: lib.fileset.maybeMissing (root + "/${d}");
    in
    lib.fileset.difference (lib.fileset.fileFilter (f: !(lib.hasSuffix "_test.go" f.name)) (
      root + "/${dir}"
    )) (lib.fileset.unions (map at (nested ++ [ "${dir}/testdata" ])))
  ) lock.package;

  # The source of a package: its files and those of everything it imports.
  packageSrc =
    path:
    let
      closure = builtins.genericClosure {
        startSet = [ { key = path; } ];
        operator =
          item:
          map (key: { inherit key; }) (
            lib.filter (p: lock.package ? ${p}) (lock.package.${item.key}.require or [ ])
          );
      };
    in
    lib.fileset.toSource {
      inherit root;
      fileset = lib.fileset.unions ([ ../go.mod ] ++ map (i: packageFiles.${i.key}) closure);
    };

  # Every file that can be part of a binary, whatever the lock says.
  allSrc = lib.fileset.toSource {
    inherit root;
    fileset = lib.fileset.unions [
      ../go.mod
      ../go.sum
      (lib.fileset.fileFilter (f: !(lib.hasSuffix "_test.go" f.name)) ../cmd)
      (lib.fileset.fileFilter (f: !(lib.hasSuffix "_test.go" f.name)) ../internal)
    ];
  };

  ownPackage =
    drv:
    let
      path = drv.goPackagePath;
    in
    withEnv { goBuildPackages = path; } (
      drv.overrideAttrs {
        name = "galactus-go-${GOOS}-${GOARCH}-${lib.replaceStrings [ "/" ] [ "-" ] (dirOf path)}";
        src = packageSrc path;
        # `go list -export` compiles without linking, also for a main package
        # (nix/checks.nix). An error is left to the binary's own build,
        # which reports it properly.
        buildPhase = ''
          runHook preBuild
          ${useCores}
          go list -e -export -f '{{with .Error}}{{.}}{{end}}' ${path} || true
          runHook postBuild
        '';
        dontInstall = true;
        # Nothing here is a program; only the build cache entries matter.
        dontStrip = true;
        dontPatchELF = true;
        dontPatchShebangs = true;
        dontPatch = true;
        dontUpdateAutotoolsGnuConfigScripts = true;
        noAuditTmpdir = true;
      }
    );

  # Shell: respect the `cores` setting of Nix (Go would use every CPU).
  useCores = ''
    if [ "''${NIX_BUILD_CORES:-0}" -gt 0 ]; then
      export GOMAXPROCS=$NIX_BUILD_CORES
    fi
  '';

  goSet =
    (callPackage gobuild-nix.lib.mkGoSet {
      inherit go;
      goLock = lock;
      rootDir = root;
      overridePackage = ownPackage;
    }).overrideScope
      (
        _: prev:
        {
          # Without the go command and the tools, which nothing links.
          std = withEnv { } (prev.std.overrideAttrs { goBuildPackages = "std"; });
        }
        // lib.mapAttrs (path: _: withEnv { } prev.${path}) lock.locked
      );
in
{
  inherit
    go
    env
    lock
    goSet
    allSrc
    useCores
    modulePath
    ;
  # The packages of this repository, by import path.
  packages = lib.mapAttrs (path: _: goSet.${path}) lock.package;

  # The third-party modules.
  modules = map (path: goSet.${path}) (lib.attrNames lock.locked);

  # What `go vet` and `go test` see: the whole repository except the parts
  # that no Go test reads.
  checkSrc = lib.fileset.toSource {
    inherit root;
    fileset = lib.fileset.difference root (
      lib.fileset.unions (
        map lib.fileset.maybeMissing [
          ../nix
          ../deploy
          ../docs
          ../flake.nix
          ../flake.lock
          ../gobuild-nix.lock
          ../.envrc
          ../.gitignore
        ]
      )
    );
  };
}
