# tally: status

## Works

- `nix flake check`: unit and CLI tests, clippy with warnings as errors, rustfmt.
- `nix build` on x86_64-linux.

## In progress

## Next

- First run on Windows and macOS nodes: `galactus matrix --os linux,darwin,windows -- cargo test`.

## Known problems

- `scoopfile.json` and the Windows toolchain path are untested on a real Windows node.
