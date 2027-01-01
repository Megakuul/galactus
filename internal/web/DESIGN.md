# Galactus web UI: design system

The UI is an **observatory console**: a night-sky surface, hairline
instruments, small mono "telemetry" labels, one quiet slate-blue accent,
and an orbit as the mark of activity. It is a tool for directing a fleet of
agents and machines in a short window of attention, mostly from a phone, so
it is dense where the user reads and generous where the user taps.
Over it all stands **Barack Obama**, in photographs known from memes (see
"The photographs" and "The name on everything"). The owner found what was there
before, a tentacled giant in the dark, too serious, threatening and dystopian.

Tokens live in `ui/static/css/tokens.css`, components in `css/kit.css` and
`js/ui/kit.js`. Views compose components; they do not invent new ones.

## Type

| Role | Family | Use |
|---|---|---|
| UI | Inter Variable | everything by default |
| Display | Space Grotesk Variable | page and card titles, figures |
| Mono | JetBrains Mono Variable | code, paths, IDs, telemetry labels |

Scale (rem, 16px root): `2xs` 11, `xs` 12, `sm` 13, `base` 15, `md` 16,
`lg` 18, `xl` 22, `2xl` 28, `3xl` 36. Body is 15/1.55. Inputs are 16px on
phones so iOS does not zoom. Titles are 600 with slight negative tracking.
The **telemetry label** (`.label`: mono, 11px, caps, +0.09em) names fields
and sections; it is the one decorative type treatment.

## Space, shape, elevation

- Space: a 4px grid, `--s-1` … `--s-16` (4 8 12 16 20 24 32 40 48 64).
  Page gutter `--pad` is 16px on phones, 24px from 900px.
- Radii: 4 / 7 / 10 / 14 / 20 / full. Controls 10, cards 14, sheets 20.
- Elevation is mostly **borders, not shadows**: surfaces step
  `--bg` → `--surface` → `--surface-2` → `--surface-3` with a 1px `--line`.
  Shadows are for things that float: popovers (`--shadow-2`), sheets and
  dialogs (`--shadow-3`).
- Touch targets are at least 44px (`--touch`); 40px on a desktop with a
  mouse; 38px in compact density,
  which is meant for desktop.

## Colour

Dark is the home theme; light is equal in function: a pale, cold variant
(blue-grey paper, white cards). The photographs are the same in both and fade into the ground.
Both are defined as the same token names. Text tokens meet WCAG AA on their surfaces (`--text-3`,
the weakest, is ≥ 4.5:1 on `--surface`).

- **Accent (slate blue)**: interactive things and selection, always as a flat
  colour. No gradients, glows or coloured shadows on controls; the
  ultraviolet gradient lives only in the app mark. A filled button
  (`-primary`) is the one main action of a view or dialog: actions that
  repeat per card or row are plain buttons, and a primary button that cannot
  be used yet is grey.
- **Status colours are reserved** and never used as decoration; each always
  comes with a word or icon:
  `live` (blue, working), `ok` (green), `warning` (amber, limited/queued),
  `danger` (red, failed), `attention` (pink, **needs you**).
- **Agent colours** (Claude coral, Codex teal, Antigravity blue, Gemini lime)
  appear only on the agent mark next to the agent's name.
- Syntax and diff colours have their own tokens per theme.

## Motion

Short and purposeful: 110ms for hover/press, 190ms for state changes, 300ms
for sheets. One easing (`--ease`); toasts hang on a spring instead
(`lib/spring.js`), because their stack changes while it moves. Things that are **live** move: the orbit
spinner, the pulsing dot of a working pill, the streaming caret. Nothing
else loops. Everything is switched off under `prefers-reduced-motion`.
Live updates never move what the user is reading: lists are reconciled by
key in place, the session timeline keeps its scroll anchor, and new output
while scrolled up shows a "jump to latest" pill instead of scrolling.

## Icons

One set, drawn for this project: 24px grid, 1.7px round strokes, no fills,
in `ui/static/icons/sprite.svg`, used as `<svg class="icon"><use href>`
through `icon(name)`. Icons are decorative unless they are the only label,
in which case the control has an `aria-label`. Navigation icons are the
conventional object, drawn plainly: a house for Home, a rocket for Deploy, an
identity card for Accounts. No brand metaphors in the navigation.

**Provider marks** are a second, separate set in
`ui/static/icons/providers.svg`, used only through `avatar()`: the product's
own mark (Claude, Codex, Antigravity, Gemini) as a single-colour path in the
agent's colour on a tinted tile (17% of the agent colour over `--surface-2`,
32% border). They are the vendors' marks, used so that an account or session
is recognised at a glance and only to name the vendor's own product (see
VENDORED.md for sources and terms); unknown providers get a neutral rounded
square of our own. Tile/mark sizes: 32/20 (default), 24/16 (`small`), 20/14
and 16/12 (`size`). The mark normally stands next to the product name; where
it does not, pass `label: true` so it carries the name. Do not recolour a
mark beyond the single agent colour, distort it, or combine it with other
artwork.

**Vendor marks** are a third set, `ui/static/icons/vendors.svg`, used only
through `vendorMark()` (or `tag(text, { mark })`): the makers of a node's
system, processor and graphics. `js/lib/vendor.js` decides which one applies.
They take the colour of the text around them, never a brand colour, and the
name is always written next to them or in the tooltip. Wordmarks (AMD, Intel,
Arm) keep their proportions and are drawn lower so that they weigh the same.
Without a mark the plain icon stands there.

**Project marks** (`projectMark()` in `js/ui/project-icon.js`) stand next to
a project's name wherever one is named. A project with an icon in its
repository (a favicon or app icon; see docs/API.md, Revision 5) is shown with
it, on a neutral plate that neither a dark nor a light transparent logo
disappears on. Every other project gets its initials on a tile built like the
agent mark's (17% tint, 32% border), in one of ten hues derived from the
project's ID, so projects stay tellable apart and keep their colour
everywhere. The hues are tints with a letter on them and never carry meaning.
Sizes as for provider marks, plus 40 on a project's own card; below 24px the
tile holds one letter. The image is someone else's drawing: it is never
recoloured, cropped or animated.

**The app mark** (`icons/icon-*.png`, `maskable-512.png`, `tab.ico`) is his official
portrait, closer the smaller it is. It is the tray icon too (`cmd/galactus-node/tray.png`,
grey without a connection, with a ball while jobs run) and the icon of the screen
viewer. It is also the loading state: it holds still and one thin arc turns around it.
Only the push badge is no photograph: Android paints it in one colour, so it is his
initials. `tools/photos.py` makes all of them.

## The name on everything

Every big word says **Barack Obama** and nothing else: the navigation, the phone's
menu, tab rows, section links, page titles, section titles, the browser tab, the login
and the installed app. `major('Deploy')` in `ui/kit.js` makes it, and `section()`,
`tabs()` and `pageHead()` use it by themselves. There was a small line with the real
word at first; the owner did not want it. What remains for finding one's way: the icon,
which every entry of a menu and every tab keeps (give a new one an icon of its own),
his head before a section title, always the same one for the same section, the tooltip,
and the word for screen readers. The name is in `lib/name.js` (and in `index.html`, the
manifest and `sw.js`, which cannot import it).

As they are stay: names the user gave (projects, sessions, machines, clusters;
`pageHead(name, { named: true })`, and first in the browser tab), titles of dialogs
that change something, buttons, messages and the command palette.

## The photographs

Only photographs, never a drawing of him. Which one stands where is decided in
`js/ui/photos.js` and nowhere else; neighbours never show the same one.

- **The top of a page** has one (`css/presence.css`, chosen per route in `app.js`,
  handed over by `js/ui/presence.js`). On a desktop it lies at the right and fades
  towards the title, on a phone it is a band the title stands at the foot of. It
  scrolls away with the page. Projects share four, each keeps the same one.
- **The whole screen** is one at the login, where there is no such screen, and beside the list
  of sessions while none is open; what is to be read lies on a card.
- **The end of a page**, the start of a conversation and every empty state
  (`empty()`, by its icon) have one as a card.
- **His head** in a circle stands before section titles, in toasts (by tone), on
  errors, in confirmations and on the button that opens the chat.

Rules:

- Only photographs in the public domain, listed with their source in
  `VENDORED.md`. Cropped, scaled and faded at the edge, never edited: nothing is put
  into them, no words into his mouth. They are friendly to him and to whoever else is
  in them. Pictures that are fakes or belong to an agency stay out.
- Add one in `tools/photos.py` (it fetches, crops and names it) and place it in
  `photos.js`. His face stays in view at every width: look at 390 and 1440 pixels, in
  both themes, and set `y` there.
- Text never lies on one, only where it has faded into the ground, or on a surface of its
  own. Buttons beside a title stand next to it on a desktop, so that none covers his face.
  A page without a title (gone, or not loaded) begins below it and shows no second one.
- They come in once loaded, by opacity alone; nothing moves afterwards. They are not
  fetched at the installation of the app but when first shown (`web.go`).
- In a session and a terminal there is none behind the text.

**Levels** (Profile > Appearance, stored in this browser): `full` (default), `subtle`
(paler) and `off` (no large ones; default when the browser is to save data).

**Voice.** Empty states may carry one short, cheerful line in his spirit
("Nothing needs you. Thanks, Obama.", "No machine yet. Yes, you can."). The line
never replaces the information or the next step, and no words are put into his mouth as
a real quote. Errors, warnings, destructive confirmations, forms and anything about
security stay plain.

## Sound

Short synthesised sounds answer the user's own actions (`js/ui/sound.js`):
soft, low, restrained; fingertips, damped keys and small bells in a large
stone building, not bleeps. Every sound is made with the Web Audio API when
it is played; there are no audio files. A voice is a **timbre** (`TIMBRES`:
sine partials of which the upper ones die first), and every sound is sent into
a **space** (`SPACES`: a short room, or the hall). The room is what makes them
belong together. A sound keeps its pitch; only a few cents and half a dB vary.
What is clicked (`tap`, the toggles, `slide`, `copy`) is the exception: almost
dry, under 50 ms a note, with a contact noise and full overtones. A longer bare
tone in a room was heard as hollow.
**They were written by something that cannot hear** and set by measurement:
rendered in Chromium at volume 60%, most of them stay between -33 and -46 LUFS
(100 ms, K-weighted, approximate). Expect to tune them by ear; ask for changes
by name.

**Background** (`js/ui/ambience.js`, own switch and volume). The *rumble*: a
low hum while the session, side question or project chat on screen is working;
it rises over seconds, settles lower after 14 s and fades at the end (about
-38, then -43 LUFS; small speakers carry almost none of it). The *hall*: a deep
distant sound (`hall-door`, `hall-swell`, `hall-toll`) first after one to two
minutes, then every two and a half to six. Neither plays while the page is
hidden or after ten minutes without input. A view only calls
`ambience.working(key, on)`.

Rules: sounds are for what the user does. Incoming events (no successes, unless switched on) get one `chime` at
most (one per 4 s, only while the tab is visible, own switch). The chime and
the background are off by default under `prefers-reduced-motion`. Nothing plays while the page is hidden or
before the first gesture; a browser without audio is simply silent. The same
sound plays at most every 50 ms and at most six at once. Profile > Sound
has the master switch (on by default), volume, the chime switch, "Play
sample" and the background's switch, volume and sample; the command palette has "Mute sounds".

Wiring is central: one delegated click listener maps an element to a sound
(`data-sound="name"` wins, `data-sound="none"` silences; otherwise buttons
and links are `tap`, `.btn-danger` is `danger`, switches are `toggle-on` /
`toggle-off`, range inputs are `slide`); `sheet()`, `menu()` and the palette
play `open` / `close`; a toast with tone `ok`, shown or not, is the one place `success` is
heard and a failed state-changing request in `core/api.js` the one place
`error` is. Views do not call the audio code, except the composer (`send`,
`queue`).

Scale: A major pentatonic on A2 = 110 Hz (semitones 0 2 4 7 9); "step n" is
the nth scale note above the root, so step 5 is A3 and step 10 is A4. Each
play picks its base step at random from the listed set, never the one just
used. Envelopes are a linear attack and an exponential decay. Path: voices,
a low-pass per sound (Q 0.5), master gain (volume squared), a compressor.
Gains are peak linear amplitude before the master.

| Sound | When | Base steps | Voices (wave, steps above base, start, attack/decay, gain) | Noise | Low-pass | Length |
|---|---|---|---|---|---|---|
| `tap` | buttons, links, navigation | 10 (A4) | key +0, 2/40 ms, 0.05 | bandpass 2600 Hz, 1/14 ms, 0.05 | 4200 Hz | 42 ms |
| `toggle-on` | a switch turned on | 9 | key +0, 0 ms, 2/45 ms, 0.045; key +2, 55 ms, 2/70 ms, 0.045 | bandpass 2400 Hz, 1/12 ms, 0.03 | 3600 Hz | 127 ms |
| `toggle-off` | a switch turned off | 9 | key +2, 0 ms, 2/45 ms, 0.042; key +0, 55 ms, 2/70 ms, 0.04 | bandpass 2000 Hz, 1/12 ms, 0.03 | 3000 Hz | 127 ms |
| `open` | sheet, dialog, menu, palette opens | 3–5 (E3–A3) | sine gliding +0 to +3 over 120 ms, 15/150 ms, 0.16 | bandpass 900 Hz, 30/110 ms, 0.03 | 1600 Hz | 165 ms |
| `close` | the same closing | 3–5 | sine gliding +3 to +0 over 110 ms, 10/140 ms, 0.14 | bandpass 700 Hz, 20/100 ms, 0.025 | 1600 Hz | 150 ms |
| `send` | message sent | 5–6 | triangle +0, 0 ms, 2/70 ms, 0.18; triangle +3, 45 ms, 2/70 ms, 0.16; sine +5, 90 ms, 3/90 ms, 0.12 | none | 1800 Hz | 183 ms |
| `queue` | message queued behind a running turn | 5–7 | triangle +0, 0 ms, 2/60 ms, 0.16; same note, 80 ms, 2/60 ms, 0.11 | none | 1400 Hz | 142 ms |
| `answer` | question answered | 6–7 (B3, C#4) | sine +0 and sine +3 together, 5/160 ms, 0.14 and 0.12 | none | 2000 Hz | 165 ms |
| `success` | an `ok` toast (deploy started, PR opened, saved) | 5–6 | sine +0, +2, +4 at 0 / 50 / 100 ms, 3/90 ms each, 0.16 / 0.16 / 0.15 | none | 2400 Hz | 193 ms |
| `error` | a state-changing request failed | 3–4 (E3, F#3) | triangle +1, 0 ms, 6/110 ms, 0.20; triangle +0, 70 ms, 6/110 ms, 0.20 | none | 900 Hz | 186 ms |
| `danger` | a destructive button | 0–1 (A2, B2) | sine gliding +5 to +0 (an octave down) over 60 ms, 2/180 ms, 0.32; triangle +5, 2/120 ms, 0.06 | lowpass 300 Hz, 2/60 ms, 0.08 | 700 Hz | 182 ms |
| `slide` | a slider moves | 5 + round(value × 10): A3 to A5 | key +0, 2/35 ms, 0.035 | none | 3600 Hz | 37 ms, at most one per 80 ms |
| `copy` | copied to the clipboard | 10 (A4) | key +0, 0 ms, 2/30 ms, 0.035; key +3, 60 ms, 2/40 ms, 0.03 | bandpass 3000 Hz, 1/12 ms, 0.03 | 4400 Hz | 102 ms |
| `signature` | the user starts a session | 0 (fixed) | sine A1 55 Hz, 0 ms, 200/650 ms, 0.18; sine A2, 0 ms, 250/600 ms, 0.22; sine E3, 80 ms, 300/500 ms, 0.10; triangle A3, 150 ms, 350/380 ms, 0.05 | lowpass 400 Hz, 300/500 ms, 0.02 | 700 Hz | 880 ms |
| `chime` | an incoming event | 10, 12, 13 (A4, C#5, E5) | sine +0, 6/190 ms, 0.12; sine +5 (octave), 6/120 ms, 0.035 | none | 3000 Hz | 196 ms |

## Layout

- **Phone**: bottom navigation with Home, Agents, Projects, Fleet, More.
  A session or terminal is immersive (no bottom bar). Modals are bottom
  sheets; the session side panel is a slide-over. Pull to refresh on lists.
- **Desktop (≥ 900px)**: a 76px navigation rail, then list + detail panes
  (`.split`); the session screen adds a third pane (context panel). Sheets
  become centred dialogs, action sheets become popovers. `Ctrl/Cmd-K` opens
  the command palette, `?` the shortcut sheet.

## Components

| Pattern | Class / function | Notes |
|---|---|---|
| Button | `.btn` (+`-primary`, `-ghost`, `-danger`, `-sm`, `-lg`), `.icon-btn`, `button()`, `busy()` | one primary per view |
| Pill | `.pill[data-tone]`, `statePill()` | state of a session/job/deployment |
| Tag | `.tag`, `tag()` | facts: capabilities, versions, branches (mono) |
| Card | `.card`, `.card-stripe[data-tone]` | a thing with actions; stripe marks urgency |
| Stat | `.stat` | one figure with a telemetry label |
| List | `.list.boxed` + `.row`, `reconcile()` | rows are whole-row links |
| Sheet / dialog | `sheet()`, `confirm()` (optionally typed) | one component, two shapes |
| Menu | `menu()` | action sheet on phone, popover on desktop |
| Toast | `toast()` | errors, warnings and notices; success (tone `ok`) is only heard, unless the user turned it on, so what the page does not show by itself is a notice (`info`); a pill as wide as its text, bottom right (under the top bar on a phone), above or beside what is used in that corner; they lie on top of each other, newest in front, and open into a list while pointed at, focused or after a tap; errors stay longer, none goes while the list is open; swiped over the edge to dismiss |
| Sound | `sound.play(name)`, `data-sound` | synthesised tones for the user's own actions; see "Sound" |
| Tabs | `tabs()` | sections of one screen, lazy panels |
| Segmented | `segmented()` | one of a few modes |
| Choice cards | `choiceCards()` | one of a few options that each need a sentence (audience, AI traces) |
| Chips | `.chip` | filters, attachments, queued messages |
| Project mark | `.pmark`, `projectMark()`, `projectRef()` | the project's icon or its initials, next to its name |
| Switch | `toggle()`, `setting()` | applies at once |
| Slider | `slider()` | range plus numeric entry, same value |
| Meter / progress | `meter()`, `progress()`, `.orbit`, `.spinner` | unknown is hatched, never 0; a limit the plan does not have is not shown (`usageLimits()`) |
| Skeleton | `skeleton()` | shape of what is loading |
| Empty | `empty()` | says what belongs here and offers the next step |
| Error | `errorBox()`, `gate()` | what failed, the server's words, retry |
| Note | `note()` | explanation or warning inside a flow |
| Code | `codeBlock()`, `markdown()` | language label, wrap toggle, copy |
| Diff | `fileDiff()`, `unifiedDiff()` | unified, syntax colours, +/− counts |
| Log | `outputBlock()`, `liveLog()` | ANSI colours, follows while at the end |

Every screen has a designed loading (skeleton), empty and error state;
`gate()` gives the three states one shape.

## Accessibility

Landmarks (`nav`, `main`), a skip link, visible focus (2px accent ring),
labels on icon-only controls, `aria-live` on toasts and the session's
activity line, real `<dialog>` modals with focus return, roving tabindex in
tabs and segmented controls, no information by colour alone, no hover-only
affordances.
