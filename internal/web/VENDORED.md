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
So were the app mark (`icons/icon.svg` and the PNGs rendered from it) and the
star dust of the backdrop (`icons/stars.svg`, generated once with a fixed seed).

## Provider glyphs (not vendor logos)

The marks shown for Claude Code, Codex, Antigravity and Gemini CLI
(`ui/static/icons/providers.svg`) are original drawings made for this
project. They are not the vendors' logos and are not derived from them. No
vendor artwork is shipped. "Claude" and "Anthropic" are trademarks of
Anthropic, PBC; "Codex" and "OpenAI" of OpenAI; "Antigravity", "Gemini" and
"Google" of Google LLC. The names are used only to identify the products an
account or session belongs to; this project is not affiliated with or
endorsed by any of them.

An official mark would be used only if the artwork came from the vendor's own
brand resources and the vendor's published terms allowed showing it in a
third-party tool without an agreement or prior approval. Checked on
2026-12-22; none passed:

- Anthropic (Claude): https://www.anthropic.com/legal/trademark-guidelines
  says "You may only use our trademarks as specifically permitted by us and
  only in materials we approve beforehand"; no artwork is published there.
- OpenAI (Codex): https://openai.com/brand/ says "Use these logos in
  accordance with our usage terms or with separate permission from OpenAI"
  and "You may use the OpenAI trademarks solely for the purposes expressly
  authorized by OpenAI"; it grants no general permission for third-party
  products and forbids altering colour.
- Google (Gemini): https://about.google/brand-resource-center/guidance/
  allows referring to products "in an informational context in plain text";
  for product icons "you'll need to submit a request first".
- Google (Antigravity): https://antigravity.google/press/ offers logo
  downloads but states no terms for third-party use, and
  https://antigravity.google/terms/ has none either; Google's general
  guidance above therefore applies.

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
