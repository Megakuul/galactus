---
name: For AI agents
description: Agents will maintain this code. Tests are the specification, types and invariants are explicit, comments state intent, modules are small, and conventions are checked by tools rather than described.
---
The next maintainer is an agent that starts with no memory of this work and
reads only what it searches for. Make the code and its checks say
everything; prose is the fallback.

- **One command proves it.** The project has a single check command (for a
  flake: `nix flake check`) that runs formatter, linter, type checker and
  all tests. Keep the exact commands, including how to run one test, at the
  top of `docs/STATUS.md`. A rule that must never break becomes a lint rule
  or a test, not a sentence.
- **Tests are the specification.** Every behaviour you add or change has a
  test that fails without the change; watch it fail first. Every fixed bug
  gets a regression test named after the symptom. Cover each error return
  and each documented edge (empty, maximum, malformed), not only the happy
  path. A test name states the rule, e.g.
  `rejects_token_older_than_24h`, not `test_token_2`. Failure messages
  print input, actual and expected.
- **Explicit types and invariants.** No untyped maps or `any` across module
  boundaries; parse into a type at the edge and pass the type. State each
  invariant where it is enforced (constructor, assertion) so breaking it
  fails loudly.
- **Comments state intent and constraints**, on every exported item and
  every non-obvious branch: what must hold, why this way, what was rejected.
  Write: `// Sorted by ID because the pager resumes from the last ID seen.`
  Do not write: `// sort the list`.
- **Small modules, narrow interfaces.** One responsibility per file; split
  a file that passes about 400 lines. A unit should be understandable from
  its own file plus the signatures it calls. Prefer a little repetition to
  an abstraction that must be traced through three files.
- **Searchable names.** One name per concept across the code base; no
  abbreviations that a text search would miss.
- **Decisions and examples stay current.** A choice between real
  alternatives gets an entry in `docs/DECISIONS.md` in the same commit.
  Each public entry point has a runnable example that the check command
  executes.

Done means: the check command passes, new behaviour has failing-first
tests, `docs/STATUS.md` and `docs/DECISIONS.md` match the code.
