---
name: galactus-write-tests
description: How to write tests in this project, which runs in production for real users. Use when adding or changing behaviour, fixing a bug or incident, writing a migration, or when asked to add or improve tests.
---
# Write tests (production)

Tests here protect users and data; test the ways things go wrong.

1. Unit tests for all logic, including each error return.
2. Integration tests against the real database engine and real protocol
   (a temporary instance), not mocks of them, for every query and endpoint.
3. Failure paths: for each external dependency at least one test where it
   times out, refuses or returns garbage, asserting what the user sees and
   that nothing is left half-written.
4. Migrations: each one is tested by applying it to a database at the
   previous schema with representative rows, and by running the previous
   code's queries against the new schema where both must work together.
5. Compatibility: a test that reads data and requests in the old format
   for as long as the old format is supported.
6. Authorisation: for every new route or action, a test that a caller
   without the right is refused.
7. Every incident or bug fixed gets a regression test that failed before
   the fix, named after the symptom.
8. Tests are deterministic: injected clock, no sleeps, no shared state
   between tests, no dependence on the public network.
9. While you work run the tests your change could break; before delivery the
   suite once on that content, on a node (`galactus run -- <command>`); start the
   built package there too and check its health endpoint.
