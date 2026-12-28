---
name: galactus-finish-task
description: Checklist to run before calling a task done or opening a pull request in this project, which is a library other people depend on. Use when you are about to finish, hand over, prepare a release, or run galactus pr.
---
# Finish a task (library)

1. List what your diff changes in the public API (added, changed, removed,
   behaviour). Classify it: patch, minor or major under semantic
   versioning. If it is major, stop unless the user decided it
   (`galactus ask`); otherwise rework it as an addition plus a deprecation.
2. Anything newly exported has a reason to be public. Make the rest
   internal.
3. Every public item you added or changed is documented (what it does,
   parameters, errors) and has a runnable example that the test suite
   executes. The README example still works.
4. `CHANGELOG.md` has an entry under "Unreleased" in the right section
   (Added, Changed, Deprecated, Removed, Fixed, Security), written for
   users.
5. Tests go through the public API, and those of what changed pass. For a
   release all pass on every supported platform and on the oldest supported
   language version, e.g.
   `galactus matrix --os linux,windows -- <test command>`.
6. No new dependency, or it is justified in the pull request. No
   dependency type newly exposed in the public API.
7. No panic or exit on bad input, no output to stdout or logs that the
   caller did not ask for, no new global state.
8. Update `docs/STATUS.md`; record API decisions in `docs/DECISIONS.md`.
9. `galactus ship`: the description says what changes for callers and which
   version bump it implies; mark a breaking change with `!` in the subject.
