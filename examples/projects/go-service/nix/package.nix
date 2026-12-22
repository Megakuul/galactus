{
  lib,
  buildGoModule,
  version,
}:

buildGoModule {
  pname = "go-service";
  inherit version;

  # Only what the build reads: editing docs or nix files does not rebuild.
  src = lib.fileset.toSource {
    root = ../.;
    fileset = lib.fileset.unions [
      ../go.mod
      ../go.sum
      (lib.fileset.fileFilter (f: f.hasExt "go") ../.)
    ];
  };

  # Update after changing go.mod: set to lib.fakeHash, build, copy the hash
  # from the error.
  vendorHash = "sha256-h49chNxOMzKUKN26Hf51eZjtfu7zIY0PRhI5w8XhDrQ=";

  # Static binary: modernc.org/sqlite is pure Go, so no cgo is needed.
  env.CGO_ENABLED = "0";
  ldflags = [
    "-s"
    "-w"
    "-X main.version=${version}"
  ];

  # `go test ./...` runs in checkPhase; a failing test fails `nix build`.

  meta = {
    description = "Small notes API with a health endpoint";
    mainProgram = "go-service";
  };
}
