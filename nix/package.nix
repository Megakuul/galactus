# One builder for all Galactus binaries. They are mains of a single Go module,
# so they share one source tree, one go.mod and one set of build caches
# (nix/go.nix). This derivation only links: the standard library, the
# dependencies and Galactus's own packages come compiled from those caches.
#
#   cmd     which cmd/<name> to build ("galactusd", "galactus-node", "galactus")
#   goos    cross-compile target, e.g. "windows" or "darwin"; null = host
#   goarch  e.g. "amd64", "arm64"; null = host
#   subPackage  main package to build when it is not cmd/<cmd>, e.g. the
#           deploy VM test driver internal/deploy/cmd/deploy-vmtest
#
# Cross builds do not use pkgsCross: with CGO_ENABLED=0 Go cross-compiles by
# itself, so we only set GOOS/GOARCH and reuse the host toolchain (no cross
# toolchain to build, everything comes from the binary cache).
#
# `version` contains the git revision and so changes with every commit. It is
# used here and nowhere in nix/go.nix: a new commit links again (seconds) and
# compiles nothing unless Go sources changed.
{
  lib,
  stdenv,
  callPackage,
  version,
  cmd,
  goos ? null,
  goarch ? null,
  subPackage ? "cmd/${cmd}",
}:

let
  parts = callPackage ./go.nix { inherit goos goarch; };

  cross = goos != null || goarch != null;
  suffix = lib.optionalString cross "-${goos}-${goarch}";
  exe = cmd + lib.optionalString (parts.env.GOOS == "windows") ".exe";
in
stdenv.mkDerivation {
  pname = cmd + suffix;
  inherit version;

  src = parts.buildSrc;

  nativeBuildInputs = [
    parts.go
    parts.lndir
  ];

  inherit (parts) env;

  dontConfigure = true;

  buildPhase = ''
    runHook preBuild
    ${parts.useCaches [
      parts.depsCache
      parts.pkgsCache
    ]}
    mkdir -p $out/bin
    # -v names the packages that are compiled here. With complete caches that
    # is none: any package listed in the build log was missing from them.
    go build -v -o $out/bin/ -ldflags="-s -w -X main.version=${version}" ./${subPackage}
    runHook postBuild
  '';

  # `go build -o dir/` writes nothing for a package that is not a main.
  # Fail loudly instead of producing an empty package.
  installPhase = ''
    runHook preInstall
    if [ ! -e "$out/bin/${exe}" ]; then
      echo "error: ${subPackage} produced no binary (no main package yet?)" >&2
      exit 1
    fi
    runHook postInstall
  '';

  # Linked with -s -w already; the host's strip and patchelf have nothing to
  # do on a static binary and do not understand the cross targets.
  dontStrip = true;
  dontPatchELF = true;

  passthru = {
    inherit exe;
    # For nix/update-vendor-hash.sh and nix/checks.nix.
    inherit (parts) goModules;
    goParts = parts;
  };

  meta = {
    description = "Galactus ${cmd}: self-hosted control plane for coding agents";
    homepage = "https://github.com/megakuul/galactus";
    mainProgram = cmd;
    platforms = if cmd == "galactusd" then lib.platforms.linux else lib.platforms.unix;
  };
}
