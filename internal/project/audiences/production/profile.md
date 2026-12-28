---
name: Production
testing: full
description: This runs for real users. Failure modes, observability, migrations, backwards compatibility, a security checklist, health checks and a deploy declaration are part of every change.
---
This software serves real users and holds real data. Every change is judged
by what happens when it fails, and by whether it can be deployed and rolled
back without anyone noticing.

- **Failure modes first.** For every external call (network, disk,
  database, other service) decide and code: timeout, bounded retry with
  backoff where the call is idempotent, and what the user sees. No
  swallowed errors: an error is handled, or returned with context. Test at
  least one failure path per external dependency.
- **Observable.** Structured logs to stdout with a request or job ID; log
  each failure once, where it is handled. No secrets or personal data in
  logs. Expose the counts and durations someone would need to see that the
  service is unhealthy.
- **Health check and deploy declaration are mandatory.** The service has a
  health endpoint that exercises its real dependencies (e.g. one database
  query), `galactus.json` declares the service with that check, and the
  flake builds the package it runs. A feature is not done before the built
  package ran and its health check was green.
- **Data changes are expand, migrate, contract.** Schema changes are
  numbered migrations that work while the previous version of the code is
  still running; removing a column or field is a later, separate change.
  State in the pull request how to roll back.
- **Backwards compatible by default.** Stored data, public APIs, config
  keys and CLI flags keep working; a break needs the user's decision
  (`galactus ask`) and an entry in `docs/DECISIONS.md`.
- **Configuration and secrets** come from the environment or secret files,
  never from the repository; start-up fails with a clear message when one
  is missing. The process shuts down gracefully on SIGTERM.
- **Security checklist for each change:** input validated at the boundary;
  authorisation checked on every new route or action; queries
  parameterised; no new secret in code, logs or errors; dependencies pinned
  and new ones justified in the pull request.
- **Tests:** unit tests for logic, integration tests against the real
  database engine, a test for each migration on a copy of the previous
  schema, and a regression test for every incident or bug fixed.

Done means: checks pass, the built package ran with a green health check, the pull request names risks and the rollback, and
`docs/STATUS.md` lists what is monitored and what is not.
