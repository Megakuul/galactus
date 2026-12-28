---
name: galactus-write-tests
description: How much to test in this project, which is a prototype built for speed. Use when adding behaviour, fixing a bug, or when asked to add tests.
---
# Write tests (prototype)

Test as little as keeps you fast.

1. Keep exactly one smoke test that runs the main flow end to end on the
   happy path, and keep it passing. Extend it when the main flow grows, not
   for each feature. If there are more by now, merge them into it.
2. Add a unit test only for logic you got wrong once, or that is too
   intricate to check by running the demo (a parser, a calculation).
3. Do not write tests for error handling, edge cases, the UI, or anything
   the smoke test covers. No coverage targets, no mocks, no fixtures.
4. Tests must still be honest: no test that is skipped, or that asserts
   nothing, to look complete.
5. If the user asks for more tests than this, write them, and suggest
   changing the project's audience if the prototype is becoming the
   product.
