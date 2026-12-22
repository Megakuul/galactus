# TypeScript (projects with a package.json)

- npm with a committed `package-lock.json`. Scripts and CI use `npm ci`, never `npm install`.
- devShell: `nodejs_24` and `prefetch-npm-deps`. No global npm packages; tools are `devDependencies` run through `npm run` or `npx` from `node_modules`.
- Scripts every project has, all must pass: `npm run lint` (at least `tsc --noEmit`), `npm test`, `npm run build`.
- `tsconfig.json`: `"strict": true`, `"noUncheckedIndexedAccess": true`. ESM: `"type": "module"`.
- Package: `buildNpmPackage` with `npmDepsHash`; set `doCheck = true` and a `checkPhase` running `npm test`. After every lock file change: `prefetch-npm-deps package-lock.json`, put the hash into `flake.nix`.
- Avoid dependencies that ship native binaries as one optional package per platform (the Nix build fetches all of them) when a pure JavaScript alternative exists.
- Tests: `node:test` (`node --test`) unless the project already uses vitest. Servers in tests listen on port 0.
- Dev servers take host and port arguments. Show them to the owner with
  `galactus run --detach -- npm run dev -- --host 0.0.0.0 --port 5173`, then
  `galactus preview --job <job> --port 5173`, and put the URL in the PR.
