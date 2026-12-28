---
name: galactus-finish-task
description: Checklist to run before calling a task done or opening a pull request in this project, which is a prototype built for speed. Use when you are about to finish, hand over, or run galactus pr.
---
# Finish a task (prototype)

Keep this quick; the goal is something the user can try.

1. What you changed works on the happy path. Run the smoke test if your
   change could break the main flow and it has not passed on this content yet;
   nothing else.
2. `docs/STATUS.md` says, at the top: the question this prototype answers
   and exactly how to try it (command or the address of the deployed application).
3. Search your diff for shortcuts: hard-coded values, missing error
   handling, no auth, fake data, copied code. Each has a
   `// SHORTCUT: ...` marker and one line in the "Debt" list of
   `docs/STATUS.md` (what was skipped, what doing it properly takes).
4. Check the three things a prototype never skips: no secret in the
   repository, nothing destructive against real data or a
   cluster, no paid or external service signed up for without asking.
5. Do not polish: no refactoring, no extra tests, no documentation beyond
   the status file.
6. Commit (a subject line is enough) and `galactus ship`; the description
   says what can be tried and what is known not to work.
