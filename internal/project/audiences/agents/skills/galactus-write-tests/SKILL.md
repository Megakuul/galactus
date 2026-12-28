---
name: galactus-write-tests
description: How to write tests in this project, where future AI agents rely on tests for what the code does not say. Use when adding or changing behaviour, fixing a bug, or when asked to add or improve tests.
---
# Write tests (project written for agents)

Tests here guard what a future agent could break without noticing. Few and
fast ones, that are read and run, beat many.

1. Look for a test to extend before you write one. A new one fails without
   your change, for the right reason.
2. Test rules and invariants that are not obvious from the code, errors that
   callers act on, and edges where a mistake would go unnoticed. Not every
   error return, not what the compiler or another test covers.
3. Name a test after the rule it proves, e.g.
   `rejects_token_older_than_24h`, never `test2` or `works`.
4. One behaviour per test. Table-driven tests are welcome when each row has
   a name that states its rule.
5. Failure messages print the input, the actual and the expected value.
6. Tests are deterministic and need no network: inject the clock, the
   random source and external services. No sleeps; wait on conditions.
7. For a bug: first a test that reproduces it and is named after the
   symptom, then the fix.
8. Run the tests of the part you changed, then the short check command (top
   of `docs/STATUS.md`). What is slow stays out of it.
