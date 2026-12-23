#!/bin/sh
# Build the files of the rolling release "node" (packaging/get.sh installs
# from it): the helper for every platform, the installers and SHA256SUMS.
#
#   nix develop -c packaging/node-assets.sh DIR VERSION
set -eu

out=${1:?usage: node-assets.sh DIR VERSION}
version=${2:?usage: node-assets.sh DIR VERSION}
cd "$(dirname "$0")/.."
mkdir -p "$out"
# What helpers compare releases with (internal/node/update). Only a clean
# checkout is a revision.
commit='' released=''
if [ -z "$(git status --porcelain --untracked-files=no)" ]; then
	commit=$(git rev-parse HEAD)
	released=$(git log -1 --format=%ct)
fi
for t in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64; do
	os=${t%/*} arch=${t#*/} ext=
	[ "$os" != windows ] || ext=.exe
	CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w -X main.version=$version -X main.commit=$commit -X main.released=$released" \
		-o "$out/galactus-node-$os-$arch$ext" ./cmd/galactus-node
done
tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner --format=gnu --mode='u+rw,go=rX' \
	--transform 's|^|galactus-node-packaging/|' \
	-czf "$out/galactus-node-packaging.tar.gz" packaging/linux packaging/macos packaging/windows docs/node-install.md
(cd "$out" && sha256sum galactus-node-* >SHA256SUMS)
