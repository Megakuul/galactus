{
  description = "web-app: a small TypeScript web app with a dev server";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs =
    { self, nixpkgs }:
    let
      lib = nixpkgs.lib;
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "aarch64-darwin"
      ];
      forAll = f: lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});

      npmVersion = (lib.importJSON ./package.json).version;
      version = npmVersion + "+" + (self.shortRev or self.dirtyShortRev or "dirty");

      webApp =
        pkgs:
        pkgs.buildNpmPackage {
          pname = "web-app";
          inherit version;
          nodejs = pkgs.nodejs_24;
          src = lib.fileset.toSource {
            root = ./.;
            fileset = lib.fileset.unions [
              ./package.json
              ./package-lock.json
              ./tsconfig.json
              ./src
              ./test
              ./public
            ];
          };
          # Update after changing package-lock.json: set to lib.fakeHash,
          # build, copy the hash from the error.
          npmDepsHash = "sha256-y9JZ5OGiaovDUJ7RMO2yF1Sewa5tfxZ28+ei1XTVTP4=";

          # `npm run build` runs by default; run the tests as well.
          doCheck = true;
          checkPhase = ''
            runHook preCheck
            npm test
            runHook postCheck
          '';

          # The server finds public/ and the client relative to itself
          # (dist/src/server.js -> ../../), so keep that layout.
          installPhase = ''
            runHook preInstall
            mkdir -p $out/lib/web-app $out/bin
            cp -r dist public package.json $out/lib/web-app/
            makeWrapper ${lib.getExe pkgs.nodejs_24} $out/bin/web-app \
              --add-flags $out/lib/web-app/dist/src/server.js
            runHook postInstall
          '';

          meta.mainProgram = "web-app";
        };
    in
    {
      packages = forAll (pkgs: {
        default = webApp pkgs;
      });

      devShells = forAll (pkgs: {
        default = pkgs.mkShell {
          packages = [
            pkgs.nodejs_24
            pkgs.prefetch-npm-deps # prints npmDepsHash for package-lock.json
          ];
        };
      });

      checks = forAll (pkgs: {
        package = webApp pkgs;
      });

      formatter = forAll (pkgs: pkgs.nixfmt);
    };
}
