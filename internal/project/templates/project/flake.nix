{
  description = "{{nix .Name}}";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs = { self, nixpkgs }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" "x86_64-darwin" "aarch64-darwin" ];
      forAll = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
    in {
      # The project's toolchain: add what it needs to build and test here.
      devShells = forAll (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [ ];
        };
      });
    };
}
