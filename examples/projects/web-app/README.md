# web-app

A small TypeScript web app: a shared counter with a JSON API, served by a
plain `node:http` server. The only dependencies are `typescript` and
`@types/node` (build time). It is the starter for web projects and shows
how a dev server is run on a node and shown to the owner through a preview
URL.

## Layout

| Path | What |
|---|---|
| `src/server.ts` | HTTP server: `public/`, the compiled client under `/app/`, `/api/counter`, `/health` |
| `src/client/app.ts` | browser code |
| `src/counter.ts` | the state, free of I/O |
| `test/` | `node --test` tests (server on a random port, counter) |
| `scripts/dev.mjs` | dev server: `tsc --watch` plus `node --watch` |
| `flake.nix` | package (`buildNpmPackage`, tests in `checkPhase`), devShell with Node 24 |

## Commands

```sh
nix develop -c npm ci
nix develop -c npm test
nix develop -c npm run dev -- --host 0.0.0.0 --port 5173
nix flake check -L
nix build && ./result/bin/web-app --port 8080
```

## Showing it to the owner from a Galactus session

```sh
JOB=$(galactus run --detach -- sh -c 'npm ci && npm run dev -- --host 0.0.0.0 --port 5173')
galactus preview --job "$JOB" --port 5173
```

`galactus preview` prints a URL the owner can open; put it in the PR or a
question. The server must listen on `0.0.0.0` or localhost.

## Dependencies and the lock file

`package-lock.json` is committed and `npmDepsHash` in `flake.nix` is its
hash. After changing dependencies: `npm install`, then
`prefetch-npm-deps package-lock.json` (in the devShell) and put the printed
hash into `flake.nix`.

TypeScript is pinned to 5.9: TypeScript 7 ships a native compiler as one
npm package per platform, which makes the offline Nix build fetch all of
them.
