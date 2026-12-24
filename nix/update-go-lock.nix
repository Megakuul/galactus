# `nix run path:.#update-go-lock`: write gobuild-nix.lock, which names every
# third-party module with its hash and the imports between the packages of this
# repository. Needed after go.mod or go.sum changed, and after a package was
# added, removed or began to import another one of this repository (what is
# not named here is compiled once more for every binary; `go test
# ./tools/golock` compares it).
#
# The generator of gobuild.nix lists the packages for one system. Files such
# as tray_windows.go import other packages than their Linux counterparts, so
# it runs once per system Galactus is built for and the imports are joined.
{
  callPackage,
  writeShellApplication,
  gobuild-nix,
  path,
  go,
  jq,
  yj,
  nix,
}:

let
  generate = (gobuild-nix.packages { inherit callPackage; }).gobuild-nix-generate;
in
writeShellApplication {
  name = "update-go-lock";
  runtimeInputs = [
    generate
    go
    jq
    yj
    nix
  ];
  text = ''
    while [ ! -f go.mod ]; do
      [ "$PWD" != / ] || { echo "run this inside the repository" >&2; exit 1; }
      cd ..
    done
    root=$PWD
    export CGO_ENABLED=0 GOFLAGS=-mod=readonly GOWORK=off
    work=$(mktemp -d)
    trap 'rm -rf "$work"' EXIT
    # A copy: the generator writes its lock beside go.mod, and it needs a
    # setting there. Symlinks would be listed by their targets' paths.
    tar --exclude=./.git --exclude='./result*' -cf - go.mod go.sum cmd internal | tar -xf - -C "$work"
    [ ! -f gobuild-nix.lock ] || cp gobuild-nix.lock "$work/"
    cd "$work"
    echo 'package = true' > gobuild-nix.toml
    for os in linux darwin windows; do
      GOOS=$os GOARCH=amd64 gobuild-nix-generate -f ${path}
      yj -tj < gobuild-nix.lock > "$os.json"
    done
    jq -S -s '
      .[0] + {package: (map(.package) | map(to_entries) | add | group_by(.key)
        | map({key: .[0].key, value: {dir: .[0].value.dir, require: (map(.value.require // []) | add | unique)}})
        | from_entries)}
    ' linux.json darwin.json windows.json | yj -jt > "$root/gobuild-nix.lock"
    echo "wrote gobuild-nix.lock"
  '';
}
