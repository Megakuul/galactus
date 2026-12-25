{
  description = "A service that exists only to try deployments";
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/23bf3288d87fd6d46b0f2ef6e7050b770839f5d6";
  outputs =
    { self, nixpkgs }:
    {
      packages = nixpkgs.lib.genAttrs [ "x86_64-linux" "aarch64-linux" ] (
        system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
        in
        {
          trial = pkgs.writeShellScriptBin "trial" ''
            export PATH=${pkgs.busybox}/bin
            exec httpd -f -p "$HOST:$PORT" -h ${./www}
          '';
        }
      );
    };
}
