# The shared, cacheable parts of every Galactus Go build for one target
# (GOOS/GOARCH). nix/package.nix links binaries on top of them and
# nix/checks.nix runs `go vet` and `go test` on top of them.
#
#   goModules   downloaded dependency modules (fixed-output, vendorHash)
#   modCache    the same modules unpacked as a read-only GOMODCACHE
#   depsCache   Go build cache: standard library and third-party packages
#   pkgsCache   Go build cache: Galactus's own packages
#
# What rebuilds when:
#
#   go.mod / go.sum change, or nixpkgs (the Go toolchain) is bumped:
#       goModules, modCache, depsCache, then everything below.
#   a non-test Go file or an embedded file under cmd/ or internal/ changes:
#       pkgsCache (compiles Galactus's own packages, once for all binaries),
#       then each binary is linked again.
#   only the commit changes (docs, tests, examples/, nix/, ...):
#       each binary is linked again, because it carries the revision in its
#       version string. Nothing is compiled.
#
# It works because the Go build cache is content-addressed: a compile step is
# looked up by a hash of its inputs (source files, flags, compiler,
# GOOS/GOARCH, dependencies). Every derivation here therefore uses the same
# environment (`env` below) and starts from the caches of the ones before it.
# A package that is not in a cache is not an error, it is compiled where it
# is needed. So a stale or incomplete cache costs time, never correctness.
{
  lib,
  stdenv,
  buildGoModule,
  go,
  lndir,
  goos ? null,
  goarch ? null,
}:

let
  # ---------------------------------------------------------------------------
  # vendorHash: the hash of all Go module dependencies (go.mod + go.sum).
  # It changes every time someone adds, removes or bumps a dependency.
  #
  # Refresh it with:   nix/update-vendor-hash.sh
  # (it sets lib.fakeHash, builds .#galactus-node.goModules, and writes the
  # hash Nix reports back into this line).
  # Manual way: set vendorHash = lib.fakeHash; run
  #   nix build path:.#galactus-node.goModules
  # and copy the "got: sha256-..." value here.
  # ---------------------------------------------------------------------------
  vendorHash = "sha256-g3bo+J/CtsTd1a/1Op+eqa76qF4Him9ZMqanlsqSwiw=";

  host = stdenv.hostPlatform.go;
  GOOS = if goos != null then goos else host.GOOS;
  GOARCH = if goarch != null then goarch else host.GOARCH;
  target = "${GOOS}-${GOARCH}";
  # galactus-node-linux-amd64 built on x86_64-linux is a native build.
  native = GOOS == host.GOOS && GOARCH == host.GOARCH;

  root = ../.;
  rootPrefix = toString root + "/";

  # Dependencies are defined by these two files alone.
  modSrc = lib.fileset.toSource {
    inherit root;
    fileset = lib.fileset.unions [
      ../go.mod
      ../go.sum
    ];
  };

  # What a binary is made of: go.mod, go.sum and everything under cmd/ and
  # internal/ except tests. "Everything" rather than "*.go" because of
  # //go:embed (the web UI, SQL migrations, templates, hook.sh, ...): a new
  # embedded file must not need a change here.
  buildSrc = lib.cleanSourceWith {
    name = "galactus-go-src";
    src = root;
    filter =
      path: type:
      let
        rel = lib.removePrefix rootPrefix (toString path);
        top = lib.head (lib.splitString "/" rel);
        base = baseNameOf rel;
      in
      rel == "go.mod"
      || rel == "go.sum"
      || (
        lib.elem top [
          "cmd"
          "internal"
        ]
        && !(lib.hasSuffix "_test.go" base)
        && !(type == "directory" && base == "testdata")
      );
  };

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
          ../.envrc
          ../.gitignore
        ]
      )
    );
  };

  # Downloaded modules ($out is a GOPROXY directory). Fixed-output, so it is
  # fetched again only when vendorHash changes.
  goModules =
    (buildGoModule {
      name = "galactus-go-modules";
      src = modSrc;
      inherit vendorHash;
      proxyVendor = true;
      overrideModAttrs = _: { name = "galactus-go-modules"; };
    }).goModules;

  # The modules unpacked once, for all targets. Builds read sources from this
  # store path, so nothing is unpacked or verified again per build.
  modCache = stdenv.mkDerivation {
    name = "galactus-go-modcache";
    nativeBuildInputs = [ go ];
    buildCommand = ''
      export HOME=$TMPDIR
      mkdir module && cd module
      cp ${modSrc}/go.mod ${modSrc}/go.sum .
      GOMODCACHE=$out GOPROXY=file://${goModules} GOSUMDB=off GOTOOLCHAIN=local \
        go mod download
    '';
  };

  # The environment of every `go` command below. Compile steps are cached by
  # their flags and environment, so a difference here between two derivations
  # silently turns cache hits into recompiles.
  env = {
    inherit GOOS GOARCH;
    CGO_ENABLED = "0";
    GOFLAGS = "-trimpath";
    GOMODCACHE = "${modCache}";
    GOPROXY = "off";
    GOSUMDB = "off";
    GOTOOLCHAIN = "local";
    GOWORK = "off";
  };

  # Shell: a writable GOCACHE made of symlinks into the given cache
  # derivations. trim.txt is written fresh because Go otherwise deletes
  # entries older than five days when it exits, and store files are from 1970.
  useCaches = caches: ''
    export HOME=$TMPDIR GOPATH=$TMPDIR/go GOCACHE=$TMPDIR/go-cache
    # Respect the `cores` setting of Nix (Go would use every CPU).
    if [ "''${NIX_BUILD_CORES:-0}" -gt 0 ]; then
      export GOMAXPROCS=$NIX_BUILD_CORES
    fi
    mkdir -p "$GOCACHE"
    for cache in ${toString caches}; do
      lndir -silent "$cache" "$GOCACHE"
    done
    rm -f "$GOCACHE/trim.txt"
    date +%s > "$GOCACHE/trim.txt"
  '';

  # Shell: keep what this build added to GOCACHE (regular files; what came
  # from other caches are symlinks) as $out.
  saveCache = ''
    mkdir -p $out
    (cd "$GOCACHE" && find . -mindepth 2 -type f -exec cp --parents -t $out {} +)
    echo "saved $(find $out -type f | wc -l) cache entries, $(du -sh $out | cut -f1)"
  '';

  # Standard library and third-party packages. It sees go.mod and go.sum but
  # no Galactus source, so it cannot know which packages Galactus imports.
  # It compiles all of them: the whole standard library and every package of
  # the modules go.mod requires directly (Galactus can only import from
  # those), as far as they build for this target.
  depsCache = stdenv.mkDerivation {
    name = "galactus-go-deps-${target}";
    nativeBuildInputs = [
      go
      lndir
    ];
    inherit env;
    buildCommand = ''
      ${useCaches [ ]}
      mkdir module && cd module
      cp ${modSrc}/go.mod ${modSrc}/go.sum .

      go build std

      # The modules go.mod requires directly, as patterns: "example.org/mod/...".
      modules=$(awk '
        $1 == "require" && $2 == "(" { block = 1; next }
        block && $1 == ")" { block = 0; next }
        /\/\/ indirect/ { next }
        block && NF >= 2 { print $1 "/..." }
        $1 == "require" && $2 != "(" { print $2 "/..." }
      ' go.mod)
      # -e and .Incomplete: skip packages that do not exist on this target or
      # need modules Galactus does not use. Commands (examples) and
      # directories with only tests are skipped too.
      packages=$(go list -e -f '{{if and .GoFiles (not (or .Incomplete (eq .Name "main")))}}{{.ImportPath}}{{end}}' $modules 2>/dev/null || true)
      echo "compiling $(echo "$packages" | wc -w) third-party packages for ${target}"
      if [ -n "$packages" ]; then
        # Best effort: one package that does not compile must not cost the
        # cache of all the others.
        go build $packages || echo "warning: some third-party packages did not compile; they stay uncached"
      fi

      ${saveCache}
    '';
  };

  # Galactus's own packages, compiled once for all binaries of this target.
  # `go list -export` compiles without linking. Errors are left to the
  # binaries' own `go build`, which reports them properly; a package that is
  # broken but unused by a binary must not fail that binary.
  mains =
    if native then
      "./cmd/... ./internal/..."
    else
      # Only the node helper is cross-compiled.
      "./cmd/galactus-node";
  pkgsCache = stdenv.mkDerivation {
    name = "galactus-go-pkgs-${target}";
    src = buildSrc;
    nativeBuildInputs = [
      go
      lndir
    ];
    inherit env;
    dontConfigure = true;
    buildPhase = ''
      ${useCaches [ depsCache ]}
      go list -e -export -f '{{if .Error}}{{.ImportPath}}: {{.Error}}{{end}}' ${mains} || true
    '';
    installPhase = saveCache;
    dontFixup = true;
  };
in
{
  inherit
    go
    lndir
    env
    useCaches
    goModules
    modCache
    depsCache
    pkgsCache
    buildSrc
    checkSrc
    target
    native
    ;
}
