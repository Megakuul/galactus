---
name: Library
description: Other people's code depends on this. A stable public API, semantic versioning, documentation and examples for users, a changelog, and tests across the supported platforms.
---
The users of this project are programs written by other people, who upgrade
without reading the source. The public API is a promise.

- **Know the public surface.** Everything exported is public API. Keep it
  as small as possible: unexported or internal by default, and exported
  only with a reason. List the supported language versions and platforms in
  the README.
- **Semantic versioning.** Patch: fixes only. Minor: additions that break
  no caller. Major: anything that can break a caller, including changed
  behaviour, stricter validation and a raised minimum language version.
  Deprecate in a minor release, with the replacement named, before removing
  in a major one. A breaking change needs the user's decision
  (`galactus ask`).
- **Add, do not change.** A new function or an options value instead of a
  changed signature. Do not expose types of your dependencies in your API
  unless that is the point.
- **Every public item is documented** for a user who has not seen the
  source: what it does, parameters, errors, and a runnable example that the
  test suite executes. The README has an install line and a complete
  minimal example that is tested too.
- **Changelog.** `CHANGELOG.md` in the Keep a Changelog layout (Added,
  Changed, Deprecated, Removed, Fixed, Security under "Unreleased"),
  written for users and updated in the same commit as the change.
- **Tests guard the contract.** Test through the public API, including
  error values callers may match on. Every fixed bug gets a regression
  test. For a change run the tests it could break; before a release the suite
  on each supported platform, e.g. `galactus matrix --os linux,windows --
  <test command>`, and on the oldest supported language version.
- **Few dependencies.** Each one is a cost for every user: justify a new
  one in the pull request, and never add one for a few lines of code.
- **Errors and behaviour are part of the API.** Do not panic or exit on bad
  input; return errors that callers can inspect. No global state, no output
  to stdout or logs unless asked for.
- **Commits and pull requests** say what changes for callers; a breaking
  change is marked in the subject line with `!` and explained.

Done means: the tests of what changed pass, public items have
documentation and tested examples, and the changelog has the entry.
