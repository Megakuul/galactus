"""Makes the photographs of Barack Obama in the console and the icons from them.

python3 tools/photos.py            (needs Pillow; originals are fetched into .photos/)

All are in the public domain: works of the White House, taken from Wikimedia
Commons. They are cropped and scaled, nothing else. For each:

static/photos/NAME.webp        960x640, for cards and the top of a page on a phone
static/photos/NAME-wide.webp   1600 wide, for the top of a page and whole screens
static/photos/NAME-tall.webp   9:16, for a whole phone
static/photos/NAME-face.webp   192x192, his head

The app icons, the tray icon and the icon of the screen viewer come from his portrait.
js/ui/photos.js says what is used where; internal/web/VENDORED.md lists the sources.
"""

import io
import pathlib
import struct
import time
import urllib.parse
import urllib.request

from PIL import Image, ImageDraw, ImageFont

ROOT = pathlib.Path(__file__).parent.parent
OUT = ROOT / "internal/web/ui/static/photos"
ICONS = ROOT / "internal/web/ui/static/icons"
CACHE = ROOT / ".photos"

# name: (title on Commons, left and top of the 3:2 picture, its width, (middle of
# the face, its width) or None, which larger ones). All as a part of the width or height.
PHOTOS = {
    "feet": ("P121209PS-0101 (4504044818).jpg", (0, 0, 1), (0.60, 0.43, 0.27), "wide"),
    "pirate": ("U.S. President Barack Obama \"meets\" with speechwriter Cody Keenan, who dressed as a pirate for an Oval Office photo taken for use in the President's humorous speech to the White House Correspondents Association dinner May 9, 2009.jpg", (0, 0, 1), (0.737, 0.315, 0.16), "wide"),
    "pirate-laugh": ("U.S. President Barack Obama reacts to seeing speechwriter Cody Keenan outside the Oval Office on May 8, 2009.jpg", (0, 0, 1), (0.36, 0.30, 0.17), ""),
    "mic-drop": ("Barack Obama Mic Drop 2016.jpg", (0.062, 0, 0.8375), (0.445, 0.20, 0.19), "wide"),
    "scale": ("White House Trip Director Marvin Nicholson stopped to weigh himself on a scale, August 2010 (2).jpg", (0, 0, 1), (0.60, 0.235, 0.12), "wide"),
    "hush": ("P040811PS-0157 (5640471667).jpg", (0, 0, 1), (0.155, 0.22, 0.14), "wide"),
    "biden": ("Barack Obama smiling at Joe Biden, November 2009.jpg", (0, 0, 1), (0.555, 0.40, 0.34), "wide"),
    "arms": ("Barack Obama jokes with Joe Biden in the Oval Office, Feb. 9, 2015.jpg", (0, 0.03, 1), (0.385, 0.25, 0.28), "wide"),
    "run": ("President Barack Obama runs down the East Colonnade with family dog, Bo, on the dog's initial visit to the White House on March 15, 2009.jpg", (0, 0, 1), None, "wide"),
    "peek": ("P070109PS-0667 (3817333091).jpg", (0, 0.10, 1), (0.585, 0.243, 0.14), "wide"),
    "under-desk": ("Barack Obama looking under Resolute desk.jpg", (0, 0, 1), (0.87, 0.73, 0.25), "wide"),
    "football": ("P010614PS-0248 (14084698345).jpg", (0, 0, 1), None, "wide"),
    "punch": ("P030515PS-0002 (20904640935).jpg", (0, 0, 1), None, "wide"),
    "golf": ("P122610PS-0346 (5384983501).jpg", (0, 0.02, 1), None, "wide"),
    "facepalm": ("Barack Obama reacts to a comment during a briefing with Joe Biden, July 2009.jpg", (0, 0, 1), (0.81, 0.27, 0.26), "wide tall"),
    "not-impressed": ("Barack Obama with artistic gymnastic McKayla Maroney (Obama cropped).jpg", (0, 0, 1), (0.28, 0.125, 0.42), "tall"),
    "pint": ("Barack Obama in Ollie Hayes Pub (cropped).jpg", (0, 0, 1), (0.66, 0.215, 0.42), "tall"),
    "koala": ("President Obama holding a koala 2.jpg", (0, 0, 1), (0.265, 0.20, 0.25), ""),
    "spider": ("Barack Obama with Spider-Man.jpg", (0, 0, 1), (0.165, 0.215, 0.14), ""),
    "tan-suit": ("Barack Obama delivers a statement, Aug 2014.jpg", (0, 0, 1), (0.205, 0.145, 0.15), ""),
    "putt": ("Barack Obama takes a practice putt in the Oval Office.jpg", (0, 0, 1), (0.217, 0.20, 0.14), ""),
    "hoops": ("Barack Obama playing basketball.jpg", (0, 0.03, 1), None, ""),
    "cheers": ("Barack Obama celebrates Saint Patrick's Day 2012.jpg", (0, 0, 1), (0.305, 0.27, 0.17), ""),
    "crowd": ("Barack Obama in an Irish pub on Saint Patrick's Day 2012.jpg", (0, 0, 1), None, ""),
    "lightsaber": ("Barack Obama and Tim Morehouse 2.jpg", (0, 0, 0.96), None, ""),
    "portrait": ("President Barack Obama.jpg", (0, 0, 1), (0.495, 0.19, 0.44), ""),
}
TALL = {"facepalm": 0.625, "not-impressed": 0, "pint": 0}  # where the 9:16 picture begins


def original(name):
    file = CACHE / f"{name}.jpg"
    if not file.exists():
        CACHE.mkdir(exist_ok=True)
        title = urllib.parse.quote(PHOTOS[name][0].replace(" ", "_"))
        for width in (1920, 1280, 960, 500):  # Commons scales down only, to these
            url = f"https://commons.wikimedia.org/wiki/Special:FilePath/{title}?width={width}"
            try:
                with urllib.request.urlopen(urllib.request.Request(url, headers={"User-Agent": "photos.py"}), timeout=60) as r:
                    file.write_bytes(r.read())
                break
            except urllib.error.HTTPError as e:
                if e.code == 429:
                    raise SystemExit("Commons wants a break; run it again in a minute")
        time.sleep(2)
    return Image.open(file).convert("RGB")


def square(im, face, size):
    """The square around the face, moved into the picture where it sticks out."""
    w, h = im.size
    side = min(face[2] * w, w, h)
    x = min(max(face[0] * w - side / 2, 0), w - side)
    y = min(max(face[1] * h - side / 2, 0), h - side)
    return im.resize((size, size), Image.Resampling.LANCZOS, box=(x, y, x + side, y + side))


def save(im, name, quality=74):
    im.save(OUT / f"{name}.webp", quality=quality, method=6)


def png(im):
    b = io.BytesIO()
    im.save(b, "PNG", optimize=True)
    return b.getvalue()


def rounded(im, radius):
    """Cut out with smooth corners; radius as a part of the width."""
    n = im.width * 4
    mask = Image.new("L", (n, n), 0)
    ImageDraw.Draw(mask).rounded_rectangle((0, 0, n - 1, n - 1), radius * n, fill=255)
    im = im.convert("RGBA")
    im.putalpha(mask.resize(im.size, Image.Resampling.LANCZOS))
    return im


OUT.mkdir(exist_ok=True)
for name, (_, (x, y, width), face, sizes) in PHOTOS.items():
    im = original(name)
    w, h = im.size
    box = (x * w, y * h, (x + width) * w, min(y * h + width * w / 1.5, h))
    save(im.resize((960, 640), Image.Resampling.LANCZOS, box=box), name)
    if "wide" in sizes:
        n = min(1600, round(width * w))
        save(im.resize((n, round(n / 1.5)), Image.Resampling.LANCZOS, box=box), f"{name}-wide", 72)
    if "tall" in sizes:
        side = h * 9 / 16
        save(im.resize((810, 1440), Image.Resampling.LANCZOS, box=(TALL[name] * w, 0, min(TALL[name] * w + side, w), h)), f"{name}-tall", 72)
    if face:
        save(square(im, face, 192), f"{name}-face", 80)

# The icons are his official portrait, closer the smaller they are.
portrait = original("portrait")
for name, size, face in (
    ("icon-180", 180, (0.495, 0.235, 0.56)),
    ("icon-192", 192, (0.495, 0.235, 0.56)),
    ("icon-512", 512, (0.495, 0.235, 0.56)),
    ("maskable-512", 512, (0.495, 0.25, 0.72)),
):
    im = square(portrait, face, size)
    # iOS and Android cut their own corners.
    (ICONS / f"{name}.png").write_bytes(png(rounded(im, 0.22) if name in ("icon-192", "icon-512") else im))

close = (0.495, 0.19, 0.38)
sizes = [(n, png(rounded(square(portrait, close, n), 0.2))) for n in (16, 32, 48)]
head, at = struct.pack("<HHH", 0, 1, len(sizes)), 6 + 16 * len(sizes)
for n, data in sizes:
    head += struct.pack("<BBBBHHII", n, n, 0, 0, 1, 32, len(data), at)
    at += len(data)
(ICONS / "tab.ico").write_bytes(head + b"".join(d for _, d in sizes))
(ROOT / "cmd/galactus-node/tray.png").write_bytes(png(rounded(square(portrait, close, 88), 0.5)))
(ROOT / "internal/screencast/viewer/favicon.png").write_bytes(png(rounded(square(portrait, close, 96), 0.2)))

# Android paints the badge in one colour by its alpha channel: his initials.
badge = Image.new("RGBA", (96, 96), (255, 255, 255, 0))
ImageDraw.Draw(badge).text((48, 50), "BO", font=ImageFont.load_default(66), fill="white", anchor="mm", stroke_width=2, stroke_fill="white")
(ICONS / "badge-96.png").write_bytes(png(badge))
