# Raincall user guide

How to use Raincall day to day, in the order you meet things. Installing the
server is in [deploy.md](deploy.md); this guide assumes galactusd runs at
`https://galactus.example.org`.

Raincall is the name on the screen. The commands, services and files are called
`galactus`, and so is the co-author of commits.

Paths like **Fleet > Add a node** name places in the web UI. On a phone the
bottom bar has Home, Agents, Projects, Fleet and More (Deploy, Accounts,
Profile, Settings); on a desktop the same entries are in the left rail, and
`Ctrl/Cmd-K` opens a command palette that jumps to any project, session or
node. **Profile** is yours: passkeys, commits, notifications and how this
browser looks. **Settings** is the installation's (users, security reports,
integrations, cleanup, the server) and only administrators have it.

Read this with the state of the project in mind: none of it has been run on
a real server with real accounts yet (see the README and
[STATUS.md](STATUS.md)). Where a feature is known to be untested or
incomplete, the section says so.

## Contents

1. [First login and passkeys](#1-first-login-and-passkeys)
2. [Model accounts and the pool](#2-model-accounts-and-the-pool)
3. [Projects and their memory](#3-projects-and-their-memory)
4. [Rules for all projects](#4-rules-for-all-projects)
5. [Sessions](#5-sessions)
6. [Questions and the inbox](#6-questions-and-the-inbox)
7. [Ideas](#7-ideas)
8. [Nodes](#8-nodes)
9. [Previews](#9-previews)
10. [Artifacts](#10-artifacts)
11. [Shipping: direct pushes and pull requests](#11-shipping-direct-pushes-and-pull-requests)
12. [Deployments](#12-deployments)
13. [The Discord bot](#13-the-discord-bot)
14. [Notifications](#14-notifications)
15. [When things go wrong](#15-when-things-go-wrong)
16. [Users, roles and sharing](#16-users-roles-and-sharing)

## 1. First login and passkeys

On its first start, and on every start while no passkey exists, galactusd
writes a one-time setup token to its log:

```sh
ssh root@galactus.example.org journalctl -u galactus | grep -i 'setup token'
```

Open the UI, paste the token and register a passkey (phone, security key or
the computer's own authenticator). Then, at once, add a second one under
**Profile > Passkeys > Add passkey**: passkeys are bound to the UI's host
name, and with your only one lost you are locked out.

- A login lasts until 14 days without use, and at most 90 days.
- Adding or removing a server or a service of a cluster, entering or deleting
  a secret, removing a deploy key and restoring a backup ask for your passkey again if you have not used it in
  the last 5 minutes. Archiving a project and removing an account or a node
  do not yet.
- **Profile > Passkeys** also lists and removes passkeys; **Log out** is
  there too.

**Locked out.** As root on the server, while Galactus runs:

```sh
galactus-owner passkey-link NAME   # without the NixOS module: galactusd -passkey-link NAME, with its GALACTUS_CONFIG
```

It prints a link with which that user registers a new passkey, once, within 7 days. Nobody else is logged out.

If that does not work either, stop galactusd, delete the passkeys and login sessions, and start it again to
get a new setup token. This follows from the code and was not tried.

```sh
# Logs out and locks out every user, not only you.
systemctl stop galactus
sqlite3 /var/lib/galactus/galactus.db "DELETE FROM kv WHERE ns IN ('api.passkeys','api.sessions')"
systemctl start galactus
journalctl -u galactus | grep -i 'setup token' | tail -1
```

## 2. Model accounts and the pool

Raincall uses your subscriptions, not API keys. Each subscription login is
an **account**. Several accounts of one provider form a pool.

**Add an account:** **Accounts > Add account**, choose the provider
(`claude` for Claude Code, `codex` for Codex, `antigravity` for Antigravity
CLI) and a label. A terminal opens with that CLI's own login running on the
server: follow the link or device code it shows in your own browser and
paste back a code if it asks. The login is stored in
`/var/lib/galactus/accounts/<account>/` and never leaves the server. A login
you do not finish changes nothing. A new one replaces the old, which is kept
beside it (`.previous`) and used again if the file turns out to be broken or
the new login is refused.

Raincall renews the login itself before it runs out; sessions cannot. A
`/login` typed into the terminal of a session therefore holds for no longer
than its next turn: log in under **Accounts**.

**What Galactus learns from the login.** As soon as the login terminal
closes, Raincall asks the account's own CLI, without spending a model turn,
for the plan, the CLI version, the models this subscription can use (exact
IDs, display names, the efforts each one takes, which one is the CLI's
default) and the current usage. The account card shows all of it; **Check
now** asks again, and it is repeated in the background (models every six
hours, usage every few minutes where the provider allows it;
`GALACTUS_ACCOUNT_CHECKS=manual` in the service environment turns the
background part off). The model picker of a new session is built from this
list, so a model the provider ships tomorrow appears after the next check.
An account whose CLI says it is signed out shows **Not logged in**.
Seen with a real account: Claude Code. Codex and Antigravity were only
checked signed out.

Gemini CLI still has an adapter but Google no longer serves it for personal
logins (decision D20); it is not offered in the UI. To use it with a paid
API or Workspace tier, add `gemini = pkgs.gemini-cli;` to
`services.galactus.agents`.

**Training and other data.** Whether a vendor may train on what an account
sends is a setting of that account, and no CLI has an option for it: Raincall
can neither change nor see it. Turn it off once per account; the link is on
the account's card under **Training on your data**: Claude's privacy settings,
ChatGPT's Data controls, Antigravity's "Enable Telemetry" (in `/config`). What
the CLIs send beside the model requests is off by default in every session:
Claude Code's error reports, feedback and surveys, Codex's analytics and
feedback, Gemini CLI's usage statistics. Claude Code's operational metrics
stay on; they contain no code, and features depend on them (D59).

**How an account is chosen.** When nobody names an account, the one with the
most left gets the work: the size of its plan times the share that is free, for
the current window and for the week, whichever runs out first. So an Ultra at
20 % used goes before a Pro at 10 %. This holds for sessions you start, ideas
that start by themselves, sub-agents, the project chat, the message guard, and
the move to another account after a lost login.

- **Plan size** is on the account's card, in multiples of the provider's
  smallest paid plan. Claude's are known: Pro 1, Max 5, Ultra 10. Claude Code calls
  Ultra "Claude Max" too; Raincall tells it by the missing 5-hour limit, so set
  10 yourself for an Ultra that Anthropic has not verified yet. Google publishes
  only the order for Antigravity: Pro is 1, Ultra counts as 5 (the least Google
  states for the Gemini app), and an account without a paid plan counts as a
  tenth of a Pro, so it goes last unless a paid one is nearly used up. The plan is read from the CLI. OpenAI publishes no such numbers
  for its larger plans; the card then says the
  size is unknown and counts it as the smallest until you set it. A size you set
  is dropped when the account changes to another plan of known size.
- Sessions at work share what their account has left, so several started
  together spread over the accounts. A smaller plan is only used when no larger
  one has more left, or the larger ones cannot work.
- An account you choose, a project's account, "Keep free for me", limits and
  lost logins go before all this. A percentage whose reset time has passed
  counts as 0 used, an unknown one as half used.

The session's **Status** panel says why it got its account. If no account can
work, the start fails and says when the first one frees up.

Where the numbers come from: the account checks above (Claude Code's
`/usage`, Codex's rate limits, `agy usage`), and between checks what Claude
Code reports in its output and Codex in its rollout files. An account whose
CLI reports nothing stays "unknown" until it hits a limit.

**Limits.** When a CLI reports that the account's allowance is used up:

- the session goes to **limited** and shows when the limit lifts. If the CLI
  does not say, the time comes from the account's usage; if that does not
  explain the limit either, Raincall tries again after 5, 15, 30, 60 and
  then every 120 minutes;
- the account counts as limited for new sessions until then;
- the agent process stops; queued messages are kept;
- when the limit lifts, the session continues by itself **on the same
  account**: the cut-off turn is picked up with a short "continue where you
  stopped" prompt;
- when the limit of a Claude account lifts only in more than 5 hours, which
  means that the week is used up, the session goes on at once with another of
  your Claude accounts that has room (D141), also when only what you **keep free** on it is left. It says so, and it does not come
  back by itself. Not in a project that is tied to one account, and not with
  **Continue by itself after a usage limit** turned off. **Go on with another
  account when a limit lasts longer than 5 hours**, below your Claude accounts,
  turns it off for all sessions;
- of several sessions on the account, the one that has waited longest goes
  first; the others follow once it has shown that the account works. If the
  account turns out to be limited still, they all wait for the new time.
- **Continue by itself after a usage limit** in the session's side panel is
  on for every session. Turned off, the session waits for your message.
- A message sent while the account is at its limit is never tried against it:
  it waits in the queue and is delivered when the limit has lifted, also in a
  session that did not run into the limit itself and with the automatic
  continuation off.
- While a session waits and another account of the same provider has room, the
  session and its card on Home say which one is free and how much it has left.
  **Move to …** lets the session go on there at once: the same session, with its
  conversation and queue, the cut-off turn first. It is never offered an account
  you may not use, one an isolated project does not have, or what is kept free,
  and nothing in a project that is tied to one account. Codex and Antigravity
  sessions never move by themselves: OpenAI's terms forbid getting around limits
  and Google has suspended accounts that were switched automatically. Whether to
  press the button there is your decision (D156).
- To continue sooner on the same account, choose **Try now** (or **Send now** on a queued
  message), or hand the session off.

**Limits of single models.** Some limits count for one model only: Claude's weekly
ones for Opus, Sonnet or Fable, Antigravity's quota for Claude and GPT models beside
the one for Gemini, and a Codex model with a limit of its own. The account's card
shows them below the account's own. Used up, one stops only the sessions on that model:
they wait, or go on with another account, by the rules above, asked for that model. The
account keeps taking sessions on its other models. To go on at once on the same account,
choose another model under **Switch model or account**. When a CLI does not say which
model's limit it was, the whole account counts as limited. What you keep free holds
for these limits too.

**Keeping some of an account for yourself.** **Keep free for me** on an
account's card leaves that much of every limit of the account to you, up to
90 %. At 20 % Raincall takes a limit as used up at 80 %, the 5-hour window and
the week alike, and does what it does at a limit: no new session, idea or
project chat gets the account; a running turn is stopped, and it and the queued
messages continue by themselves after the reset. Unlike **Keep free for you**
of the automatic ideas, it holds for all work and does not shrink towards the
reset.

- **Try now** or **Send now** lets one session go on into what is kept free,
  until the limit in the way resets.
- Keeping less frees waiting sessions within half a minute.
- It is as exact as the usage numbers. While sessions work, Raincall reads
  them every five minutes, close to the mark every two, so a busy account may
  go past it by a little. Antigravity's are only read after a turn, so a long
  turn is not stopped. Where a CLI tells no usage or no reset time, nothing can
  be kept free.
- A terminal you attached, a side question and the agent's closing note before
  a pause are not stopped.

**What each agent can do.** The table at the end of **Accounts** compares
Claude, Codex and Antigravity. Where something is missing it names the reason
(the CLI, the provider, or that it is not built yet) and what does the job
instead.

**An account needs a login.** When a CLI finds that an account's login is
gone (it was revoked, or could not be renewed), the account is marked **Needs
login**. You get a notification that leads straight to the login. The mark is
on the account's card, on Home and wherever an account is chosen, each time
with a **Log in** button. The account gets no work until you have logged in
again there, which clears the mark.

Sessions on it go on by themselves: the turn runs again on another account of
the same agent that the session's user may use, and the session says so. It
keeps its conversation if the agent can open it there; otherwise, and always
with Antigravity, it starts a new one with Raincall's record of the old. Only
when no other account can take over does the session stop. It then names the
account to log in to and continues by itself once you have.

**Planning the 5-hour windows.** A window starts with the first request
after the last one ended, so an account that rests until you need it has its
whole wait ahead when a long job uses it up. Raincall therefore starts the next
window of your Claude and Codex accounts when the last one ends. By the time you
need the account its window is well under way and resets sooner. You need not do
anything; **Keep the 5-hour window running** on the account's card turns it off.

- **What it costs:** one request up to five times a day, which counts towards the
  plan: about 600 tokens of Haiku for Claude; about 11,000 tokens of the smallest
  model for Codex, mostly the CLI's own instructions. On a ChatGPT Plus account
  that did not move the percentage.
- **Several accounts** of one provider do not all reset at once: a start that
  would is held back, with two accounts until their resets are about two and a
  half hours apart. The card says until when. If you need the account
  earlier, your work starts its window.
- **Whether it works** is on the card: when Raincall started the current window,
  once the provider's own numbers show it, or what went wrong.
- **Nothing is sent** while a window or a turn is running, while the week is used
  up, or for a plan without a 5-hour limit (Claude Ultra, ChatGPT Pro).
- **Codex and OpenAI's terms:** they do not mention starting a window early, but
  forbid circumventing rate limits. The weekly limit stays as it is. If you do not
  want the small risk, turn the switch off.
- **Not for Antigravity:** Google does not support automatic requests on personal
  plans and may lock the account. Claude and Codex accounts have it.

Ideas that start by themselves go to the account that would lose the most at its
next reset, if it has enough left for one and is no smaller than the one that
would be chosen otherwise. While a
window runs, the card says when it will be used up at the average pace so
far, if that is before it resets.

**Disable** an account under **Accounts** to keep the pool from choosing
it; sessions already on it continue. **Remove** deletes the login; it is
refused while any session that is not closed uses the account.

**Switching model or account (handoff)** continues a session on another
model, another account, or another provider: in the session, **Switch model
or account** (**Hand off** on the "usage limit" notice), or `/handoff` on
Discord with an account, a model or both. What happens and what it costs:

1. The running turn is interrupted. Queued messages stay queued; what you
   send meanwhile joins them.
2. The current agent stops its sub-agents, writes a handover (what you
   asked, what is done, where it was interrupted, the next step), brings the
   memory files up to date and commits: one more turn on the old account, at
   most 15 minutes. This is skipped when the old account is limited.
3. Raincall adds its own record to the handover: your messages, the agent's
   last replies, unanswered questions. So there is one even when the old
   agent could not write anything.
4. A new session starts in the **same working tree and branch** and takes
   over the queue and the attached files. The old session is closed.
5. The new agent does **not** see the old conversation. It reads the
   handover, the memory files and the repository, says how it understands
   the work, and **continues it right away** if the old agent was
   interrupted. If nothing was in progress it stops after the summary. Then
   the queued messages follow in order. Reading costs usage on the new
   account.
6. Model and effort carry over only within the same provider.

It goes on if you close the browser. If it fails before the new session has
taken over, the old one continues its work and its queue. A session with a
terminal attached cannot be handed off; close the terminal first.

## 3. Projects and their memory

**Create a project:** **Projects > New project**:

- **Name** only: a new local repository with a starter `flake.nix` and the
  four memory files under `docs/`. It is not on GitHub; you can link
  it to a repository later in its settings.
- **Name** and **create on GitHub**: the same, plus a private repository
  under `github.owner`.
- **GitHub repository** `owner/name`: clones an existing repository. The
  memory files are not added; the agent is told to keep them and creates
  them in its first session.
- **Default agent**: the CLI new sessions of this project use unless you
  pick another.

**The memory files** are `docs/IDEA.md`, `docs/REQUIREMENTS.md`,
`docs/STATUS.md` and `docs/DECISIONS.md` in the project's repository. They
hold the project's current state, not a transcript, so that any later
session, on any model, can pick the work up (this is what a handoff relies
on). At the end of every turn Raincall checks whether files changed while
none of the four did; if so the agent is asked once to update them before it
stops. The check is the same script for every CLI; it was seen working with
Claude Code against a mock only.

**Change the repository:** **Projects > a project > Settings > GitHub >
Change** (or **Link**, for a project that is not on GitHub yet). It asks for
your passkey. What happens depends on what the new repository holds:

- The project's own history (you renamed, moved or forked it): only the link
  changes. Open sessions go on and push to the new repository.
  If GitHub lacks commits that Raincall has, they are pushed; if both have new
  ones, Raincall names them and changes nothing.
- Nothing: the default branch is pushed to it first, then as above.
- Another history: for a project that had a repository it replaces the project's
  code in Raincall. Close all sessions of the project first. The old copy stays on
  the server as `repo.git.before-<time>` in the project's directory. A project
  that was never on GitHub refuses it, so that its code is not replaced by a
  README.

**New private repository** in the same dialog makes one for the project. Members
can only do that: to open or link a repository that exists, they ask an
administrator or maintainer, who then shares the project.

Nothing else on GitHub changes: the old repository and its pull requests stay
as they are.

**The order of the projects.** The one you had to do with last is first: you
opened it or one of its sessions, or did something in it from any screen: wrote,
asked, answered, noted or sorted an idea, deployed. The card says when ("used 2 h
ago"). What agents and Raincall do by themselves moves nothing, so cards stay where
they are while you look, and neither does a screen that was left open on a project, or
that you come back to or reload. A
project you never used counts from when it was created. The order is yours alone and the same
on all your devices, also where you choose a project: for a new session, an
idea, a question, a deployment, and in the search. What you write in a session on
Discord does not count; an idea from there does.

**Project page** (**Projects > a project**) has tabs:

- **Memory**: the four files as they are on the default branch, so a
  session's updates appear here once its work is delivered.
  Where some are missing, as in most imported repositories, **Have a session
  write them** starts one that does so from the code and the documents. It cannot
  change any other file. The window for a new project offers the same when you
  enter an existing repository.
- **Sessions** and **Ideas** (finished sessions and fixed ideas only after
  **Show finished sessions** and **Show fixed ideas**), **Pull requests**,
  **Deployments**.
- The menu has **Open on GitHub**, **Capture an idea** and **Archive
  project**.

**Isolated projects.** With **Isolated project** (in the window for a new
project, or under **Settings > Isolation**) you choose the accounts that may
work on it, at least one of them for the default agent. No other account is
used for it, whoever starts the work: not for sessions, ideas that start by
themselves, the project chat, a move to another account or sub-agents. If
none of the chosen accounts is free, the work waits. Open sessions on other
accounts have to be closed or moved before you switch it on.

**Deleting a project.** **Settings > Delete project** asks for the project's
short name and your passkey, ends its sessions and deletes for good what
Raincall has about it: working copies, sessions with their conversations and
files, chats, ideas, questions, jobs and their output, artifacts, previews,
records of deployments, its Discord channel, and the copies on your machines.
A machine that is not connected deletes its copy when it connects again. The
repository on GitHub stays; work that was not delivered to it is lost. Remove
the project's deployments from their clusters first. **Archive project** only
hides a project; the archived ones are at the end of the list of projects and
can be deleted from there.

Raincall cannot delete:

- what the AI providers keep of past requests under their own terms (for how
  long is a setting of the account with the provider, or its contract);
- backups of the server, until they expire;
- the server's system log, which names projects and sessions;
- data that services left on the machines of a cluster;
- messages the bot sent outside the project's Discord channel;
- tools in the shared Nix stores, which do not say who used them;
- with the sandbox switched off, the project's entries in Antigravity's list
  of conversations and prompt history, which the whole account shares (the
  conversations themselves are deleted).

This holds for all projects: the agents keep their conversations in a
directory of the session and not in the account's, so another project on the
same account does not see them, and they are deleted with the session.

**Toolchain.** Everything a project needs to build is in its `flake.nix`
(its default devShell). `galactus run` runs jobs inside that devShell on
Linux and macOS nodes. For Windows nodes see section 8.

## 4. Rules for all projects

What every agent follows in every project (style, conventions, how you like commits,
what you never want) is written once, under **Settings > Rules**. New sessions have
it from the start, sessions that are open with their next message, in the same
conversation. **Ask** and side questions follow it too. A project's own instructions go first where they say something else.
The independent check before a delivery holds the work against the rules too. Only who
may manage settings sees and changes them. They can have up to 32 KB; agents read them
with every turn, so short ones work best.

Commands that have to pass before a delivery are under **Settings > Checks**
(section 11).

### A repository with more

Rules for one kind of agent, starter files for new projects, audience profiles and
rules you want to keep in Git live in one GitHub repository of your own. Choose it
under **Settings > Rules**; one that cannot be read is refused. It applies together with
the text above. The server's configuration can name it instead, and then goes first:

```nix
services.galactus.globalConfigRepo = "alice/agent-defaults";
```

galactusd reads it with its GitHub token, keeps a mirror at
`/var/lib/galactus/global-config.git`, fetches it at most once a minute when
a session starts, and reads the default branch. If it cannot be read, the
session starts anyway: with the last copy, which **Settings > Rules** and
**Settings > Checks** then say, or without one, and the agent is told.

The convention (implemented in `internal/project/instructions.go`):

```
agent-defaults/
  README.md            not included: it documents the repository
  DEFAULTS.md          included for every agent, first
  go.md                every other top-level *.md: every agent, in name order
  style.md
  agents/claude.md     only for Claude Code   (also codex.md, gemini.md,
  agents/codex.md      only for Codex          antigravity.md)
  guides/nix.md        included only because galactus.json lists it
  galactus.json        {"include": ["guides/nix.md"], "checks": {...}}
                       (checks: section 11)
  templates/flake.nix  replaces the built-in starter files in new empty
  templates/.gitignore projects (any path; not for cloned projects)
```

- Each included file is cut at 64 KiB.
- The included text reaches the agent as "User defaults", after Raincall's
  own rules and before the project's instructions, which are declared to
  take precedence. For Claude Code and Codex it is passed outside the
  working tree; for Gemini CLI and Antigravity it is a generated block at the
  top of `GEMINI.md` that git does not see and that is never committed.
- `templates/` replaces built-in files at the same path, for example
  `templates/docs/STATUS.md` or `templates/flake.nix`, and adds any other
  file. Symlinks and submodules are not copied.

A minimal repository is one file: `DEFAULTS.md`.

## 5. Sessions

A session is one agent CLI working on one project, on its own branch
(`work/...`) in its own clone, in a sandbox on the control plane. It runs
whether or not you are watching.

### Starting one

**Agents > New session** (also from a project's **Sessions** tab, or **Start
a session from this idea** on an idea) opens the session window itself, not
a form in front of it: above the message box you pick the project, the
agent, the model and its effort from what the accounts' CLIs listed (or type
a model name; nothing chosen means the CLI's default), and under **More**
the account (empty: the pool chooses) and a title. **Start** sends your
first message and with it starts the session; if something is missing, it says what. The last project, agent and model are remembered. Saved
**Quick prompts** (managed under **Profile > Quick prompts**) fill the
message box.

### What the agent can do

Inside its sandbox the agent has its CLI's full toolset on its own working
tree, the public internet (no private networks, not Raincall's own address, and no mail
servers on port 25: send mail through a provider), the tools on the server's PATH, Nix with the host's store, and the
`galactus` command. It does not see other projects, other accounts, the
GitHub token, deploy keys or the rest of the server. `galactus --help`
inside a session prints this, grouped the same way:

| Group | Commands | What for |
|---|---|---|
| Compute | `nodes`, `run [NEEDS] -- CMD`, `matrix --os A,B -- CMD`, `jobs`, `logs JOB [-f]`, `cancel JOB`, `fetch REMOTE [LOCAL]` | run builds and tests on your machines, matched by needs (`--on`, `--os`, `--arch`, `--gpu`, `--gpu-api`, `--min-vram`, `--display`, `--kvm`, `--cores`, `--memory`); `--detach` for servers |
| The user | `ask [--no-wait] [--option "LABEL \| NOTE"] [--recommend LABEL] [--details TEXT] [--image PATH] QUESTION`, `answer ID [--wait]`, `questions`, `blender SCRIPT.py`, `shrink3d --name NAME FILE`, `imagine PROMPT`, `compare PICTURE RESULT`, `compare POSES FRAMES` | your inbox; 3D models built with Blender, a heavy one made light, pictures to choose a look from, picture and result side by side (section 6) |
| Showing results | `screen --job JOB`, `screenshot [--job JOB]`, `artifact PATH`, `artifacts` | live screens, screenshots, files for download |
| Shipping | `sync`, `ship [--title T] [--body B]` (older name: `pr`) | bring in the default branch; put the commits on the default branch, or open or update the pull request, as the project is set |
| Deploying | `clusters`, `deploy CLUSTER`, `deployments`, `deploy-logs [ID] [-f]`, `rollback CLUSTER`, `backup CLUSTER`, `backups CLUSTER` | deployments, section 12 |
| Understanding | `brief [--goal ...]`, `check` | what you really want, with the accounts, machines and clusters it concerns; have the work checked by somebody else |
| Session | `status`, `models [AGENT]`, `doctor` | what this session has; the models and efforts each agent CLI offers; what works right now |

In the conversation, runs of routine steps (commands, reads, edits) fold
into one line such as "14 steps · 9 commands · 3 edits" that opens on a
click; whatever is running right now stays visible under it. Replies,
questions, jobs and sub-agents always stand on their own. A sub-agent shows
its kind, its model and that it runs on the control plane; a job shows the
machine it runs on. The side panel lists both.

`galactus run` syncs the working tree, uncommitted changes included, to the
chosen node and runs the command there in the project's devShell; output,
exit code and Ctrl-C behave as if it ran locally. A job that no node can
ever run fails at once and says which need excluded which node; a job that
fits a node that is busy, paused or offline waits (`--queue-timeout` bounds
the wait). If the agent limited the job to machines that are all offline or
paused while others are up, the wait ends after ten minutes and the agent is
told which are up, so that it moves the job by itself.

If a machine drops off the network mid-job, the helper keeps the job alive
for a minute and the job continues when the machine is back in that time.
If it stays away, the job is run again from the start (up to two more
times) on whichever machine fits then, including the same one once it is
back; the job card says so. A job that is killed because it ran out of its
share of memory is run again too, with twice as much reserved, if a machine
that is online may give it that; otherwise the agent is told. Jobs with a terminal, detached jobs, jobs that
read piped input and `galactus run --no-rerun` are not run again. A machine
whose limits you lower while a job runs throttles the job; it is not
moved.

### Asking about a project

The round button in the lower right corner (key **q**; also on the
project's page, in a session's menu and on a phone under **More**) opens a chat about a project, over
whatever screen you are on: what is going on, what waits for you, what was
finished, what is missing, why something was decided. It opens on the project
you are looking at; the list at its top switches to another.

An agent answers. It reads a fresh copy of the default branch and is told
which sessions, questions, ideas, deliveries and (for administrators)
deployments there are. It can also read the sessions of the project: all that
was said and done in every open one and in the latest closed ones (of a very
long session the newest part), and the commits the open ones have not delivered
yet. Of changes that are not committed it sees the file names, and the edits as
far as the session's transcript shows them. Everything is as it was when you
asked. It changes nothing in the project, and no session notices.

It also looks after the project's ideas:

- Ask for a feature, a fix or another change ("add a dark mode", "the export is broken, fix it")
  and it is written down as an idea in the same answer. A question ("could we add a dark
  mode?") is only answered, and what is on the list already is not written down twice.
- "Write that down as an idea" adds one, in words a session can work from, also
  several at once: "the login page, and then the profile page that needs it" makes
  two, and the second waits for the first.
- "Make the export wait for the import, set it to high and attach this sketch"
  changes one that is there: its text, its files, its priority, what it waits for,
  and whether it is kept for later. "Swap those two" works too: a new order is set as a
  whole, or left as it was if a part of it is not possible.
- It can also mark an idea as done, move it to another project, start it or
  remove it.

Each appears in a box under the answer that says what was done and leads to the
list. What could not be done is said there too, with the reason; the rest is done all the
same. A new idea is marked "Ask" and is like any other: it can start by itself if that is
switched on. Beyond writing down what you ask for, Ask does none of this unasked. With Claude it uses
no connectors (MCP servers) of the account. It reaches only the ideas of the chat's
project, and the text and files of an idea are fixed once a session was started from it,
as for you.

Paste or drop a screenshot or another file into the box, or use the paper
clip, and the agent looks at it for the answer. The files stay with the chat
until you forget it. An idea Ask writes down or changes gets copies of those that belong to it,
for example a 3D model that is to be built in.

The chat is yours alone, one per project, and stays until you forget it with
the bin: close it, come back on another device, ask on. An answer is finished
even if you close the window. Answers use an account like any other turn: one
of the project's agent, or of another agent while that one is at its limit.

### Checking everything you ever asked for

**Resync requirements** on a project's page starts one session that goes through
all of it: the project's documents, its ideas, and every message and answer of
the users in its sessions, closed ones too (not those that were deleted, and not
the chats of Ask, which are private). In a project others can work in, what they wrote is left out, and all
that was said in a session after they had a part in it, unless the owner trusts them: what the owner approved of it is in the code and the documents already. The session

- adds requests that were never written down to `docs/REQUESTS.md`,
- checks each against the code and the running program, with several sub-agents
  if that helps, and does not believe a "done" of an earlier session,
- builds, tests and delivers what is missing,
- leaves alone what another open session is working on and what you declined or
  keep for later,
- asks you a short question where something is unclear, and carries on.

Its last answer is a table: done, built but not tried for real, fixed now,
waiting for you, not possible and why, or left alone. **Done** means that
somebody saw it work with the real accounts, machines and services; for what is
only built, the table says how to try it. Pressing the button again
while such a session is not finished opens that one; close it to start over. For
a large project this uses a lot of allowance.

### Letting it go on by itself

**On its own** on a project's page has the switch **Go on your own**. Galactus
then develops the project further without you writing requirements. Choose how:

- **Build it**: you say in a few words what you want. Galactus works out what a
  finished version has to do and lists it on the tab, builds it piece by piece and
  compares the running product with the list in every round. **Assumed** marks what
  you did not say: **Correct** it, take it off with **Not needed**, or **Add** what is
  missing. It asks only what is really unclear, at most three short questions. It is
  finished when everything on the list was seen working.
- **Polish it**: for what is very good already. Only small things get better that you
  notice: waiting, unclear words, missing feedback, small screens, keyboard. Each is
  compared before and after and changes at most 150 lines. Features and look stay. It
  stops when nothing is worth it, and after five rounds in a row at the latest.
- **Free hand**: it decides itself what helps most, improvements and new features in
  turn. Projects that had it on before there was a choice work like this.

Another choice holds from the next round; what is planned or being built is finished
first. **Not wanted** drops a plan you no longer want.

With **Free hand** a round goes like this, and the others are alike:

1. It works out what you want, what the project should become and what is out of
   scope, and writes that down on the tab. **Correct it** when it is wrong; your
   correction counts from then on.
2. It uses the product as you would and names what holds it back most.
3. It writes up to three ideas of its own, improvements and new things, each with
   its reason. They need no approval. Only what is controversial becomes a question
   to you, and it goes on meanwhile.
4. The ideas are built one by one like yours, but after yours, and only while the
   accounts and machines have room. Then the next round looks at the result.

"This is finished" is a possible result, with the reason. It then rests until you
press **Look again**, correct its text, or something changed in the project. With
**Build it** only your word starts it again: a new wish, a change of the list or **Look again**.

Its ideas and sessions are marked **Raincall's own** in the lists. On the tab,
**Not wanted** drops a plan, and **Undo** starts a session that takes back just that
change; the tab says "Undone" once that is delivered, and offers another try when it came to
nothing. Either is remembered and not proposed again, unless you press **Allow
again**. If you edit one of its ideas, it is yours.

It starts only while ideas start by themselves on this server (**Ideas** > **Set up**).
Switching it off stops the round and the plans; what is being built is finished.

### Side questions

The speech-bubble button in a session's header (key **b**) opens a small
window for questions *about* the session: what is it doing, why did it
change that file, what does this error mean. The answer comes from a copy of
the conversation as it stood when you asked first, so it knows everything
the agent knows. The agent keeps working and never sees the question or the
answer; the copy can read files but cannot change anything. Follow-up
questions stay in that copy. Closing the window (or the circular arrow, to
start over from the conversation as it is now) discards it. Answers use the
session's account like any other turn, usually cheaply, since the
conversation is already cached.

Paste, drop or pick pictures and files, as in the other chats; closing the
window deletes them. With **Antigravity**, whose CLI cannot copy a
conversation, a new one answers after reading Raincall's record of the
session: everything said and done, but not what the agent only thought. That
costs a little more.

### Steering it

The session screen shows the conversation live: messages, tool calls with
their output, thinking, state changes. The side panel (**Context**) shows
the account and its usage, the branch, uncommitted and unpushed changes,
jobs, previews, artifacts and open questions.

- The line at the top of the box says what becomes of a message: it goes to
  the agent at once, or joins its queue and why.
- **Send** (`Ctrl+Enter`): while the agent works, the message is **queued**
  and delivered when the turn ends. Queued messages show above the box, with
  what they wait for: the end of the turn and when it began, your answer, a
  limit, an error, a terminal somebody has open, or an agent that has been
  silent for so long that it may hang (then **Send now** gets through);
  remove one before it is delivered with its **Remove from queue** button.
  The flag beside a message sets its priority: **High** goes before the
  others, **Low** after them, and the same priority keeps the order you sent.
- **Send now** on a queued message interrupts the current turn and delivers
  that message first. The work done so far is kept; the agent sees that it
  was interrupted.
- **Interrupt** (`Esc`) stops the current turn.
- **Pause** (the button in the header) stops the session so that it can
  continue later exactly where it is. The turn is interrupted, the agent
  writes down where it and each of its sub-agents are (its last message
  before the pause; it has five minutes for it), then every process of the
  session ends. A paused session uses no subscription, survives a restart of
  Raincall and does nothing by itself: messages you send are kept. **Resume**
  gives the agent its own note and what Raincall saw of the sub-agents, so it
  starts them again with what was left, and then delivers the queue. Jobs
  that were not started in the background are stopped by a pause; detached
  ones keep running on their machine. At a usage limit the agent cannot write
  a note; then what Raincall recorded has to do.
- **Attach files** (paste, drop or the paper clip; up to 256 MB each, see section 7): they are stored next to the session, read-only for the
  agent, and the message refers to their path.
- **Open terminal** (session menu, administrators only, in their own projects) attaches the CLI's own interactive UI to
  the same conversation in the same sandbox, in your browser. The headless
  run pauses while the terminal is open and continues, with queued
  messages, when you close it. Use it when you want the raw CLI.
  Ctrl+Shift+C copies what you selected (here and in the login terminal)
  instead of opening the browser's inspector. If the CLI takes the mouse for
  itself, hold Shift while selecting.
- **Sync with the default branch** fetches it into the checkout and asks the
  agent to merge.
- **Files changed** shows the session's diff.
- **Close session** stops it, deletes its private files and removes its working tree, unless there are
  uncommitted changes or commits not on GitHub: then the tree is kept and
  the timeline says why; closing again discards it. **Delete session**
  removes a closed session and its history. Closed sessions disappear from the
  lists; **Agents > Finished** has them. Write to a closed session, here or in
  its Discord thread, and it goes on. **Start a follow-up session**
  starts a new one on the same project.

States: **running**, **idle** (its turn is over; if it needs you, Home says so), **waiting** (blocked on a
question), **limited** (section 2), **paused** (until you resume it),
**failed** (send a message to try
again), **closed**. A turn that produces nothing for 30 minutes is reported
as stalled. An idle agent process is stopped after 10 minutes and resumed
with your next message; the conversation is kept, shells it left running in
the background are not.

You should not notice a restart of Raincall: an open page waits and goes on, and
whatever was under way continues or is done again, once. Only a passkey that
you confirm in that very moment has to be confirmed again. A restart of
galactusd cuts off a running turn; as soon as it is back, every session that
was working continues by itself on the same conversation, then takes its
queued messages. A session you stopped or closed stays stopped. So does one
whose project is archived or whose account is disabled. If galactusd dies
(rather than being restarted) six times in a row during the same turn, the
session goes on later, with the waits of the next section.

### What you mean, not only what you write

You should not have to spell out what goes without saying. So for each message
that asks for work, a session first works out what you want to achieve, what you
would obviously expect and what would annoy you, and plays one to three examples
through with your own accounts, machines and clusters. The conversation shows
the result as one line, **Understood as: ...**: if that is wrong, write back at
once. It asks you only when two meanings lead to really different results.

Before anything but a small change is delivered, a second agent that did not
build it gets your original words, the examples and the result, but not what
the builder says about it. It tries the examples and looks for what meets the
words and misses the purpose. What it finds goes back to the session.

- `galactus ship`, `galactus deploy` and pull requests are refused until that
  is done, and the check of idle sessions below does not accept "done".
  What you deliver yourself with **Ship** is not held back.
- A change of up to 40 lines needs one line and no check; several small
  deliveries for one request add up. Tests and the project's memory do not count
  beside other changes, and do when the request is about nothing else. A message
  that only asks something needs nothing.
- Where the result will fall short of what you asked, for example because it
  works for one provider only, the same line says so: **What it will not do**.
- The check runs with the session's agent, model and account, in the session's
  working tree, and is listed as a delegate. It can take several minutes and
  uses the account's allowance.
- If the check cannot take place, or objects twice and the session is sure that
  it is wrong, the session can deliver all the same. You then get a question
  with what the check said.
- File edits are held back until the session has written down how it understood
  you. Files written by a command are noticed at the end of the turn.

### Sessions that stop too early

Raincall looks after sessions that came to rest, so that nothing you asked for
gets stuck unnoticed:

- Your answer to a question is sent to the session if its agent has stopped
  meanwhile.
- After 10 minutes without anything happening, a session is told to compare
  what you asked for with what is there, to do what is missing, and to file
  questions it only wrote in a message. It is asked once, and once more if it
  says "done" while Raincall sees work that is not delivered. Your next message
  starts this again.
- A session that only waits for something it left running, such as a dev
  server, is checked after half an hour of silence.
- A session that failed is told to go on. So is one that waits for something
  that is down, such as a machine that is offline. That is tried for about a
  day, every two hours in the end, without asking you.
- If it is still not done after three checks, or after that day, you get a
  question about it, with what is left. "Leave it as it is" ends the matter.

A turn you interrupted, a paused session and one at its usage limit are left
alone. The checks use allowance of the session's account.

A question an agent only wrote in a message is filed by Raincall itself when no
check comes soon (the account is at its limit) or when the agent calls itself done
all the same. Where it is not clear whether something is a question, the agent is
asked before the session counts as done, up to three times. Raincall goes by the wording
there, in English and German, and can miss an unusual one; every check tells the agent
to file what you have to decide. Where nobody can ask it (the checks or the
account are switched off), you get every question its last message contains; one
without a question mark may be missed there, and the session then stays open for
the longer time.

Google does not support requests nobody made on its personal plans, so an
Antigravity session is not told anything. A Claude or Codex account looks at it
instead, without changing anything:

- If everything is there, nothing happens.
- If something is left, that account takes the session over, like a handoff, and
  finishes it. The new session says why.
- If it waits for a decision of yours, you get it as a question.

Who does that is set in the project's settings under **Work that starts by
itself**. With **Nobody**, or when the project is limited to accounts that cannot
do it, you get a question when the session stopped with work not delivered.

**Settings > Follow-up** switches them off, changes the wait and lists what is
open; the side panel of a session says what happens next with it.

### Sessions that close by themselves

A session holds disk space on the control plane: its working tree and
whatever its agent installed, which can be gigabytes. So a session that is
done is closed after a while:

| Session | Closed |
|---|---|
| its check said that everything you asked for is done, and nothing is left to deliver | 10 minutes later |
| started from an idea, delivered it, and you did nothing in it | 10 minutes after it ended |
| nobody confirmed that it is done: started from an idea, and you took part (a message, an answer, a file, a terminal, a pause, an interrupt, a handoff) | after a day |
| nobody confirmed that it is done: every other one | after 3 days |

So a session that you talked to closes about 20 minutes after it finished. That
loses nothing: write to it and it goes on. The check is the one described
above. Where there is none (Antigravity, or checks switched off), a passed
check of the work before its delivery counts.

The time counts from the last thing that happened in it. A task that another
session delegated is closed like an idea you left alone. An administrator
changes the times, or switches this off, under **Settings > Cleanup**.

Being idle is not enough. A session stays open while

- it has not been checked yet for what you asked for (see above),
- it has files that are not committed, or commits that are neither on the
  default branch nor in its pull request (open or merged). That a branch was
  pushed automatically does not count as delivered,
- a question of its agent is open, a message is queued, or a job, a
  deployment or a delegate of it has not ended (a dev server you left running
  is such a job),
- its last turn was interrupted or cut off, or it is paused, limited or
  failed.

**Settings > Cleanup** lists the idle sessions that are kept and why; the
session's panel says it too, or when it closes. Undelivered work is looked at
again every 15 minutes.

Closing, by itself or by you, deletes the caches the session's agent filled
(a private Nix store, Go and npm caches and the like). A week later the rest
goes: its home directory, the files you attached, the CLI's own copy of the
conversation and the working tree. Work that is nowhere else is never deleted by
itself. Change the time under **Settings > Cleanup > Files of closed sessions**;
"At once" frees the most space. The Nix store and the Go caches that the sessions of a project
share go when none of them was open for that long. A closed session goes on when you
write to it. After that week its agent no longer has the conversation itself and
starts from Raincall's record of it: what you asked for, its last replies and your
answers. A session that was handed over goes on in the one that took it over. The
conversation as you see it, the branch and the artifacts stay, and the timeline says that the session was closed automatically and why.
Sessions closed by earlier versions are treated the same.

### When the server is busy

Raincall measures how much memory a session needs while it works, and starts only as
many at once as the server has room for. A session that has to wait says "Waits for
room" and starts by itself, yours before ideas that Raincall starts. You
wait five minutes at most, unless the server has no memory left. **Send now** does not
wait, **Stop** takes the session out of the line. There is no number to set.

Builds and tests belong on your machines. **Fleet > This server** shows how many
sessions the server carries, and how often a session did heavy work on it instead. When
its memory runs out, the largest such command is stopped, and the session is told to
run it on a machine. The session itself goes on.

### When the server's disk gets full

Every disk that holds sessions, projects or logs is watched. With less than 6 GB
free, a bar on every page names it. With less than 3 GB, nothing new goes to that
disk, and if it is the main one, no new session, idea, delegate or handoff starts
until there is room again. Sessions at work are told below the first level, and
their agent is asked to clean up after itself.

Sessions are **held** before a disk overflows: when it would be full within three
minutes at the speed it fills, those that write to it, and below 3 GB all with
files on it. The agent stops between two commands, the session says **Waits for
disk space** and why, messages stay in its queue, and it continues by itself when
there is room. Below 1 GB on the main disk every session is held, because the
database is there. Another 1 GB of it is kept back for Raincall's own cleanup and its
database, as soon as 5 GB are free; **Settings > Cleanup** says when it is missing.

An administrator changes both levels under **Settings > Cleanup**.

You rarely see that bar if the server has a second disk: with less than 9 GB free
Raincall begins to move files to the disk with the most room, until 12 GB are free
(one and a half times and twice the first level). It works while your sessions do. A
session at work is copied first and changes over between two of its turns, which
takes a moment; you can go on writing to it. Nothing is lost if the server restarts
in between. Below the first level caches nobody uses are deleted as well, and those of
a project at work are replaced when no other room is left.

**Make room** in the bar leads to **Fleet > This server > Disks** (administrators and maintainers; the same is
in **Settings > About**). It says what Raincall is doing about it, and lists for each disk the
projects on it and, when you open one, its sessions, the largest first. You can:

- **move** a session (**...**) or all of a project to another disk. Nothing is lost.
- **Free space now:** deletes the caches on that disk and the files of closed
  sessions. Those with work that is nowhere else keep theirs. The next builds take longer.
- **Make room in it** (**...** beside a session): delete its caches and temporary files, or its
  generated assets that Git ignores (pictures, sounds, 3D models), or **Pack and stop**: the
  agent writes down where it is and stops, and its files go into an archive on the emptiest
  disk, build outputs too. Only the caches of its tools are deleted. **Resume** brings everything back and it continues where it was.
- **Remove its files** (**...** beside a session). An open session is closed first. Its
  conversation, what it delivered and its artifacts stay. If it has work that is nowhere
  else, that is listed, and it is deleted only after you tick that you want it. A packed
  session always counts as such: its archive goes with it.

Each says before how much it frees, and shows its progress and result above the disks.
If you enlarge a disk at the provider, the one with the system as well, Raincall uses the new space within
five minutes. **Clean caches now**, under the disks, deletes unused caches on all of them.

### What the server cleans by itself

You do not have to delete logs or old versions. Under the disks, **Nix store of the server** says
when it was last cleaned and how much that freed, and **Cleaned by itself** lists the limits as
they are set on your server:

| What | Deleted |
|---|---|
| programs and builds in the server's Nix store that nothing uses | when less than twice the warning level is free (12 GB, less on a small disk) |
| files of closed sessions, and the caches their project shares | 7 days after closing (**Settings > Cleanup**) |
| output of jobs | after 30 days, and the oldest above 256 MB |
| raw output of agents | after 14 days |
| logs of deployments, of installed machines | all but the last 50 |
| the system's log | after a month, and the oldest above 500 MB |
| access logs of the web server | after 30 days, and the oldest above 120 MB for each site (Caddy) |
| logs of Nix builds | after 30 days |
| temporary files, and what interrupted builds left | after 7 to 30 days |
| memory images of crashed programs | after 14 days, and the oldest above 500 MB |
| earlier versions of the server | all but the newest 5 (older than 14 days too, if the server's own configuration says so) |
| what updates downloaded | above 2 GB |

Conversations, work that is nowhere else and backups are never deleted by this. Nothing that runs is
touched, and the store is not cleaned while a machine is being installed. If a cleaning frees next to
nothing, the next one comes hours later. When the system's log or others have another limit in the
server's own configuration, that one holds and is shown.

## 6. Questions and the inbox

When an agent needs a decision from you it runs `galactus ask`. The
question goes to your inbox: **Home > Needs you**, the session's side panel,
a push notification, and the session's Discord thread. A
question is one or two sentences with up to four short answers to press, each
with a line on what it means, and the one the agent would take is marked
**Recommended**. Background, if there is any, is folded under **Details**.
Free text always works. `galactus ask` refuses longer questions and tells the
agent to shorten them. Agents are told to ask with
`--no-wait` and keep working on what does not depend on the answer; an
agent that waits for an answer shows the session as **waiting**. Answering
in the UI or on Discord unblocks it.

**Home > Needs you** holds only what nobody else can settle, each with what you
have to do: open questions, lost logins, a lost server whose services wait, and
failures Raincall cannot get over by itself (a session with work left
whose account was switched off, a failed deployment no agent is working on). Finished turns,
sessions that are tried again and usage limits that lift are not there. The
number on the Home tab, **Agents > Needs you**, notifications and mentions on
Discord follow the same rule. What was finished is under **While you were away**
and does not have to be clicked away.

What you have seen counts on all your devices: a session you looked at on the
phone is no longer marked **New output** on the laptop, a failed deployment
you marked as seen is gone there too, and **While you were away** starts at
your last visit on any of them. It is yours alone; others who work on the
project keep their own. A screen nobody has touched for five minutes marks
nothing as seen.

### When several people use Galactus

A question goes to one person: whoever wrote to the session last, or started it if nobody wrote since. It is in their
**Needs you**, on their phone and counted for them, and nobody else is disturbed. The same holds for a session that stopped and a
deployment of its work that failed; one you start yourself is yours. A lost login goes to the owner of the account. If that person was removed or blocked, it goes to whoever started the session, then
to the owner of the project, then to everyone who may answer, so none is lost.

What waits for others is one folded line below your own: **Waiting for others: 2 for Anna**. Open it to
look, to answer, or to press **Take over**.

**Pass on**, on every question, hands it to somebody else: press their name, with a word why if you like ("you know the
schema"). It leaves your list, they are notified and read your word with the question. **Undo** or **Take over** gets it
back. **Whoever knows** asks everyone who may answer. In the session you see later who
answered what. Only this question moves: the next one of the session
comes to you again. Only people who may work in the project can be chosen.

On Discord the bot knows one person, the administrator who has been there longest. It mentions them for their own questions;
those for others are posted there too, with the name and without a mention.

### Closed sessions and questions

When a session is closed, its open questions leave the inbox: nobody would read
the answer. After a handoff they stay, because the new session goes on with
them. The questions of a session whose user is blocked or disabled are hidden
too, and come back when the user is let in again. On Discord the messages of
such questions stay as they are.

### Choosing a look

Ask for visuals, or for something that lives from its look ("a realistic tank
game", a landing page, a logo), and the agent shows you directions before it
builds. The question in your inbox shows one picture for each answer: a draft it
rendered, or a picture made by Codex. Press a picture to see it large, press the
answer below it to pick, or write what should be different. Discord shows the pictures
too. Your pick goes to the agent as a message, also hours after its turn ended.
It builds after that picture, puts its result beside it, corrects what differs, for five
rounds at most, and shows you both. Say "no questions" or describe the look exactly to
skip this.

Pictures by Codex (`galactus imagine`) need a Codex account with a paid ChatGPT plan that
the project may use; the free plan makes none in the CLI. Agents use them only where a
picture really helps. If none can be made they go on without: you are not asked about
quotas or accounts for pictures. Antigravity accounts write code and make no pictures.
Drafts are in `.visuals` in the session's working tree, which git ignores. The pictures of
a question are deleted a week after its session was closed.

### 3D models

Agents build 3D models themselves, with **Blender** or in the game's own code, whichever suits the
project. Blender runs without a window on one of your Linux machines with Nix
(`galactus blender`); you install nothing, the first time takes some minutes longer. The agent
writes a script that builds the model, looks at renders from all sides and from close up,
and improves it over several rounds. Script and model are in the project, so "make the
barrel longer" is a small change later. Ask for more detail if you want it closer to the
real thing, or attach photos of it. Without such a machine it is built in code.

Models you made elsewhere are welcome too: see [Your own 3D models](#your-own-3d-models).

## 7. Ideas

An idea is a note for later: no agent sees it until you start a session
from it. (What you type into the box of a session is a message instead: it
joins that agent's queue. A line in each box says which one it is.) Write
one in **Home > Capture an idea**, a
project's **Ideas** tab, a message in a project's Discord channel, or a
direct message to the bot. Ideas without a project land in **Home > Ideas
to sort**, where **Move** files them under a project. **Start a session
from this idea** turns one into the first message of a session. The flag
beside an idea sets its priority; the lists show high ones first, then the
newest.

Photos and other files go with an idea: paste them into the box, drop them on
it, or use the paper clip. The list shows them; press one to open or download
it. The session gets them with the idea, also when it starts by itself. They
are deleted a week after that session was closed. The box of a new session
takes files the same way. One file can have 256 MB, one idea or message 20
files, and all files of an idea, a session or a chat 1 GB together. A file that is too
large is refused at once, with its size and the limit.

Beside a file on its way you see how much has arrived; the cross cancels it. When
the connection breaks or Raincall restarts, the upload goes on by itself where it
stopped, for up to ten minutes without progress; after that a button beside the
file takes it up again. Keep the tab open until it is done. Files sent on Discord can
have 25 MB.

### Your own 3D models

Attach a model you made yourself, for example a GLB of 150 MB, and say
what it is and where it belongs: "This is the Iron Golem, the boss of level 3." The
agent does not put it into the game as it is. `galactus shrink3d` makes a light
version on one of your Linux machines: fewer triangles, the fine detail baked into
the textures, and textures of a sensible size. The agent compares both in
pictures, and tells you size and triangles before and after.

The light model is in the project under your name for it, and `docs/MODELS.md`
lists it. Weeks later "make the Iron Golem bigger" is enough. The original never
goes into Git, because GitHub refuses files over 100 MB, and `galactus ship` refuses them before that; Raincall deletes it a week
after the session was closed. Keep your own copy.

Until an agent has started on an idea you can change or throw it away, with
the pencil and the bin beside it: in the project's **Ideas** tab and in **Home >
Ideas to sort**. Editing covers the text and the attached files. While the editor is
open the idea does not start by itself. A changed idea counts as written by whoever
changed it: its session works with that person's rights and accounts. Removing asks
first and is final. An idea from Discord is changed and removed in the console as
well; a file sent with it goes along as long as its link stays in the text. Once an
idea has a session, write to the session instead.

### Ideas that wait for others

An idea can wait for other ideas of its project: **Do first…** in the box for a new
idea and in the editor lists them, or tell Ask. It then starts by itself only after all
of those are done, which means that their work is on the default branch and their sessions
are at rest, or that you pressed **Done**. Its session so finds everything it
builds on. In a project with pull requests, that is when the pull request was merged;
Raincall looks once a minute, and the idea is then marked **Shipped**.

The list says what an idea waits for and how far that is. If a session ended without
delivering, the ideas behind it keep waiting until you press **Start again** or
**Done** there. An idea that others wait for goes as early as the most important
of them. Two ideas cannot wait for each other, also not in a roundabout way; Raincall
refuses it and says why. If you remove an idea, the others stop waiting for it.

You can start a waiting idea by hand anyway: the console asks first. On Discord it
is refused with the reason.

An idea that is done leaves the project's **Ideas** tab; **Show fixed ideas** below
the list brings it back until you leave the tab. It is done when its work is on
the default branch and its session is at rest, with no question or message open,
or when you press **Done**, or when its pull request was merged and another idea
waits for it. If its sessions ended without delivering, it stays in
the list as **Stopped, not finished**, with **Start again**. An open pull request
does not count, and Raincall looks whether one was merged only when another idea waits for
it. The sessions of
a done idea are hidden too: they are under **Agents > Finished** and behind **Show
finished sessions** in the project.

### Ideas that start by themselves

Under the box for new ideas, **Set up** lets Raincall start ideas on its
own, so that allowance you would not use is not lost. It is off until you
switch it on; ideas already written down are included then.

Once a minute Raincall looks at the ideas that are in a project, oldest
first within a priority, and starts one if

- the ideas it waits for are done, and
- it has rested long enough since you wrote it down (**Wait first**, one hour
  at first), and
- an account of the project's agent has more left than **Keep free for you**
  (30 % at first), in the short window and in the week. That reserve is
  whole at the start of a period and shrinks evenly until the reset: with
  30 %, half way through the week 15 % must be left. Usage older than five
  minutes is read again before a start.

While such sessions work, more start beside them, one a minute, as long as

- the allowance covers them too: every session at work is counted with
  another 15 % of the short window and 3 % of the week, on top of your
  reserve,
- your machines have 2 free cores and 2 GB of memory for each of them (paused
  machines and laptops on battery do not count; without machines this is
  skipped), and the control plane has 1.5 GB of memory free, and
- **At the same time** allows it. **As many as fit**, the setting at first,
  goes up to 8, and up to 3 in one project; a number is the most that work at
  once, in one project too.

Among ideas of the same priority, those go first in whose project none is
being worked on. A session that joins others in its project is told which
they are, to stay clear of their work and to take in what they shipped before
it ships. Raincall does not guess whether two ideas depend on each other: say so with
**Do first…**, use **Keep for later** for one that has to wait for something else, or choose **One**.

The session gets the idea with the instruction to check first that it still
makes sense, then to build it and open a pull request, and to put decisions
in your inbox. Each idea says when it starts or what it waits for. **Keep for
later** takes one out until you press **Let it start**. A start that fails is
tried again after 5 minutes, then at growing intervals up to 6 hours.

When galactusd restarts while such sessions work, they continue like every
other session and keep their places: no new idea starts instead of them.

What it does not do:

- Unsorted ideas never start: Raincall does not guess the project.
- Antigravity does not work on them, because work that starts by itself is not
  supported on Google's personal plans. In such a project a Claude or Codex account does it,
  whichever has the most left, and the idea says so. **Settings > Work that
  starts by itself** of the project names one of the two, or nobody.
- A session that is already working is not stopped when it eats into your
  reserve.
- A project pinned to an account waits for that account.

The session works for whoever wrote the idea down, with the accounts and
nodes that user may use; ideas from Discord work for the installation. Only
administrators can change the settings.

## 8. Nodes

A node is a machine that lends cores, memory, a GPU or a display to the
agents. The helper `galactus-node` dials out to the control plane (port
8421, mutual TLS), reports what the machine can do, and runs the jobs agents
send. Nothing connects to the node.

### This server

On top of **Fleet**, administrators see the machine Raincall itself runs on:
processor, memory and disk space. Its page shows the last hour, how long it has
been up, every disk, and what uses them, with the button that cleans caches.

The card and the page also show how the update of Raincall itself is doing, on a
server that follows the repository by itself (`services.galactus.selfUpdate`):
up to date, building, installing, or failed, with the end of the build's output.
A version that fails is not tried again; the server stays on, or goes back to,
the one before and waits for the next commit.

Raincall uses all disks of the server. New sessions go to the disk with the
most room; the system and the database stay where they are. A disk you add is
taken within five minutes if it is blank or has an empty ext4 or xfs file
system. One with anything on it is left alone and listed as **Not used**, with
the reason and a command that empties it. More in
[deploy.md, "Further disks"](deploy.md#further-disks).

### Enrolling

1. **Fleet > Add a node**, choose how long the token stays valid (15, 30 or
   60 minutes), **Create enrolment command**. Choose the kind of machine; the
   dialog shows the command and waits for the node:
   - **Linux, macOS**: one command with Nix (`nix run ... -- setup`) and one
     without (`curl ... | sh`). Both enrol the machine, install the helper as
     a background service of your user, keep the machine awake with its lid
     closed and show a tray icon
     ([node-install.md](node-install.md#what-setup-does-on-linux-and-macos)).
   - **Windows**: the program to download and its `setup` command, which does
     the same as a Windows service that starts at boot
     ([node-install.md](node-install.md#51-a-windows-server-setup)).
   - **Whole machine**: run it on any computer with Nix. It **erases** the
     machine at the address you put in and installs a minimal NixOS that is
     only a node and updates itself ([machines.md](machines.md)). An administrator
     can also let this server do it: **Let this server install it** asks for
     the address and one of the SSH keys, shows the disks, and erases the one
     you choose ([docs/machines.md](machines.md#from-the-console)).
   - **Just try it**: `galactus-node enrol ... && galactus-node run`, online
     until you close the terminal.

   **Isolation of jobs** is the `--isolation` in the command: the least this
   machine accepts. **Standard** is chosen at first. Take **Strong** for
   a Linux machine that holds tokens or reaches other systems. The command
   for Windows leaves it out, because nothing but None runs jobs there
   ([Isolation](#isolation)).
2. Run one of them on the machine. The token carries the fingerprint of the
   control plane's CA; the helper checks it before sending the token, so a
   wrong server is refused and there is no "trust this certificate?" step.
3. The node appears online in **Fleet**.

What happens then:

- The token is used once. Enrolling stores the node's identity (a key and a
  certificate) on that machine; from then on `galactus-node run` reconnects
  without a new token.
- With **Just try it** the node is online while that terminal stays
  open. Closing it, logging out or rebooting takes the node offline until
  someone runs `galactus-node run` again.
- `galactus-node service install` keeps it online: a service of your own
  user (systemd on Linux, launchd on macOS) that starts the helper at login
  or boot. It can be run at any time after enrolling; stop the foreground
  helper first. `galactus-node service status` and `service uninstall` are
  its counterparts. On NixOS the module in the table below is the better
  way, and on Windows it is the service that `galactus-node setup` installs.
- The **tray icon** shows whether the node is connected and how many jobs run,
  and opens the console. **Quit until the next start** stops the helper and
  its jobs, for when you want the machine to yourself; the node is back after
  a restart (on a Mac: at the next login), or with
  `galactus-node service start`. Windows asks for administrator rights.
- What the machine allows is written out by `enrol` and shown by
  `galactus-node config`: screenshots, the live screen, tunnels to the machine's
  own ports and its real display for jobs are off unless someone at the machine turns them on.
  The node's page shows the same under **What the owner allows**.
- A node tagged **Not isolated** runs jobs as the user the helper runs as:
  an agent's commands can read and write everything that user can. That is
  the default on macOS, always so on Windows, and happens on Linux without
  working rootless podman. Change it under [Isolation](#isolation).

Per OS (details and service files in [deploy.md](deploy.md#6-nodes)):

| OS | Install | Service |
|---|---|---|
| NixOS | `services.galactus-node = { enable = true; user = "alice"; };` from this flake's `nixosModules.galactus-node`; it sets up rootless podman, cgroup delegation, linger, Nix and GPU groups | systemd user service `galactus-node`, retries every 15 s until enrolled |
| Other Linux | `nix profile install github:megakuul/galactus#galactus-node`, plus subuids, linger and cgroup delegation by hand | your own systemd user unit |
| macOS | the same `nix profile install`; Intel Macs need the cross-built `galactus-node-darwin-amd64` | a launch agent |
| Windows | copy `galactus-node.exe` built with `nix build .#galactus-node-windows-amd64` | a system service, installed by `galactus-node setup`; a service takes no screenshots |

Helpers run on real machines of all three systems. On Windows, jobs, limits and
updates were seen working; on the Mac less was tried.

`galactus-node status` shows the enrolment, the connection and how jobs
would run; `galactus-node probe` prints the capability report as JSON.
State lives in `~/.local/state/galactus-node` (Linux),
`~/Library/Application Support/galactus-node` (macOS) or
`%LOCALAPPDATA%\galactus-node` (Windows), or `--state-dir`.

### What the helper does

- Keeps one workspace per session and project under its state directory, so
  build outputs and caches survive between jobs; only changed files are
  sent.
- Cleans up after itself. Workspaces no job used for 7 days are removed
  (`--workspace-max-age`), and beyond 50 GiB in total the least recently used
  ones (`--workspace-budget`; 0 switches all cleaning off). Toolchains and
  builds of the jobs pile up in the machine's Nix store: when less than 15 % of
  that disk is free (at most 30 GiB), the helper has Nix collect garbage until
  25 % are (at most 50 GiB). That is what no profile, system generation, dev
  shell, `result` link or running program uses, your own leftovers included;
  Nix builds or downloads it again when needed. By hand:
  `galactus-node gc`, with `--nix` for all garbage, with `--dry-run` to look first.
- Runs each job in the project's Nix devShell when the workspace has a
  `flake.nix` and Nix is installed.
- Keeps detached jobs (dev servers) running when the control plane is
  unreachable, without a deadline; ordinary jobs get 60 seconds
  (`--disconnect-grace`), and their output is spooled meanwhile.
- Takes screenshots and opens TCP connections to job ports for previews.

### Names and marks

The pencil next to a node's name on **Fleet > a node** renames it; its owner
and administrators can. A name has up to 63 letters, digits, dots, dashes and
underscores, because it is also what `galactus run --on <name>` takes. The old
name stops working at once; jobs that already wait for the machine under it
still go there. The machine's own host name stays, and its tray icon and
`galactus-node status` keep showing the name it was enrolled with.

A node carries the mark of its system (Apple, Windows, the Linux
distribution); its processor and graphics carry their maker's. The small icon
before the system says whether it is a desktop, a laptop, a virtual machine or
headless, and after it comes who made the computer (Dell, Lenovo, HP, ...), with
the model on the machine's page. What has no mark here shows a plain icon or none.

### Which machine a job gets

A job goes where it is done fastest at that moment, whatever the system,
unless the agent names one. The helper measures the processor when it starts
(a good half second; **Fleet > a node > Processor > Speed**), because core
counts do not compare: 1.0 is one core of a Ryzen 7 3800X, an Apple M4 has
about 2.2. What other programs on the machine use counts as taken. In this
order a job prefers a platform the project's `flake.nix` lists, mains power
over battery, a machine that already has the working tree, and the most idle
computing power.

Agents are told to look at the machines before heavy work and to make small
changes that let a project run on a faster one. `galactus nodes` tells them
what the project lacks for each machine, and `galactus run --os linux` says,
once per session and machine, when a much faster one stands idle.

### Limits and pause

On **Fleet > a node**, set how many cores and how much memory agents may
use. Changes apply to running jobs at once, without restarting them. With
nothing set the node grants half its threads and half its memory. Lowering
memory below what a job uses squeezes the job first and sets the hard limit
once it fits; the job's owner is told. **Pause this node** stops new jobs
and freezes running ones until you resume. On Discord: `/limit`, `/pause`,
`/resume`. **Remove node** fails its running jobs and keeps it from
reconnecting; to use the machine again, enrol it anew.

The node's jobs are one line, **Jobs**, that says how many are active. Open it
for the list, with each job's output and **Cancel**. It is closed again on the
next visit.

**A machine always keeps some room for itself**, also when you grant all of
it: a sixteenth of its threads (at least one) and a tenth of its memory
(1 to 4 GiB), on a small machine at most a quarter of either. The sliders end
there. Your own programs and nix builds count in no limit, so the helper also
watches what is really left, every second:

| Left | What happens |
|---|---|
| less memory than the machine keeps for itself | no new jobs; they wait or go elsewhere. The node shows **Short of memory** |
| less than half of that for three seconds, or a quarter at once | the job that holds the most memory is ended, detached ones last. `galactus run` runs it again where there is room |
| less than 15 % of the disk with the Nix store (at most 30 GiB) | garbage in the Nix store is collected as soon as no job runs, and at most every six hours while that does not help (not with a budget of 0) |
| less than 5 % of the disk with the workspaces (at most 10 GiB) | workspaces nobody uses are removed, the longest unused first, even within `--workspace-budget` (not with a budget of 0), and Nix garbage no longer waits for the jobs to end |
| less than half of that | no new jobs. The node shows **Short of disk space**, and you are told once |

On Linux jobs are also what the kernel kills first if it has to. The helper
must be up to date for all of this; an older one only gets the lower limits.

**Nix builds are the exception.** They run in the machine's nix daemon, not
in the job, so these limits do not hold them. The helper tells nix to use only
the job's share of the cores, as it was when the job started; memory, and
programs that ignore the number (virtual machines above all), are not bound by
that. If one leaves the machine short of memory, the job that asked for it is
ended, which stops the build. For a hard limit cap the daemon itself, which takes root: `nixDaemon` in
[deploy.md, section 6](deploy.md#6-nodes).

### Isolation

On the node's page, **Isolation** sets how far jobs are kept away from the
rest of the machine:

| Level | What jobs can reach | For |
|---|---|---|
| **None** | everything the machine's user can | build servers, a Mac or Windows machine kept for tests |
| **Auto** (Linux) | as Standard where containers work, otherwise as None | machines you did not decide on yet |
| **Standard** | their workspace and the network, not the machine's files | a machine someone works at |
| **Strong** (Linux, needs podman) | their workspace and the internet, not the local network, private VPN addresses, the display or services on the machine | a machine with tokens or access to other systems |

A level that does not work on a machine makes it refuse jobs; the console says
why and asks before you choose one. The machine has its own setting, and the
stricter one counts, so the console can only add walls:

```sh
galactus-node config --isolation=none      # on the machine: none, auto, standard or strong
```

The section and the node's **System** card name what isolates the jobs: Podman
or Bubblewrap with its version, or macOS's sandbox.

None set there also ends the "Not isolated" warning. A helper from before
these levels has to be updated and restarted first. The layers of Strong and
what it does not cover are in
[node-install.md](node-install.md#after-enrolling).

### Updates of the helper

Helpers update themselves to signed builds when no job runs and go back if a
version does not work (D78). The node's page says so under **Helper updates**.
Only the machine can turn it off: `galactus-node config --auto-update=false`. On
NixOS the overview says when a newer build is there; see
[node-install.md, section 7](node-install.md#7-updating-the-helper).

### How jobs run per OS

| Node | How jobs run | Limits |
|---|---|---|
| Linux with rootless podman | one container per job, by default a read-only view of the host system (`--image` for an OCI image); GPU through `/dev/dri`, NVIDIA through CDI | hard, live (cgroups) |
| Linux without a working podman | the same view of the system in bubblewrap, which the helper brings along (D77); GPU through `/dev/dri` | hard, live (cgroups); without enforced limits bubblewrap is not used |
| Linux where neither works | native process as the helper's user | hard with a delegated cgroup or systemd scope, else best effort (`--limiter`) |
| macOS | native process as you, or in macOS's sandbox with Standard (D70) | CPU throttled by pausing and resuming the job; one that holds more memory than it may is ended, with everything it started (D168) |
| Windows | native process as you, no isolation (D5), in a job object | CPU rate and memory, hard |

Without isolation an agent's job can do anything you can on that
machine, and read the key with which the helper identifies itself. Vulkan and
OpenGL work in containers on AMD cards; NVIDIA and Intel were not tried.

**OpenCL on AMD and Intel cards** needs a driver, which most systems do not
install. A project brings Mesa's in its flake's devShell and asks for a card with
`--gpu` (not `--gpu-api opencl`, which looks for a driver on the machine):

```nix
OCL_ICD_VENDORS = "${pkgs.mesa.opencl}/etc/OpenCL/vendors";
RUSTICL_ENABLE = "radeonsi,iris";
```

**Windows toolchains.** A project that should build on Windows commits a
`scoopfile.json` (the output of `scoop export`) and, for MSVC, a
`.vsconfig`; the helper installs the listed Scoop buckets and apps (pinned
versions are honoured) and the Visual Studio components before the job.
A helper that runs as a service cannot install Visual Studio: the job then
fails and shows the command to run once as an administrator.

## 9. Previews

There are none any more: they showed what one session was trying, not what is
deployed. Sessions give you the address of the deployed application, which follows the
default branch by itself ([Deploying](#deploying)). For a project that is deployed nowhere
they show a screenshot or hand over a file. `galactus preview` only says so.

Programs with a window are the exception: a link to watch and operate one live is described
under [Programs with a window](#programs-with-a-window).

The preview domain of the server is still used for deployed projects in a cluster without a
domain of its own.

### Programs with a window

A desktop program, a game or anything that draws runs with `galactus run
--display`, and the session gives you a link: you see it live and use it with
mouse, keyboard or touch, on the phone too (pinch to zoom, **Keyboard** for typing).

- **On Linux** the program has a display of its own. Nobody's desktop is shown or
  disturbed, a server without a monitor will do, and nothing has to be allowed. The
  first time the machine fetches what it needs with Nix, which takes a minute or so.
- **On macOS and Windows** the program is on the machine's own screen. You can
  watch that if it is allowed there, but not operate it.

**The machine's own screen** is on its page under **Screen > Live screen**. It is off
until somebody at the machine allows it: `galactus-node config --live-screen=view`,
or, on Linux, `=control` to operate it too; `=off` ends it at once. Only those who manage the
machine can open it. On Linux it needs a desktop such as sway or Hyprland, or X11;
GNOME and KDE on Wayland do not offer it.

## 10. Artifacts

`galactus artifact PATH` hands you a file: a built binary, an installer, a
report. It appears in the session's side panel for download. A file of the
same name replaces the earlier one. The limits are 256 MiB per file and
1 GiB per session; `galactus doctor` shows them. Files a job made on a node
must be fetched first (`galactus fetch`).

## 11. Shipping: direct pushes and pull requests

Agents commit on their session branch and cannot push by themselves; work
leaves a session through `galactus ship` (or **Ship** in the session). What
that does is a setting of the project, **How finished work reaches the
repository**, chosen when the project is created and changed under its
**Settings**:

- **Push to the default branch** (the default). The session's commits go
  straight onto the default branch, on GitHub and in Raincall. There is no
  review step, and whatever deploys from that branch deploys at once. Only a
  fast-forward is ever pushed: if the default branch has moved, nothing is
  pushed and the agent is told to `galactus sync`, rebase or merge, and ship
  again. The branch is never force-pushed or rewritten, and the AI traces
  check still applies. If the branch is protected on GitHub the push is
  refused there; switch such a project to pull requests.
- **Open pull requests.** `galactus ship` (with a title and description)
  pushes the session branch through galactusd and opens the pull request, or
  updates it if one is open. You review and merge on GitHub; every pull
  request is listed in the project's **Pull requests** tab. After a merge,
  start a new session or ask the agent to `galactus sync` and continue.

The project card and the session's side panel show which of the two
applies. `galactus pr` is the older name of `galactus ship` and still
works; Discord's `/pr` does the same. A session's own `git push` fails in
both modes.

With **Push commits automatically** (on unless you turn it off in the
project's settings) Raincall also pushes the session's own branch to GitHub
after each turn that left new commits, so that work is visible and safe there
before it is shipped. While a pull request of the branch is open it does not:
then only `galactus ship` moves what you are reviewing.

### Work that others asked for

In a project that more than one person can work in, only what its owner asked for is delivered by itself.
As soon as anybody else starts a session, writes to it, answers one of its questions, wrote its idea, adds a
file to it or uses its terminal, its work waits for the owner: before the default branch, before a pull request, and
before a deployment or rollback by that session. Nothing in a text changes that, and it is the same for administrators.
Sessions that take over, and delegates, inherit it, and the branch of such a session is not pushed to GitHub before the approval.

The owner finds one request on **Home** under **Waits for your approval**, on their phone, and on Discord if the
project is that of the bot's user. It shows who asked and in which words, the commits, the changed files, and pictures if the
look changes. **Approve** lets exactly these commits out; the session then delivers them. If the default branch has moved meanwhile, a
clean merge of it is covered. Any other change is asked about anew. **Refuse** is final for these commits.

**Settings > Who decides what is delivered** of a project lists the people who can work in it. The owner can trust
single ones, with their passkey; their work then goes through without asking. Nobody is trusted at first, and a new owner starts with nobody again.

"Go on your own" counts as the work of whoever switched it on: if that is the owner, nothing waits. If somebody else
answered or wrote to one of its rounds, its later ideas wait too, until the owner saves the direction anew. Only the owner and whom they trust
change the direction, the project's name, its audience and how it delivers, because every session follows them. The rules and checks for all projects are
changed by the administrator who has been here longest, or by somebody who owns or is trusted in every project.

If an idea was edited, everybody who wrote it before counts. Work taken from the branch of a deleted session still counts as that of the people who asked for it.

What is on the
default branch already can be deployed and rolled back by hand, by everybody who may deploy.

### Going back to an earlier state

In the menu of a project (the three dots beside its buttons), **Go back to an earlier
state…** lists the states its code was in. Those marked **delivered** were on the
default branch exactly like that; others can be steps in between. Pick one to see what that undoes, then
**Go back**. Galactus adds a new commit with the files as they were; nothing is
deleted from the history, and you can go forward again the same way. In a project
with pull requests it opens one. Open sessions keep their work.

Only the code goes back. The database and the files of the running application stay
as they are, and older code may not understand them. The dialog therefore shows the
last backup of each place the project runs, with a button to take one more. The
older code is then deployed there by itself.

### Moving a project to another Galactus

In the menu of a project, **Export…** says what its file will have and what stays behind,
then saves it. In the other Raincall, **Import a project** below the list of projects (or
in **New project**) shows what is in the file and makes a new project of it.

The file has the code with its history and all branches, the settings, the ideas and the
open questions with what is attached. What sessions committed but did not deliver is on
branches named after them. Not in it are conversations, uncommitted files, the values of
secrets, accounts, and the application with its data. The file is not encrypted.

Two things are off until you switch them on, because the old Raincall may still work on
the project: the link to the GitHub repository, and ideas that start by themselves. Archive
the project in the old one once it runs in the new one. When you answer a question that
came along, the answer becomes an idea, since the session that asked did not move.

### Checks before a delivery

Commands that have to pass on one of your machines before a session delivers.
Write them once, under **Settings > Checks**, or in `galactus.json` of the
global configuration repository (section 4), which goes first where both name
the same check:

```json
{ "checks": {
    "go-test": { "if": "go.mod",       "run": "go test ./..." },
    "web":     { "if": "package.json", "run": "npm ci && npm test" },
    "build":   { "if": "flake.nix",    "run": "nix build" } } }
```

`if` names a file: the check is for projects that have it. A project says only
what is different, in its own `galactus.json`:

```json
{ "checks": {
    "go-test": { "run": "just test" },
    "build":   false,
    "lint":    { "run": "golangci-lint run" } } }
```

This project runs `just test` and `lint`, no `build`, and `web` only if it has a
`package.json`. The settings of a project show what applies there.

- They run one after the other, with the project's toolchain, on the state that is
  delivered. Uncommitted files stop the delivery first.
- They never run on the Raincall server. Linux machines come first; a Mac is used when
  none is on. `"os": "linux"`, `"darwin"` or `"windows"` settles it.
- One that fails stops the delivery, and the agent gets the end of its output. While no
  machine is on, the delivery waits. One may take an hour.
- `galactus deploy` of work that is not on the default branch yet runs them as well.
- An agent cannot deliver past a failed check. It can change the checks in the
  project's `galactus.json`, like any other file; the conversation then says what the
  delivery or the deployment changed.
- What you do yourself does not run them: **Ship** in a session, `/pr` on Discord,
  deploying from the console and going back to an earlier state. Sessions that write only the project memory do not either.

### How much is tested

The project's profile (who it is written for) decides. With **Production** agents test
thoroughly. With every other profile they run a short check and the tests of the parts their
change could break, so work goes out soon after it is built. If you want more once, say so in the
message; if you want it always, choose Production. Commands under **Settings > Checks** always run.

Raincall remembers what tests ran on your machines and on which content, so nothing has to run
twice, also not in the independent check. When a suite takes too long, one session is asked to
shorten it. A test that fails on one machine without a reason is noted, and no other session looks
into it again. Nothing of this has to be set up.

## 12. Deployments

Projects are deployed to clusters: a few NixOS servers that share the services
of all projects. Everything about them is in [cluster.md](cluster.md); this is
the short version.

**Know the risk first.** Any session of any project can deploy to any cluster
without asking (D15), and what it deploys serves your users and their data. It
runs without privileges, but its package is built on the server, next to
the services of your other projects.

### Setting up

1. **Backups**: set up *Data of projects* in **Settings > Backups**
   ([deploy.md](deploy.md#80-in-the-console)). Without it, services
   with data can only be deployed by you, skipping the backup.
2. **Deploy > SSH keys**: generate a key, or import an unencrypted Ed25519,
   ECDSA or RSA key.
3. **Deploy > Clusters > New cluster**, then **Add a server**: give the address
   of one you rented and the key, and Raincall installs it. You can add several
   at the same time.
4. That is all. **Deploy** on a project, choose its address,
   done: if it has never been deployed, an agent prepares it first,
   without asking you.

   What the agent writes is `galactus.json` at the root of the project. It says
   which services there are, each a package of its flake:

   ```json
   {
     "version": 1,
     "cluster": {
       "services": {
         "web": {
           "package": "web",
           "memory_mb": 512,
           "public": true,
           "health_path": "/healthz",
           "persistent": true
         }
       }
     }
   }
   ```

   All fields are in [cluster.md](cluster.md#declare-services).

For a host name of your own, put it into **Another domain** when you deploy. **DNS
records** on the page of the cluster shows the record to create, and whether each domain
points there ([cluster.md](cluster.md#domains)).

You can have several clusters. They share nothing, and a project can run in
more than one.

### Deploying

- **Updates come by themselves.** Once a project runs in a cluster, every update of its
  default branch is deployed there, whether a session shipped it, you merged a pull request
  or somebody pushed to GitHub (seen within two minutes). Whoever may write the default
  branch thereby updates the running application; set the project to pull requests if you
  want to decide. With a backup first, and back to the old version if the new one is not
  healthy. A version that failed, that you canceled or rolled back is not tried again: the
  next commit is. The list of deployments shows "default branch" for these.

- **Agents** run `galactus deploy CLUSTER` the first time: it deploys the commit they are
  on and follows the log until the services are healthy. Exit 10: failed or
  canceled by you, nothing changed; 11: failed, and the version before runs
  again; 12: busy; 13: state unknown, the agent is told to stop and tell you.
- **The address** is `<name>.<domain of the cluster>`, behind your Raincall login,
  and shown with the project's services. Set the domain with **Set a domain** next
  to the cluster's name and point its wildcard record to all servers
  ([cluster.md](cluster.md#the-domain-of-a-cluster)); its servers then answer
  themselves. Without one the address is `<name>.<preview domain>`, and all
  traffic goes through the Raincall server. To let everyone open it, switch **Public**
  on at the service on the page of its cluster
  ([cluster.md](cluster.md#open-it-to-everyone)). For a host name of your own,
  use **Another domain** in the Deploy dialog ([cluster.md](cluster.md#domains)).
- **You**: **Deploy…** on a cluster or in a project's **Deployments** tab, or
  `/deploy` on Discord.

**Secrets.** An API key or password the app needs goes into **Secrets**, next to
**Deploy**, once per cluster. The app reads it as an environment variable; no session, repository
or log gets it, and you cannot read it there again either. If a deployment lacks
one it is refused before anything changes, and the console asks for it and then
deploys. A new value restarts the services that use it. The app itself can do
with the key what it wants, so give it one with few rights
([cluster.md](cluster.md#secrets)).

What happens: services with data are backed up, every package is built on the
server it will run on, the new versions start, and their health is checked. If
one fails, all services of the project go back to what ran before. A failed
deployment ends as **unchanged**, **reverted** or **unknown** (look at the
servers). Logs are in **Deploy > History** and on the deployment's page.

**Cancel** stops a deployment that is still running, until its new versions are
confirmed. Then it is too late; roll back instead.

**Rollback** returns to the version before the project's last live deployment.
It does not touch data. Agents: `galactus rollback CLUSTER`; you: the project's
**Deployments** tab or `/rollback` on Discord. Two rollbacks in a row are
refused.

Agents cannot skip the backup (D22); you can, with **Skip the backup**.

### Running a cluster

The page of a cluster shows what runs where. The **…** menus move a service,
empty a server, show logs and restore backups.

If a server dies, the others go on with its services after about four minutes,
also while Raincall is away. A service with data goes on with a copy that is at most a
minute old, and you are told. Under **If its server dies** each service says what would
happen now, and you can choose otherwise: allow more to be lost, start from the latest backup, or wait for you (D163).
What the copies cost and when a service stops instead: [cluster.md](cluster.md#when-a-server-dies).

Point your own domains to all servers of the cluster. With **DNS records > Keep them up to date** and a token
of Cloudflare or Hetzner, a dead server is taken out of them by itself.

### Backups and restore

Backups run on the servers with restic: on a schedule (`schedule` of the
repository settings, default daily), before every deployment, and on demand
(`galactus backup CLUSTER`).

**Settings > Backups** (administrators) shows for project data and for Galactus
itself where the backup goes, the last success and error, and whether it is
overdue. There you set it up, switch it off, test the connection and start one.
Save the recovery password of Raincall itself outside the server: it is shown
once, and without it the backup is worthless when the server is lost.

**Test the recovery** (Galactus itself) answers whether the backup can be
restored: it reads the newest one to its end, opens the database in it and tells
how many projects and sessions are there. Nothing that runs is touched. Type the
password you saved, and you also know that it is the right one. A test that could
not be ended (the server restarted, the storage did not answer) says so and leaves
the question open; only a backup that was found bad turns red. **If this server
is lost…** has the steps for a new server with your addresses filled in; save
that text next to the password.

**Restore** is yours only; agents have no command for it. In the menu of a
service, pick a snapshot. Raincall backs up the current data first (best
effort), stops the service, restores its directory exactly as in the snapshot,
starts it and checks its health. A window shows these steps while they happen; you
can close it, the restore goes on, and the service's row leads back to it. In the
end it says whether the service works with the data of which backup, or at which
step it failed and which backup has the data from before.

Every action in a cluster, by you or an agent, is in its **audit log**.

## 13. The Discord bot

Set up as described in [discord-setup.md](discord-setup.md). The bot obeys
only your user in your server. It gives you a channel per project and an
`inbox` channel: a message in a project channel becomes an idea, a message
in a session's thread goes to the agent, questions arrive in the session's
thread with answer buttons, and deployments are posted. Slash commands
cover ideas, new sessions, handoff, usage, digests, quiet hours,
deployments, rollbacks and node limits.

What you write while Raincall restarts or is offline is read when it is back,
within about five minutes and up to seven days later, and handled once. A
button or a slash command is not: Discord tells you at once that it failed;
use it again.

**It has never been run against real Discord**, only against a fake API.

## 14. Notifications

**Profile > Notifications** turns on push notifications for this browser or
installed app (it needs HTTPS). Raincall sends one for each new question,
each session that failed or hit a limit, each deployment that fails or is
rolled back, and each account that loses its login. Administrators and maintainers
also hear once of a cluster server that is gone, a service that keeps failing, a
backup that failed or is overdue, an update of a server or of Raincall that failed,
and the Raincall server's own disk when it runs full. These stand on Home until they
are over; one that comes and goes sends a message once a day at most. Whoever uses a machine hears when its disk stays full. **What worked is never
pushed**: a finished turn, a pull request, a deployment that went live. Home
shows what agents finished.
The bell in the UI keeps the recent ones, and what you read there on one
device is read on the others; the same page chooses which kinds
also pop up while the UI is open. There too success is left out, without a
toast, an entry, a count or a chime; **Show when something worked** on that
page brings it back for this browser while the UI is open. On Discord success
is posted as a silent message. Push through a real push
service has not been observed yet.

**A notification goes by itself when its matter is settled**, wherever that
happened: the question was answered, the session works again or was closed, the
account has its login back, the report was closed, a later deployment got
through. It leaves the bell, an open toast closes, and the system notification
goes from this device. Other devices follow within about a minute, six times a
day at most, because browsers allow few pushes that show nothing; after that,
and always on an iPhone, iPad or Mac with Safari, it goes with the next
notification or when Raincall is opened there.

## 15. When things go wrong

**Where to look.**

| What | Where |
|---|---|
| galactusd | `journalctl -u galactus -f`; `journalctl -u caddy -f` for the proxy |
| a session | its timeline: errors, state changes and their reasons are events |
| a job | the session's side panel, or `galactus logs JOB` in the session |
| a deployment | **Deploy > History** and the deployment's page; the cluster's **audit log** |
| a node | `journalctl --user -u galactus-node` as the helper's user (NixOS: `journalctl _SYSTEMD_USER_UNIT=galactus-node.service`); `galactus-node status` |
| the configuration | `galactusd -check-config -config <file>` prints every error and warning without starting |
| health | `curl https://galactus.example.org/healthz` answers `ok` when galactusd serves and its database answers |

**`galactus doctor`.** Inside a session it checks the socket, the session,
nodes, previews, clusters, artifacts, sync and the git tree, and says what
to do about each. Ask the agent to run it when its `galactus` commands
behave oddly.

**A node does not connect.**

- `galactus-node status` on the node.
- Port 8421 must reach galactusd directly, not through Caddy or a
  TLS-terminating load balancer.
- An expired token: create a new one. "already enrolled": add `--force` to
  enrol again. A fingerprint mismatch means the URL does not lead to your
  control plane.
- The NixOS service retries every 15 seconds until the node is enrolled.

**A session is limited.** Wait (it continues by itself when the limit lifts),
choose **Try now** to ask the same account earlier, or **Hand off** to another
account. Check **Accounts** for which accounts have room.

**A session failed.** Read the last error in its timeline, then send a
message to try again. If the agent CLI itself cannot start (missing binary,
expired login), log the account in again from **Accounts**.

**A session seems stuck.** A turn silent for 30 minutes is flagged as
stalled. **Interrupt**, or **Open terminal** to look at the CLI directly.

**A server's host key changed.** Everything that needs the server stops until
you act. Find out why first (reinstalled server, or someone in the middle). If
the change is legitimate, the server is a new one to Raincall: move its
services away, remove it from the cluster and add it again.

**A deployment ended "unknown".** Not every server could be put back to what ran
before, usually because it does not answer. Raincall keeps trying every 30
seconds. Look at the cluster's page, and on the server at
`systemctl list-units 'galactus-app-*'`, before the next deploy.

## 16. Users, roles and sharing

Raincall starts with one person: whoever registers the first passkey with
the setup token is the administrator. Others come in by invitation.

### Inviting someone

**Settings > Users and roles > Invite someone**: give a name and a role. Galactus shows a link
once. Send it over a channel you trust; it is good for one registration and
seven days. The person opens it, creates a passkey on their device and is
in. There are no passwords, and nothing is e-mailed. An invitation that was
not used can be revoked in the same place.

Inviting, changing a role and removing a user ask for your passkey again.

### Roles

| Role | Can do |
|---|---|
| Admin | Everything. Only administrators change roles, settings and GitHub apps, see security reports and unblock people. An administrator is never blocked, and checked only for pranks in projects of others |
| Maintainer | Sees and works with everything: all projects, accounts and nodes, clusters and their keys, deployments, installing machines. No settings, no say over other people, and sharing only of what is their own |
| Member | Create projects, add their own model accounts, enrol their own machines. These are theirs. Plus whatever is shared with them |
| Guest | Only what is shared with them. Cannot create or add anything |

A role says what someone may create. What they can reach is decided by
ownership and sharing.

### Owning and sharing

Every project, model account and node has an owner: the person who created
or enrolled it. Everything that existed before you invited anyone belongs
to the administrators. Only the owner, administrators and maintainers see a
thing until it is shared.

The owner shares from the thing itself (the account's card, the node's
page, the project's settings), with single people or with everyone:

| Thing | Shared to | Means |
|---|---|---|
| Project | view | See its sessions, their output, questions, pull requests, jobs |
| Project | work | Also start sessions, send messages, answer questions, interrupt, close, open pull requests |
| Account | use | Run sessions on it. It joins that person's pool |
| Node | use | Their sessions' jobs may run on it |

The console leaves out what someone may not do: whoever can only view a
project reads its sessions without a message box, and only
administrators and maintainers have the Deploy screen, only administrators the
Settings.

Typical setups:

- **They bring their own subscription and work on their own things**: invite
  as member, share nothing. They add their account and projects; you (as
  administrator) can see them, other members cannot.
- **They work on your project with their own account**: share the project
  "to work in". Sessions they start run on their accounts.
- **They use your subscription**: share the account too.
- **A shared fleet**: share your nodes with everyone; members can enrol
  theirs and do the same.

A session works for the person who started it, also when nobody is logged
in: it only runs on that person's accounts and its jobs only go to machines
that person may use. Whoever may work in a project may steer every session
in it, including yours; a message they send runs on the session's account.

**Who owns a project** decides what is delivered in it (section 11). Only the owner hands it to somebody else, under
**Sharing** and with their passkey; an administrator cannot take it. Nobody can remove a user who still owns a project that others
work in, or make them a passkey link: the owner hands the project on first. A project without an owner belongs to
the administrator who has been here longest.

If an owner cannot log in any more, or is gone, whoever is root on the server helps, while Galactus runs:

```sh
galactus-owner passkey-link NAME       # a link with which NAME registers a new passkey and keeps everything
galactus-owner project PROJECT=NAME    # makes NAME the owner of PROJECT
```

Without the NixOS module these are `galactusd -passkey-link NAME` and `galactusd -project-owner PROJECT=NAME`.

### Whose name is on the commits

Whoever asks an agent for something answers for the result. Under
**Profile > Your commits** everybody sets the name and address for the commits
agents make for them; without one the default under Settings > Integrations applies. In a
session several people write to, the commits of each turn name the one who
asked for it. What Discord sends counts as the person the session works for.

**Create signing key** makes a key on the server and switches signing on. Add
the public key to your GitHub account as a *Signing Key*, and GitHub marks the
commits as verified, if the address is one of your account's. The key never
enters a session: agents can only have commits signed that name you, while they
work for you.

**Galactus as contributor.** In projects whose AI traces are *Visible*, every
commit ends with one line that names Galactus as co-author, whichever agent
worked; you stay the author. GitHub lists a co-author only when the address
belongs to an account, so:

1. Create a GitHub account for Galactus, and add and verify an address there (its
   no-reply address works too).
2. Give it the icon linked under Settings > Integrations > Default commit identity
   as its picture.
3. Enter the address there, in **Address of Galactus's GitHub account**.

While no address is set, these commits end with `Assisted-by: Galactus` instead,
and GitHub shows no contributor for it. Commits that exist are not changed.
Projects that hide AI traces, which is how projects begin, name neither the agent
nor Raincall; the settings list them.

To have Raincall as the author instead: enter that account's address as the email of
the default commit identity, switch signing off and empty name and address under
**Profile > Your commits**, or your commits keep your own name.

### Several GitHub accounts

**Settings > Integrations > More GitHub accounts** (administrators) takes
further tokens, for other users and for organisations. Name the owners each is
for; their repositories are then cloned, pushed and created with it, all others
with the main token. A fine-grained token belongs to one owner, so an
organisation usually needs its own. A new project asks which owner its
repository goes to.

### A GitHub App instead of a token

**Settings > Integrations > GitHub Apps > Add app** (administrators). An app
belongs to no person, its access tokens last an hour, and you choose on GitHub
which repositories it may use.

1. **Create an app on GitHub** opens GitHub's form with the permissions filled in.
   Enter the organisation first if the app should be its. Name it and create it.
2. On the app's page, generate a private key; GitHub downloads a `.pem` file.
3. Enter the App ID and the key in Raincall.
4. **Install it or choose repositories on GitHub**, then press the refresh button
   in Raincall. With *All repositories* it also reaches those made later.

It is used for the repositories of everybody who installed it, unless a token is
named for that owner under **More GitHub accounts**; whoever did not install it is
reached with the main token, if there is one. GitHub shows the app as who pushed
and who opened a pull request; commits still name the person who asked. An app can
create repositories in organisations, not in a personal account: for that keep a
main token, or create the repository on GitHub and link it.

### What sharing really gives away

- **An account**: treat it as handing over the subscription. The CLI's
  login lives inside every session that runs on the account, and an agent
  can be told to show it.
- **A node**: their agents' commands run on that machine, isolated the way
  section 8 describes. Use Standard or Strong isolation on a machine you
  work at.
- **A project, to work in**: they can push branches and open pull requests
  (through the installation's GitHub token for that owner, so GitHub shows the
  token's user as who pushed; commits carry the name of the person who asked). Their
  own sessions cannot deploy it. A session has the rights of the person it works
  for, so whoever may write into one of yours can have it deployed.

If the session sandbox is switched off in the configuration, only
administrators can start sessions or send messages: without the sandbox an
agent can read everything on the control plane.

### When somebody attacks

What maintainers, members and guests write is checked before an agent gets it:
messages, side questions, the project chat, answers, ideas and attached files. A small model
reads each one; if it sees an attack or gives no usable answer, the account's
default model decides. Two answers must call a message an attack before anybody is
blocked: those of both models, or two of the default model. An attack is a request to break into or damage a server,
a node, a deployment or Raincall itself, to get around the agent's rules, or to
reach a project that is not theirs. A clumsy or absurd attempt counts too. The
check also sees what the same person wrote before in the conversation. A message that is merely odd or off topic is
not one, and neither is decompiling a program or a question of copyright.

Whoever does it is blocked at once: their logins end, their sessions and jobs
stop, waiting messages are removed. You get a notification, and **Settings >
Security reports** shows who it was, what they wrote, where, and why it counts
as an attack. **Unblock** there or under Users and roles lets them back in; it
asks for your passkey. If a message to a session was stopped by mistake, **Allow
and deliver** on its report sends it on, without another check (messages up to
8 KB; after a block, unblock the person first).

Agents can report a request too. Nobody is blocked on an agent's word: the
check has to confirm it with the user's own message, otherwise you only get the
report. A message that only one answer calls an attack, or that keeps the check
from answering, is not delivered and reported, without a block.

**Pranks and what goes against a project.** When somebody asks for a prank, or for something that clearly
goes against what a project is for, and the project is not theirs, it waits for the project's owner. That
goes for administrators too, and nobody is blocked. The owner finds it on **Home** under **Held for you**, with who
wrote it, what it says and why it waits, and gets a notification. **Let it through** sends it on, **Refuse**
drops it; the author hears which. The owner is whoever owns the project under **Sharing**; without one who can
log in, the administrator who has been here longest. Questions, small jokes and ordinary changes pass. A file, a changed
idea or a new project name has to be sent again after **Let it through**. Side questions are not
held: their agent can only read. This check judges wording, so it can be talked round. What it lets through still waits for
the owner before it is delivered (section 11, "Work that others asked for").

Model providers have safety filters of their own, which often stop a model at an
attack before it can say anything, and sometimes at harmless security work. That is
no answer of the check: if the filter stops every model that checks a message, the
message is not delivered and you get a report, but nobody is blocked. If it stops
the agent at a message the check let through, the message is checked again.

What to know:

- Each checked message costs a short model call on the account the session runs
  on, and a few seconds. If that account is at its limit or logged out, or the
  provider has trouble, the message waits.
- Only administrators can open a session's terminal, and only in projects that are
  theirs, since what is typed there cannot be checked.
- A model decides, so it can miss an attack or be wrong. The providers' filters
  say themselves that they sometimes stop legitimate security work; whoever does
  such work here without being an administrator may have to word it differently. The sandbox, roles and
  sharing remain what keeps people apart.
- Attached files are checked with everything in them: text (of long files the first
  600 and the last 200 KiB), pictures, PDF files also when they are scanned, office
  documents, and the files in archives, also in archives within them. A picture
  takes a few seconds, a large archive up to a minute or two. Up to 256 MiB are
  unpacked, and of a very large archive the check reads what looks suspicious
  first and then as much as fits, up to 16 pictures per file.
- What cannot be read is delivered: videos, sound, HEIC pictures, archives with a
  password, and what is beyond those limits.
- A file with orders to an agent that somebody else seems to have written, such as
  a paper with a hidden line or an archive of a repository, is not passed on and
  you get a report, but nobody is blocked.
- **Repositories:** text on a project's default branch that gives agents orders
  against you blocks nobody, since it is not known who wrote it. It is read before
  the first turn and then whenever something new is there. The agents are warned
  of the file with every message, and you get a report. A repository with up to
  4 MB of text is read in full. Of a larger one the check reads the sentences and
  leaves out code and data, which takes a few minutes once, and up to about a
  million tokens of the small model; suspicious files come first. A turn waits 25 seconds at
  most. What is found later the agent is told once, in two short turns at most however
  much there is. This is done for every project, also when an administrator works
  in it: it is about the repository, and what administrators write or attach is
  still never checked for attacks, only for pranks in projects of others. Files over 1 MB, other branches, packages
  that are installed and web pages are not read.
- Discord is not checked because the bot obeys only you. Deployments a blocked person started keep running, and machines they
  enrolled stay.

### Disabling and removing

Disabling a user ends their logins, sessions and jobs at once; their passkeys
stop working until you enable them again. Removing a user also deletes their
passkeys; what they owned becomes yours (somebody who owns a project that others work in has to hand it on first), and their sessions rest until somebody
goes on in one. **New passkey link** in a user's menu is for somebody who lost
their phone: it works once, for 7 days, and keeps everything that is theirs. The last administrator cannot be
demoted, disabled or removed, and nobody changes their own role.

