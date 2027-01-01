"""Draws the pictures of the console: one cartoon of Barack Obama, varied.

python3 tools/draw-obama.py        writes the SVG files in internal/web/ui/static/icons
then tools/render-icons.py         makes the PNG icons and tab.ico from them

icon.svg            the app mark: his grin in front of a sunrise
tab.svg             the same for 16 pixels
presence-wide.svg   backdrop: he spins a planet on a finger like a basketball
presence-tall.svg   backdrop of phones held upright: thumbs up in the confetti

The head is drawn around (0, 0), about 230 wide and 300 high. The pupils and
the lids of the backdrops are not in the pictures: css/presence.css lays them
over the eyes, so that they can look around and blink. This script prints
where they are, in percent of the picture.
"""

import math
import pathlib
import random

ICONS = pathlib.Path(__file__).parent.parent / "internal/web/ui/static/icons"

SKIN, SHADE, LIGHT, LINE = "#b17a50", "#925e3a", "#c99368", "#5b3522"
HAIR, GREY = "#3a3536", "#8f8886"
SUIT, SUIT_DARK, SUIT_LIGHT = "#24395f", "#1a2a48", "#33507f"
RED, CREAM, BLUE, SUN = "#e4574c", "#fff1d2", "#5fb4e0", "#ffc861"
EYE = (41, -19)  # centre of his eyes, left and right of the nose


def defs():
    return f"""<linearGradient id="skin" x2="1" y2=".5"><stop stop-color="{LIGHT}"/><stop offset=".45" stop-color="{SKIN}"/><stop offset="1" stop-color="#a26c44"/></linearGradient>
<linearGradient id="hair" x2="0" y2="1"><stop stop-color="{HAIR}"/><stop offset=".55" stop-color="#565050"/><stop offset="1" stop-color="{GREY}"/></linearGradient>
<linearGradient id="suit" x2="1" y2="1"><stop stop-color="{SUIT_LIGHT}"/><stop offset=".5" stop-color="{SUIT}"/><stop offset="1" stop-color="{SUIT_DARK}"/></linearGradient>"""


def eye(side, pupils):
    x, y = EYE[0] * side, EYE[1]
    white = f'<path fill="#fffaf2" d="M{x-20} {y+3}Q{x-11} {y-10} {x} {y-10}Q{x+12} {y-10} {x+20} {y+3}Q{x+9} {y+8} {x} {y+8}Q{x-10} {y+8} {x-20} {y+3}Z"/>'
    pupil = f'<circle cx="{x}" cy="{y-1}" r="8.5" fill="#3a2118"/><circle cx="{x+3}" cy="{y-4}" r="2.6" fill="#fff"/>' if pupils else ""
    lines = (
        f'<path fill="none" stroke="{LINE}" stroke-width="4" stroke-linecap="round" d="M{x-22} {y+3}Q{x-11} {y-11} {x} {y-11}Q{x+12} {y-11} {x+22} {y+3}"/>'
        f'<path fill="none" stroke="{SHADE}" stroke-width="2.6" stroke-linecap="round" d="M{x-15} {y+15}Q{x} {y+20} {x+15} {y+14}"/>'
        # laughter lines, outside
        f'<path fill="none" stroke="{SHADE}" stroke-width="2.2" stroke-linecap="round" d="M{x+27*side} {y}l{8*side} -4M{x+27*side} {y+6}l{9*side} 2"/>'
    )
    return white + pupil + lines


def ear(side):
    return (
        f'<g transform="scale({side} 1)"><path fill="{SKIN}" d="M82 -34C94 -54 117 -50 115 -20C113 4 102 28 86 26Z"/>'
        f'<path fill="{SHADE}" d="M92 -28C100 -40 108 -36 107 -19C105 -3 99 12 91 13C97 2 97 -14 92 -28Z"/></g>'
    )


def head(pupils=True):
    return f"""{ear(-1)}{ear(1)}
<path fill="url(#skin)" d="M-86 -62C-92 -14 -88 36 -75 80C-64 120 -36 156 0 156C36 156 64 120 75 80C88 36 92 -14 86 -62C83 -122 50 -150 0 -150C-50 -150 -83 -122 -86 -62Z"/>
<path fill="{SHADE}" opacity=".4" d="M86 -62C92 -14 88 36 75 80C64 120 36 156 0 156C28 142 52 108 61 72C73 30 76 -20 72 -74Z"/>
<path fill="url(#hair)" d="M-88 -30C-98 -96 -82 -166 0 -168C82 -166 98 -96 88 -30C85 -34 83 -40 82 -50C81 -72 78 -90 65 -102C44 -115 -44 -115 -65 -102C-78 -90 -81 -72 -82 -50C-83 -40 -85 -34 -88 -30Z"/>
<path fill="none" stroke="#827b79" stroke-width="3" stroke-linecap="round" opacity=".6" d="M-44 -147Q0 -162 44 -147M-59 -130Q0 -150 59 -130"/>
<path fill="none" stroke="{SHADE}" stroke-width="2.6" stroke-linecap="round" opacity=".7" d="M-34 -84Q0 -91 34 -84M-27 -71Q0 -77 27 -71"/>
<path fill="{HAIR}" d="M-67 -44C-56 -61 -36 -62 -18 -51C-17 -48 -18 -45 -20 -44C-36 -52 -53 -51 -65 -39C-68 -39 -69 -41 -67 -44ZM67 -44C56 -61 36 -62 18 -51C17 -48 18 -45 20 -44C36 -52 53 -51 65 -39C68 -39 69 -41 67 -44Z"/>
{eye(-1, pupils)}{eye(1, pupils)}
<path fill="{LIGHT}" opacity=".65" d="M-6 -28Q0 -32 6 -28L9 20Q0 27 -9 20Z"/>
<path fill="none" stroke="{SHADE}" stroke-width="4" stroke-linecap="round" stroke-linejoin="round" d="M-15 18C-24 20 -25 33 -17 36C-12 37 -9 35 -7 37Q0 42 7 37C9 35 12 37 17 36C25 33 24 20 15 18"/>
<path fill="{LINE}" d="M-16 33q5-4 9 2q-5 2-9-2ZM16 33q-5-4-9 2q5 2 9-2Z"/>
<circle cx="31" cy="20" r="3" fill="{LINE}"/>
<path fill="none" stroke="{SHADE}" stroke-width="3.4" stroke-linecap="round" d="M-31 38C-45 48 -53 60 -54 76M31 38C45 48 53 60 54 76"/>
<path fill="#7b2f2c" d="M-43 72Q0 84 43 72C41 96 24 112 0 112C-24 112 -41 96 -43 72Z"/>
<path fill="#fffdf6" d="M-39 75Q0 86 39 75C37 89 30 98 21 100Q0 104 -21 100C-30 98 -37 89 -39 75Z"/>
<path fill="none" stroke="#dcd3c4" stroke-width="1.4" d="M0 82V102M-12 81L-11 101M12 81L11 101M-24 79L-21 99M24 79L21 99"/>
<path fill="none" stroke="#8d4a3a" stroke-width="4" stroke-linecap="round" stroke-linejoin="round" d="M-47 69L-43 72Q0 84 43 72L47 69"/>
<path fill="none" stroke="#9c5a44" stroke-width="4" stroke-linecap="round" d="M-24 111Q0 121 24 111"/>
<path fill="none" stroke="{SHADE}" stroke-width="3" stroke-linecap="round" d="M-11 137Q0 132 11 137"/>"""


def bust(tie=RED, stripes=CREAM):
    """Neck, shirt, tie and a buttoned jacket, under the head."""
    return f"""<path fill="{SHADE}" d="M-48 90H48V190L0 226L-48 190Z"/>
<path fill="url(#suit)" d="M-62 168C-130 190 -214 206 -240 262C-258 304 -262 380 -264 760H264C262 380 258 304 240 262C214 206 130 190 62 168L0 300Z"/>
<path fill="#fffdf8" d="M-54 158L0 214L54 158L70 190L40 400L0 470L-40 400L-70 190Z"/>
<path fill="#e6e0d6" d="M-54 158L0 214L-32 250L-72 186ZM54 158L0 214L32 250L72 186Z"/>
<path fill="{tie}" d="M-19 222L0 210L19 222L12 248L28 420L0 470L-28 420L-12 248Z"/>
<path fill="none" stroke="{stripes}" stroke-width="6" d="M-16 300L16 276M-20 344L20 314M-24 388L24 352M-26 426L27 388"/>
<path fill="{SUIT_DARK}" d="M-62 168L-84 176L-128 264L-96 282L-112 306L0 478L-60 260ZM62 168L84 176L128 264L96 282L112 306L0 478L60 260Z"/>
<path fill="none" stroke="{SUIT_DARK}" stroke-width="5" d="M0 470V760"/><circle cx="-16" cy="508" r="8" fill="{SUIT_DARK}"/><circle cx="-16" cy="590" r="8" fill="{SUIT_DARK}"/>
<g transform="translate(-112 244) rotate(-8)"><rect width="30" height="20" rx="2" fill="#fff"/><path stroke="{RED}" stroke-width="3" d="M0 3H30M0 10H30M0 17H30"/><rect width="13" height="11" fill="#2f5ea8"/></g>"""


def finger_hand():
    """His right hand, palm to us, the index finger up; its tip is at (0, 0)."""
    folded = "".join(
        f'<rect x="{x}" y="{y}" width="25" height="58" rx="12" fill="{SKIN}" stroke="{SHADE}" stroke-width="3"/>'
        for x, y in ((-80, 92), (-59, 82), (-37, 76))
    )
    return f"""<path fill="{SKIN}" stroke="{SHADE}" stroke-width="3" d="M-12 9C-12 -5 12 -5 12 9L16 92C26 112 24 142 8 182H-62C-76 160 -80 136 -78 112L-14 96Z"/>
<path fill="{LIGHT}" opacity=".6" d="M-5 10Q0 6 5 10L8 74H-6Z"/>{folded}
<path fill="{SKIN}" stroke="{SHADE}" stroke-width="3" stroke-linejoin="round" d="M19 112C8 104 -2 110 -14 118L-46 128C-60 134 -54 154 -40 152L-10 148C4 146 14 150 18 146"/>"""


def thumb_hand():
    """A thumbs up; the middle of the fist is at (0, 0)."""
    fingers = "".join(
        f'<rect x="-50" y="{y}" width="{w}" height="27" rx="13" fill="{SKIN}" stroke="{SHADE}" stroke-width="3"/>'
        for y, w in ((-32, 76), (-7, 80), (18, 76), (42, 66))
    )
    return f"""<path fill="{SKIN}" stroke="{SHADE}" stroke-width="3" d="M-26 -28C-30 -58 -22 -74 -24 -104C-24 -124 6 -126 10 -104C14 -80 14 -62 20 -44C44 -40 56 -20 56 12C56 46 46 70 26 72H-20Z"/>
<path fill="{LIGHT}" opacity=".8" d="M-16 -104Q-6 -116 3 -104L2 -90Q-6 -86 -14 -90Z"/>{fingers}"""


def rays(cx, cy, r, n, colour, opacity):
    out = []
    for i in range(n):
        a, b = 2 * math.pi * i / n, 2 * math.pi * (i + 0.5) / n
        out.append(f"M{cx} {cy}L{cx + r*math.cos(a):.0f} {cy + r*math.sin(a):.0f}L{cx + r*math.cos(b):.0f} {cy + r*math.sin(b):.0f}Z")
    return f'<path fill="{colour}" opacity="{opacity}" d="{"".join(out)}"/>'


def star(x, y, r, colour, turn=0):
    pts = []
    for i in range(10):
        a, q = math.pi * i / 5 - math.pi / 2 + turn, r if i % 2 == 0 else r * 0.42
        pts.append(f"{x + q*math.cos(a):.1f} {y + q*math.sin(a):.1f}")
    return f'<path fill="{colour}" d="M{"L".join(pts)}Z"/>'


def confetti(rnd, n, area):
    x0, y0, x1, y1 = area
    out = []
    for _ in range(n):
        x, y, c = rnd.uniform(x0, x1), rnd.uniform(y0, y1), rnd.choice((RED, CREAM, BLUE, SUN))
        kind = rnd.random()
        if kind < 0.35:
            out.append(star(x, y, rnd.uniform(7, 13), c, rnd.uniform(0, 1)))
        elif kind < 0.75:
            out.append(f'<rect x="{x:.0f}" y="{y:.0f}" width="{rnd.uniform(7,11):.0f}" height="{rnd.uniform(14,20):.0f}" rx="2" fill="{c}" transform="rotate({rnd.uniform(0,180):.0f} {x:.0f} {y:.0f})"/>')
        else:
            out.append(f'<circle cx="{x:.0f}" cy="{y:.0f}" r="{rnd.uniform(4,7):.0f}" fill="{c}"/>')
    return "".join(out)


def cloud(x, y, k, opacity=0.9):
    return f'<path transform="translate({x} {y}) scale({k})" fill="#fff6e6" opacity="{opacity}" d="M-90 20C-118 20 -118 -16 -88 -16C-86 -46 -44 -54 -30 -32C-14 -62 38 -54 40 -22C70 -34 98 -8 82 20Z"/>'


def basketball_planet(r):
    """A planet that is a basketball too, with a ring and two small moons."""
    return f"""<g transform="rotate(-16)"><path fill="none" stroke="{CREAM}" stroke-width="9" opacity=".95" d="M{-r*1.55:.0f} 0A{r*1.55:.0f} {r*.36:.0f} 0 0 1 {r*1.55:.0f} 0"/>
<circle r="{r}" fill="#ef8a3c"/><path fill="#d86f2a" d="M0 {-r}A{r} {r} 0 0 1 0 {r}A{r*1.5:.0f} {r*1.5:.0f} 0 0 0 0 {-r}"/>
<path fill="none" stroke="#6b3216" stroke-width="5" d="M0 {-r}V{r}M{-r} 0H{r}M{-r*.72:.0f} {-r*.69:.0f}Q{-r*.1:.0f} 0 {-r*.72:.0f} {r*.69:.0f}M{r*.72:.0f} {-r*.69:.0f}Q{r*.1:.0f} 0 {r*.72:.0f} {r*.69:.0f}"/>
<ellipse cx="{-r*.42:.0f}" cy="{-r*.5:.0f}" rx="{r*.22:.0f}" ry="{r*.13:.0f}" fill="#fff" opacity=".45" transform="rotate(-35 {-r*.42:.0f} {-r*.5:.0f})"/>
<path fill="none" stroke="{CREAM}" stroke-width="9" d="M{-r*1.55:.0f} 0A{r*1.55:.0f} {r*.36:.0f} 0 0 0 {r*1.55:.0f} 0"/></g>"""


def svg(w, h, body, extra=""):
    return f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {w} {h}">\n<!-- Drawn by tools/draw-obama.py; change it there. -->\n<defs>{defs()}{extra}</defs>\n{body}\n</svg>\n'


def icon():
    extra = f'<clipPath id="tile"><rect width="512" height="512" rx="112"/></clipPath><linearGradient id="sky" x2="0" y2="1"><stop stop-color="#3f8fd0"/><stop offset="1" stop-color="#8fd0ee"/></linearGradient>'
    return svg(512, 512, f"""<g clip-path="url(#tile)"><rect width="512" height="512" rx="112" fill="url(#sky)"/>
{rays(256, 270, 420, 14, CREAM, .35)}<circle cx="256" cy="262" r="196" fill="{SUN}"/><circle cx="256" cy="262" r="196" fill="none" stroke="{CREAM}" stroke-width="12"/>
<g transform="translate(256 244) scale(1.2)">{bust()}{head()}</g></g>""", extra)


def tab():
    return f"""<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32">
  <!-- icon.svg for a browser tab: only what survives at 16 pixels. Drawn by tools/draw-obama.py. -->
  <rect width="32" height="32" rx="7" fill="#5fb4e0"/>
  <path fill="{SUIT}" d="M3 32Q5 27 16 26Q27 27 29 32Z"/>
  <path fill="{SKIN}" d="M3.4 14.5a2.9 3.9 0 1 1 5.8 0a2.9 3.9 0 1 1-5.8 0ZM22.8 14.5a2.9 3.9 0 1 1 5.8 0a2.9 3.9 0 1 1-5.8 0Z"/>
  <path fill="#bd865a" d="M6.6 12Q6.6 3.5 16 3.5T25.4 12Q25.6 28.6 16 28.6T6.6 12Z"/>
  <path fill="{HAIR}" d="M6.3 13Q4.9 2 16 2T25.7 13Q24.9 8.2 22.6 7.6Q16 6.2 9.4 7.6Q7.1 8.2 6.3 13Z"/>
  <path fill="{HAIR}" d="M9.2 12.1Q11.6 9.9 14.3 11.5V12.9Q11.6 11.8 9.2 13.4ZM22.8 12.1Q20.4 9.9 17.7 11.5V12.9Q20.4 11.8 22.8 13.4Z"/>
  <circle cx="12" cy="14.9" r="1.5" fill="#2b1810"/><circle cx="20" cy="14.9" r="1.5" fill="#2b1810"/>
  <path fill="#fff" stroke="#7b2f2c" stroke-width=".8" stroke-linejoin="round" d="M11.2 20.4Q16 21.6 20.8 20.4Q20 24.8 16 24.8T11.2 20.4Z"/>
</svg>
"""


def eyes_at(w, h, x, y, k, turn):
    """Where the eyes of a head at (x, y), scaled by k, lie in the picture."""
    a = math.radians(turn)
    at = [((x + k*(s*EYE[0]*math.cos(a) - EYE[1]*math.sin(a)))/w*100, (y + k*(s*EYE[0]*math.sin(a) + EYE[1]*math.cos(a)))/h*100) for s in (-1, 1)]
    (lx, ly), (rx, ry) = at
    return f"--lx: {lx:.2f}%; --ly: {ly:.2f}%; --rx: {rx:.2f}%; --ry: {ry:.2f}%; --ew: {k*44/w*100:.2f}%; --tilt: {turn}deg"


def sky(w, h, glow, fade):
    """The sky of a backdrop. It ends in nothing, so the page shows through."""
    gx, gy, gr = glow
    return f"""<radialGradient id="day" gradientUnits="userSpaceOnUse" cx="{gx}" cy="{gy}" r="{gr}"><stop stop-color="#ffe2a0"/><stop offset=".28" stop-color="#ffb26b"/><stop offset=".5" stop-color="#e9798a"/><stop offset=".74" stop-color="#5b7fd0"/><stop offset="1" stop-color="#2f5ba8"/></radialGradient>
{fade}<mask id="m" maskUnits="userSpaceOnUse" x="0" y="0" width="{w}" height="{h}"><rect width="{w}" height="{h}" fill="url(#fade)"/></mask>"""


def wide():
    w, h, x, y, k, turn = 1672, 941, 1235, 372, 1.42, 4
    rnd = random.Random(44)  # the 44th
    fade = '<radialGradient id="fade" gradientUnits="userSpaceOnUse" cx="1260" cy="380" r="980" gradientTransform="translate(0 76) scale(1 .8)"><stop stop-color="#fff"/><stop offset=".42" stop-color="#fff"/><stop offset=".62" stop-color="#999"/><stop offset=".82" stop-color="#333"/><stop offset="1" stop-color="#000"/></radialGradient>'
    hand = (918, 314)
    body = f"""<g mask="url(#m)"><rect width="{w}" height="{h}" fill="url(#day)"/>{rays(x, 420, 1500, 18, CREAM, .2)}
<circle cx="{x}" cy="400" r="330" fill="{SUN}"/><circle cx="{x}" cy="400" r="330" fill="none" stroke="{CREAM}" stroke-width="14" opacity=".8"/>
{cloud(640, 620, 1.3, .6)}{cloud(1560, 250, 1.1)}{cloud(1010, 800, 1.2, .5)}{cloud(620, 140, .8, .55)}
{confetti(rnd, 46, (520, 30, 1650, 560))}
<g transform="translate({x} {y})"><g transform="scale({k})">
<path fill="url(#suit)" stroke="{SUIT_DARK}" stroke-width="3" d="M-150 236C-214 250 -262 236 -268 180L-276 104L-214 98C-208 140 -198 156 -170 176L-110 200Z"/>
<path fill="#fffdf8" d="M-280 82H-210V104H-278Z"/>{bust()}</g><g transform="rotate({turn}) scale({k})">{head(False)}</g></g>
<g transform="translate({hand[0]} {hand[1]}) scale(1.06)">{finger_hand()}</g>
<g transform="translate({hand[0]} {hand[1]-116})">{basketball_planet(112)}</g></g>"""
    print("wide: ", eyes_at(w, h, x, y, k, turn))
    return svg(w, h, body, sky(w, h, (x, 420, 1100), fade))


def tall():
    w, h, x, y, k, turn = 941, 1672, 470, 410, 1.5, -4
    rnd = random.Random(2008)
    fade = '<linearGradient id="fade" x2="0" y2="1"><stop stop-color="#fff"/><stop offset=".46" stop-color="#fff"/><stop offset=".62" stop-color="#777"/><stop offset=".76" stop-color="#222"/><stop offset=".9" stop-color="#000"/></linearGradient>'
    body = f"""<g mask="url(#m)"><rect width="{w}" height="{h}" fill="url(#day)"/>{rays(x, 430, 1500, 18, CREAM, .2)}
<circle cx="{x}" cy="420" r="345" fill="{SUN}"/><circle cx="{x}" cy="420" r="345" fill="none" stroke="{CREAM}" stroke-width="14" opacity=".8"/>
{cloud(120, 640, 1.1, .8)}{cloud(850, 200, .9)}{cloud(90, 130, .8, .8)}
{confetti(rnd, 44, (20, 20, 920, 760))}
<g transform="translate({x} {y})"><g transform="scale({k})">{bust(tie="#3f8fd0")}
<path fill="url(#suit)" stroke="{SUIT_DARK}" stroke-width="3" d="M112 340L140 470C156 530 262 530 282 462C294 416 272 330 240 262L184 326Z"/>
<path fill="#fffdf8" d="M108 322L186 308L190 330L113 344Z"/></g><g transform="rotate({turn}) scale({k})">{head(False)}</g></g>
<g transform="translate({x+222} {y+400}) rotate(-6) scale(1.35)">{thumb_hand()}</g></g>"""
    print("tall: ", eyes_at(w, h, x, y, k, turn))
    return svg(w, h, body, sky(w, h, (x, 430, 1150), fade))


if __name__ == "__main__":
    for name, draw in (("icon", icon), ("tab", tab), ("presence-wide", wide), ("presence-tall", tall)):
        (ICONS / f"{name}.svg").write_text(draw())
