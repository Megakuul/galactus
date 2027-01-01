"""Prepares the paintings of the console's backdrop for the web.

nix shell --impure --expr 'with import (builtins.getFlake "nixpkgs") {};
  python3.withPackages (p: [ p.pillow ])' -c python3 tools/render-backdrop.py DIR

DIR holds the originals wide.png and tall.png. Their black is lifted
to the console's own ground, so the painting has no edge on the page.
"""

import pathlib
import sys

from PIL import Image, ImageChops

ICONS = pathlib.Path(__file__).parent.parent / "internal/web/ui/static/icons"
GROUND = (8, 9, 13)  # --bg of the dark theme

for name in ("wide", "tall"):
    art = Image.open(pathlib.Path(sys.argv[1]) / f"{name}.png").convert("RGB")
    art = ImageChops.screen(art, Image.new("RGB", art.size, GROUND))
    art.save(ICONS / f"presence-{name}.webp", quality=84, method=6)
