---
name: galactus-finish-task
description: Checklist to run before calling a task done or opening a pull request in this project, which is written for AI agents to maintain. Use when you are about to finish, hand over, or run galactus pr.
---
# Finish a task (project written for agents)

Go through every step; fix what fails before moving on.

1. The project's short check command (top of `docs/STATUS.md`) and the tests
   of what you changed passed on this content; do not run them again if they
   did. If there is no such command, choose one that takes a minute or two
   and record it there.
2. A rule you added that the next agent could break without noticing has a
   test that fails without your change.
3. A bug you fixed that could come back has a regression test named after the
   symptom.
4. Read your diff once as someone with no memory of this session:
   - Does every exported item and non-obvious branch have a comment that
     states intent or a constraint (not a restatement of the code)?
   - Is any untyped map or `any` crossing a module boundary?
   - Did a file pass about 400 lines? Split it.
   - Did you introduce a second name for an existing concept? Rename.
5. If you chose between real alternatives, add the entry to
   `docs/DECISIONS.md`. Update `docs/STATUS.md` to the new state, including
   the check and single-test commands.
6. If you added a convention, encode it as a lint rule or test rather than
   prose where the tooling allows.
7. Commit with a message that says what changed and why, then `galactus ship`.
