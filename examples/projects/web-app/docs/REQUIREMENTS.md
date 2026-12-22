# web-app: requirements

- R1 `/` shows the counter; buttons change it by -1, +1, +10.
- R2 API: `GET /api/counter` returns `{"value"}`; `POST /api/counter` with `{"step"}` (an integer from -100 to 100) adds it; invalid input gets 400 with `{"error"}`.
- R3 `GET /health` returns 200.
- R4 `npm run dev` recompiles on change and restarts the server; host and port are arguments.
- R5 `nix build` produces `bin/web-app` from the committed lock file, with tests run during the build.
- R6 Runtime dependencies: none besides Node.

## Out of scope for now

- Persistence (the counter lives in memory).
- A bundler; a frontend framework.
