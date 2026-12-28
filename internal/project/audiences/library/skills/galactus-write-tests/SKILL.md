---
name: galactus-write-tests
description: How to write tests in this project, which is a library other people depend on. Use when adding or changing public API, fixing a bug, or when asked to add or improve tests.
---
# Write tests (library)

Tests here guard the contract with callers.

1. Test through the public API only, from outside the package or module
   where the language allows, so the tests see what users see.
2. For every public function: the documented behaviour, each documented
   error (asserted by the value or type callers match on), and edge inputs
   (empty, zero, maximum, invalid encoding).
3. Every documentation example is executed by the test suite.
4. Compatibility tests: when you deprecate something, keep its tests until
   it is removed; serialised formats have golden files that old versions
   wrote.
5. Every fixed bug gets a regression test that failed before the fix.
6. No test depends on network, wall-clock time, locale, file-system case
   or path separators; those differ on users' machines.
7. For a change run the tests it could break. Before a release run all on
   each supported platform and language version, e.g. `galactus matrix --os linux,windows -- <test command>`.
8. Do not weaken or delete an existing test to make a change pass: that is
   a breaking change to discuss with the user. Merging tests that check the
   same is not.
