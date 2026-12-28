---
name: galactus-finish-task
description: Checklist to run before calling a task done or opening a pull request in this project, which is written for human developers to maintain. Use when you are about to finish, hand over, or run galactus pr.
---
# Finish a task (project written for developers)

1. Formatter, linter and the tests of what you changed pass. What passed on
   this content already is not run again.
2. Read the diff top to bottom as a reviewer would:
   - Remove comments that restate the code; keep or add those that explain
     a why that is not visible.
   - Remove abstractions with a single caller, unused options, dead code,
     debugging output and commented-out code.
   - Does it look like the surrounding code (naming, layout, error style)?
3. Tests: logic with branches has unit tests, a user-visible flow has one
   integration test, a fixed bug has a regression test. Delete tests that
   only exercise the framework or generated code.
4. Tidy the history: one logical change per commit, no "fix" or "wip"
   commits (squash with `git rebase -i` or `git commit --amend`; the branch
   is yours). Subject at most 50 characters, imperative; the body says why.
5. If the README's run, test or release steps changed, update them and
   follow them once literally.
6. Update `docs/STATUS.md`; add a `docs/DECISIONS.md` entry for a real
   choice.
7. `galactus ship` with a description for people: what changes for the user,
   why, how it was verified, what to look at first. One topic per pull
   request; mention unrelated clean-ups you left out.
