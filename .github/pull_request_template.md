## What and why

<!-- One paragraph. Link the requirement (R-number) or decision (D-number) if any. -->

## Packages touched

<!-- e.g. internal/session, cmd/galactusd. Contract files (internal/core,
internal/proto, internal/config, docs/API.md) changed? Say so explicitly. -->

## Checked

- [ ] `nix develop -c just check` passes, or the failures are in packages listed here as not mine:
- [ ] New files are staged (flakes only see tracked files)
- [ ] `just go-lock` run if go.mod/go.sum or the imports between packages changed
- [ ] VM tests (`just test-vm`) run if nix/ or the NixOS modules changed

## Not done / needs someone else

<!-- Contract changes you need, known gaps, follow-ups. -->
