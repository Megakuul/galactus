# go-service: requirements

- R1 HTTP API
  - R1.1 `GET /health` answers 200 with the version only when the database answers.
  - R1.2 Notes: create (`POST /notes`, JSON `{"text"}`, 1 to 4096 bytes after trimming), list, get, delete.
  - R1.3 Invalid input gets 400 with a message; unknown IDs 404.
- R2 Persistence: notes survive restarts and deploys; the database lives in `$STATE_DIRECTORY`.
- R3 Build: one static binary from `nix build`, version taken from git.
- R4 Deployment
  - R4.1 `galactus.json` declares one persistent cluster service with a domain and a health check.
  - R4.2 The service listens on `$HOST:$PORT` and writes only to `$STATE_DIRECTORY`.
  - R4.3 A VM test runs the package as a cluster does, and restores a copy of its data.

## Out of scope for now

- Authentication, TLS (the proxy of the cluster does TLS).
- Editing notes, pagination.
