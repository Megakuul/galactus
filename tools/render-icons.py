"""Renders the PNG icons of the console from icons/icon.svg.

nix shell --impure --expr 'with import (builtins.getFlake "nixpkgs") {};
  python3.withPackages (p: [ p.playwright ])' -c python3 tools/render-icons.py

Needs PLAYWRIGHT_BROWSERS_PATH (nixpkgs#playwright-driver.browsers).
"""

import pathlib

from playwright.sync_api import sync_playwright

ICONS = pathlib.Path(__file__).parent.parent / "internal/web/ui/static/icons"
svg = (ICONS / "icon.svg").read_text()

# Maskable icons fill the square; what matters stays in the middle 80%.
inner = svg.replace('rx="112"', 'rx="0"')
maskable = (
    '<div style="background:#050509;width:100vw;height:100vh;display:grid;place-items:center">'
    f'<div style="width:86%;height:86%">{inner}</div></div>'
)

# Android tints the badge by its alpha channel, so it is a plain silhouette.
badge = """<svg xmlns="http://www.w3.org/2000/svg" viewBox="-48 -48 96 96" fill="#fff">
<circle r="31" fill="none" stroke="#fff" stroke-width="7"/>
<path d="M0-46L5-31L0-26L-5-31ZM0 46L5 31L0 26L-5 31ZM-46 0L-31-5L-26 0L-31 5ZM46 0L31-5L26 0L31 5Z"/>
<path d="M0-23C13-10 13 10 0 23C-13 10-13-10 0-23"/></svg>"""

with sync_playwright() as p:
    page = p.chromium.launch().new_page()
    for name, size, body in (
        ("icon-180", 180, svg),
        ("icon-192", 192, svg),
        ("icon-512", 512, svg),
        ("maskable-512", 512, maskable),
        ("badge-96", 96, badge),
    ):
        page.set_viewport_size({"width": size, "height": size})
        page.set_content(f"<style>body{{margin:0}}svg{{display:block;width:100%;height:100%}}</style>{body}")
        page.screenshot(path=ICONS / f"{name}.png", omit_background=True)
