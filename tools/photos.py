"""Makes the photographs of rain frogs in the console and on its landing page, the
icons from them, and the page that names their authors.

python3 tools/photos.py            (needs Pillow; originals are fetched into .photos/)

All come from iNaturalist, where their authors gave them free for any use: CC0, or
CC BY with their name. They are cropped and scaled, nothing else. For each:

static/photos/NAME.webp        960x640, for cards and the top of a page on a phone
static/photos/NAME-wide.webp   up to 1600 wide, for the top of a page and whole screens
static/photos/NAME-hero.webp   2048 wide, for the landing page
static/photos/NAME-tall.webp   9:16, for a whole phone
static/photos/NAME-face.webp   256x256, the head

js/ui/photos.js says what is used where. The list of authors, ui/credits.html, is
written from the table below, so nobody can be forgotten.
"""

import concurrent.futures
import html
import io
import pathlib
import struct
import urllib.request

from PIL import Image, ImageDraw

ROOT = pathlib.Path(__file__).parent.parent
UI = ROOT / "internal/web/ui"
OUT = UI / "static/photos"
ICONS = UI / "static/icons"
CACHE = ROOT / ".photos"

# name: ((photo, its type), (observation, author, licence, species, date), (left and top
# of the 3:2 picture, its width), (middle of the head, its width) or None, which larger
# ones). Places are parts of the width or height.
PHOTOS = {
    "moss": ((110956232, "jpeg"), (68514153, "Marius Burger", "cc0", "Breviceps adspersus", "2008-04-10"), (0, 0, 1), (0.585, 0.43, 0.36), "wide hero"),
    "copper": ((110956215, "jpeg"), (68514153, "Marius Burger", "cc0", "Breviceps adspersus", "2008-04-10"), (0, 0, 1), (0.8, 0.42, 0.3), "wide"),
    "dusk": ((199149011, "jpg"), (117899552, "Marius Burger", "cc0", "Breviceps mossambicus", "2022-05-16"), (0, 0, 1), (0.55, 0.43, 0.34), "wide tall"),
    "umber": ((199148963, "jpg"), (117899552, "Marius Burger", "cc0", "Breviceps mossambicus", "2022-05-16"), (0, 0, 1), (0.26, 0.42, 0.34), ""),
    "elder": ((446852116, "jpeg"), (249920021, "Marius Burger", "cc0", "Breviceps gibbosus", "2024-10-31"), (0, 0, 1), (0.49, 0.52, 0.38), ""),
    "stripes": ((81128738, "jpeg"), (51072382, "Marius Burger", "cc0", "Breviceps rosei rosei", "2017-10-25"), (0, 0, 1), (0.64, 0.37, 0.28), "wide"),
    "earth": ((97086554, "jpeg"), (60704842, "Marius Burger", "cc0", "Breviceps passmorei", "2010-12-10"), (0, 0, 1), (0.68, 0.38, 0.3), "wide"),
    "watch": ((250125597, "jpg"), (145599779, "Ioannis Magouras", "cc-by", "Breviceps passmorei", "2022-11-22"), (0, 0, 0.94), (0.49, 0.36, 0.27), ""),
    "litter": ((16003387, "jpg"), (11261518, "Ryan van Huyssteen", "cc-by", "Breviceps sylvestris taeniatus", "2016-07-01"), (0, 0, 1), (0.39, 0.33, 0.34), ""),
    "night": ((392993091, "jpg"), (221902888, "Jakob Horz", "cc-by", "Breviceps adspersus", "2019-11-12"), (0, 0, 1), (0.59, 0.57, 0.24), "wide"),
    "desert": ((15180300, "jpg"), (10831904, "Ryan van Huyssteen", "cc-by", "Breviceps namaquensis", "2013-01-03"), (0, 0, 1), (0.7, 0.45, 0.25), "wide"),
    "dune": ((254655594, "jpeg"), (147936469, "Mahomed Desai", "cc-by", "Breviceps namaquensis", "2023-01-24"), (0, 0.08, 1), (0.56, 0.46, 0.32), "wide"),
    "ridge": ((254655620, "jpeg"), (147936469, "Mahomed Desai", "cc-by", "Breviceps namaquensis", "2023-01-24"), (0, 0.08, 1), (0.49, 0.56, 0.27), ""),
    "namaqua": ((84200082, "jpeg"), (52950751, "Marius Burger", "cc0", "Breviceps namaquensis", "2014-09-06"), (0, 0, 1), (0.61, 0.43, 0.32), "wide"),
    "olive": ((328169270, "jpg"), (187628646, "Sunčana Bradley", "cc-by", "Breviceps adspersus", "2023-10-12"), (0, 0.06, 1), (0.44, 0.5, 0.34), ""),
    "clay": ((234114076, "jpg"), (137113029, "Sunčana Bradley", "cc-by", "Breviceps adspersus", "2022-09-28"), (0, 0.03, 1), (0.71, 0.53, 0.28), "wide"),
    "sand": ((234114091, "jpg"), (137113029, "Sunčana Bradley", "cc-by", "Breviceps adspersus", "2022-09-28"), (0, 0.14, 1), (0.51, 0.56, 0.4), ""),
    "granite": ((316438918, "jpeg"), (181580788, "Ryan van Huyssteen", "cc-by", "Breviceps rosei rosei", "2023-09-03"), (0, 0, 1), (0.5, 0.52, 0.42), ""),
    "shore": ((83477837, "jpeg"), (52510009, "Marius Burger", "cc0", "Breviceps rosei rosei", "2020-07-09"), (0, 0, 1), (0.48, 0.53, 0.36), "wide"),
    "ember": ((310640223, "jpeg"), (178509990, "Ryan van Huyssteen", "cc-by", "Breviceps montanus", "2023-08-13"), (0, 0.05, 1), (0.53, 0.6, 0.38), ""),
    "bark": ((88330400, "jpg"), (55470370, "Ryan van Huyssteen", "cc-by", "Breviceps montanus", "2020-06-13"), (0, 0, 1), (0.6, 0.53, 0.28), "wide"),
    "gravel": ((722670944, "jpg"), (394212454, "Ryan van Huyssteen", "cc-by", "Breviceps adspersus", "2017-05-25"), (0, 0, 1), (0.34, 0.47, 0.3), ""),
    "terracotta": ((722769200, "jpg"), (394263071, "Ryan van Huyssteen", "cc-by", "Breviceps adspersus", "2017-02-23"), (0, 0, 1), (0.35, 0.39, 0.3), ""),
    "forest": ((722782639, "jpg"), (394269969, "Ryan van Huyssteen", "cc-by", "Breviceps adspersus", "2016-12-14"), (0.07, 0, 1), (0.58, 0.47, 0.32), "wide"),
    "rust": ((117982715, "jpg"), (72371204, "Ryan van Huyssteen", "cc-by", "Breviceps adspersus", "2021-03-08"), (0, 0, 1), (0.69, 0.5, 0.27), "wide"),
    "garden": ((239920332, "jpg"), (140183148, "Sunčana Bradley", "cc-by", "Breviceps", "2022-10-25"), (0, 0.06, 1), (0.65, 0.5, 0.32), "wide"),
    "moon": ((15341243, "jpg"), (10911903, "Ryan van Huyssteen", "cc-by", "Breviceps adspersus", "2013-11-23"), (0, 0, 1), (0.64, 0.3, 0.4), ""),
    "rock": ((73524187, "jpg"), (46362993, "Ryan van Huyssteen", "cc-by", "Breviceps mossambicus", "2019-04-12"), (0.02, 0, 1), None, ""),
    "hill": ((256652923, "jpeg"), (148982465, "Carrie Powers", "cc-by", "Breviceps adspersus", "2023-02-14"), (0, 0.03, 1), (0.55, 0.42, 0.3), ""),
    "burrow": ((515435793, "jpg"), (286702528, "Tom Field", "cc-by", "Breviceps poweri", "2023-10-25"), (0, 0, 1), (0.45, 0.6, 0.34), "wide tall"),
    "digging": ((15463113, "jpg"), (10980480, "Robert Taylor", "cc-by", "Breviceps", "2009-06-28"), (0, 0.05, 1), (0.45, 0.47, 0.38), ""),
    "eye": ((722832293, "jpg"), (394295707, "Ryan van Huyssteen", "cc-by", "Breviceps adspersus", "2013-12-18"), (0, 0, 1), (0.56, 0.49, 0.28), ""),
    "ombela": ((246351533, "jpg"), (143626418, "Robert Taylor", "cc-by", "Breviceps ombelanonga", "2022-11-07"), (0, 0, 1), (0.53, 0.43, 0.36), "wide"),
    "charcoal": ((77175327, "jpg"), (48630902, "YvettevWijk", "cc-by", "Breviceps fuscus", "2008-11-25"), (0, 0.02, 1), (0.46, 0.46, 0.4), ""),
    "pale": ((72469829, "jpeg"), (45700142, "Mahomed Desai", "cc-by", "Breviceps verrucosus", "2019-09-18"), (0, 0.04, 1), (0.51, 0.52, 0.38), "wide"),
    "slope": ((288907694, "jpeg"), (166849373, "Mahomed Desai", "cc-by", "Breviceps poweri", "2023-06-08"), (0, 0.05, 1), (0.52, 0.42, 0.28), "wide"),
    "grass": ((328169330, "jpg"), (187628676, "Sunčana Bradley", "cc-by", "Breviceps adspersus", "2023-10-12"), (0, 0.06, 1), (0.33, 0.4, 0.32), ""),
}
TALL = {"dusk": 0.363, "burrow": 0.27}  # where the 9:16 picture begins
LICENCE = {
    "cc0": ("CC0 1.0", "https://creativecommons.org/publicdomain/zero/1.0/"),
    "cc-by": ("CC BY 4.0", "https://creativecommons.org/licenses/by/4.0/"),
}


def original(name):
    photo, ext = PHOTOS[name][0]
    file = CACHE / f"{name}.{ext}"
    if not file.exists():
        CACHE.mkdir(exist_ok=True)
        url = f"https://inaturalist-open-data.s3.amazonaws.com/photos/{photo}/original.{ext}"
        with urllib.request.urlopen(urllib.request.Request(url, headers={"User-Agent": "photos.py"}), timeout=60) as r:
            file.write_bytes(r.read())
    return Image.open(file).convert("RGB")


def square(im, head, size):
    """The square around the head, moved into the picture where it sticks out."""
    w, h = im.size
    side = min(head[2] * w, w, h)
    x = min(max(head[0] * w - side / 2, 0), w - side)
    y = min(max(head[1] * h - side / 2, 0), h - side)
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


def make(name):
    _, _, (x, y, width), head, sizes = PHOTOS[name]
    im = original(name)
    w, h = im.size
    cw = min(width * w, w - x * w, h * 1.5)
    ch = cw / 1.5
    top = min(y * h, h - ch)
    box = (x * w, top, x * w + cw, top + ch)
    save(im.resize((960, 640), Image.Resampling.LANCZOS, box=box), name)
    if "wide" in sizes:
        n = min(1600, round(cw))
        save(im.resize((n, round(n / 1.5)), Image.Resampling.LANCZOS, box=box), f"{name}-wide", 72)
    if "hero" in sizes:
        save(im.resize((2048, 1365), Image.Resampling.LANCZOS, box=box), f"{name}-hero", 72)
    if "tall" in sizes:
        save(im.resize((810, 1440), Image.Resampling.LANCZOS, box=(TALL[name] * w, 0, TALL[name] * w + h * 9 / 16, h)), f"{name}-tall", 72)
    if head:
        save(square(im, head, 256), f"{name}-face", 78)


OUT.mkdir(exist_ok=True)
with concurrent.futures.ThreadPoolExecutor(8) as pool:
    list(pool.map(make, PHOTOS))

# The mark is one frog, seen from the front, closer the smaller it is.
mark = original("moss")
for name, size, head in (
    ("icon-180", 180, (0.585, 0.44, 0.50)),
    ("icon-192", 192, (0.585, 0.44, 0.50)),
    ("icon-512", 512, (0.585, 0.44, 0.50)),
    ("maskable-512", 512, (0.57, 0.46, 0.64)),
):
    im = square(mark, head, size)
    # iOS and Android cut their own corners.
    (ICONS / f"{name}.png").write_bytes(png(rounded(im, 0.22) if name in ("icon-192", "icon-512") else im))

close = (0.587, 0.43, 0.36)
sizes = [(n, png(rounded(square(mark, close, n), 0.2))) for n in (16, 32, 48)]
start, at = struct.pack("<HHH", 0, 1, len(sizes)), 6 + 16 * len(sizes)
for n, data in sizes:
    start += struct.pack("<BBBBHHII", n, n, 0, 0, 1, 32, len(data), at)
    at += len(data)
(ICONS / "tab.ico").write_bytes(start + b"".join(d for _, d in sizes))
(ROOT / "cmd/galactus-node/tray.png").write_bytes(png(rounded(square(mark, close, 88), 0.5)))
(ROOT / "internal/screencast/viewer/favicon.png").write_bytes(png(rounded(square(mark, close, 96), 0.2)))

# Android paints the badge in one colour by its alpha channel, so it cannot be a
# photograph: the outline of the same frog, with its eyes left open.
n = 96 * 4
badge = Image.new("L", (n, n), 0)
d = ImageDraw.Draw(badge)
d.ellipse((0.10 * n, 0.14 * n, 0.90 * n, 0.80 * n), fill=255)
for side in (-1, 1):
    d.line([((0.5 + side * a) * n, b * n) for a, b in ((0.30, 0.60), (0.37, 0.76), (0.31, 0.86))], fill=255, width=round(0.10 * n), joint="curve")
    d.ellipse(((0.5 + side * 0.17 - 0.065) * n, 0.36 * n, (0.5 + side * 0.17 + 0.065) * n, 0.49 * n), fill=0)
d.line([(0.37 * n, 0.64 * n), (0.5 * n, 0.60 * n), (0.63 * n, 0.64 * n)], fill=0, width=round(0.04 * n), joint="curve")
white = Image.new("RGBA", (96, 96), (255, 255, 255, 0))
white.putalpha(badge.resize((96, 96), Image.Resampling.LANCZOS))
(ICONS / "badge-96.png").write_bytes(png(white))

# Who took them.
rows = []
for name, (_, (seen, author, licence, species, date), *_rest) in PHOTOS.items():
    title, url = LICENCE[licence]
    rows.append(
        f'<li><img src="__STATIC__/photos/{name}.webp" alt="" width="480" height="320" loading="lazy">'
        f"<p><em>{html.escape(species)}</em><br>{html.escape(author)}, {date[:4]}<br>"
        f'<a href="https://www.inaturalist.org/observations/{seen}" rel="noopener">iNaturalist</a> · <a href="{url}" rel="license noopener">{title}</a></p></li>'
    )
page = (ROOT / "tools/credits.html").read_text()
(UI / "credits.html").write_text(page.replace("ROWS", "\n".join(rows)))
