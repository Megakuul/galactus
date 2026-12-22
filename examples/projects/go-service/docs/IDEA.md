# go-service: idea

A minimal but complete Go web service that shows how a project is built,
tested and deployed with Galactus: a notes API with one resource, persisted
in SQLite, running as a hardened systemd service on NixOS servers that
Galactus deploys to, with backups and a health check declared in
`galactus.json`.

It is deliberately small so that the deployment parts, not the business
logic, are what one reads. It doubles as a test fixture for Galactus'
deploy pipeline.
