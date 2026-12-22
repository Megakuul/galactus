# Previews: a separate origin per preview

Status: implemented (`internal/preview`, the handoff in
`internal/api/previews.go`). The same-origin proxy under `/preview/` that the
first version of this document described is removed, together with its
Content-Security-Policy special cases.

## The problem, once more

A preview shows a dev server that an agent started on a node. Its HTML and
JavaScript are written by the agent, so by the security model they may be the
product of a prompt injection. Served under a path of the UI's origin, one
line in such a page was enough to act as the user:

```js
fetch('/api/v1/sessions', {method: 'POST', body: ...})   // cookie attached by the browser
```

The first wave narrowed that with a dozen headers and still left a persistent
takeover open (the page shared the UI's Cache API and service worker). The
owner chose the proper fix.

## What is done now

Every preview has its own host name, `<id>.<preview_domain>`, where `id` is 16
random characters. The browser's same-origin policy does the isolation;
galactusd adds an access check, because a host name is not a secret.

```
UI origin (https://galactus.example.org)          preview host (https://<id>.preview.example.org)
----------------------------------------          ------------------------------------------------
link: /api/v1/previews/<id>/open
  login cookie present, navigation
  started by the UI or the user
  -> one-time token (60 s, this preview,
     this login session)
  302 --------------------------------------------> /__galactus/auth?t=<token>
                                                      token redeemed (single use)
                                                      Set-Cookie: __Host-galactus_preview (host-only,
                                                        HttpOnly, Secure, SameSite=Lax, 12 h)
                                                      303 -> /
                                                    every further request: cookie -> this preview
                                                      -> reverse proxy over Nodes.Dial
  <-------------------------------------------- 302 no or expired cookie, page navigation
```

### Closed by the separate origin

All of these were rows of the old table or items of its "remains open" list.

| Before | Now |
|---|---|
| Previewed script calls the API with the user's cookie | Different origin. The login cookie is host-only and `SameSite=Strict` and is not sent to or from preview hosts; the API additionally refuses every request that is not same-origin (fetch metadata, `Origin`) |
| Shared `localStorage`, IndexedDB, Cache API; poisoning the UI's service worker cache (the persistent takeover) | Storage is per origin |
| Unregistering or messaging the UI's service worker, reading its push subscription | Per origin |
| A genuine passkey prompt for the UI's relying party from a previewed page | The preview domain may not be the UI's host or below it (checked at start), so the UI's relying party ID is not available to it |
| Previews reading each other | Each preview is its own origin |
| Notification and clipboard permissions of the UI's origin | Per origin |
| The page is displayed under the Galactus host name | It is displayed under `<id>.<preview_domain>` |
| `document.cookie` setting cookies for the UI's path | Other host. See "cookie tossing" below for the same-site case |
| Navigating the tab to any `/preview/{node}/{port}/` made the node open that port | Only registered previews are dialled; registering needs the login or an agent's socket |
| No third-party `fetch`, no frames, no service workers, no WebAuthn in previews; apps needed a base path | Gone: the app has a whole origin and runs at `/` |

### Checks galactusd adds

| Threat | Measure |
|---|---|
| Somebody who knows or guesses a preview host name | Nothing is proxied without the preview cookie; IDs are 82 bits of randomness; certificates are only issued for existing previews (`/internal/tls-check`) |
| A token leaking (reverse proxy access log, shoulder) | 60 seconds, single use (also when it is presented to the wrong preview), stored as a hash; the exchange only answers a top-level navigation, so a page cannot redeem or burn one with `fetch`, a frame or an image |
| A token or cookie of preview A used on preview B | Both are bound to the preview ID; B's host refuses them |
| The UI's login cookie presented to a preview host, or a preview cookie to the API | Different cookie names and stores; neither side looks at the other's. Verified end to end |
| Access outliving the login | Tokens, cookies and open connections are tied to the login session and revoked on logout, session expiry and passkey deletion. Cookies live 12 hours at most, and not past a restart of galactusd |
| One preview using the user's access to another (`<script src>`, `fetch`, form posts, WebSockets; previews are the same *site*, so `SameSite=Lax` cookies are sent between them) | The preview host refuses every request that the browser marks as coming from another origin unless it is a top-level navigation; WebSocket handshakes must carry the preview's own `Origin` |
| A page sending the user's tab into a preview (so that the preview gets to run at all), or looping the tab between the origins | `open` redirects only when the navigation started in the UI or with the user (`Sec-Fetch-Site` `same-origin`/`none`); otherwise it shows a page with a link |
| The app's server seeing Galactus cookies or the client address | The preview cookie and anything named like a Galactus cookie are removed from the request; forwarding headers are removed |
| The app setting cookies for the whole preview domain or planting ours | `Domain` is removed from every `Set-Cookie` (the cookie becomes host-only); cookies with Galactus names are dropped; our cookie has the `__Host-` prefix, which browsers refuse to accept with a `Domain` |
| The gate's own path being served by the app (to phish a token) | `/__galactus/...` never reaches the app |
| The UI being served under a preview host name by a routing mistake | The UI/API handler answers 421 for hosts under the preview domain |
| Burning the certificate quota (50 per week at Let's Encrypt) by creating previews | Stable IDs per node/job/port and per session/port; a persisted budget of approvals in the TLS check |

## What remains

Previews are still untrusted content that the user chooses to open. The
separate origin protects Galactus from the preview; it does not make the
preview trustworthy.

1. **The preview itself can be hostile.** It can show a fake login form, ask
   for permissions for its own origin, mine, or attack the browser. The host
   name tells the user that it is not Galactus; nothing more.
2. **Same site, different origin.** With `preview.example.org` next to
   `galactus.example.org` both are the site `example.org`:
   - *Cookie tossing.* Script in a preview can set a cookie for `example.org`
     (`document.cookie = "x=1; domain=example.org"`), which the browser then
     sends to the UI and to all previews. Galactus only reads cookies with the
     `__Host-` prefix, which cannot be set that way, so neither the login nor
     a preview login can be planted or overwritten. But an *app* in another
     preview sees such foreign cookies, and a flood of large cookies makes
     the browser's requests to the UI fail (431): a denial of service until
     the cookies are cleared. On plain http (development) there is no
     `__Host-` prefix and a planted cookie with our name is merely ignored
     because its value is unknown.
   - *The login cookie travels.* `SameSite=Strict` does not stop requests
     from a preview page to the UI's origin, since they are same-site. They
     are refused by the API's fetch-metadata and `Origin` checks, which every
     current browser supports; a browser without `Sec-Fetch-*` is protected
     for state changes (`Origin`) and by CORS for reads.
   Both disappear when the preview domain is its own site: a separate
   registrable domain, or a domain on the public suffix list. **Recommended.**
3. **Sibling previews and domain cookies.** Even on its own site, a preview
   can set cookies for the whole preview domain from script, and other
   previews' apps receive them. Apps that trust any cookie they are sent
   (session fixation) are exposed to a hostile sibling preview. The
   `Set-Cookie` header path is closed (see above); `document.cookie` cannot be
   closed from the server.
4. **Opening a preview from another preview.** A top-level navigation from
   preview A to preview B is allowed when the user already has B's cookie
   (links between a project's previews should work). A hostile A can thus
   move the tab to B. It cannot read B, and cannot get a cookie for B the user
   does not have (the `open` page asks for a click).
5. **Agents choose what is previewed.** A preview without a job exposes a
   port of the node's own localhost. An agent can register one through its
   socket and so show the user (and only the user) any local service of a
   node. Whether that is allowed per port is for the node to decide; this
   proxy only dials what is registered.
6. **Preview logins are in memory.** A restart of galactusd ends them. Page
   navigations recover through `open`; running pages see 401 for their XHR and
   WebSocket requests until reloaded.
7. **Cross-origin use of a preview is impossible by design**: a frontend
   preview cannot call a backend preview from the browser, and previews cannot
   be embedded by other origins (the UI included). This is the price of
   item 2's and "one preview using the user's access to another"'s defence.
8. **The token is in a URL** for one redirect. It reaches the reverse proxy's
   access log. It is single use and expires after 60 seconds, so a log reader
   would have to win a race against the user's own browser.
9. **The TLS check trusts the local proxy setup.** It tells proxy from public
   requests by loopback peer, loopback `Host` and absent forwarding headers. A
   reverse proxy that rewrites `Host` to the upstream address and adds no
   forwarding header would let the internet ask it; the answer reveals whether
   a host name the caller already knows is a live preview, and each "yes"
   costs nothing from the budget unless the name is new. Block `/internal/*`
   on the public site as well.
10. **Certificate transparency.** Every issued certificate publishes its host
    name, so preview IDs become public. They were never the secret; access
    needs the login.

## Deployment requirements

- A wildcard DNS record for `*.<preview_domain>`.
- Certificates: on-demand issuance guarded by `/internal/tls-check`, or one
  wildcard certificate (DNS-01), in which case the check is not used.
- `preview_domain` in the configuration; the reverse proxy passes `Host`
  through unchanged to the one HTTP listener, where `cmd/galactusd` routes by
  host (`preview.Service.Route`).
