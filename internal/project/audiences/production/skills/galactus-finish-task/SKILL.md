---
name: galactus-finish-task
description: Checklist to run before calling a task done or opening a pull request in this project, which runs in production for real users. Use when you are about to finish, hand over, deploy, or run galactus pr.
---
# Finish a task (production)

Every step applies to every change; write "not applicable" with a reason in
the pull request rather than skipping silently.

1. Checks: formatter, linter, unit and integration tests passed once on this
   content. After a merge, those the merged changes can affect.
2. Failure modes: for each external call you added or changed there is a
   timeout, a bounded retry only where idempotent, an error that is handled
   or returned with context, and a test for one failure path.
3. Observability: failures are logged once with a request or job ID; no
   secret or personal data in logs; a new operation has its count and
   duration exposed.
4. Data: schema changes are numbered migrations that work while the
   previous code version still runs; nothing is dropped in the same change
   that stops using it; the migration was tested on the previous schema.
5. Compatibility: stored data, public APIs, config keys and flags still
   work. A break has the user's decision (`galactus ask`) and a
   `docs/DECISIONS.md` entry.
6. Security: input validated at the boundary; authorisation on every new
   route or action; parameterised queries; no new secret in code, logs or
   error messages; new dependencies pinned and justified.
7. Deploy: the health check exercises real dependencies and is declared in
   `galactus.json`; run the built package on a node and see the health
   check green. Where the project is deployed (`galactus clusters`), what
   you ship goes live by itself: `galactus deployments` has to say so before
   you report. Deploy it to another cluster only when the task says so.
8. `docs/STATUS.md` lists what is monitored and what is not.
9. `galactus ship`: the description names the risks, how to roll back, and
   what was verified where.
