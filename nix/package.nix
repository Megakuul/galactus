# One builder for all Galactus binaries. They are mains of a single Go module
# and share its compiled packages (nix/go.nix). This derivation compiles the
# main package and links.
#
#   cmd     which cmd/<name> to build ("galactusd", "galactus-node", "galactus")
#   goos    cross-compile target, e.g. "windows" or "darwin"; null = host
#   goarch  e.g. "amd64", "arm64"; null = host
#   subPackage  main package to build when it is not cmd/<cmd>, e.g. the
#           deploy VM test driver internal/deploy/cmd/deploy-vmtest
#   ldflags further flags for the linker
#
# Cross builds do not use pkgsCross: with CGO_ENABLED=0 Go cross-compiles by
# itself, so we only set GOOS/GOARCH and reuse the host toolchain (no cross
# toolchain to build, everything comes from the binary cache).
#
# `version` contains the git revision and so changes with every commit. It is
# used here and nowhere in nix/go.nix: a new commit links again (about a
# second) and compiles no other package unless Go sources changed.
{
  lib,
  stdenv,
  callPackage,
  gobuild-nix,
  version,
  commit ? "",
  released ? "",
  cmd,
  goos ? null,
  goarch ? null,
  subPackage ? "cmd/${cmd}",
  ldflags ? [ ],
}:

let
  parts = callPackage ./go.nix { inherit gobuild-nix goos goarch; };
  path = "${parts.modulePath}/${subPackage}";
  main =
    parts.packages.${path}
      or (throw "${subPackage} is not in gobuild-nix.lock; run: nix run path:.#update-go-lock");

  cross = goos != null || goarch != null;
  suffix = lib.optionalString cross "-${goos}-${goarch}";
  exe = cmd + lib.optionalString (parts.env.GOOS == "windows") ".exe";
in
stdenv.mkDerivation {
  pname = cmd + suffix;
  inherit version;

  src = parts.allSrc;

  nativeBuildInputs = [ parts.goSet.hooks.goAppHook ];
  # The compiled packages it is made of, and every module: a package that the
  # lock does not name yet is compiled here and may need any of them.
  buildInputs = lib.unique (main.propagatedBuildInputs ++ parts.modules);
  dontPatch = true;
  dontUpdateAutotoolsGnuConfigScripts = true;

  inherit (parts) env;

  buildPhase = ''
    runHook preBuild
    ${parts.useCores}
    mkdir -p $out/bin
    # -v names the packages that are compiled here. With a current lock that
    # is the main package alone: any other one was missing from the parts.
    go build -v -o $out/bin/ -ldflags="-s -w -X main.version=${version}${
      lib.optionalString (
        cmd == "galactus-node" && commit != ""
      ) " -X main.commit=${commit} -X main.released=${released}"
    }${lib.concatMapStrings (f: " ${f}") ldflags}" ${path}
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
    # For nix/checks.nix.
    goParts = parts;
    # What the next rebuild starts from (nix/self-update.nix).
    buildParts = [
      parts.go
      parts.goSet.std
      parts.goSet.hooks.goPackageHook
      parts.goSet.hooks.goModuleHook
      parts.goSet.hooks.goAppHook
    ]
    ++ main.propagatedBuildInputs;
  };

  meta = {
    description = "Galactus ${cmd}: self-hosted control plane for coding agents";
    homepage = "https://github.com/megakuul/galactus";
    mainProgram = cmd;
    platforms = if cmd == "galactusd" then lib.platforms.linux else lib.platforms.unix;
  };
}
