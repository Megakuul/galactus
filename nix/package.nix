# One builder for all Galactus binaries. The three binaries are mains under
# cmd/ of a single Go module, so they share one source tree, one go.mod and
# therefore one vendorHash, which lives only here.
#
#   cmd     which cmd/<name> to build ("galactusd", "galactus-node", "galactus")
#   goos    cross-compile target, e.g. "windows" or "darwin"; null = host
#   goarch  e.g. "amd64", "arm64"; null = host
#   subPackage  main package to build when it is not cmd/<cmd>, e.g. the
#           deploy VM test driver internal/deploy/cmd/deploy-vmtest
#
# Cross builds do not use pkgsCross: with CGO_ENABLED=0 Go cross-compiles by
# itself, so we only override GOOS/GOARCH and reuse the host toolchain (no
# cross toolchain to build, everything comes from the binary cache).
{
  lib,
  buildGoModule,
  version,
  cmd,
  goos ? null,
  goarch ? null,
  subPackage ? "cmd/${cmd}",
}:

let
  # ---------------------------------------------------------------------------
  # vendorHash: the hash of all Go module dependencies (go.mod + go.sum).
  # It changes every time someone adds, removes or bumps a dependency.
  #
  # Refresh it with:   nix/update-vendor-hash.sh
  # (it sets lib.fakeHash, builds .#galactusd.goModules, and writes the hash
  # Nix reports back into this line; it uses null when there are no deps).
  # Manual way: set vendorHash = lib.fakeHash; run
  #   nix build .#galactusd.goModules
  # and copy the "got: sha256-..." value here.
  # ---------------------------------------------------------------------------
  vendorHash = "sha256-hY2unvEls1sjKy500wGaEGwDVBgxBWPeA+g2+dtrydQ=";

  cross = goos != null || goarch != null;
  suffix = lib.optionalString cross "-${goos}-${goarch}";
  exe = cmd + lib.optionalString (goos == "windows") ".exe";

  # Only Go inputs: changes to nix/, deploy/ or docs/ must not rebuild the
  # binaries or change the source hash of goModules.
  root = ../.;
  src = lib.fileset.toSource {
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
in
buildGoModule (finalAttrs: {
  pname = cmd + suffix;
  inherit version src vendorHash;

  # All variants share one goModules derivation (same name, same src, same
  # hash), so dependencies are fetched once, not per binary or per commit.
  overrideModAttrs = _: { name = "galactus-go-modules"; };

  subPackages = [ subPackage ];

  env.CGO_ENABLED = 0;

  ldflags = [
    "-s"
    "-w"
    "-X main.version=${version}"
  ];

  # buildGoModule pins GOOS/GOARCH to the host platform via env; exporting
  # here wins over that. It runs in postConfigure, not preBuild, because
  # preBuild is inherited by the goModules derivation and would change it.
  postConfigure = lib.optionalString cross ''
    export GOOS=${goos} GOARCH=${goarch}
  '';

  # `go install` puts cross binaries in bin/<goos>_<goarch>/.
  postBuild = lib.optionalString cross ''
    if [ -d "$GOPATH/bin/${goos}_${goarch}" ]; then
      mv "$GOPATH/bin/${goos}_${goarch}"/* "$GOPATH/bin/"
      rmdir "$GOPATH/bin/${goos}_${goarch}"
    fi
  '';

  # Tests run once, in the go-test check (nix/checks.nix), not per binary.
  doCheck = false;

  # buildGoModule silently skips a subPackage without buildable Go files and
  # would produce an empty package. Fail loudly instead.
  postInstall = ''
    if [ ! -e "$out/bin/${exe}" ]; then
      echo "error: ${subPackage} produced no binary (no main package yet?)" >&2
      exit 1
    fi
  '';

  passthru.exe = exe;

  meta = {
    description = "Galactus ${cmd}: self-hosted control plane for coding agents";
    homepage = "https://github.com/megakuul/galactus";
    mainProgram = cmd;
    platforms = if cmd == "galactusd" then lib.platforms.linux else lib.platforms.unix;
  };
})
