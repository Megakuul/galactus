# web-app: decisions

| # | Decision | Reason | Rejected |
|---|---|---|---|
| D1 | `node:http` and `tsc`, no framework or bundler | Two build-time packages, nothing native, small `npmDepsHash` churn | Vite (several native optional packages), Express |
| D2 | TypeScript 5.9 | One pure-JS package; works offline in `buildNpmPackage` | TypeScript 7 (a native binary package per platform) |
| D3 | One `tsconfig.json` for server, client and tests | Small project; `DOM` types do not hurt the server | project references |
| D4 | Node 24 | Current LTS in nixpkgs; `node --test` with globs, `node --watch` | Node 22 |
