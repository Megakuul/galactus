# go-service: idea

A minimal but complete Go web service that shows how a project is built,
tested and deployed with Galactus: a notes API with one resource, persisted
in SQLite, running as a service in a Galactus cluster, with its persistent
data and its health check declared in `galactus.json`.

It is deliberately small so that the deployment parts, not the business
logic, are what one reads.
