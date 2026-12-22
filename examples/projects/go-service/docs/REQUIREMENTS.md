# go-service: requirements

- R1 HTTP API
  - R1.1 `GET /health` answers 200 with the version only when the database answers.
  - R1.2 Notes: create (`POST /notes`, JSON `{"text"}`, 1 to 4096 bytes after trimming), list, get, delete.
  - R1.3 Invalid input gets 400 with a message; unknown IDs 404.
- R2 Persistence: notes survive restarts and deploys; the database lives in `/var/lib/go-service`.
- R3 Build: one static binary from `nix build`, version taken from git.
- R4 Deployment
  - R4.1 One `nixosConfigurations` entry per Galactus target (`test`, `prod`).
  - R4.2 The service runs as its own system user with systemd hardening.
  - R4.3 `galactus.json` declares the database (dump/restore), the services to stop on restore, and a health check.
  - R4.4 A VM test proves the declared health check, dump and restore commands work.

## Out of scope for now

- Authentication, TLS (a reverse proxy on the server does that).
- Editing notes, pagination.
