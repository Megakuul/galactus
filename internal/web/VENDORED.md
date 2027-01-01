# Vendored third-party files

The web UI ships without a build step and loads nothing from other origins,
so the few third-party files it needs are copied here unmodified from their official
releases. Update by downloading the new release tarball, checking its
integrity against the npm registry, and replacing the files.

## xterm.js (terminal emulator)

- Package: `@xterm/xterm` 6.0.0
- Source: https://registry.npmjs.org/@xterm/xterm/-/xterm-6.0.0.tgz
  (project: https://github.com/xtermjs/xterm.js)
- Integrity (npm `dist.integrity`, verified on download):
  `sha512-TQwDdQGtwwDt+2cgKDLn0IRaSxYu1tSUjgKarSDkUM0ZNiSRXFpjxEsvc/Zgc5kq5omJ+V0a8/kIM2WD3sMOYg==`
- Licence: MIT, see `ui/static/vendor/xterm/LICENSE-xterm.txt`
- Files: `package/lib/xterm.mjs` -> `ui/static/vendor/xterm/xterm.mjs`,
  `package/css/xterm.css` -> `ui/static/vendor/xterm/xterm.css`

## xterm.js fit addon

- Package: `@xterm/addon-fit` 0.11.0
- Source: https://registry.npmjs.org/@xterm/addon-fit/-/addon-fit-0.11.0.tgz
- Integrity:
  `sha512-jYcgT6xtVYhnhgxh3QgYDnnNMYTcf8ElbxxFzX0IZo+vabQqSPAjC3c1wJrKB5E19VwQei89QCiZZP86DCPF7g==`
- Licence: MIT, see `ui/static/vendor/xterm/LICENSE-addon-fit.txt`
- Files: `package/lib/addon-fit.mjs` -> `ui/static/vendor/xterm/addon-fit.mjs`

## Fonts

Three variable fonts, Latin subset only, as packaged by Fontsource (which
repackages the upstream releases unmodified, split by Unicode range). They
are part of the visual identity (see DESIGN.md) and make the UI look the
same on a phone, a NixOS desktop and in screenshots; `system-ui` differs too
much between them. Together 111 KiB, cached with the app shell.

| Font | Package | Integrity (npm `dist.integrity`, verified on download) | File (sha256) |
|---|---|---|---|
| Inter | `@fontsource-variable/inter` 5.3.2 | `sha512-uCZvVMkXSHx/ZIfx4ahVFFH1iyI+Lm2utPI5X12NXXfoAjWBm50tC6N9clm5vBrAl0Fm0sa5Vrnr1qYGcEs67A==` | `inter-latin-wght-normal.woff2` (`7607354f…9caa90`) |
| Space Grotesk | `@fontsource-variable/space-grotesk` 5.3.1 | `sha512-GhwnT6YFaclGwj/9pICM7l1TIXxlV1SH4m2hc0dFkkrmonervA/Hl88sMblYVYMFxfDVLaUQ7Hr4xw8lqM4+Dg==` | `space-grotesk-latin-wght-normal.woff2` (`06408904…ab1ce9d`) |
| JetBrains Mono | `@fontsource-variable/jetbrains-mono` 5.3.1 | `sha512-vMT6GZLekHGSS+WxmiIcIiA7rStudDPKVMNezDVonS/8cVB12vyF0bhGAHWWBJuTq4c8VYf36/N+eMLhlPsQBg==` | `jetbrains-mono-latin-wght-normal.woff2` (`18be4527…51f6a7e`) |

- Source: `https://registry.npmjs.org/@fontsource-variable/<name>/-/<name>-<version>.tgz`,
  file `package/files/<name>-latin-wght-normal.woff2` ->
  `ui/static/vendor/fonts/`. Upstream projects: rsms/inter,
  floriankarsten/space-grotesk, JetBrains/JetBrainsMono.
- Licence: SIL Open Font License 1.1 for all three; the texts are
  `ui/static/vendor/fonts/LICENSE-*.txt` (copied from each package).
- The `@font-face` rules with the subset's `unicode-range` are in
  `ui/static/css/tokens.css`. Characters outside Latin fall back to system
  fonts.

## What is deliberately not vendored

Markdown, syntax highlighting, diffing and ANSI colour parsing are small
modules of our own under `ui/static/js/lib/` (with tests), not libraries.
The icon set (`ui/static/icons/sprite.svg`) was drawn for this project.

## Photographs of Barack Obama

`ui/static/photos/`, the icons in `ui/static/icons/` (`portrait`),
`cmd/galactus-node/tray.png` and `internal/screencast/viewer/favicon.png`, all made by
`tools/photos.py`.

- Source: Wikimedia Commons, where each is marked as in the public domain, as a work of
  the White House (seen 2027-01-01). Fetched at up to 1920 pixels.
- Cropped and scaled, nothing else.
- The White House asks that its photographs are not used in a way that suggests it or the
  persons in them approve of something. This console is its owner's own, and says nothing of the
  kind.

| Name | Taken | By | Source |
|---|---|---|---|
| `arms` | 2015-02-09 | The White House | <https://commons.wikimedia.org/wiki/File:Barack_Obama_jokes_with_Joe_Biden_in_the_Oval_Office,_Feb._9,_2015.jpg> |
| `biden` | 2009-11-05 | The White House | <https://commons.wikimedia.org/wiki/File:Barack_Obama_smiling_at_Joe_Biden,_November_2009.jpg> |
| `cheers` | 2012-03-17 | Pete Souza | <https://commons.wikimedia.org/wiki/File:Barack_Obama_celebrates_Saint_Patrick%27s_Day_2012.jpg> |
| `crowd` | 2012-03-17 | Pete Souza | <https://commons.wikimedia.org/wiki/File:Barack_Obama_in_an_Irish_pub_on_Saint_Patrick%27s_Day_2012.jpg> |
| `facepalm` | 2009-07-30 | Pete Souza | <https://commons.wikimedia.org/wiki/File:Barack_Obama_reacts_to_a_comment_during_a_briefing_with_Joe_Biden,_July_2009.jpg> |
| `feet` | 2009-12-12 | The White House | <https://commons.wikimedia.org/wiki/File:P121209PS-0101_(4504044818).jpg> |
| `football` | 2014-01-06 | The White House | <https://commons.wikimedia.org/wiki/File:P010614PS-0248_(14084698345).jpg> |
| `golf` | 2010-12-26 | The White House | <https://commons.wikimedia.org/wiki/File:P122610PS-0346_(5384983501).jpg> |
| `hoops` | 2009-05-09 | Pete Souza | <https://commons.wikimedia.org/wiki/File:Barack_Obama_playing_basketball.jpg> |
| `hush` | 2011-04-08 | The White House | <https://commons.wikimedia.org/wiki/File:P040811PS-0157_(5640471667).jpg> |
| `koala` | 2014-11-15 | Pete Souza | <https://commons.wikimedia.org/wiki/File:President_Obama_holding_a_koala_2.jpg> |
| `lightsaber` | 2009-09-16 | Pete Souza | <https://commons.wikimedia.org/wiki/File:Barack_Obama_and_Tim_Morehouse_2.jpg> |
| `mic-drop` | 2016-04-30 | The White House | <https://commons.wikimedia.org/wiki/File:Barack_Obama_Mic_Drop_2016.jpg> |
| `not-impressed` | 2012-11-15 | Pete Souza | <https://commons.wikimedia.org/wiki/File:Barack_Obama_with_artistic_gymnastic_McKayla_Maroney_(Obama_cropped).jpg> |
| `peek` | 2009-07-01 | Pete Souza | <https://commons.wikimedia.org/wiki/File:P070109PS-0667_(3817333091).jpg> |
| `pint` | 2011-05-23 | Pete Souza | <https://commons.wikimedia.org/wiki/File:Barack_Obama_in_Ollie_Hayes_Pub_(cropped).jpg> |
| `pirate` | 2009-05-09 | Pete Souza | <https://commons.wikimedia.org/wiki/File:U.S._President_Barack_Obama_%22meets%22_with_speechwriter_Cody_Keenan,_who_dressed_as_a_pirate_for_an_Oval_Office_photo_taken_for_use_in_the_President%27s_humorous_speech_to_the_White_House_Correspondents_Association_dinner_May_9,_2009.jpg> |
| `pirate-laugh` | 2009-05-09 | Pete Souza | <https://commons.wikimedia.org/wiki/File:U.S._President_Barack_Obama_reacts_to_seeing_speechwriter_Cody_Keenan_outside_the_Oval_Office_on_May_8,_2009.jpg> |
| `portrait` | 2012-12-06 | Pete Souza | <https://commons.wikimedia.org/wiki/File:President_Barack_Obama.jpg> |
| `punch` | 2015-03-05 | The White House | <https://commons.wikimedia.org/wiki/File:P030515PS-0002_(20904640935).jpg> |
| `putt` | 2009-09-30 | Samantha Appleton | <https://commons.wikimedia.org/wiki/File:Barack_Obama_takes_a_practice_putt_in_the_Oval_Office.jpg> |
| `run` | 2009-03-15 | Pete Souza | <https://commons.wikimedia.org/wiki/File:President_Barack_Obama_runs_down_the_East_Colonnade_with_family_dog,_Bo,_on_the_dog%27s_initial_visit_to_the_White_House_on_March_15,_2009.jpg> |
| `scale` | 2010-08-09 | The White House | <https://commons.wikimedia.org/wiki/File:White_House_Trip_Director_Marvin_Nicholson_stopped_to_weigh_himself_on_a_scale,_August_2010_(2).jpg> |
| `spider` | 2012-10-26 | Pete Souza | <https://commons.wikimedia.org/wiki/File:Barack_Obama_with_Spider-Man.jpg> |
| `tan-suit` | 2014-08-28 | The White House | <https://commons.wikimedia.org/wiki/File:Barack_Obama_delivers_a_statement,_Aug_2014.jpg> |
| `under-desk` | 2009-03-03 | Pete Souza | <https://commons.wikimedia.org/wiki/File:Barack_Obama_looking_under_Resolute_desk.jpg> |

## Provider marks

`ui/static/icons/providers.svg` holds the marks of the agent products
Galactus drives, so that an account, a session or a model picker shows at a
glance which product it is: Claude (Anthropic), Codex (OpenAI), Antigravity
and Gemini (Google). The fallback for an unknown provider is our own drawing.

- Source: the single-colour SVGs of `@lobehub/icons-static-svg` 1.107.0
  (https://github.com/lobehub/lobe-icons, MIT for the packaging),
  `icons/claude.svg`, `icons/codex.svg`, `icons/antigravity.svg` and
  `icons/gemini.svg`, fetched 2026-12-22 from
  `https://cdn.jsdelivr.net/npm/@lobehub/icons-static-svg@latest/icons/<name>.svg`.
  Only the `d` attribute of each path is taken; the paths are unmodified.
- The marks themselves are trademarks of their owners: "Claude" and
  "Anthropic" of Anthropic, PBC; "Codex" and "OpenAI" of OpenAI; "Antigravity",
  "Gemini" and "Google" of Google LLC. This project is not affiliated with or
  endorsed by any of them.
- How they are used: only to identify the vendor's own product next to (or in
  place of) its name, in a console the owner runs for themselves; never as
  this project's own branding, never altered in shape, and in one flat colour.
- The vendors' brand pages do not grant third-party tools a general licence
  to show their logos (checked 2026-12-22: Anthropic's trademark guidelines
  ask for prior approval; OpenAI's brand page asks for use "in accordance with
  our usage terms or with separate permission"; Google's brand resource
  centre asks for a request for product icons). The owner decided on
  2026-12-22 to show the real marks anyway, as identification of the products
  in a self-hosted tool (DECISIONS.md, D34). Anyone who redistributes
  Galactus under their own name should make that decision again; replacing
  the five `<symbol>` elements is all it takes to ship without them.

## Hardware and system marks

`ui/static/icons/vendors.svg` holds the marks of the makers of a node's
operating system, processor and graphics, and of the computer itself, shown in
the fleet.

- Package: `simple-icons` 16.41.0 (https://github.com/simple-icons/simple-icons,
  CC0 1.0 for the packaging), `package/icons/<name>.svg`:
  `apple`, `nixos`, `debian`, `ubuntu`, `fedora`, `archlinux`, `redhat`,
  `opensuse`, `alpinelinux`, `rockylinux`, `almalinux`, `centos`, `linux`,
  `nvidia`, `amd`, `intel`, `arm`, `qualcomm`. Integrity (npm
  `dist.integrity`, verified on download 2026-12-23):
  `sha512-29nOUWjDlGmcPn2IOPbYRsvDDPnQgtI3WHv2Fm/BD4eVe8rtdf+h07v4rAEco0B/jx9H3vsFjPbKZzrbzs/xbQ==`
- Who made a computer, same package and version:
  `dell`, `lenovo`, `hp`, `asus`, `acer`, `msi`, `samsung`, `framework`,
  `supermicro`, `toshiba`, `fujitsu`, `huawei`, `honor`, `razer`, `lg`,
  `raspberrypi`, `system76`, `tuxedo`, `panasonic`, `sony`, `xiaomi`.
- `windows11` is from `simple-icons` 12.0.0; the current release has no
  Windows mark. Integrity:
  `sha512-KsqyGTRS1c9hp1oGEspCdp8qbqljjH199pUZZWR3DeStg2RBjzB3EJT9kLZ8tPlIrWOyktjj+TIgDQphYHq7XQ==`
- Only the `d` attribute of each path is taken, unmodified. The `viewBox` of
  the wide marks (NVIDIA, AMD, Intel, Arm) leaves out the empty space above
  and below them.
- The marks are trademarks of their owners, and CC0 covers the packaging, not
  the trademarks. They are used as the provider marks above are: only to name
  what a machine is made of, in one flat colour, unaltered (DECISIONS.md, D68).
  This project is not affiliated with or endorsed by any of the owners.

## Notes

- Both `.mjs` files end with a `sourceMappingURL` comment; the maps are not
  shipped, so browser developer tools report a missing map. That is harmless.
- xterm.js creates `<style>` elements for its per-terminal rules. Under a CSP
  without `style-src 'unsafe-inline'` the browser ignores them; the terminal
  view mirrors their text into constructed stylesheets
  (`document.adoptedStyleSheets`), which style-src does not govern. See
  `mirrorStyles` in `ui/static/js/views/terminal.js`.
- xterm.js is loaded only on the terminal screens (dynamic `import()`), and not precached
  by the service worker, so the rest of the app stays small.
