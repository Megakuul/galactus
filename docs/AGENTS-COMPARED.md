# What each agent can do in Galactus

Written from `internal/core/features.go`, which the console shows too (Accounts); change it there
and run `go test ./internal/core -run TestAgentFeatures -update`.

Versions and terms read on 2026-12-26: Claude Code 2.1.354, Codex 0.179.0, Antigravity 1.6.2. Sources: `spikes/agent-clis.md` and
`spikes/subscription-usage.md`.

| Feature | Claude | Codex | Antigravity |
|---|---|---|---|
| Sessions: messages, queue, stop, pause, files and pictures, model and effort, jobs, delivery, going on after a restart or a limit | yes | yes | yes |
| Doing a part of another agent's work, checking it, taking a session over | yes | yes | yes |
| Project chat | yes | yes | yes |
| Side questions, with pictures and files | yes | yes | partly (CLI) |
| Text appears while it is written | yes | no (CLI) | yes |
| Commands and sub-agents that go on after the turn | yes | no (CLI) | no (CLI) |
| Opening the session in the agent's own terminal | yes | yes | partly (CLI) |
| Edits wait until the request is understood | yes | yes | yes |
| Skills of the project's audience | yes | yes | yes |
| Each session has its own copy of the account's settings | yes | yes | no (not built yet) |
| Ideas that start by themselves | yes | yes | no (provider) |
| A session that stopped too early is checked and goes on | yes | yes | partly (provider) |
| The next 5-hour window starts by itself | yes | yes | no (provider) |
| Usage is read while a turn runs, so that “Keep free for me” can stop it | yes | yes | partly (provider) |
| A session at a long limit moves to another account by itself | yes | no (provider) | no (provider) |
| The conversation comes along to another account | yes | yes | partly (not built yet) |
| Making pictures | no (CLI) | partly (not built yet) | yes |
| Missing pictures are made later, when the quota is back | yes | yes | partly (provider) |

## The gaps, their reasons, and what does the job instead

- **Side questions, with pictures and files, Antigravity** (CLI): The CLI cannot copy a conversation outside its own terminal. A new conversation reads Galactus's record of the session and answers from that.
- **Text appears while it is written, Codex** (CLI): “codex exec” reports a message when it is finished. Each message, command and edit appears as soon as it is complete.
- **Commands and sub-agents that go on after the turn, Codex** (CLI): The CLI runs one turn and ends, and what it started ends with it. The agent starts long work with “galactus run --detach”, which goes on by itself.
- **Commands and sub-agents that go on after the turn, Antigravity** (CLI): The CLI runs one turn and ends, and what it started ends with it. The agent starts long work with “galactus run --detach”, which goes on by itself.
- **Opening the session in the agent's own terminal, Antigravity** (CLI): A conversation begun there has an ID that the CLI tells nobody. It opens after the first message.
- **Each session has its own copy of the account's settings, Antigravity** (not built yet): Its sessions share the settings folder of their account, so one can change it for the others. Use a Google account for one project only if that matters (project settings, Isolation).
- **Ideas that start by themselves, Antigravity** (provider): Google's terms allow its CLI in scripts, but its developer forum says that requests nobody made are not supported on personal plans and can lock the account. A Claude or Codex account does it, if the project allows one (project settings, “Work that starts by itself”).
- **A session that stopped too early is checked and goes on, Antigravity** (provider): Google's terms allow its CLI in scripts, but its developer forum says that requests nobody made are not supported on personal plans and can lock the account. A Claude or Codex account looks at it and takes it over if something is left, if the project allows one (project settings, “Work that starts by itself”). Otherwise you are asked.
- **The next 5-hour window starts by itself, Antigravity** (provider): Google's terms allow its CLI in scripts, but its developer forum says that requests nobody made are not supported on personal plans and can lock the account. Claude and Codex accounts have it. Here a window starts when you use the account.
- **Usage is read while a turn runs, so that “Keep free for me” can stop it, Antigravity** (provider): Requests nobody made are not supported on Google's personal plans, so it is read when a session starts and when a turn ends.
- **A session at a long limit moves to another account by itself, Codex** (provider): OpenAI's terms forbid getting around rate limits. The session names an account that is free, and you move it with one press.
- **A session at a long limit moves to another account by itself, Antigravity** (provider): Google has suspended accounts that were switched automatically. The session names an account that is free, and you move it with one press.
- **The conversation comes along to another account, Antigravity** (not built yet): Whether the CLI opens a conversation of another account has not been tried; it takes two Google accounts. A new conversation reads Galactus's record of the session.
- **Making pictures, Claude** (CLI): The CLI has no tool for it. Any session has them made by an Antigravity account (“galactus imagine”).
- **Making pictures, Codex** (not built yet): The CLI has a tool for it, but “galactus imagine” does not use it yet. A Codex session makes a picture when you ask it to, or has them made by an Antigravity account.
- **Missing pictures are made later, when the quota is back, Antigravity** (provider): Google's terms allow its CLI in scripts, but its developer forum says that requests nobody made are not supported on personal plans and can lock the account. A Claude or Codex account takes the session over and has them made, if the project allows one. Otherwise you are asked once the quota is back.
