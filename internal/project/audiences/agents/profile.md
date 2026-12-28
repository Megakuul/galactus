---
name: For AI agents
description: Agents will maintain this code. Tests say what matters, types and invariants are explicit, comments state intent, modules are small, and conventions are checked by tools rather than described.
---
The next maintainer is an agent that starts with no memory of this work and
reads only what it searches for. Make the code and its checks say
everything; prose is the fallback.

- **One short command.** The project has a single check command that runs
  formatter, linter, type checker and the fast tests in a minute or two. Keep
  it at the top of `docs/STATUS.md`, with how to run the tests of one part and
  what is slow and only run when needed. A rule that must never break becomes
  a lint rule or a test, not a sentence.
- **Tests specify what is not obvious.** A rule the next agent could break
  without noticing has a test, and so has a bug that was real, named after the
  symptom. Extend a test that is there before you add one; one table says more than ten
  tests. A test name states the rule, e.g.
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
