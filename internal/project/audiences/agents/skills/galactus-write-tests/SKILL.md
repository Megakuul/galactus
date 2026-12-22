---
name: galactus-write-tests
description: How to write tests in this project, where tests are the specification that future AI agents rely on. Use when adding or changing behaviour, fixing a bug, or when asked to add or improve tests.
---
# Write tests (project written for agents)

Tests are the specification here: a future agent learns what the code must
do by reading and running them.

1. Before changing code, write the test for the new behaviour and run it.
   It must fail for the right reason. Then make it pass.
2. Cover, for every unit you touch:
   - the normal case,
   - each error return, with the error identified (type or code, not text),
   - each documented edge: empty, one, maximum, malformed, duplicate,
   - each invariant the unit promises.
3. Name a test after the rule it proves, e.g.
   `rejects_token_older_than_24h`, never `test2` or `works`.
4. One behaviour per test. Table-driven tests are welcome when each row has
   a name that states its rule.
5. Failure messages print the input, the actual and the expected value.
6. Tests are deterministic and need no network: inject the clock, the
   random source and external services. No sleeps; wait on conditions.
7. For a bug: first a test that reproduces it and is named after the
   symptom, then the fix.
8. Give each public entry point a runnable example that the check command
   executes.
9. Run the single test, then the whole check command (top of
   `docs/STATUS.md`). Heavy suites go to a node: `galactus run -- <command>`.
