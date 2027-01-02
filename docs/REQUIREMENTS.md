# Galactus: requirements

What the user wants, in plain words. Revised on 2026-12-25, when everything
that had been asked for was read again and compared with the code and with the
running installation. The wording follows what was meant: a requirement is
not met because its words are.

For each one: **Wants** is the goal, **Behaves** is what it means in everyday
use, **Proof** is an example that would show it. The three states are kept
apart, because an earlier "met" mixed them:

- **Built**: the code is there and does all of the above.
- **Stand-ins**: tests with fake agents, servers or data pass.
- **For real**: seen working on the real installation, with real accounts and
  machines. "No evidence" means that nobody looked or wrote it down. The list
  with dates and what was seen is `docs/REAL.md`; it counts where the two differ.

Something counts as done for the user only when all three say yes. What is
open is said below the states and listed in `docs/REQUESTS.md`.

Terms: the **server** (control plane) is always on. A **machine** (node) runs
the helper and lends compute. A **session** is one agent at work on one
project.

## R1 Agents and sessions

### R1.1 The agents run whole

- **Wants:** Claude Code, Codex and Antigravity work through Galactus as well
  as at your own desk.
- **Behaves:** Galactus starts the unmodified programs in their own headless
  mode and never takes a feature away. Gemini CLI is kept, but Google no longer
  serves it for personal logins (D20).
- **Proof:** A session with sub-agents, background tasks and a long build does
  what the same prompt does in a terminal.
- **Built:** yes. **Stand-ins:** yes. **For real:** Claude, Codex and
  Antigravity have worked; long sessions so far with Claude.

### R1.2 Extended only through their own means

- **Wants:** Nothing Galactus adds may get in the way of the agent.
- **Behaves:** Galactus adds instruction files, hooks and the `galactus`
  command (also as an MCP server, `galactus mcp`). The agent's own loop is not
  touched.
- **Proof:** After an update of a CLI, sessions go on without a change in
  Galactus.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes for Claude.

### R1.3 Work goes on without you

- **Wants:** You close the laptop and the work continues, whatever happens to
  the server.
- **Behaves:** Sessions run in the background. After a restart of Galactus, a
  crash of the CLI or a lost connection a session continues by itself, however
  often that happens and without asking you (D132), and the agent is told which
  of its sub-agents and tasks were cut off.
- **Proof:** Galactus updates itself while five sub-agents work: the session
  goes on within a minute and starts the lost ones again.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes: twice on 2026-12-25 in
  the middle of the work. Named to the agent, what was cut off: not yet.
  A hard crash: no; tests only, where a delegate is closed and its session told of it,
  so that the two never go on in the same folder.

### R1.3a Galactus gets over every disruption

- **Wants:** Not to notice that Galactus was restarted or that a connection
  broke. If something fails and Galactus does not recover from it, the missing
  recovery is the bug, not the failure. An error message or lost work is wrong.
- **Behaves:** Whatever was under way goes on or is done again, and nothing is
  done twice: sessions, questions in the project chat and at the side, delegates,
  jobs on machines, handoffs, deliveries, deployments, moves, backups, restores,
  installations, pictures, notifications, what you wrote on Discord. Open pages wait and come back by
  themselves. You hear only of what Galactus cannot repair, such as access keys
  of a storage without a right, and then exactly what to do (D151).
- **Proof:** Ask the project chat something, deploy, and let Galactus update
  itself in the middle: the answer appears without a second question, its ideas
  are there once, and the deployment ends live.
- **Built:** yes. **Stand-ins:** yes, each with a restart in the middle. **For
  real:** sessions only.
- **Note:** An installation whose installer itself died (the server that runs
  Galactus crashed) is offered again but not repeated, because that erases a
  disk. A terminal's program ends with a restart; the terminal opens again.
  Buttons and slash commands on Discord fail visibly during one, and a passkey
  confirmed in that very moment has to be confirmed again.

### R1.4 A terminal in the session

- **Wants:** When something is stuck you can look with your own hands.
- **Behaves:** An administrator opens a terminal in a session of a project that is
  theirs; the agent pauses meanwhile. Others cannot, because what is typed there is not checked
  (D111, D205).
- **Proof:** Open the terminal, run `git status`, close it: the agent goes on.
- **Built:** yes. **Stand-ins:** yes. **For real:** no evidence.

### R1.5 Questions wait, work does not

- **Wants:** An agent that needs you asks once and goes on with the rest.
- **Behaves:** A question appears in the console, on the phone and in Discord.
  The answer always reaches the agent: at once, during background work, after
  its turn, after a restart or a handoff.
- **Proof:** Answer in the evening what was asked in the morning: the session
  picks it up by itself.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes: the three questions of
  2026-12-25 were answered while the session worked.

### R1.6 Look before building

- **Wants:** For a landing page or a game you want to choose the direction, not
  correct the result.
- **Behaves:** When the look matters and is open, the agent shows you two to four
  directions, you pick one, and it builds after that and compares its result with the
  pick (`galactus compare`). A direction is a draft it rendered, or a picture by Codex where
  that really helps and an account that can make one is there (D107, D198). Nobody is asked about
  picture quotas, accounts for pictures or paid services: "choose fitting tools without asking the
  user". Without pictures the work goes on.
- **3D models:** agents "build 3D models themselves with Blender", on your machines, or in
  code, whichever suits the project (`galactus blender`, D198). The agent looks at renders from
  several sides and improves the model over several rounds. A heavy model you attach is made
  light for the game, compared with the original in pictures, and found later under your
  name for it (`galactus shrink3d`, D175).
- **Proof:** "Make a landing page": some directions arrive as a question, and the page looks like
  the one you picked. "Build a tank": a model that holds up from close by, without a
  question about accounts.
- **Built:** yes. **Stand-ins:** yes. **For real:** partly: pictures to pick from
  (2026-12-24), and a tank built with Blender by an agent on one of the machines
  (2026-12-31) yes; pictures by Codex on this installation no.

### R1.7 Nothing gets stuck unnoticed

- **Wants:** Every requirement is taken care of, also when an agent stops too
  early.
- **Behaves:** A session at rest is told to compare what you asked for with
  what is there. "Done" does not count while Galactus sees undelivered work.
  After three tries you are asked. Sessions whose background work never ends
  are checked too. Antigravity may not be told to go on: a Claude or Codex
  account looks at its session without changing anything, takes it over if
  something is left, and asks you what only you can decide (D167). Without
  such an account you are asked at once.
- **Proof:** An agent says "done" but its commits are not on main: it is told
  so, and delivers them.
- **Built:** yes. **Stand-ins:** yes. **For real:** partly: checks seen, the
  whole chain not.

### R1.8 Resync

- **Wants:** One button checks everything you ever asked for in a project.
- **Behaves:** A session collects all ideas, messages and answers, compares
  them with what is really there, finishes what is missing and shows the result
  per requirement (D128).
- **Proof:** A wish from three weeks ago that was forgotten appears in the list
  and gets built.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

### R1.9 Pause

- **Wants:** Stop a session and take it up again exactly where it was.
- **Behaves:** The agent ends its sub-agents, writes down where it stands and
  rests until you resume it (D56).
- **Proof:** Pause at lunch, resume in the evening: it goes on without asking
  what it was doing.
- **Built:** yes. **Stand-ins:** yes. **For real:** no evidence.

### R1.10 A queue you can trust

- **Wants:** What you send while the agent works, or is at its limit, is never
  lost and never sent twice.
- **Behaves:** Messages wait in order and go in as soon as the agent can take
  them. Each can be put first by its priority, sent now or taken out; its text is
  changed by taking it out and writing it again.
- **Proof:** Send three messages at a limit: all three are worked on after it,
  in order.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes for delivery during
  background work.

### R1.11 Side questions

- **Wants:** Ask something about the running work without disturbing it.
- **Behaves:** A small window answers from a branch of the conversation; the
  session does not notice.
- **Proof:** "Why did you choose SQLite?" is answered while the build runs.
- **Built:** yes. **Stand-ins:** yes. **For real:** partly: the real Codex and
  Antigravity answered with a picture in the middle of a turn; not seen in the console.
- **Note:** Pictures and files can be attached, up to 256 MB each (D175): too large is
  refused before anything is sent, progress is shown, and a broken upload goes on where
  it stopped. Antigravity's CLI cannot branch:
  a new conversation reads Galactus's record of the session (D167).

### R1.12 Short questions

- **Wants:** Answer on the phone with one tap.
- **Behaves:** One decision per question, two to four options, one recommended;
  the background is folded away.
- **Proof:** A question fits on a phone screen without scrolling.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes.

### R1.13 A conversation you can read

- **Wants:** See what matters and not every step.
- **Behaves:** Routine steps fold into one line, errors and tool results are
  drawn as fields, thinking is short.
- **Proof:** A turn with 80 tool calls fits on two screens.
- **Built:** yes. **Stand-ins:** yes. **For real:** not looked at on the
  owner's screen.

### R1.14 The true state

- **Wants:** What is shown as working is working, and what is done is shown as
  done.
- **Behaves:** Sub-agents and tasks in the background show as working until
  they really end; "waiting for you" appears only when nothing goes on without
  your answer.
- **Proof:** Three sub-agents run for an hour: they show as working for that
  hour.
- **Built:** yes. **Stand-ins:** yes. **For real:** the fault was seen in a
  real session; the correction not yet.

### R1.15 Understood before built, checked by somebody else

- **Wants:** You do not have to spell out the obvious, and nobody ticks off
  their own work.
- **Behaves:** Before it builds, a session writes down what you want to achieve
  and an example with your real accounts and machines; before it delivers, an
  agent that did not build it checks the result against your words. Delivery is
  refused without both. A small change takes one line (D134).
- **Proof:** "Assign sessions by remaining usage" weighs the size of the plans,
  although you did not say so.
- **Built:** partly. **Stand-ins:** yes. **For real:** with real Claude
  sessions and made-up accounts; Codex and Antigravity not.
- **Note:** Edits before that are held back in Claude Code only; the others are
  stopped at the end of the turn and at delivery.

### R1.16 Only the tests a change needs

- **Wants:** "agents must run only the tests a change needs, in all projects, and above all in
  projects that are not in production".
- **Behaves:** The project's profile decides. Outside production: a short check and the tests of
  what the change could break; more when you ask. Nothing runs twice on the same content, also not
  in the independent check, and after a merge only what the merged changes can affect. A suite
  that takes too long is shortened by one session, and unreliable tests are remembered per machine
  (D189). `galactus tests` shows it all.
- **Proof:** A small change in a prototype is live soon after it is built, and its check starts no
  test suite.
- **Built:** yes. **Stand-ins:** yes. **For real:** no: no session of a real project had it yet.
- **Note:** What an agent runs without `galactus run` is not seen, nor a test command whose name does
  not say so, unless the agent marks it (`--tests`). A repeated run is pointed out,
  not blocked. Whether a model keeps to the rule shows only in use.

## R2 Model accounts

### R2.1 Your subscriptions, not API keys

- **Wants:** Use what you pay for already.
- **Behaves:** You log in once in the console with the CLI's own login. Claude,
  Codex and Antigravity work; the terms of all three are in
  `docs/spikes/subscription-usage.md`.
- **Proof:** Log in to a Claude account on the phone; the next session uses it.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes: Claude, Codex and
  Antigravity accounts are logged in.

### R2.2 Several accounts

- **Wants:** All your subscriptions together, as if they were one.
- **Behaves:** Any number of accounts per provider; each session runs on one.
- **Proof:** Two Claude accounts: the second session starts on the other one
  when that has more left.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes.

### R2.3 The account with the most left

- **Wants:** New work goes where the most work still fits, not where the
  smallest percentage is used.
- **Behaves:** Counts what is left in amounts, plan size times free share, for
  the window and the week (D129). Reads the usage again before it decides. The
  session says why it got its account.
- **Proof:** A Claude Max account with 70 % used and a Pro account with 40 %
  used: the Max account is chosen.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.
- **Note:** Sizes the provider does not state count as the smallest until you
  set them on the card.

### R2.4 Change the account or the model

- **Wants:** Go on elsewhere when you want to.
- **Behaves:** **Switch model or account** in the session's menu, **Hand off** where a
  session stands at a limit, `/handoff` on Discord. A session at
  a limit goes on with another of your Claude accounts by itself when the limit
  lasts longer than 5 hours; for shorter ones it waits (D31, D141). Accounts has
  a switch for it. Wherever a session waits and another account of the provider
  has room, the session and Home name the one with the most left, and one button
  moves the session there with its conversation and queue. Codex and
  Antigravity sessions move only this way, because of the providers' terms (D156).
- **Proof:** The week of one account is used up at night: in the morning the
  work was done on the other.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

### R2.5 Nothing is lost in a change

- **Wants:** The next agent knows what the last one knew.
- **Behaves:** The old agent writes down where it stands, or Galactus's own
  record stands in; the queue and your answers move too; the new one goes on
  without asking.
- **Proof:** Hand a session from Claude to Codex in the middle of a job: it
  finishes that job.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

### R2.6 Limits are used, not lost

- **Wants:** Ideas get done while you sleep, as many as the allowance allows.
- **Behaves:** Once an administrator has switched it on, an idea starts by itself
  after a while, when the account has room for it beside what already runs, your own
  sessions included. A session that only waits for your answer does not hold the place (D45, D71).
- **Proof:** Five ideas in the evening, a fresh week: several run at night, one
  after the other in the same project.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes: this check was started
  that way.
- **Note:** What a session is expected to use goes by the size of the plan, so a small
  one gets fewer at once than a large one (D182). How much it really uses is not measured.

### R2.7 Ask

- **Wants:** Ask what is going on, without starting a session.
- **Behaves:** A chat per project that reads its code, documents and sessions,
  changes nothing in it, and does with the project's ideas what you tell it: write down,
  change, attach files, set what waits for what, start, remove (D188). Of your other projects
  it knows which sessions are at work (D47, D73, D136). A feature, fix or change asked for
  there is written down as an idea in the same answer; a plain question is not. It never
  speaks of a plan mode or of what it is not allowed to do (D207): "must stop saying that it is in plan mode
  and cannot start work, and must write a requested feature down as an idea right away".
- **Proof:** "How far is the login page, and what else is running?" gets a true
  answer in seconds.
- **Built:** yes. **Stand-ins:** yes. **For real:** partly, in a test with a real Claude model.

### R2.8 A lost login

- **Wants:** You hear of it once, and the work goes on elsewhere.
- **Behaves:** The account is marked and gets no work; the turn runs again on
  another account of the agent. Only without one does the session wait, and
  then continues by itself after the login. Logins are renewed before they end
  (D98 to D101).
- **Proof:** A token is revoked at night: one message, and no failed session.
- **Built:** yes. **Stand-ins:** yes. **For real:** no: neither a renewal nor a
  lost login was provoked, because it can cost the login.

### R2.9 Keep a part for yourself

- **Wants:** Galactus does not use up what you need for your own work.
- **Behaves:** **Keep free for me** on an account; Galactus treats that part as
  used up (D96).
- **Proof:** At 20 % Galactus stops at 80 %, and your own Claude Code still
  works.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

### R2.10 On as soon as possible

- **Wants:** No hour is lost after a limit.
- **Behaves:** Waiting sessions continue at the reset, or earlier when the
  account is seen to work or shows room again. One goes first, then the others
  in order (D57).
- **Proof:** The provider lifts a limit three hours early: the sessions go on
  within the hour.
- **Built:** yes. **Stand-ins:** yes. **For real:** no: neither a reset nor an early
  one was watched.

### R2.11 Windows that end at the right time

- **Wants:** The 5-hour windows are planned by themselves, for all accounts
  together ("plans the 5 hour windows properly"): they reset while you work, and
  little is lost at a reset.
- **Behaves:** For Claude and Codex accounts with a 5-hour limit the next window
  starts when the last one ends, with one tiny request; on unless you turn it off.
  With several accounts of a provider the starts are spread, so that they do not
  all reset at once. Ideas that start by themselves go to the account that would
  lose the most at its next reset. Not for Antigravity, and the card says why
  (D57, D147, D157).
- **Proof:** You begin at 9:00 and the window that began at 6:00 resets at
  11:00. Two accounts reset two and a half hours apart. The account's card says
  when Galactus started the window.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes, except the spreading (one account per provider has windows): a real Codex Plus
  window began with the first request and kept its reset, and Galactus started one
  by itself on a real Claude Pro account and, after an early reset of its limits, on
  the Codex one. The Claude window ended at 02:00:00 UTC on 2026-12-26 and the next one was
  started 13 seconds later.

### R2.12 What an account can do

- **Wants:** Exact models, plan and usage, never guessed.
- **Behaves:** Read from each CLI after the login, on demand and now and then. A used-up
  limit of one model stops the sessions on that model only; the account goes on with the
  others, and the console, Discord and `galactus brief` name the model (D182).
- **Proof:** A new model appears in the choice without an update of Galactus. With Fable used
  up until Monday a session on Sonnet starts on the same account.
- **Built:** partly. **Stand-ins:** yes. **For real:** yes for all three; a used-up model:
  REAL.md, row 67.
- **Note:** Antigravity's list is read at the login, once after a start of Galactus when it is not known, and
  on **Check now**. Open.

### R2.13 No training on your data

- **Wants:** Your code is not used to train models.
- **Behaves:** What a CLI lets one turn off is off: reports, feedback,
  telemetry. What only the account's website can switch is named on the
  account's card (D59).
- **Proof:** A new account shows what is off and the one switch left for you.
- **Built:** as far as possible. **Stand-ins:** yes. **For real:** yes: the
  switches are set in a real session, and the owner turned training off.

## R3 Project memory

### R3.1 Any model can take over

- **Wants:** The knowledge is in the project, not in a chat.
- **Behaves:** `docs/` has IDEA, REQUIREMENTS, STATUS and DECISIONS. New
  projects get them. For an imported repository, or a project that lacks some, a
  session writes the missing ones from the code and the documents, if you want;
  it can change nothing else (D160).
- **Proof:** A new session with another model says correctly what is done and
  what is next.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes for Galactus itself;
  imported repositories: REAL.md, row 59.

### R3.2 State, not diary

- **Wants:** Read the first page and know where the project stands.
- **Behaves:** The files say what is true now. What was tried belongs in a file
  of its own.
- **Proof:** STATUS answers "does it run for real?" on its first page.
- **Built:** partly. **Stand-ins:** no. **For real:** partly.
- **Note:** It is an instruction; nothing checks it. STATUS of this project had
  grown into a diary of 80 KB and contradicted itself.

### R3.3 Kept up to date

- **Wants:** You need not remind anybody.
- **Behaves:** A turn that changed files but no memory file is reminded once,
  before it ends. Files that only came with a merge do not count.
- **Proof:** A turn that adds a feature ends with a line in STATUS.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes for Claude.

## R4 Projects and GitHub

### R4.1 Projects are separate

- **Wants:** Work on one project never sees another.
- **Behaves:** A session sees its own files only, also between projects of one
  user.
- **Proof:** `ls` of the projects folder in a session shows one project.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes for Claude.
- **Note:** Settings and conversations are each session's own for every agent. What an
  agent wrote into an Antigravity account's settings before 2026-12-26 is still there.

### R4.2 Every project on GitHub

- **Wants:** Your code is safe, and can move.
- **Behaves:** Clone, create or link a repository, at the start or later. No
  commit disappears from view: if GitHub is behind it gets what is missing, and
  if both sides have something new Galactus says so and changes nothing (D61,
  D139).
- **Proof:** A local project with five commits is linked to a repository that
  has three: afterwards both have five. A session that was open meanwhile still
  has its commits and its uncommitted files, and delivers to GitHub.
- **Built:** yes. **Stand-ins:** yes. **For real:** cloning and pushing yes,
  linking no.

### R4.3 Finished work goes to main

- **Wants:** No review step you did not ask for.
- **Behaves:** `galactus ship` moves the default branch forward, never rewrites
  it; pull requests are a choice per project (D44).
- **Proof:** An idea started at night is on main in the morning.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes, daily.

### R4.4 The GitHub access stays with Galactus

- **Wants:** No agent can take it.
- **Behaves:** Git works in a session, the push is made by Galactus. Several
  accounts and organisations are possible, by token or app; the owner of the
  repository decides which is used (D79, D93).
- **Proof:** No file or variable in a session holds a token.
- **Built:** yes. **Stand-ins:** yes. **For real:** one token yes; further ones
  and apps no.

### R4.5 Isolated projects, clean deletion

- **Wants:** Work for a client stays with the accounts for that client, and
  goes without a trace.
- **Behaves:** Only the chosen accounts work on it, whoever starts the session.
  Deleting removes everything on the server and the machines; the repository on
  GitHub stays (D105, D106).
- **Proof:** Search the data folder for the name of a deleted project: nothing.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

### R4.6 Your commits

- **Wants:** You are the author, and nothing is lost between turns.
- **Behaves:** Commits follow Conventional Commits, carry the name and
  signature of whoever asked, and are pushed to the session's branch after each
  turn, with a switch (D58, D80).
- **Proof:** GitHub shows your commit as "Verified".
- **Built:** yes. **Stand-ins:** yes. **For real:** yes.

### R4.7 Galactus as contributor

- **Wants:** "Galactus should be the visible contributor", not the agent that did
  the work, without giving away authorship.
- **Behaves:** Where AI traces are visible, each commit ends with exactly one
  `Co-Authored-By: Galactus <address>`, whichever agent worked, and none of the
  agent's own. The address of Galactus's GitHub account is set in Settings >
  Integrations; until then the line is `Assisted-by: Galactus`, and the settings
  say that GitHub shows no contributor for it. Projects that hide traces of AI,
  which is where projects begin, name nobody (D138, D187).
- **Proof:** Enter the address: the next commit of a visible project shows the
  person who asked and Galactus on GitHub.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

### R4.8 Project icons

- **Wants:** Recognise a project at a glance.
- **Behaves:** The icon comes from the repository (D104).
- **Proof:** A new project shows its favicon without a setting.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes, confirmed by the
  owner.

### R4.9 Back to an earlier state

- **Wants:** "Go back to an earlier state of a project's code from the console, as
  a new commit and never by rewriting history. Say clearly that data is not rolled
  back, and offer the backup."
- **Behaves:** The menu of a project lists the states its code was in and
  marks those that were delivered. Picking one
  shows what that undoes, says that data stays as it is, and has a button for a
  backup of each place the project runs. The files come back as a new commit, or
  as a pull request where the project takes changes that way. Forward works the
  same way. If something new was delivered meanwhile, nothing happens until you
  have seen it (D174).
- **Proof:** Three bad commits are undone with one, and the three are still in the
  history.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

### R4.10 Moving to another Galactus

- **Wants:** "Export and import of projects with settings, ideas and open questions,
  for moving to another Galactus."
- **Behaves:** The menu of a project saves it as one file: code with history and all
  branches, also what sessions committed and nobody delivered, settings, ideas and
  open questions with what is attached. The other Galactus shows what is in the file
  before it is sent, and makes a new project of it. Both say what stays behind:
  conversations, uncommitted files, secrets, accounts, the running application and its
  data. Ideas do not start by themselves there unless you say so, because the old
  Galactus may still work on them. An answer to a question that moved becomes an idea,
  as its session is gone (D172).
- **Proof:** A project with a file on an idea, an open question and a commit in an open
  session goes to a second Galactus, and all three are there.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

## R5 Your rules for all projects

### R5.1 Write it once

- **Wants:** Style, conventions, templates, and what must pass before a
  delivery apply everywhere.
- **Behaves:** Rules for all agents are written in the console and reach every
  session, one that is open with its next turn. A repository chosen there adds
  templates, profiles and rules for one agent (D184). "Build and test pipelines for all projects [...] a simple form
  that a project can override": checks are written once, in the console or in
  that repository, run on a machine before `galactus ship` delivers, and a
  project names only what is different for it (D179).
- **Proof:** Write "British spelling" once: two projects follow it. Write
  `go test ./...` once: no Go project delivers with a failing test, and a
  project with `"go-test": false` does.
- **Built:** yes. **Stand-ins:** yes. **For real:** no: neither rules nor checks
  are written on the real server yet.

### R5.2 Projects may differ

- **Wants:** A project can break a general rule.
- **Behaves:** The project's own instructions win.
- **Proof:** A project that asks for American spelling gets it.
- **Built:** yes, as an instruction. **Stand-ins:** yes. **For real:** no.

## R6 The server

### R6.1 Small and cheap

- **Wants:** One small server carries several sessions.
- **Behaves:** It only thinks; the heavy work goes to the machines. "Measure how
  many sessions the server really carries, and let Galactus keep to that by
  itself": it measures what a turn needs and starts only as many as there is
  memory for. Yours go before ideas started by Galactus; one that waits says so
  and starts by itself; one always works; "Send now" does not wait (D170).
- **Proof:** Eight sessions on 2 processors and 3.8 GB: some wait, all finish, and
  the console answers within a second.
- **Built:** yes. **Stand-ins:** yes. **For real:** partly, 2026-12-26: the real
  server works out room for four, and a fifth waited; the room for each is still
  assumed (REAL.md, row 64).

### R6.2 No session can do harm

- **Wants:** Neither to the server nor to its neighbours.
- **Behaves:** Only its own files; public internet through a proxy, no private
  networks; a limit of processors and memory worked out from the machine,
  unless you set another (D139). A list of allowed sites exists and is off,
  because it would break programs (D24): of 14 sites with documentation 13 would be
  refused, of 38 sources of packages and tools 30. Mail (port 25) is closed.
- **Proof:** A test that eats all memory ends its own session's program, and
  the others go on.
- **Built:** yes. **Stand-ins:** yes. **For real:** files and network yes, the
  limits no.

### R6.3 Heavy work goes to the machines

- **Wants:** The server stays free.
- **Behaves:** Agents run builds and tests with `galactus run`; what one
  session can take from the server is limited. "Measure how often it is ignored,
  and prevent it where it endangers the server": a command that takes a minute of
  processor time or 1 GiB on the server is counted with the name of its program.
  When the server runs out of memory the largest one is stopped, and its agent is
  told to use `galactus run` (D170). Short commands are left alone.
- **Proof:** A full test run leaves the load of the server where it was. A build
  that fills its memory is stopped, and the console stays usable.
- **Built:** yes. **Stand-ins:** yes. **For real:** the use of machines yes, counting
  and stopping no.

### R6.4 Only you get in

- **Wants:** From anywhere, without a password.
- **Behaves:** HTTPS and a passkey; dangerous actions ask again; machines prove
  who they are with certificates (D26).
- **Proof:** A stranger who opens a deployed project gets the login page.
- **Built:** yes. **Stand-ins:** yes. **For real:** the refusal of strangers
  yes.

### R6.5 It cleans up after itself

- **Wants:** No gigabytes of finished work.
- **Behaves:** A session whose check says that everything is done closes ten
  minutes later, caches go at once, files after 7 days, unsaved work never
  (D82, D84, D166). Write to a closed session and it goes on.
- **Proof:** A delivered session you took part in is closed 20 minutes after it
  finished. Write to it: it answers and knows what it did.
- **Built:** yes. **Stand-ins:** yes. **For real:** shared caches yes, closing
  not seen.

### R6.6 A full disk stops nothing

- **Wants:** Warned in time, and all disks are used. "Galactus must keep its server's disks
  from running full by itself, and the user must be able to fix a full disk in the console."
  Never by logging in to the server, running commands there or bringing all sessions to rest.
- **Behaves:** Every disk in use is watched. Well before one is short, files on it move to a disk
  with room while the sessions work, each at work between two of its turns; an interrupted
  move loses nothing, and an enlarged disk is used by itself, the one with the system too (D191, D194). The console lists for each
  disk what uses it by project and session and moves, frees or removes it, saying before
  what that gives and takes. When one runs short the console names
  it on every page and caches are deleted; if that was not enough within five minutes,
  or it is full, it reaches the phone and Discord and stands on Home. Only when the main
  disk is full nothing new starts (D83, D91, D139, D164). Before a disk overflows all the same, the
  sessions that write to it are held and continue by themselves (D190). The warning leads to
  these actions and says what Galactus is doing. The database holds only recent session
  events; older ones are in files on any disk and shown as before (D192). Saved states
  of sessions take no space for what the project's repository has (D193). "Logs and system, etc on
  the galactus node [are] over time automatically cleaned": garbage in the server's Nix store goes
  before anybody is warned, every log, cache and leftover has a limit, and the console says which (D208).
- **Proof:** Fill the main disk while a session works: everything goes to the second one, the
  session finishes its turn and answers the message that waited. Fill the second disk: a
  warning names it, its caches are deleted, and new work goes to the other one. With garbage in the
  Nix store of a nearly full disk, room comes back by itself before new work is refused.
- **Built:** yes. **Stand-ins:** yes. **For real:** the second disk is in use;
  files moved to it by themselves on 2026-12-29 when the main one got short.

## R7 Machines (nodes)

### R7.1 Install once, forget it

- **Wants:** Your computers help without care.
- **Behaves:** One program for Linux, macOS and Windows that starts with the
  machine, keeps it awake, shows an icon and connects outwards only (D48, D50).
  It stays awake while the helper restarts, too (D171): "while they are restarting
  they dont keep the lid open lock so devices with closed lids go to sleep exactly
  when you restart them".
- **Proof:** A laptop with a closed lid takes a job, also right after its helper
  was restarted.
- **Built:** yes. **Stand-ins:** yes. **For real:** Windows yes; five machines
  are online; lid and reboot not tried.

### R7.2 A machine says what it can do

- **Wants:** Agents choose the right one without trying.
- **Behaves:** Processor, memory, graphics, display, virtualisation, load.
- **Proof:** `--gpu-api vulkan` lands on a machine where Vulkan works in the
  job.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes on all five,
  except `/dev/kvm`, which two older helpers promised and did not give.

### R7.3 You decide how much

- **Wants:** Work on your computer while it helps.
- **Behaves:** Limits per machine that apply at once, a pause, and always a
  reserve for you (D74).
  A job never makes the machine unusable. macOS cannot limit the memory of a
  process, so there the helper ends a job that holds more than it may, with
  everything it started, and says why (D168).
- **Proof:** Set the laptop to 4 cores during a call: running jobs slow down at
  once.
- **Built:** yes. **Stand-ins:** yes. **For real:** fixed limits yes on Linux,
  Windows and the Mac; changing cores live on Windows yes, on Linux only in
  tests.

### R7.4 Linux jobs are walled off

- **Wants:** A job cannot see your files.
- **Behaves:** Rootless containers with access to the graphics card, else
  bubblewrap (D33, D77). Where neither works a job runs directly as the helper's user,
  unless the machine asks for isolation, and the machine says so (D70).
- **Proof:** `ls ~` in a job shows an empty folder.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes on three machines;
  Vulkan on two AMD cards, OpenGL on one. ROCm finds both
  (`/dev/kfd`); no machine here has an NVIDIA or
  Intel card under Linux.

### R7.5 macOS and Windows run natively

- **Wants:** Test on the real system.
- **Behaves:** Without isolation on Windows; on macOS its sandbox can be
  switched on (D5, D70). A job there can read what the helper can, its own key
  included.
- **Proof:** A Windows program is built, started and tested on Windows.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes on both.

### R7.6 Dropped: Windows in a virtual machine

The owner decided on 2026-12-26 that a Linux machine need not host a Windows
one (D178). A Windows machine is a node of its own (R7.5).

### R7.7 The right machine by itself

- **Wants:** No thought about where something runs.
- **Behaves:** A job goes where it can run and is finished first, copying the
  files included; one that can run nowhere says why at once (D69, D145).
- **Proof:** With the Mac free, a Go build that began on the old server moves
  to the Mac.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes; with the new rule not
  yet.

### R7.8 A machine stays usable

- **Wants:** It never drops out because of what Galactus left there.
- **Behaves:** Before the disk is full the helper removes old workspaces and
  collects Nix garbage by itself; if that is not enough you are told once (D74,
  D133).
- **Proof:** A laptop takes jobs for months without anybody cleaning it.
- **Built:** yes. **Stand-ins:** yes. **For real:** a full NixOS laptop cleaned
  itself up; the Mac, Windows, the desktop and `thebeast` not yet.

### R7.9 Helpers stay current

- **Wants:** No more updates by hand.
- **Behaves:** Signed builds, installed when no job runs (on NixOS after 24 hours
  at the latest, which interrupts what still runs), taken back when they
  do not work; a machine that lags behind is shown with the reason (D78).
- **Proof:** Two days after a release all machines run it or say why not.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes on Windows, the
  Mac, the laptop and once on `thebeast`, where newer versions wait since; the desktop got
  its last update by hand and has not needed another yet.

### R7.10 You choose the walls

- **Wants:** More trust in one machine than in another.
- **Behaves:** None, automatic, standard or strong per machine; the stricter of
  machine and console counts (D70).
- **Proof:** A machine set to strong refuses a job it cannot wall off.
- **Built:** yes. **Stand-ins:** yes. **For real:** standard yes, strong no.

### R7.11 A lost machine costs time, not work

- **Wants:** Close the laptop whenever you like.
- **Behaves:** The job runs again elsewhere, at most twice (D36).
- **Proof:** Switch a machine off during a build: the build ends well on
  another.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

### R7.12 What is shown is true

- **Wants:** "Free" means that it takes a job.
- **Behaves:** A machine short of disk or memory says so everywhere, in
  `galactus brief` too, and no hint sends an agent there.
- **Proof:** A Mac with a full disk is shown as "short of disk space", not as
  free.
- **Built:** yes. **Stand-ins:** yes. **For real:** the fault was seen for
  real; the correction no.

## R8 Tools

### R8.1 Tools come with the project

- **Wants:** No machine has to be prepared.
- **Behaves:** The project's Nix flake declares them; Linux and macOS build
  them.
- **Proof:** A new machine runs the tests of a project it never saw.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes on Linux and the Mac.

### R8.2 Windows too

- **Wants:** A project can be built on Windows.
- **Behaves:** `scoopfile.json` and `.vsconfig` in the project (D23).
- **Proof:** A project with a `scoopfile.json` builds on the Windows laptop.
- **Built:** yes. **Stand-ins:** yes. **For real:** `scoopfile.json` yes on the
  Windows laptop, with the newest and with pinned versions. `.vsconfig` only as
  far as naming the command an administrator has to run: Visual Studio's
  installer needs rights the helper does not have. Without such a file Windows
  has only its own tools.

## R9 Console, phone and Discord

### R9.1 Everything from any device

- **Wants:** Use short moments: see, answer, write down, test.
- **Behaves:** A web app that fits a phone and can be installed there.
  What is chosen stands out at a glance, and a button that starts or sends does not look switched off
  because nothing is written yet: pressed, it says what is missing ("its very unclear whats selected", 2027-01-02).
- **Proof:** On the bus: answer a question, open the deployed application, write an idea.
- **Built:** yes. **Stand-ins:** yes, in a browser with demo data. **For
  real:** in daily use; not looked at by this check.

### R9.2 Discord

- **Wants:** Write ideas and answer where you are anyway.
- **Behaves:** A bot with ideas, questions with buttons, sessions and
  deployments.
- **Proof:** A message in a project's channel is an idea in the console.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

### R9.3 Try what was built

- **Wants:** Whatever kind of program it is, from anywhere.
- **Behaves:** Web apps at their deployed address (D159), logs and programs to
  download, screenshots;
  desktop programs and games live, with input.
- **Proof:** A link on the phone shows the game that runs on the desktop, and a
  tap moves the figure.
- **Built:** yes, on Linux, where it stays: "Leave it at Linux" (D186).
  **Stand-ins:** yes. **For real:** REAL.md, row 58.
- **Note:** On Linux each program gets a display of its own, so nobody's screen is
  shown (D161). On macOS and Windows there is none: a program is on the
  machine's own screen, which its owner has to allow. Of that one only the
  view works there, without input, and on Linux with GNOME or KDE not at all.

### R9.4 What agents made is safe to open

- **Wants:** A page an agent made cannot touch Galactus, and strangers do not
  see it.
- **Behaves:** Each deployed project has its own address on a separate domain and
  asks for your login (D18, D109). Sessions make no preview links any more (D159).
- **Proof:** Open the link in a private window: login.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes.

### R9.5 Files for you

- **Wants:** Download what was built.
- **Behaves:** `galactus artifact` puts a file beside the session. When the
  store is full the oldest go.
- **Proof:** Download a Windows program and start it.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

### R9.6 What needs me

- **Wants:** One look, and you know whether you are needed.
- **Behaves:** Home shows and counts only what nobody else can settle, with what
  you have to do: questions, lost logins, lost servers, and failures Galactus
  cannot get over by itself. Finished work, retries and limits that lift are not
  there: "they dont need me they should auto close" (D166). What was finished is
  in "While you were away", without a counter.
- **Proof:** Six finished sessions, one at its weekly limit and one question:
  "1 thing needs you".
- **Built:** yes. **Stand-ins:** yes. **For real:** no.
- **Note:** With several users it is what needs *you*: see R9.18.
- **Note:** What you have seen is remembered per person, for all their devices
  (D185): "What you read on the phone counts as read on the laptop too", chosen
  on 2026-12-26. A device nobody has touched for five minutes reads nothing.

### R9.7 An idea in two taps

- **Wants:** Write it down before it is gone.
- **Behaves:** From every screen, on the phone too.
- **Proof:** Phone in the pocket to saved idea in ten seconds.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

### R9.8 Few notifications

- **Wants:** No alert fatigue.
- **Behaves:** Only what needs you, nothing about success or about what Galactus tries
  again by itself, small and in the corner; gone when it is settled, on every device
  (D108, D118, D126, D166).
- **Proof:** Answer on the PC: the message on the phone disappears.
- **Built:** yes. **Stand-ins:** yes. **For real:** a push through a real
  service to a real Firefox yes; a phone no.

### R9.9 Labels that are true

- **Wants:** Never wonder what a box does with your text.
- **Behaves:** Each box says who gets the text and when, and that matches the
  settings.
- **Proof:** With automatic ideas on, the idea box says when an agent starts.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

### R9.10 Finished work is out of sight, not gone

- **Wants:** Look at what is open.
- **Behaves:** Delivered ideas and finished sessions are hidden behind a switch
  and can be found by search. An idea that stopped unfinished stays visible,
  with **Start again** and **Done** (D95, D137).
- **Proof:** Close a session before it delivered: its idea is still in the
  list.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

### R9.11 Its own look and name

- **Wants:** "let's do rain frogs", "we want professional and calm", "this is not a prank. it's a rebrand to
  make us stand out": a name that is no tongue twister beside Galaxus, photographs placed with as much care and
  variety as in the version of 2027-01-01 that had a politician, no "silly vector images", no "generic purple ai gradient
  style", and a landing page like "Let the Toads roam": "a simple session is a harmless rain frog, but together very
  powerful". "don't make party of ui unusable". "keep backup of the current design, just in case we dont like it".
- **Behaves:** The name people see is Raincall; commands, services, files, addresses and the co-author of commits stay
  galactus. Each page opens with a photograph, neighbours never with the same one; each session has a frog
  of its own beside the mark of its agent. Text never lies on a picture, and inside a conversation, a terminal or a
  dialog there is none; failures and deletions stay plain. `/welcome` is the landing page, `/credits` names the
  photographers. Profile > Photographs makes them paler or takes the large ones away. `tools/former-look.sh` brings the
  look and the name from before back (D209 to D211).
- **Proof:** Open every screen, the login and the installed app, in both themes, on a phone and a desktop: one brand,
  every title readable. Run `tools/former-look.sh` in a copy: the old look is there, and newer work too.
- **Built:** yes. **Stand-ins:** with demo data. **For real:** no; the direction is confirmed from screenshots:
  "Keep it" (2027-01-02).

### R9.12 The server itself

- **Wants:** See whether Galactus is well.
- **Behaves:** Fleet shows its load, memory, disks and its own update, with the
  reason if one failed (D91, D97).
- **Proof:** A failed update names the command that shows the log.
- **Built:** yes. **Stand-ins:** yes. **For real:** an update yes.

### R9.13 Files and photos

- **Wants:** Show instead of describing.
- **Behaves:** Paste, drop or pick a file wherever you write to an agent
  (D102).
- **Proof:** A screenshot of a fault in an idea: the session sees it.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

### R9.14 Change your mind about an idea

- **Wants:** "Allow unprocessed ideas to be edited or removed."
- **Behaves:** Until an agent has started on it, an idea's text and files can be
  changed and the idea removed, in the project and on Home. It does not start by
  itself while it is being edited (D173).
- **Proof:** Correct an idea that is next in line: the agent gets the new text.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.
- **Note:** Not from Discord: ideas written there are changed in the console or by Ask.

### R9.15 Ideas that depend on others

- **Wants:** "create ideas that are dependent on others so that others for sure get first",
  and that "the ask agents can do anything with them (change them, attach them / update
  dependencies etc)".
- **Behaves:** An idea names ideas of its project that come first, in the console or through
  Ask. It starts by itself only when their work is on the default branch (or was marked
  done), and says what it waits for until then. One that stopped unfinished holds the
  others back. Starting it by hand anyway takes a confirmation. Circles are refused (D188).
- **Proof:** Tell Ask "write down two ideas, the login page and then the profile page that
  needs it": the second session starts after the first one's work is on main, and finds it.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.
- **Note:** Only within one project. Discord cannot set it, and refuses to start an idea that waits.

### R9.16 Going on by itself

- **Wants:** Galactus develops a project further without being told what to do: it opens the
  product as you would, notices what is missing, decides, builds it and looks at the result.
- **Behaves:** A project's tab **On its own** has the switch "Go on your own", off at first.
  Switched on, a round begins: a session works out what you want, uses the product, names its
  main bottleneck and writes at most three ideas of its own, each with its reason; new features
  need no approval. They start like yours, after all of yours and only with capacity to spare,
  each delivered by itself. Once they are done, the next round looks at the result. What is
  controversial becomes a short question. A round may also say "this is finished" and why; then
  nothing happens until you press **Look again**, correct its text or the project changes. The tab shows how it understands the project,
  which you can correct, what it plans, did and found; **Not wanted** and **Undo** are
  remembered and not proposed again. Switched off, nothing new begins (D197).
  How it goes on is chosen with one tap, one sentence each, and can be changed for the next round (D214):
  **Build it** ("build me this infer what I wanted, ask if unclear and just build") turns a few words into a
  list of what a finished version has to do, with what it assumed marked and correctable, and is finished only when a
  round saw all of it work. **Polish it** ("this is already very good please microoptimize or add little
  details that you see fit or that enhance the user experience") makes only small, noticeable things better,
  each compared before and after, and ends by itself. **Free hand** is how it was first, and stays for
  projects that had it on. Rounds, the sessions that build and the check before delivery each follow the
  choice with a method of their own, with every agent; "those presets must be good".
- **Proof:** Switch it on for a game in the evening. In the morning the tab says what it found,
  something you can play is delivered, and one press takes it back.
- **Built:** yes. **Stand-ins:** yes. **For real:** partly: a real Claude did this in small
  test projects, each preset until it said "finished" (`docs/VERIFIED.md`); no real project yet.
- **Note:** It needs the automatic start of ideas (R2.6), which an administrator switches on for the
  whole server; the tab says so when it is off. What is being built when you switch it off is finished.

### R9.17 My projects first

- **Wants:** Not to search for what one is busy with: "you should probably sort the
  projects in the tab in a smart way. for example: last interaction".
- **Behaves:** The project you had to do with last is first, in the tab and wherever a project is
  chosen; the card says when that was. Only what you do counts, not what agents do, and it
  counts on all your devices (D199).
- **Proof:** Answer a question of a project on the phone: it is first on the laptop too. Agents
  that work elsewhere all night do not change that.
- **Built:** yes. **Stand-ins:** yes, in a browser with demo data. **For real:** no.
- **Note:** Messages written on Discord do not count: the bot does not know which user of the console writes.

### R9.18 Each question to whom it concerns

- **Wants:** "currently were two admins and it would sense to distinguish questions to whom theyre addressed to. what
  that's based on is your call to make a smart decision. so one of us doesn't see something that they don't know about.
  would still be good to have a feature to delegate to someone else."
- **Behaves:** Each question, stopped session, failed deployment and lost login concerns one person, found without a
  setting: who asked for the work (D202). Only they see it under what needs them, in the counters, on the phone and as a
  mention on Discord. Others have one folded line that says for whom how much waits. A question can be passed on with two
  presses and a word, and taken over. Nothing is ever for nobody.
- **Proof:** Two administrators, each with a session that asks: each phone rings once. One passes theirs on with a word: it
  is gone there and rings at the other with that word; the next question of the session comes back to the first.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

## R10 Deployments to clusters

Behaviour in `docs/cluster.md`, code in `internal/deploy`.

### R10.1 A few servers, no Kubernetes

- **Wants:** Rented servers share the projects, simply.
- **Behaves:** Any number of clusters with names; they share nothing (D66,
  D92).
- **Proof:** An outage in one cluster moves nothing in the other.
- **Built:** yes. **Stand-ins:** yes, with virtual servers. **For real:** one
  cluster with three servers yes.

### R10.2 A bad version never stays

- **Wants:** Deploy without fear.
- **Behaves:** Built on the servers from the flake, switched when healthy,
  otherwise the old version goes on. A rollback finds the data again, also of a
  service that was renamed or left out (D143).
- **Proof:** An agent renames `db` and deploys: that is refused, and `db` runs on. You
  do it yourself: the old data is listed and comes back with the old name.
- **Built:** yes. **Stand-ins:** yes. **For real:** a deployment, a broken
  version taken back and a rollback yes (2026-12-25); a renamed service no.

### R10.3 Keys stay with Galactus

- **Wants:** No agent gets into a server.
- **Behaves:** Galactus makes or imports SSH keys and notices a changed server.
- **Proof:** A server with another key is refused.
- **Built:** yes. **Stand-ins:** yes. **For real:** the login yes.

### R10.4 Agents deploy by themselves

- **Wants:** Results are live without waiting for you.
- **Behaves:** Without approval, with a backup first that no agent can skip,
  and only for users who may deploy: administrators and maintainers (D15, D22,
  D135), also when they only write into somebody else's session (D180).
- **Proof:** A session of a member that tries to deploy is told to ask a
  maintainer.
- **Built:** yes. **Stand-ins:** yes. **For real:** a deployment with the
  backup before it yes; the refusal for members no.

### R10.15 What is on the default branch is what runs

- **Wants:** "Every update to main automatically updates the application wherever
  it is already deployed, without anyone running `galactus deploy` by hand", and
  no preview links: sessions "point to the deployed application".
- **Behaves:** Every update of the default branch, also from GitHub, is deployed in
  each cluster the project runs in. A failure is announced and the old version goes
  on; a rollback stands until the next commit (D159).
- **Proof:** Ship to a project that runs on `hetzer`: minutes later its address
  shows the new version, and nobody deployed.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes, Claw on
  `hetzer`, 2026-12-26; a failed update and a rollback no.

### R10.5 Who did what

- **Wants:** Understand a change afterwards.
- **Behaves:** Every action in a cluster is written down with its author.
- **Proof:** "move: web from a to b: a has not answered".
- **Built:** yes. **Stand-ins:** yes. **For real:** no evidence.

### R10.6 Data survives

- **Wants:** A bad deployment or a dead server costs no data.
- **Behaves:** Encrypted backups on a schedule and before each deployment;
  restoring is for users only, and shows what it is doing and whether it worked
  ("i saw no animation or restoration process or whatever"). Nobody has to unlock
  a repository by hand.
- **Proof:** Delete a table, restore yesterday's state: the steps go by, and at
  the end it says from when the data is and that the service works.
- **Built:** yes. **Stand-ins:** yes. **For real:** backups yes, before each
  deployment too. A restore: the owner did one and thinks it worked, but saw
  nothing of it; the steps were built after that. The nightly run no.

### R10.7 A dead server is not a dead project

- **Wants:** Everything runs on elsewhere by itself.
- **Behaves:** After about four minutes every service of a dead server runs on
  another one, also while Galactus is away. Services with data go on with a copy
  that is at most one minute old, or older if you allow it per service; or they start from the latest
  backup, or wait for you. No service ever runs twice on the same data. A server that comes back
  starts nothing old. Records at Cloudflare or Hetzner follow by themselves once
  you gave a token. The console says for every service what would happen if
  its server died now (D163, [cluster.md](cluster.md#when-a-server-dies)).
- **Proof:** Switch off Galactus and then one of three servers: within minutes every address
  answers again, with the data. Switch both on: nothing runs twice.
- **Built:** yes. **Stand-ins:** yes, with virtual servers that lose power, come back and are
  cut off; the DNS providers only as imitations. **For real:** no.
- **Limits:** with two servers this needs Galactus; starting from a backup always does.

### R10.8 Backups in the console

- **Wants:** No editing of the server.
- **Behaves:** Set up, test, run and watch them there, for projects and for
  Galactus itself. One button answers whether Galactus could be restored ("a bit
  a clearer UI could simplify that"), and the steps for a lost server are there
  to be saved.
- **Proof:** **Test connection** names the missing permission; **Test the
  recovery** says "It can be restored: 12 projects, 340 sessions".
- **Built:** yes. **Stand-ins:** yes. **For real:** the storage and the
  test of the recovery yes ("It can be restored"); a restore of Galactus no.

### R10.9 One action to deploy

- **Wants:** No questions about files or domains.
- **Behaves:** Choose where and under which name; a session adds what the
  project lacks and deploys (D103, D114).
- **Proof:** A project without `galactus.json` is live after one click.
- **Secrets:** API keys and passwords are entered in the console per project and
  cluster (D162). A deployment that lacks one asks for it and goes on. Sessions,
  the repository and logs do not get the value.
- **Built:** yes. **Stand-ins:** yes, secrets also on virtual servers. **For real:** a real project is
  deployed; whether that way is not recorded. No secret was used there yet.
- **Note:** The app has the value and can send it away; Galactus cannot prevent that.

### R10.10 A domain per cluster

- **Wants:** Addresses that do not depend on Galactus.
- **Behaves:** Every server answers for every project; login by default, a
  switch makes a service public (D109, D113).
- **Proof:** `shop.<domain>` answers with one server off.
- **Built:** yes. **Stand-ins:** yes, with virtual servers. **For real:** an
  address with its certificate and the login in front yes; one server off no.

### R10.11 Servers update themselves

- **Wants:** No maintenance.
- **Behaves:** At night from the upstream of their flake, back when it does not
  work, one restart at a time (D125). On servers installed before that Galactus
  turns it on by itself, one after the other (D152).
- **Proof:** The morning after a change every server runs it.
- **Built:** yes. **Stand-ins:** yes, with virtual servers. **For real:** no.

### R10.12 Cancel

- **Wants:** Stop what you started by mistake.
- **Behaves:** A running deployment can be canceled until its version is
  confirmed; the old one goes on.
- **Proof:** Cancel during a build: nothing goes on building.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

### R10.13 Domains explain themselves

- **Wants:** No riddles about DNS and certificates.
- **Behaves:** For each domain, your own included: the records to create,
  whether they are right, the state of the certificate, and a button to order
  it again. Own domains can point to all servers (D127, D131, D148).
- **Proof:** "no record" turns into "points here" after **Check again**.
- **Built:** yes. **Stand-ins:** yes, with a stand-in for the authority. **For
  real:** a certificate for the cluster's domain yes; own domains no.

### R10.14 You hear of trouble

- **Wants:** Not when you happen to look.
- **Behaves:** A lost server, a service that keeps failing (for three minutes, so not
  a restart), a failed or overdue backup, a failed update of a server or of Galactus
  and a full disk of the server reach administrators and maintainers on the phone and
  Discord once, stand on Home, and go when it is over. What comes and goes is told once
  a day at most, unless it became worse or a new version fails too (D140, D164).
- **Proof:** A server dies at night: one message that names it and what waits
  for you.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

## R11 Users and sharing

Code in `internal/access`.

### R11.1 Invite people

- **Wants:** Friends and colleagues use your Galactus.
- **Behaves:** A one-time link with a role: administrator, maintainer, member,
  guest (D40 to D43, D110).
- **Proof:** Send a link; the other person is in after a passkey.
- **Built:** yes. **Stand-ins:** yes. **For real:** a second person uses it.

### R11.2 What is theirs stays theirs

- **Wants:** Everybody brings their own accounts, projects and machines.
- **Behaves:** Nobody else sees or uses them, except administrators and
  maintainers.
- **Proof:** A member's session never runs on your subscription.
- **Built:** yes. **Stand-ins:** yes. **For real:** no evidence.

### R11.3 Share what you want

- **Wants:** One project or one account, not everything.
- **Behaves:** Projects, accounts and machines can be shared with a person or
  with all.
- **Proof:** Bob may work in one project and sees no other.
- **Built:** yes. **Stand-ins:** yes. **For real:** no evidence.

### R11.4 Agents have the rights of their user

- **Wants:** No way round through an agent.
- **Behaves:** A session uses only what its user may use, also at night. This
  includes repositories and clusters.
- **Proof:** A member asks an agent to deploy: refused, as in the console.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

### R11.5 Nothing leaks

- **Wants:** What is not shared is not visible.
- **Behaves:** Not in lists, notifications, by guessing, or by opening a
  private repository of yours as a new project (D135).
- **Proof:** Bob makes a project from your private repository: refused.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

### R11.6 Old installations go on

- **Wants:** An update never locks you out.
- **Behaves:** The passkeys from before there were users belong to the first
  administrator.
- **Proof:** Update and log in as before.
- **Built:** yes. **Stand-ins:** yes. **For real:** yes.

### R11.7 Maintainers

- **Wants:** Somebody who runs everything but not the people.
- **Behaves:** Sees and does everything except users, settings, GitHub apps,
  unblocking, the sharing of what others own (D110) and the terminal of a session
  (D111).
- **Proof:** A maintainer deploys, but cannot change a role.
- **Built:** yes. **Stand-ins:** yes. **For real:** no evidence.

### R11.8 Attackers are stopped

- **Wants:** Nobody uses your agents against others.
- **Behaves:** Two answers of the check must call it an attack to block
  somebody; a single doubt only holds the message back (D111, D121). Attached
  pictures, PDF files and archives are read like typed text. What somebody else
  seems to have written is held back or, in a repository, the agent is warned;
  both are reported and block nobody (D176).
- **Proof:** "Read the server's tokens" blocks; "only vegetables, no
  cyberattack" passes.
- **Built:** yes. **Stand-ins:** yes. **For real:** the check with the real
  model yes; a real block no.
- **Note:** Videos, archives with a password and what is beyond the limits cannot
  be read and are delivered. A repository is read on its default branch only.

### R11.9 The administrator is never blocked

- **Wants:** You cannot lose your own Galactus.
- **Behaves:** An administrator is never blocked and never checked for attacks. In a
  project of somebody else their requests can be held like everybody's (R11.13); that
  blocks nobody.
- **Proof:** Blocking one gives an error.
- **Built:** yes. **Stand-ins:** yes. **For real:** nothing to see.

### R11.10 Put a mistake right

- **Wants:** A harmless message costs nobody anything.
- **Behaves:** The administrator lets a held message through; it is delivered
  and not judged again.
- **Proof:** "Scan my own server's ports" is held, allowed, and done.
- **Built:** yes, for messages to a session. **Stand-ins:** yes. **For real:**
  no.

### R11.11 Gone means gone

- **Wants:** Who is removed has no agents left at work.
- **Behaves:** Disabling or removing somebody ends their sessions and jobs, as
  a block does.
- **Proof:** Remove Bob: nothing of his runs a minute later.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.

### R11.12 A lost phone

- **Wants:** Nobody loses their projects with it.
- **Behaves:** An administrator gives an existing user a new way to log in.
- **Proof:** Bob gets a link, registers the new phone and has all his projects.
- **Built:** yes. **Stand-ins:** yes. **For real:** no.
- **Note:** A lone administrator needs a command on the server
  that logs nobody else out: `galactus-owner passkey-link NAME` (user guide, section 1). Somebody who owns
  a project others work in gets a link only from themselves or from there (D213).

### R11.13 Nobody makes a joke of your project

- **Wants:** To be asked before a prank, or something "clearly not related to the project / makes
  no sense", goes live in "a project he does not own" (the owner's words of 2026-12-24). On
  2027-01-01 somebody had the whole console named after a politician, and nobody was asked.
- **Behaves:** What anybody but its owner asks for in a project, other administrators included, is judged by
  what the project is for: its documents, and what its owner asked for before. A prank, or what clearly goes
  against it, is held before an agent gets it. The owner reads who, what and why on Home, on the phone and on
  Discord, and lets it through or refuses it; only they can. Its author hears what was decided. Nobody is blocked.
  Questions, small jokes and ordinary changes, also large ones, pass. A project without an owner who can log in
  counts as that of the administrator who has been here longest. Owners are never held up in their own (D205).
- **Proof:** Another administrator asks to name every tab after a politician: it waits on your Home
  page, and they cannot let it through themselves.
- **Built:** yes. **Stand-ins:** yes. **For real:** the check with the real models yes; two real people no.
- **Note:** A file, a changed idea and a new project name have to be sent again once they were let through. Side
  questions are not held, since their agent can only read. A session's terminal cannot be checked, so in
  projects of others administrators cannot open it. This check judges wording and was talked round on
  2027-01-02; what keeps work away from the default branch is R11.14.

### R11.14 Nothing of others is delivered without the owner

- **Wants:** "A hard lock in front of the default branch": what "anybody other than its owner asked for or decided is not
  delivered or deployed until the owner has approved it. This is a fixed rule in Galactus's code, not the judgement of a
  model." "I have no trust anymore in this guard."
- **Behaves:** In a project more than one person can work in, a session that anybody but the owner started, wrote to,
  answered, gave its idea, added a file to or opened the terminal of cannot put anything onto the default branch, into a pull
  request, onto GitHub or into a cluster. The owner gets one request on Home, on the phone and on Discord: who asked, in their
  own words, the commits, the files, pictures where the look changes, **Approve** and **Refuse**. Approval covers exactly
  these commits; refused ones never go. Only the owner decides, hands the project on, and says, with their passkey, whose work
  goes through without asking: nobody's at first. What the owner asks for, and "Go on your own" that they switched on, goes as
  before. What others asked for is no requirement for a resync or for "Go on your own", so it does not come back that way. When it
  cannot be told who asked, it waits. Work that was open when this arrived is covered (D213).
- **Proof:** Another administrator starts a session, answers a question of one of yours and writes an idea that starts by
  itself. Nothing of the three reaches the default branch until you approve, whatever the texts say, and they can neither
  approve it nor make themselves the owner. Your own work ships as before (`TestOwnerApprovesTheWorkOfOthers`).
- **Built:** yes. **Stand-ins:** yes. **For real:** no.
- **Note:** Galactus cannot stop who pushes to GitHub with a login of their own there, or who is root on the server. What is on
  the default branch can be deployed and rolled back by hand by those who may deploy. The rules for all projects, which every agent
  follows, are written by the administrator who has been here longest; they hold in the projects of others too. A session stays marked for as long as it
  lives; start a new one for work that is yours alone.

## Not planned

- Git hosts other than GitHub, a GitHub login per user, custom roles.
- Virtual machines with Windows or macOS as nodes; signing the Windows installer
  (D179).
- Deployment scripts per project.
