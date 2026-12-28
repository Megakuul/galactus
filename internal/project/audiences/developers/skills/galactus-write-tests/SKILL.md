---
name: galactus-write-tests
description: How to write tests in this project, where human developers maintain the code and the test suite. Use when adding or changing behaviour, fixing a bug, or when asked to add or improve tests.
---
# Write tests (project written for developers)

Write the tests a team would be glad to keep: few, readable, fast.

1. Test behaviour through the interface callers use, not private details,
   so a refactoring does not break tests.
2. What gets a test:
   - logic with branches or arithmetic: unit tests,
   - each user-visible flow: one integration test,
   - each fixed bug: a regression test that failed before the fix.
3. What does not: getters and setters, generated code, the framework or
   standard library, one-line wrappers.
4. Use the project's existing test framework, helpers and layout. Do not
   introduce a new library for tests without asking.
5. Each test reads as arrange, act, assert, with a name that says what is
   expected ("returns 404 for unknown user"). Avoid clever shared fixtures;
   a little repetition in tests is fine.
6. Failure messages say input, actual and expected.
7. Many fast unit tests, few end-to-end tests. Mock only what is slow or
   external; prefer a real in-memory or temporary instance.
8. Run the tests you wrote and those of the parts your change could break,
   not the whole suite. Heavy ones go to a node: `galactus run -- <command>`.
