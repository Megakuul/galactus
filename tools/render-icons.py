"""Renders the PNG icons of the console from icons/icon.svg
and the icon of a browser tab (tab.ico) from icons/tab.svg.

python3 tools/draw-obama.py && nix shell nixpkgs#resvg -c python3 tools/render-icons.py
"""

import pathlib
import struct
import subprocess
import tempfile

ICONS = pathlib.Path(__file__).parent.parent / "internal/web/ui/static/icons"
svg = (ICONS / "icon.svg").read_text()

# Maskable icons fill the square; the head stays in the middle 80%.
maskable = svg.replace('rx="112"', 'rx="0"').replace("scale(1.2)", "scale(1.06)")

# Android tints the badge by its alpha channel. A line drawing: hair, ears, a smile.
badge = """<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 96 96">
<path fill="#fff" d="M19 42Q12 5 48 5T77 42Q75 29 68 25Q48 20 28 25Q21 29 19 42Z"/>
<path fill="none" stroke="#fff" stroke-width="6" stroke-linecap="round" d="M23 40Q22 90 48 90T73 40M20 44C8 40 8 62 23 62M76 44C88 40 88 62 73 62M34 66Q48 80 62 66"/>
<circle cx="37" cy="47" r="4.5" fill="#fff"/><circle cx="59" cy="47" r="4.5" fill="#fff"/></svg>"""


def png(body, size):
    with tempfile.TemporaryDirectory() as d:
        src, out = pathlib.Path(d) / "in.svg", pathlib.Path(d) / "out.png"
        src.write_text(body)
        subprocess.run(["resvg", "-w", str(size), "-h", str(size), src, out], check=True)
        return out.read_bytes()


for name, size, body in (
    ("icon-180", 180, svg),
    ("icon-192", 192, svg),
    ("icon-512", 512, svg),
    ("maskable-512", 512, maskable),
    ("badge-96", 96, badge),
):
    (ICONS / f"{name}.png").write_bytes(png(body, size))

# Each size is drawn from the vector, not scaled down from the largest.
sizes = [(n, png((ICONS / "tab.svg").read_text(), n)) for n in (16, 32, 48)]
head, at = struct.pack("<HHH", 0, 1, len(sizes)), 6 + 16 * len(sizes)
for n, data in sizes:
    head += struct.pack("<BBBBHHII", n, n, 0, 0, 1, 32, len(data), at)
    at += len(data)
(ICONS / "tab.ico").write_bytes(head + b"".join(d for _, d in sizes))
