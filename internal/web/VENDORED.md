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

Four variable fonts, Latin subset only, as packaged by Fontsource (which
repackages the upstream releases unmodified, split by Unicode range). They
are part of the visual identity (see DESIGN.md) and make the UI look the
same on a phone, a NixOS desktop and in screenshots; `system-ui` differs too
much between them. The three of the console are 111 KiB together and cached with
the app shell; Newsreader is loaded only by the landing page and the credits.

| Font | Package | Integrity (npm `dist.integrity`, verified on download) | File (sha256) |
|---|---|---|---|
| Inter | `@fontsource-variable/inter` 5.3.2 | `sha512-uCZvVMkXSHx/ZIfx4ahVFFH1iyI+Lm2utPI5X12NXXfoAjWBm50tC6N9clm5vBrAl0Fm0sa5Vrnr1qYGcEs67A==` | `inter-latin-wght-normal.woff2` (`7607354f…9caa90`) |
| Space Grotesk | `@fontsource-variable/space-grotesk` 5.3.1 | `sha512-GhwnT6YFaclGwj/9pICM7l1TIXxlV1SH4m2hc0dFkkrmonervA/Hl88sMblYVYMFxfDVLaUQ7Hr4xw8lqM4+Dg==` | `space-grotesk-latin-wght-normal.woff2` (`06408904…ab1ce9d`) |
| JetBrains Mono | `@fontsource-variable/jetbrains-mono` 5.3.1 | `sha512-vMT6GZLekHGSS+WxmiIcIiA7rStudDPKVMNezDVonS/8cVB12vyF0bhGAHWWBJuTq4c8VYf36/N+eMLhlPsQBg==` | `jetbrains-mono-latin-wght-normal.woff2` (`18be4527…51f6a7e`) |
| Newsreader | `@fontsource-variable/newsreader` 6.0.3 | `sha512-Fnlorab32O2xWW3mfOSOHkgKdWSNQiXZmtFu6gSnStET/n8AdLNe0VV7SJOj84xpqExI7WJj33VZlrgkv3IO9A==` | `newsreader-latin-wght-normal.woff2` (`d04b5b6a…cb8f29`), `newsreader-latin-wght-italic.woff2` (`54195c9a…396f80`) |

- Source: `https://registry.npmjs.org/@fontsource-variable/<name>/-/<name>-<version>.tgz`,
  file `package/files/<name>-latin-wght-normal.woff2` ->
  `ui/static/vendor/fonts/`. Upstream projects: rsms/inter,
  floriankarsten/space-grotesk, JetBrains/JetBrainsMono,
  productiontype/Newsreader.
- Licence: SIL Open Font License 1.1 for all four; the texts are
  `ui/static/vendor/fonts/LICENSE-*.txt` (copied from each package).
- The `@font-face` rules with the subset's `unicode-range` are in
  `ui/static/css/tokens.css` (Newsreader: `css/welcome.css`). Characters outside Latin fall back to system
  fonts.

## What is deliberately not vendored

Markdown, syntax highlighting, diffing and ANSI colour parsing are small
modules of our own under `ui/static/js/lib/` (with tests), not libraries.
The icon set (`ui/static/icons/sprite.svg`) was drawn for this project.

## Photographs

`ui/static/photos/*.webp`, the app icons (`icons/icon-*.png`, `maskable-512.png`,
`badge-96.png`, `tab.ico`), the tray icon and the icon of the screen viewer come
from photographs of rain frogs on [iNaturalist](https://www.inaturalist.org).

- Each is under **CC0 1.0** or **CC BY 4.0**. Both allow commercial use and changes;
  CC BY asks for the author's name, the licence and a note of the changes.
  `/credits` (`ui/credits.html`) gives all of that and links every observation.
- The list with photo number, observation, author, licence and crop is the table
  `PHOTOS` in `tools/photos.py`. Nothing else may come in, above all nothing under
  an NC, ND or SA licence or "all rights reserved".
- Changes: cropped, scaled and converted to WebP. `badge-96.png` is the outline.
- `photos/console.webp` is a screenshot of the console with demo data.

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
