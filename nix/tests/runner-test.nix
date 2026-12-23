# The Go tests of internal/node/runner as a program, for the VM tests.
{ pkgs, galactus-node }:

let
  parts = galactus-node.goParts;
in
pkgs.stdenv.mkDerivation {
  name = "galactus-runner-test";
  src = parts.checkSrc;
  nativeBuildInputs = [ parts.goSet.hooks.goAppHook ];
  buildInputs = pkgs.lib.attrValues parts.packages;
  inherit (parts) env;
  buildPhase = ''
    ${parts.useCores}
    mkdir -p $out/bin
    go test -c -o $out/bin/runner-test ./internal/node/runner
  '';
  dontInstall = true;
  dontFixup = true;
}
