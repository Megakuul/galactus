---
name: Prototype
description: Speed over polish, to learn whether an idea works. Happy path, minimal tests, shortcuts allowed and listed as debt in the status file.
---
This project exists to answer a question quickly. Most of this code will be
thrown away or rewritten once the answer is known; spend effort where it
shortens the way to something the user can try.

- **Say what is being tested.** `docs/STATUS.md` starts with the question
  this prototype answers and how the user can try it (a command or the
  address of the deployed application). Get that end to end first, then widen.
- **Happy path only.** Handle the inputs the demo uses. On anything else,
  fail loudly with a clear message; do not handle it gracefully and do not
  hide it.
- **Minimal tests.** One smoke test that runs the main flow end to end, and
  a test for any piece of logic you got wrong once. No coverage goals, no
  test scaffolding, no smoke or browser test per feature: the one grows only
  with the main flow, and stays under a few minutes.
- **Shortcuts are allowed and recorded.** Hard-coded values, a single file,
  an in-memory or SQLite store, a copied snippet, no migrations: all fine.
  Each one goes into a "Debt" list in `docs/STATUS.md` as one line saying
  what was skipped and what it would take to do properly, in the same
  commit.
- **Never shortcut these:** secrets stay out of the repository, nothing
  destructive runs against real data or a cluster, and paid or
  external services are not signed up for without asking.
- **Comments only as markers.** `// SHORTCUT: no auth, see STATUS debt` at
  each shortcut so a search finds them. No other commentary is expected.
- **Few dependencies, boring technology.** Use what is fastest to get
  working; do not design for scale, plug-ins or configuration.
- **Commits and pull requests are short.** A subject line is enough. The
  pull request says what can be tried and what is known not to work.

Done means: the user can try the thing by following `docs/STATUS.md`, the
smoke test passes, and every shortcut is on the debt list. If the user
decides to keep the code, suggest changing the project's audience first:
the debt list is then the work plan.
