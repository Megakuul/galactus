{
  description = "gpu-demo: a headless Vulkan compute render whose test needs a real GPU";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs =
    { self, nixpkgs }:
    let
      lib = nixpkgs.lib;
      # Linux only: Vulkan on macOS needs MoltenVK, which this demo does not
      # set up.
      systems = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      forAll = f: lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
      version = "0.1.0+" + (self.shortRev or self.dirtyShortRev or "dirty");

      gpuDemo =
        pkgs:
        pkgs.stdenv.mkDerivation {
          pname = "gpu-demo";
          inherit version;
          src = lib.fileset.toSource {
            root = ./.;
            fileset = lib.fileset.unions [
              ./Makefile
              ./src
            ];
          };
          nativeBuildInputs = [ pkgs.glslang ];
          buildInputs = [
            pkgs.vulkan-headers
            pkgs.vulkan-loader
          ];
          makeFlags = [ "PREFIX=$(out)" ];
          # No checkPhase: the build sandbox has no GPU. The test runs on a
          # machine with one: galactus run --gpu --gpu-api vulkan -- make test
          meta.mainProgram = "gpu-demo";
        };
    in
    {
      packages = forAll (pkgs: {
        default = gpuDemo pkgs;
      });

      devShells = forAll (pkgs: {
        default = pkgs.mkShell {
          inputsFrom = [ (gpuDemo pkgs) ];
          packages = [ pkgs.vulkan-tools ]; # vulkaninfo, to see what the machine offers
          # On NixOS the loader finds the system's drivers in
          # /run/opengl-driver (hardware.graphics.enable = true). Elsewhere
          # point VK_DRIVER_FILES at the driver's ICD json.
        };
      });

      checks = forAll (pkgs: {
        package = gpuDemo pkgs;
      });

      formatter = forAll (pkgs: pkgs.nixfmt);
    };
}
