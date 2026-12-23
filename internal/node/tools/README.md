# Programs the Linux helper carries

Static builds, compressed, for amd64 and arm64. The helper unpacks and runs
them as separate programs where podman does not work (docs/node-install.md,
"Without podman"). They are not linked into it.

| file | program | licence | source |
| --- | --- | --- | --- |
| `bwrap-*.gz` | bubblewrap 0.13.1 | LGPL-2.0-or-later | https://github.com/containers/bubblewrap |
| `pasta-*.gz` | pasta, of passt 2026_07_16 | GPL-2.0-or-later | https://passt.top/passt |

Both are statically linked with musl (MIT), bubblewrap also with libcap
(BSD-3-Clause or GPL-2.0). They are built, unchanged, from the nixpkgs that
`flake.lock` names. `nix build .#galactus-node-tools` builds them again, and

    nix build .#galactus-node-tools.sources

gives exactly the source archives and patches they were made from.

`just node-tools` renews the files after nixpkgs was updated. The flake's
`node-tools` check fails when they are not what that build gives.
