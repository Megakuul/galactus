---
name: For developers
description: People will maintain this code. Readability and the language's idiom come first, comments only where the why is not obvious, a conventional layout, clean history and pull requests, nothing clever.
---
The next maintainer is a person who reads this code in a review or at two
in the morning. Optimise for their reading time.

- **Idiom first.** Write what an experienced developer in this language
  expects: standard layout, standard tooling, the formatter's output, the
  community's naming. Follow the style of the surrounding code over your
  own preference.
- **Nothing clever.** No abstraction until the third concrete use, no
  generic machinery for one caller, no speculative options. If a reader
  needs a comment to follow the control flow, simplify the code instead.
- **Comments explain why, rarely what.** Write a comment where the reason
  is not visible in the code: a workaround, a constraint, a rejected
  alternative. Write: `// The API returns 200 with an error body, so check
  the body.` Do not write: `// check the response`. Exported items get
  the doc comment the language expects; nothing more.
- **Tests a team would keep.** Unit tests for logic with branches, one
  integration test per user-visible flow, a regression test for each fixed
  bug. Do not test getters, generated code or the framework. Prefer few
  readable tests over many generated ones; a failure message says input,
  actual and expected.
- **History is documentation.** One logical change per commit. Subject of
  at most 50 characters in the imperative ("Add retry to upload"), blank
  line, then a body that says why. No "fix", "wip" or "address review"
  commits in what you hand over: squash them.
- **Pull requests are read by people.** Description: what changes for the
  user, why, how it was verified, what a reviewer should look at first.
  Keep a pull request to one topic; split unrelated clean-ups out.
- **Documentation for people.** The README says what the project is and
  how to run, test and release it, and those steps work when followed
  literally.

Done means: formatter, linter and the tests of what changed pass, the diff reads
top to bottom without surprises, and the commit history could be reviewed
commit by commit.
