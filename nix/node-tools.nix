# The programs the Linux helper carries along for machines without podman:
# bubblewrap (the sandbox) and pasta (its private network), static, for both
# processors. tools/update-node-tools.sh puts them, compressed, into
# internal/node/tools/; the `node-tools` check compares them with this build.
{
  lib,
  pkgs,
}:

let
  forTarget =
    cross:
    let
      static = cross.pkgsStatic;
    in
    {
      bwrap = (static.bubblewrap.override { }).overrideAttrs (_: {
        doCheck = false;
      });
      pasta = static.passt;
    };
  sources =
    let
      static = pkgs.pkgsCross.musl64.pkgsStatic;
    in
    pkgs.linkFarm "galactus-node-tools-sources" (
      lib.concatMap
        (
          p:
          [
            {
              name = p.name;
              path = p.src;
            }
          ]
          ++ lib.imap0 (i: patch: {
            name = "${p.name}-patches/${toString i}-${builtins.unsafeDiscardStringContext (baseNameOf patch)}";
            path = patch;
          }) (p.patches or [ ])
        )
        [
          static.bubblewrap
          static.passt
          static.libcap
          static.musl
        ]
    );
  targets = {
    amd64 = forTarget pkgs.pkgsCross.musl64;
    arm64 = forTarget pkgs.pkgsCross.aarch64-multiplatform-musl;
  };
in
pkgs.runCommand "galactus-node-tools" { passthru = { inherit sources; }; } (
  lib.concatStrings (
    lib.mapAttrsToList (arch: t: ''
      mkdir -p $out/${arch}
      cp ${lib.getExe t.bwrap} $out/${arch}/bwrap
      cp ${t.pasta}/bin/passt $out/${arch}/pasta
    '') targets
  )
)
