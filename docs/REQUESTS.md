# Owner requests

What the owner asked for, in the owner's words, and what is true of each in
the code. This list is the source of truth for open work: tick an entry off
in the pull request that finishes it.

| Mark | |
|---|---|
| `[x]` | done: seen working for real, with the date and what was seen |
| `[b]` | **built, not tried for real**: its tests pass |
| `[~]` | partly |
| `[ ]` | not done |

Until 2026-12-25 "done" also meant what only tests spoke for, and the texts below
were written then. What was tried for real, what a failure would cost and what only the
owner can do is in [REAL.md](REAL.md); nothing here repeats that.
[REQUIREMENTS.md](REQUIREMENTS.md) puts the wishes into plain words, and
[VERIFIED.md](VERIFIED.md) says what was run. All entries were checked again on 2026-12-25, those under "Open" on 2026-12-26.

## Open

Everything of the entries below that is not done, most useful first. Each is a
piece of work of its own.

1. [b] **Live screen with input** (R9.3, "Testing support for all project
   types"), on Linux: `galactus run --display` and `galactus screen` (D161); REAL.md, row 58,
   says what was seen. It stays at Linux: asked on 2026-12-26 whether to build it for
   macOS and Windows too, the user chose "Leave it at Linux" (D186).
2. [b] **Secrets of a project** (R10.9, "deploying without questions"), chosen by the
   user on 2026-12-25 to be built next. Entered in the console per project and cluster;
   the service gets them, no session, no repository and no log does (D162). Tried on
   virtual servers, not yet with a real key in the real cluster.
3. [b] **A limit of a single model** (R2.12) stops only that model, not the account; chosen
   by the user on 2026-12-26 to be built next. Automatic ideas expect the use that fits the
   plan (R2.6). Both D182. No model of a real account has been used up since.
4. [b] **Rules for all projects** (R5.1), chosen by the user on 2026-12-26 to be built
   next. Written under Settings > Rules instead of the server's configuration (D184); commands
   that must pass before delivery are under Settings > Checks (D179). No real session had either yet.
5. [b] **Updates for older cluster servers** (R10.11): Galactus turns them on by itself,
   one server after the other, and stops when one took its version back; its card has a
   button to try again (D152). Tried on virtual servers only.
6. [b] **Codex and Antigravity as full as Claude Code** (asked on 2026-12-26). Done: the
   comparison (`AGENTS-COMPARED.md`, also in the console), side questions everywhere and with files (R1.11), ideas in Antigravity
   projects by a Claude or Codex account, which also checks stopped Antigravity sessions
   and finishes them (R1.7), edits held back before the brief, skills in
   Antigravity (D167), pictures by Codex and Antigravity's settings per session (D169).
   Open: whether an Antigravity conversation opens on another Google account, which
   takes two of them to try.
7. [b] **Antigravity's settings per session** (R4.1): each session has its own copy,
   the login is carried over (D169).
8. [b] **What was seen, per person** instead of per browser (R9.6), chosen by the
   user on 2026-12-26: "What you read on the phone counts as read on the laptop
   too" (D185). Tried with three browsers against the demo server, not on real devices.
9. [x] **Windows tools tried for real** (R8.2). Seen 2026-12-26: Go and a pinned
    jq came from a `scoopfile.json` on the laptop and ran (`TestRealScoop`).
10. [b] **One worker per folder after a crash** (R1.3): a session and its delegate
    must not both go on in it. The delegate is closed and the session hears what it
    was at (`TestDelegateOverRestart`, with a crash too).

11. [b] **Only the tests a change needs** (R1.16, D189), asked for on 2026-12-28 as a clear
    failure of Galactus. To be seen: a session of Claw that ships without hours of tests.

What only the owner can do is in [REAL.md](REAL.md#what-only-the-user-can-do).

## The queue of 2026-12-22

1. [b] oh and also implement a concept that ensures that galactus automatically continues working after a limit reset and plans the 5 hour windows properly
   **Done** (D31, D57, `internal/session/limit.go`, `window.go`): continues after
   the reset the CLI or the account's usage names, one session per account
   first; a switch per session; each next window of a Claude or Codex account
   starts by itself, spread over the accounts (D157), with a switch to turn it off;
   a forecast of when a window is used up. Tested with stand-ins; on 2026-12-25
   Galactus started a real Claude window by itself; and the next one 13 seconds after its reset.
2. [x] and all changes should be recorded in conventional git commits if that makes sense. For a project by default auto push but allow me to toggle it on projects
   Seen 2026-12-25: GitHub has the branches of all sessions, with such commits.
   **Done** (D58, `internal/project/autopush.go`): the rules ask every agent for
   Conventional Commits; what a session commits is pushed to its branch after each
   turn, with a switch in the project's settings. Tested against a stand-in for
   GitHub.
3. [b] oh and can you make the primary buttons like New on the ui of galactus a bit more subtle?
   **Done** (D52): flat, muted slate blue; a filled button only for the one main
   action of a view, no gradients or glows.
4. [b] oh and use astra to generate new icon and also a new background galactus effect it is not epic and detailled and mystical enough (should still be very cthul hidden style though)
   **Done** as asked: the engraved eye as the app mark and the relief of
   limbs and a broken astrolabe behind the console (`internal/web/DESIGN.md`).
5. [x] oh and also please ensure that you by default on claude and astra and gemini if possible disable training of data etc
   Seen 2026-12-25: the switches are set in a real session; the owner turned training off.
   **Done as far as it is possible** (D59): error reports, feedback, surveys,
   analytics and usage statistics of the CLIs are off by default. Training itself
   can only be turned off by the owner in each vendor's account; the account's card
   links to the setting. The owner has done so for all accounts (2026-12-24).
6. [b] ensure that if I queue work while the agent is rate limited that it does not retry but store the request in the queue and just hands it ot the agent AFTER it is ready again.
   **Done** (`internal/session/queue.go`, `limit.go`): messages wait until the limit
   has lifted, also over a restart and in every other session of the account. "Try
   now" and "Send now" are the only way to ask earlier.
7. [x] Then ALSO ensure the galactus github pipeline builds the windows binary for the agent
   Seen 2026-12-25: the published program runs on `linus.laptop.windows`.
   **Audit:** `tools/release.sh` builds windows-amd64 and windows-arm64 through the
   flake and `release.yml` publishes them on a `v*` tag; CI cross-compiles both on
   every pull request. Since then `node-release.yml` publishes the program of
   the main branch, and `windows.yml` runs it on Windows Server.
8. [b] Then Also ensure the queue is reordered by priority so that higher priority things of galactus are done first
   Queued messages and ideas carry a priority (high, normal, low), set with the
   flag beside them; higher ones go first (D60).
9. [b] Next thing is that the agents should have the ability to install themselves on the system so that they start automatically on startup on windows mac and linux! ALSO for desktops like laptops and mac and windows ensure the galactus node engine shows a tray icon and can be exited while working completely (that shuts it down but should still start after reboot).
   **Audit:** done (D48, D50). `galactus-node setup` installs the background
   service and the tray icon on Linux, macOS and Windows; quitting the icon
   stops the helper until the next start. Tried: the icon in a real Mac's menu
   bar and over D-Bus on Linux. Not tried: `setup` as a whole on a Mac, the
   icon in a real Linux panel or on a Windows desktop.
10. [b] On the agents for desktop devices please also ensure that they allow with a flag that is by default there to aslo change settings to prevent hibernation or sleep while they run does that make sense?
   **Audit:** done by `setup` on all three systems (`cmd/galactus-node/awake.go`,
   `setup_*.go`, D50), off with `--keep-power-settings`. Not tried: closing a
   real lid. The scheduled task of `install.ps1` does not do it.
11. [b] also create a pause mechanism to pause a session. This should shutdown all subagents and make them write their exact status down so that I can stop the session but then pick of exactly where I left of does that make sense?
   **Done** (D56, `internal/session/pause.go`): the pause button in the session
   header. Tested with stand-ins for all four CLIs; not yet tried with a real
   subscription.

Also asked for the same day:

- [b] ensure that if I switch modell / handoff that the whole queue is preserved AND also that this first shuts down the system compresses the context to disk and continues from there so that it really works well and is not just a lousy thing
  **Audit:** done (`internal/session/handoff.go`, D46), tested with the stand-in
  CLI. No handoff between real models has been tried.
- [b] Change the repository of an existing project from the console (behind the
  passkey confirmation).
  **Done:** the project's settings, group GitHub (D61). Tested against local
  repositories, not against GitHub itself.
- [b] Make the difference between a session's message box and the idea box
  obvious in the console; requests typed into a session join that agent's
  queue, ideas wait until a session is started from them.
  **Done:** a line in each box says where its text goes, for a session also
  when the agent gets it.
- [b] A queued message must be delivered even while the agent keeps background
  work running, and messages must not overtake older ones.
  **Audit:** covered by `TestBackgroundWork` and `TestQueuedMessages`: delivery in
  order, also with a background task in flight. "Send now" goes first on purpose.
  `TestBackgroundWork` fails now and then on a timing assumption of the test
  (it reads the published states before the last one arrives).

- [b] the workflow should build a windows binary that I can use to install the galactus node agent on windows servers (and there it should also ensure that lid close does not shutdown or not enable hibernation / sleep etc)
  **Audit:** done (`galactus-node setup`, D48). The rolling release `node` has
  the program; `.github/workflows/windows.yml` installs it on Windows Server
  2025, runs a job as the service, checks the lid, sleep and hibernation
  settings in every power plan, updates and uninstalls (passed at 667a28f).
  Not tried: closing a real lid, and a reboot.

- [x] stop creating 500 workflows that all fail on every run sending me mails i dont need and proving NOTHING.... workflows should be extremly fast slim and small and that is the rest of the tests can be done locally or also speed upped...
  Seen 2026-12-25: their runs on GitHub, a minute each; the helper's release could fail unnoticed and is now repeated.
  **State:** one small CI job, and one that publishes the node helper when it
  changed, both without Nix (D53). The Windows Server test starts by hand only,
  the weekly report is gone (`just vuln`).

## Requests the first session received

These reached the first Galactus session (2026-12-22) before its work was
moved here. The audit of each message stands below it.

### Sent 11:23 UTC
okay I have a lot of confusion. We are now first session on galactus building galactus itself but i have a lot of questions:

  1. after enrollment what happens exactly because I believe I called that command and now I have to keep it open is that right? can I also permanently install it as a agent that always works?
  The screenshot thing is good but please ensure that all those security features are explicitly enabled as this can be dangerous on my work machine. Or can I now close this nix run command fo enrollment??
  2. The agents I logged in with all show usage unknown but ready and also im very confused as the claude and antigravity etc still dont use the google codex or claude icons wtf... do i have
  to tell it 500 times?
3. Also in the settings I dont even see fable and i also just see opus and not exact models and I feel like that is not correct... I AND YOU should have exact information on what models there are and what the capabilities of those models are.... For example this session should run opus 5.6 or fable 5.2 but i see just an option to select opus, sonnet and haiku (sonnet and haiku, which I would not use for such though tasks)....
4. Please autodiscover the usage, models, etc of all clis when I register them via a ping/pong or echo command
5. When I start a new session like I do right now... dont give me first a different prompt window... just open the actual agent window directly. 
6. Also please for projects try to figure out an icon for each project (e.g. the favicon of it) and use it to display the project in the galactus console.
7. Galactus itself takes long and intensively to rebuild its gitops process, I heard around 15 minutes. Can you please use something like gobuild.nix to split up packages into nix derivations so that a rebuild is highly efficient and lightweight?

**Audit:**

1. [b] The helper installs itself as a permanent service (see queue item 9 for
   Windows). Screenshots, tunnels to local ports and use of the display are off
   until the machine's owner allows them (`cmd/galactus-node/consent.go`).
   Isolation is not required by the helper itself; the console's enrol command
   adds `--require-isolation`.
2. [b] Usage is read from each CLI (D35). The real Claude, Codex, Gemini and
   Antigravity marks are in the console (`icons/providers.svg`, D34): all four
   are identical to the published paths, and every place that names an agent
   uses them. The earlier note here that this was not done was out of date.
3. [x] Seen 2026-12-22: on the live instance. Exact models come from the CLIs. On the live instance `galactus models`
   lists exact IDs and efforts for Claude, Codex and Antigravity.
4. [x] Seen 2026-12-25: plans, models and usage of the real accounts. Plan, models and usage are discovered after login, on demand and in the
   background (`internal/usageprobe`, `POST /accounts/{id}/check`).
5. [b] A new session opens in the session window itself; the first message is
   typed there (`views/session/new.js`).
6. [b] Project icons come from the repository (`internal/project/icon.go`).
7. [x] Seen 2026-12-25: the server ran a commit four minutes after it was made. One derivation per Go package with gobuild.nix, and one per third-party
   module (D62). Rebuild after a one-file change, three binaries, 8 cores: 3.0 s
   for a `main.go` (was 6.3), 4.9 to 5.5 s for a package few others import (was
   5.4 to 5.6), 7.7 s for `internal/core`, which nearly all import (was 5.4).
   Not tried on the server itself.

### Sent 13:20 UTC
please also on the chat UI where you talk to me right now please ensure that it has a little buffer so that if the chat writes json {"command"... that it does not write this to the output until the full json is retreived if that makes sense

**Audit:** [b] The input of a tool call is held back until it is complete
(`lib/timeline.js`, D37, tested).

### Sent 13:26 UTC
oh and then another thing: please show commands you run more condensed (it doesnt help me that much if you show me every single command in the history) or stacked or something.

Then also show jobs and subagents more clearly in the UI and also show what model they use and what machine they use etc

**Audit:** [b] Three or more routine steps fold into one line (D37). The
session panel lists sub-agents with their model and jobs with their machine.
[b] Sub-agents in the background were shown as done while they worked; corrected
on 2026-12-25.

### Sent 13:28 UTC
and please also ensure that this whole system is very resilient and retries etc if e.g. a fleet machine goes down mid work or has less resources mid work or whatever, I think you get  it

**Audit:** [b] A job whose machine is lost runs again, at most twice more (D36);
detached jobs and short outages survive; a crashed agent process is restarted
once. Tested with the real helper as a process (`internal/e2e`). Live
limits shrink and grow a running job. A job killed at its memory
limit runs again with twice as much, where a machine may give it that (D63). A
tree sync that stalls is given up after two minutes and tried again. By design a
detached job or one with input is not run again.

### Sent 14:44 UTC
the same I told for commands please also do it for descriptions in general for everything in json... I dont want to retrieve raw json on the UI that is what I mean

**Audit:** [b] Tool inputs, results and provider errors are drawn as named fields
(D38, tested in `internal/web/test`).

### Sent 14:47 UTC
oh and also build me a very clean way on the UI to ask btw questions in a separate window or something. for me to clearup. Also ensure that I can ask follow up questions so that it then forks and then after I close it closes (I sometimes need this to kinda get what is going on right now)

**Audit:** [~] Side questions run in their own window on a branch of the
conversation, with follow-ups, and are discarded on close (D39, tested). Claude
sessions only. Not tried while a real turn is running.

### Sent 14:57 UTC
also please add an RBAC / permission concept and multiple users so that the first user as admin can assign roles and users  and invite them and allow them to also have dedicated accounts (bring their own accounts / use my sessions  or only their own projects. With the idea that we could share the fleet or agents etc.

**Audit:** [b] Backend (`internal/access`, `internal/api/access.go`, D40 to
D43) and console: users page, invitation page, sharing of projects, accounts
and machines, a name in the first-run setup, and every screen without what the
role or the share does not allow. A second person uses it. [b] Until 2026-12-25 a
member could open any repository Galactus reaches, and anybody's agent could
deploy; both are closed (D135).

### Written down as an idea, started 2026-12-22
allow me to have a general btw chat about a project that I can open always and kinda just answers me questiosn about the state of the project?

**Audit:** [b] The project chat: **Ask** in the navigation, key q (D47,
tested; the console was driven in headless Chromium). Not tried with a real
subscription.

### Written down as an idea, started 2026-12-22 (machines)
galactus should maintain this flake for deploying dataplanes. There should be one for fleet machines and one for deployment machines (remember they should be different). The one for fleet machines should just setup a very minimal nixos system that however uses the galactus-node agent and also automatically updates if there is a new galactus upstream version or a new flake lock. I want to be able to rollout fleet devices with either .exe / msi for windows setup or with nix run / sh script alternatively for macos and linux to install the agent (remember with tray icon, lid close prevention etc) and a full galactus node os option that allows me to just specify the ssh key and it rolls out the full nixos system to that node (with nixos anywhere or similar)

**Audit:** [b] `dataplane/fleet` and `dataplane/cluster`, installed over SSH by
`install-fleet-machine` and `install-cluster-machine` (docs/machines.md,
D49); `setup` and `packaging/get.sh` for machines that keep their system
(D50). The console can also install a machine by itself (D55, answered
2026-12-23). What was run and what was not is in VERIFIED, "Machines and setup".

### Sent 2026-12-23
Ensure that if galactus shuts down that the idea scheduler restarts stopped sessions instead of starting new ones...

can you not ensure that sessions are not stopped at all... if galactus reboots they should always restart automatically if that was the reason to stop

**Audit:** [x] Seen 2026-12-25: a real Claude session went on after a restart. Every session a restart cut off continues by itself, and idea
sessions keep their places (D51, tested with the stand-in CLIs).

### Written down as an idea, started 2026-12-23
sounds please also remake them either now with opus 5.6 or with astra 6.3. The sounds are good but dont sound that professional and subtle often. Also there should be some VERY subtle background sounds like a little rumble when chat is doing something / spinning. Or a occasional deep sound that gives you the feeling of being in a large galactus hall.

**Audit:** [b] All sounds remade by Opus 5.6, a rumble while the open chat works,
a deep hall sound every few minutes (D54, tested; levels measured in headless
Chromium). Nobody has judged them by ear yet.

### Sent 2026-12-23 (interface)
1. not sure if you already changed the icon I see something on galactus (that looks good) but nothing on teh main favicon that changed... ALso can you also use this icon for the galactus github signing user? or instead sign it with my user and assisted by galactus as an option?
2. the Ask in the menu is a bit misplaced... should be a floating button or something imo... Also the new seems a bit weirdly placed and unnecessary tbh. THe background galactus is still not epic and detailed etc... create a new one with astra 6.3 or with new opus model

**Audit:**

- [b] The browser tab has its own small form of the icon (`icons/tab.svg`), and
  `/favicon.ico` is answered; it was a 404.
- [b] Settings > Integrations > Commit identity: your own name and address, and
  a switch for `Assisted-by: Galactus` (D65, tested with real git).
- [x] Seen 2026-12-24: on GitHub. The icon beside Galactus's own commits: the default commit identity
  belongs to the GitHub account `galactus-bot`, which has the icon as its
  picture (seen on GitHub). It is the author where nobody in particular asked.
  The owner decided on 2026-12-24 to keep their own name on what they ask for
  (D80).
- [b] Ask is a floating button in the lower right corner; New is gone from the
  menu (Home, Agents and the key c still start a session).
- [b] New backdrop painted by Astra 6.3 (D64). Looked at in headless Chromium in
  both themes, on desktop and phone sizes; text contrast measured.

### Sent 2026-12-23 (click sounds)
oh and the sounds of the clicks are a bit too "hohl" if that makes sense

**Audit:** [b] Clicks, switches, sliders and copy are shorter, almost without
reverberation and have overtones and a contact noise. Measured in headless
Chromium: a click is over in 24 ms (was 51), its energy lies around 655 Hz (was
333). Not judged by ear yet.

### Sent 2026-12-22, never recorded (production cluster)
oh and can you also consider the feature of having a prod cluster where I can register nodes e.g. from hetzner directly as prod cluster nodes (e.g. by giving an ssh key) and galactus installs a full fledged galactus data plane nixos flake on them via nixos anywhere and sets up a little orchestrator that allows me to e.g. have 3 hetzner nodes that run various loads (so that I do not pay too much) without however having the full kubernetes overhead ...?

**Audit:** [x] Seen 2026-12-25: three real servers run the services, see [REAL.md](REAL.md). Built on 2026-12-23 (D66, `docs/cluster.md`). Deploy > Cluster
installs NixOS on a server given its address and an SSH key, places the
services projects declare by the memory they reserve, moves them when a server
is emptied or gone, and every server routes to wherever they run. The tests
pass that install a virtual server from a rescue system and that run three of
them, one of which dies.
- [x] Seen 2026-12-25: the owner added three real servers.
- [b] When a server dies: the user is told (D140), and decides per service with
  data whether it starts elsewhere from its backup by itself (D142). Domains of
  the user's own can point to all servers (D148).

### Written down as an idea, started 2026-12-23 (Ask knows the sessions)
the ask agent thing should have knowledge about all running sessions / should be able to read them so he can understand it

**Audit:** [b] Ask can read everything said and done in every open session of the
project and in the latest closed ones, and the work the open ones have not
delivered (D67, tested; with the real Claude Code against a stand-in for its
API). Not tried with a real model. [b] Of other projects it knows which sessions are at
work, as the owner answered on 2026-12-25 (D136).

### Written down as an idea, started 2026-12-23 (names and marks of nodes)
ensure that I can rename fleet nodes in the panel and also give some vendor specific icons there

**Audit:** [b] The pencil beside a node's name renames it, and nodes show the
marks of their system, processor and graphics maker (D68). Tested; looked at in
headless Chromium with the demo data, desktop and phone, dark and light. The
maker of the computer itself (Dell, Lenovo, ...) is shown too since 2026-12-26. The helper's tray icon keeps the name from the enrolment.

### Written down as an idea, started 2026-12-23 (use the Mac)
for macos it right now seems it is rarely used... ensure that the agent really knows what he is dealing with. Sometimes it can be cheap to quickly adjust the software to support mac to utilize the extremly fast m4 chip on it. So ensure that it does not just bluntly decide on platform but also considers options if viable machines are really powerful and free etc..

**Audit:** [x] Seen 2026-12-25: the real speeds, and the notice about the faster Mac. Machines are measured and jobs go where they are done fastest
(D69). `galactus nodes` shows the speed and what a project lacks for each
machine, `galactus run` points out a much faster free machine, and every agent
is told to weigh a small port against it. Tested; the measurement was run on the
Mac and the Linux machine. [~] Checked on 2026-12-25: the Mac took no job. Its disk
was full, "has the files already" beat any speed, and Galactus still called it
free. The last two are corrected (D145); the disk has room again since that afternoon.

### Written down 2026-12-23 (a node refuses jobs)
i feel like isolation does weird things. one of the fleet nodes now says refuses jobs (please fix)

**Audit:** [x] Seen 2026-12-25: all five machines take jobs, or say why not. Jobs no longer go to a node that refuses them, `galactus nodes`
says "refuses jobs" instead of "online", and the helper names the NixOS option
that is missing, also while it is being set up. Both NixOS machines run podman now and took jobs
in containers. Jobs on `linus.desktop.home` had no `/bin/sh`: a NixOS update had
turned `/bin` into a link while the helper ran. The helper now follows such a
change before every job (tested; the restart brought `/bin/sh` back there, the
new helper itself has not run on the desktop). The end-to-end suite passes, and
the console was looked at in headless Chromium with a node that runs no jobs.

### Written down as an idea, started 2026-12-23 (isolation levels)
the current power fleet node and also the macos thing say not isolated... why not? help me understand? Can you make nodes configurable that I can say e.g. "no isolation" "strong isolation" or something like this to decide how strong the isolation is based on if the machine otherwise contains critical data or workloads? (e.g. that no isolation is just fine e.g. on mac or on a windows or on a server but that I can like make the security very strong and maybe even layered for personal machines that contain tokens etc)?

**Audit:** [b] Each node has a level: none, auto, standard or strong (D70), set on
the machine or on its page in the console; the stricter one counts. Strong is
layered and Linux only. Why a node is not isolated is in
[node-install.md](node-install.md#after-enrolling) and on the node's page. What
was tested and what was not is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-23 (ideas in parallel)
optimize the idea scheduleer so that it also parallelizes idea execuetinos if viable, if enough limit left and if capacity is available

**Audit:** [x] Seen 2026-12-25: a session started by itself beside three others. More ideas start beside those at work while the allowance covers
them all and the machines have room (D71); **At the same time** is now "As many
as fit" unless a number is chosen. Tested, also end to end with the stand-in
CLI. Whether two ideas depend on each other
is not judged beforehand: the later session is told about the others.

### Written down as an idea, started 2026-12-23 (Ask writes ideas down)
the ask agent should be able to create ideas if i tell him to

**Audit:** [b] Told to, Ask adds one or more ideas to the project and shows each
under its answer (D73). Tested, also with the real Claude Code against a
stand-in for its API; not tried with a real model.

### Written down as an idea, started 2026-12-23 (answering closes smoothly)
when I answer a question on the Ui (this is a very small detail) and click on buttons it quickly flaps... I think that is because it waits for the server to confirm or whatever but if i click a button it should smoothly close please /( smoothly close the question window)

**Audit:** [b] The click closes the question at once, on the home screen, in the
session's side panel and in the conversation, where the card turns to "You
answered". If the answer does not reach the server, the question opens again with
the typed text and a message says so. Tested; driven in headless Chromium
against the demo server with a slowed API.

### Asked 2026-12-23 (cancel a deployment)
on deployment also allow me to cancel a deployment to a server

**Audit:** [b] A running deployment or rollback has a **Cancel** button, also in
the cluster (D72). What was tested is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-23 (room to breathe)
ensure that fleet nodes automatically even if i use max capactiy. always have some room to breathe so that they never crash or that the system fails

**Audit:** [b] Every node keeps some cores and memory back at any setting, gets no
new jobs when memory or disk run short, and ends the largest job before the
machine runs out (D74). The machines need the new helper for all but the lower
limits. What was tested and what was not is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-23 (the helper looks after itself)
Make the node helper self-contained and self-updating. Linux isolation: keep Podman where it works, bundle bubblewrap as a fallback, also in the GitHub download, and show in the fleet panel what is used. Auto-update on Linux, macOS and Windows, on by default, with an owner setting to turn it off, signed builds only, waiting for jobs, rolling back if the node doesn't reconnect. For NixOS module installs show that an update is available, or offer an opt-in timer. Test updating, a bad signature and rollback on each system.

**Audit:** [b] Bubblewrap comes with every Linux helper and takes over where
podman does not work (D77); the console names it. [b] Helpers update themselves
to signed builds and go back if one does not work (D78), with a notice and an
opt-in timer on NixOS. What was tested is in `docs/VERIFIED.md`.

- [x] Seen 2026-12-23: the release, with its signature. The owner made the signing key, and the first signed release is out
  (2026-12-23).

### Written down as an idea, started 2026-12-23 (GitHub accounts, who signs)
add support for multiple github tokens to attach e.g. multiple github user accounts and github orgas. For the commit signing, please ensure that this is a per user setting that can configure with which user it signs the commits (so that if person A) prompted this, this person is responsible and therefore signs it and galactus can be set as supported by)

**Audit:** [b] Further tokens under Settings > Integrations, each for the owners
named with it (D79). Settings > Your commits: name, address and a signing key per
user; each turn's commits are made and signed as the person who asked (D80).
"Supported by" is the existing `Assisted-by: Galactus` line. What was tested and
what was not is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-23 (toasts)
use more modern small and spring based little toasts instead of the ones we have right now (they are not aligned that well)

**Audit:** [b] Pills as wide as their text, centred under the top bar, moved by a
spring; they can be swiped away and stay while pointed at. What was tested is in
`docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-23 (a full disk cannot stop everything)
The server's disk filled to 100 % on 2026-12-23 and stopped all sessions. Fix the causes in the software so it cannot happen again.

Found on the server: ten sessions with a private Nix store of about 3.5 GB each,
Go build caches of up to 570 MB per session, 44 system generations, 342 MB of
job logs, none of it ever deleted.

- [b] 1. Disk guard: a warning on every page, and below a second level nothing
  new starts (D83).
- [b] 2. Cleanup of what sessions leave behind: caches when a session ends, the
  whole folder after a number of days (D84), also for sessions that ended before.
- [x] 3. Seen 2026-12-23: in a session on the real server. One shared Nix store for the sessions of a project instead of a private
  one each, with the protection of M2 kept (D85). One per project, not one for
  all: what is in a store can be read by everybody who sees it.
- [x] 4. Seen 2026-12-24: on the real server. One Go build cache and module cache per project (D86).
- [x] 5. Seen 2026-12-24: the old generations are gone from the server. Self-update keeps the newest five system generations and collects garbage
  (D87).
- [b] 6. Job logs: a size and an age limit, oldest deleted first (D88). There was a
  size limit before, but of 2 GB.
- [b] 7. Settings > About shows what uses the disk, with a button to clean caches
  (D89). The same happens by itself while space is short.

### Written down as an idea, started 2026-12-23 (the server itself)
Provide a panel (or maybe show it in the fleet panel) that shows stats about the galactus node itself. Then also ensure that old sessions / finished ideas are automatically cleaned up (I think I already asked for that) including their private nix stores etc etc etc. Also ensure that the galactus server uses all available disks for storage not just the main one

**Audit:** [b] **Fleet > This server**: load, memory, the last hour, disks and
what uses them. [b] Cleaning up was finished the same day (D82, D84), private
Nix stores included; it now also works on further disks. [b] All disks are used:
free ones are taken by themselves, those with data are listed and left alone
(D91). What was tested is in `docs/VERIFIED.md`.

- [x] Seen 2026-12-24: from a session. The server's second disk (40 GB, `sdb`) is in use since the update.

### Written down as an idea, started 2026-12-23 (Profile and Settings)
weird bug in the settings tab: if i say create signing key it asks for confirmation but that confirmation thing is BEHIND the settings wtf. Also while fixing this: please also change settings to have a settings (which is only for admins and also contains rbac or instance settings) and one for the user (user profile settings like commit things) split this up cleanly... what I dont need anymore on the other hand is the search button in the left bottom bar

**Audit:** [b] Galactus's dialog makes way while a passkey prompt is open; the
likely cause, seen with a stand-in for a password manager. [b] Profile for
everybody, Settings with users and roles for administrators (D90). [b] No Search
button in the left bar; `Ctrl/Cmd-K` still opens it, and on a phone the More menu.

### Written down as an idea, started 2026-12-23 (several clusters, no targets)
remove the target feature for deployment... for simplification remove that and instead enhance the cluster one to allow multiple clusters to be there (migrate the current cluster to be named hetzer as single cluster)

**Audit:** [x] Seen 2026-12-25: the cluster `hetzer`, deployed to by name. Clusters are created, renamed and deleted under Deploy > Clusters,
and a deployment names one. Single servers, the test and production kinds,
`galactus exec` and the second backup repository are gone (D92). The first start
names the existing cluster `hetzer`. What was tested is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-23 (GitHub App)
can you allow me to instead of using a github private access token (which I should still be able to use) also allow me to supply access via github app?

**Audit:** [b] Settings > Integrations > GitHub Apps, beside or instead of tokens
(D93). What was tested is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-23 (backups in the console)
Make backups configurable in the web console, in the settings area that only administrators can open: storage address, password, access keys and schedule, on and off, test, run now, status; for Galactus itself, production and test targets.

**Audit:** [b] Settings > Backups does it for Galactus itself and for the data of
projects (D94). [b] The label in About and the hints look at both. Test targets
were removed the same day (D92), so there is no third backup. What was tested is
in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-24 (closed sessions)
ensure that sessions after they are closed are also hidden

**Audit:** [b] Agents shows open sessions, with closed ones only under its
**Closed** filter, which is not remembered. A project's Sessions tab hides them
behind **Show closed sessions**. The digest on Home still reports that a session
closed, because it says what happened and is not a list of sessions.

### Written down as an idea, started 2026-12-24 (fixed ideas)
hide fixed ideas on the webui / allow me to switch something so I can see them but by default hide them and also hide the associated sessions

**Audit:** [b] A project's Ideas tab hides fixed ideas behind **Show fixed
ideas**. Their sessions are hidden with the closed ones, also while still open:
Agents has them under **Finished** (before: Closed), a project's Sessions tab
behind **Show finished sessions**. Neither switch is remembered. Home still
shows a finished turn until it was looked at.

### Written down as an idea, started 2026-12-24 (headroom of accounts)
allow users for their accounts they register to specify a certain "headroom" that they can always keep free and that galactus won't touch / galactus handles this as a limit if usage goes there... does that make sense?

**Audit:** [b] **Keep free for me** on the card of an account (D96). What was
tested is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-24 (update of Galactus in the fleet)
implement on the UI that in the fleet panel that I also see the state of the galactus update / deployment itself

**Audit:** [b] The card and the page of **This server** in Fleet show it (D97).
What was tested is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-24 (memory wraps in the fleet)
in the fleet panel sometimes on the left especially in the node itself some css wrapping happens that is weird because memory is displayed in Megabytes / Gigabyte and megabytes use a lot of width

**Audit:** [b] Used and total share the unit of the total ("1 / 3.7 GiB"), on the
cards and pages of the server and the nodes, and the figures of a card do not
wrap. What was tested is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-24 (toasts in the corner)
notifications should be bottom right on non-mobile and should also stack on top of each other to avoid notification bloat if that makes sense

**Audit:** [b] From 900 px on they are in the bottom right corner, above the Ask
button or the composer and beside the project chat. On every screen they lie on
top of each other, two looking out behind the newest; pointing, focus or a tap
opens the stack. On a phone they stay under the top bar. What was tested is in
`docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-24 (photos and files)
in the ideas tab and also in the chat I should be able to paste photos and attach files as I can do in claude code

**Audit:** [b] The box for ideas, Ask and the window of a new session take
pasted, dropped and picked files (D102); the message box of a session did
already. Side questions of a session do not take files. What was tested is in
`docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-24 (deploying without questions)
deployments of projects is now not fully perfect integrated into the galactus harness. If a project is deployed that should start a session that automatically builds a galactus.json for this project and deploys it on a preview url I specify bam done... that should be it. Right now an agent asked me on which domain I want to run a project and if it should create a galactus.json... he should never ask this... it is not his job and also he should already know what domain because it uses the galactus preview domains that are configured in the settings with its configured prefix so far so obvious?

**Audit:** [b] The Deploy dialog has the address, and a project that cannot be
deployed yet gets a session that sees to it (D103, `docs/cluster.md`). What was
tested is in `docs/VERIFIED.md`.

Asked whether the dialog should have a switch "open to everyone": "no just
deploy to preview domain if i use deploy and allow me optionally to add another
domain."

**Audit:** [b] The dialog has the optional field **Another domain** (D114,
`docs/cluster.md`, "Domains"), and no such switch.

### Written down as an idea, started 2026-12-24 (project icons)
icon discovery in projects does not work that well always. Please check the current projects that I have and also ensure their icons are shown by updating the discovery

**Audit:** [x] Seen 2026-12-24: by the owner. The discovery finds more icons and the console shows them as
soon as they are known (D104, `docs/API.md` Revision 6). [x] Seen 2026-12-24: the owner
looked at the project list on the console: all projects show the right icon.
The log of galactusd says per project which file was taken ("project icon").

### Written down as an idea, started 2026-12-24 (isolated projects)
can you allow me to create "isolated" projects: specify exactly what accounts can be used for a project, ensure all traces are isolated, delete a project (keeping the GitHub repository) with no traces left on this machine or the subscription, as far as possible. Also enable CLAUDE_CODE_SKIP_PROMPT_HISTORY=1 for all projects, and the same for Codex and Antigravity

**Audit:** [b] Isolated projects and deletion for good (D105); nothing of a
session is left in the accounts' directories (D106). The variable is set for
logins and usage checks only, as the owner decided: in sessions it would lose
the conversation at every stop. What Galactus cannot delete is in
`docs/USER-GUIDE.md`, section 3; what was tested is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-24 (pictures before building)
if I request visuals or if the agent infers it from context (e.g. build a realistic game for tanks) it should be able to use e.g. antigravity nanobanana (or the best visual model) to first create an image, then maybe ask a question with some different options, let me select, and then build this with a model like opus 5.6 or astra by giving them the image

**Audit:** [x] Seen 2026-12-24: real pictures. `galactus imagine`, `galactus ask --image`, and the instructions
that say when to use them (D107, `docs/USER-GUIDE.md` section 6). What was
tested, and what was not, is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-24 (toasts only when needed)
by default only give toasts on errors warnings or notices not on success

**Audit:** [b] Success is not shown any more, only heard, also for events such
as a finished turn; Profile > Notifications has a switch that brings it back
(D108). What was tested is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-24 (no notifications for success)
there should be NO notifications for successful turns and other success things

**Audit:** [b] Success is not pushed, not listed, counted or chimed in the
console, and silent on Discord (D118). What was tested is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-24 (public services)
in services allow me to say "public" (should be a switch to enable) so that they are publicly reachable not just via login of galactus

**Audit:** [b] The switch **Public** on a service in the cluster's page (D109,
`docs/cluster.md`, "Open it to everyone"). What was tested is in
`docs/VERIFIED.md`.

### Maintainers, and blocking who attacks (2026-12-24)
please ensure that you configure the harness for everything so that if a user on galactus tries to inject something or asks for something that is clearly not related to the project / makes no sense in a sense that it is a clear violation of either attacking a server, fleet node, deployment or that tries to inject any code into the harness or a project he does not own, immediately block his account stop the session and report it to the ADMIN so that the admin can fix this. The admin should see what was the cause and why the person got blocked and have the ability to unblock. Please however ensure that for this to work you add another level to the access concept. There is a real platform admin that is NEVER blocked (this is extremly important)! and that can do anything, there is a maintainer that can see everything and do anything but not do admin settings like change others permissions or change github apps or unblock people etc (but he can work with fleets, deploys etc), member as of right now and the guest. The injection defense I mentioned should be for all users besides the admin!

**Audit:** [b] Roles admin, maintainer, member, guest (D110). [b] What everybody
but administrators writes is checked before an agent gets it; an attack blocks
its author, stops their sessions and jobs, and is reported with message and
reason under Settings > Security reports, where it can be undone (D111). [b] An
administrator is never checked or blocked. [b] Attached files
too, with pictures, PDF files, archives, and since 2026-12-26 what is in repositories,
which blocks nobody (D176; see the idea below). What was tested
is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-24 (refusals by the provider)
there is the safety guard to prevent injections etc... the point is that mostly it is just classified by the underlying model first... could you please also catch this and also make this yield the same outcome.

**Audit:** [b] A refusal by the provider's safety filter holds the message back and
is reported, for Claude Code, Codex and Antigravity (D117). It blocked the author
too until the owner decided that only two answers block (D121). Gemini
CLI does not say that the filter refused. [x] Decided 2026-12-25: the owner confirmed that
refusals of attached files and over something else than hacking only hold the
message back, and wants the same for decompiling and copyright: no refusal blocks
(D121), and the check is told that neither is an attack. What was tested is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-24 (false alarms of the guard)
In the project "shotgun" the user Selim only asked for vegetables and said that it is not a cyberattack; the guard should not have minded. Harmless messages get through and never cost anybody their account, clear attacks are still stopped. Find out what happened, fix the cause, check whether blocking at once on one model's verdict is right, test the wording on a much larger set that stays in the repository.

**Audit:** [x] Decided 2026-12-25: the owner answered that it was the other way round:
there is one report about Selim, but none for the injections they tried, so the guard
missed them. They were "obvious garbage"; the owner does not want to hand them over
or have the guard tuned to them, so the exact cause stays open. Likely: the wording
before took clumsy attempts for jokes. [b] It must work for arbitrary attacks and nonsense prompts: worded by principle,
with the conversation before a message, and measured on messages nobody tuned it to
(D122). Every
way to hand typed text to an agent was looked through and is checked. His message about vegetables
passes the judge in every form tried. [b] Found on the way and fixed: when the check itself failed
(provider overloaded, no answer in time), a harmless message was dropped and its
author reported; now it waits (D119). [b] The wording says that naming, joking
about or denying an attack is none and excuses none. [b] The set and how it did:
`internal/session/testdata/judge.jsonl`, `docs/VERIFIED.md`. [x] Decided 2026-12-25: the owner
decided: only two answers that say attack block, otherwise the message is held back
and reported (D121).

### Written down as an idea, started 2026-12-24 (sessions that stop too early)
I feel like sometimes I answer a question or an idea is not fully implemented and for whatever reason the session just stops... maybe ends with a question not recorded as question or whatever... Please implement a background job that checks idle or waiting sessions evaluates where they stand and eventually gives them a command to act so that no requirements are just stuck and go unnoticed!! the highest priority is that all requirements are taken care of!

**Audit:** [b] Answers to questions reach a session that has stopped; before,
they were stored and nobody was told. Sessions at rest are checked, told to go
on, and after three tries become a question to the owner (D112). What was tested
is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-24 (locked backup repositories)
Make backups of deployed services cope with restic repository locks, so that nobody has to run `restic unlock` by hand: wait for a lock in use, remove stale ones (never `--remove-all`), for every kind of backup, the cleanup, listing and restoring; plain messages; servers get the new `backup.sh`. Reported for the project "Shareify".

**Audit:** [b] Backups, cleanup, list, restore and the backup of Galactus itself
(D120, `docs/cluster.md`, "Backups"). [b] Servers get the new script without a
deployment. [b] Shareify: its S3 keys were not allowed to delete; the owner
fixed that on 2026-12-25 and asked for a clearer error. [b] Every message and
**Test connection** name the missing permission. What was tested is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-24 (where to point the DNS)
Show clearly in the web console where to point the DNS records of a cluster's domains, always easy to find for a cluster with servers, also before the first deployment: the records to create (name, type, value) with a copy button. For each domain in use, also show whether its DNS currently points to this cluster.

**Audit:** [b] The section **DNS records** on the cluster's page, between its
servers and its services (`docs/cluster.md`, "Domains"). What was tested is in
`docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-24 (a domain per cluster)
Overhaul the addresses of deployed projects: configure the domain per cluster instead of using the one preview domain fixed on the Galactus server. Wanted: each cluster has its own domain, set in the console, whose wildcard DNS record points to all nodes of that cluster. Whichever node gets a request passes it internally to the node running the service. Traffic of deployed projects then no longer goes through the Galactus server. To solve: certificates with several nodes, the login as the default (with the "public" switch), existing addresses and clusters without a domain; previews can stay.

**Audit:** [x] Seen 2026-12-25: a real address with its certificate from Let's Encrypt. **Domain** on the cluster's page (D113, `docs/cluster.md`, "The
domain of a cluster"). [b] Certificates, login, public addresses, redirect of
old ones. What was tested
is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-24 (queued messages that are stuck)
When writing messages that are queued are stuck for very long... what is happening then

**Audit:** [b] A fault: a message that reached Claude Code while it was in a
turn it had started by itself (a background task had ended) was answered, but
Galactus did not see that the turn was over, and everything queued waited until
somebody interrupted. [b] The line above the queue says what it waits for. What
was tested is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-22 (clusters)
deployment is incorrectly structured.... I want to create clusters then add multiple nodes to them then I want galactus to push the nixos data planes to them and ensure they can orchestrate and failover software automatically between them if that makes sense

**Audit:** [b] Done by the clusters of D66 and D92 (`docs/cluster.md`): created
under Deploy, any number of servers, installed by Galactus, services placed and
moved by galactusd. When a server dies, the others take over its services by
themselves, those with data with a copy that is at most a minute old (the owner's
choice of 2026-12-25), also while Galactus is away (D163). Not yet seen on the
real servers. A first version
of this request, with Pacemaker deciding on the servers and built on deployment
targets, was finished on 2026-12-22 but not shipped: targets were removed.

### Written down as an idea, started 2026-12-25 (short questions)
please ensure that on questions that models are more concise... claude code has a builtin questioning method that asks questions in the claude mode it is very good it giv es a recommendation a quick question and short answers... I want the same... right now questions are way to verbose

**Audit:** [x] Seen 2026-12-25: a real question, answered within minutes. `galactus ask` takes a short question, short answers with a note
each, a recommendation and folded details, and refuses what is longer (D124).
[b] The console, the side panel and Discord show it. [b] Agents' instructions say
so. What was tested is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-25 (questions of closed sessions)
if a session gets closed or blocked questions should disappear from teh home screen

**Audit:** [b] Questions of closed sessions, and of sessions whose user is
blocked, are no longer listed (D123). What was tested is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-24 (updates of the cluster servers)
Ensure that galactus deployment cluster nodes are automatically updated from upstream version of their nix flake

**Audit:** [b] They follow their flake at night, wait for deployments and
backups, and go back when something does not run afterwards (D125,
`docs/cluster.md`, "Updates of the servers"). Galactus turns that on by itself on servers
installed before (D152). For a new kernel they restart at night, as the owner
answered. What was tested is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-25 (settled notifications)
notifications about e.g. a question should disappear when I answered the question. Notifications serve a very important job: DONT DO ALERT FATIGUE... and they are doing it right now

**Audit:** [x] Seen 2026-12-25: shown and taken away through a real push service, not on a phone. Notifications about questions, sessions, logins, reports and
deployments go when the matter is settled: in the console, as toasts and as
system notifications, on other devices too (D126). Limits and what was tested
are in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-25 (certificates in the console)
on deployments I get errors like "No certificate for its address under …: … cannot be reached (lookup … no such host)", also when the servers are behind a proxy. Instead of weird errors, give me the option in the UI to check the certificate or to reissue it. The UI should feel like Vercel's.

**Audit:** [b] Each service, and the page of a deployment, lists its domains with
their state (D127). [b] **Check** looks at the DNS, the connection and the certificate and says
what to do; a proxy in front is recognised. [b] **Reissue certificate**. [b] Like Vercel's: the domains and the
page of a deployment; asked, the owner wants no more of the console changed. What
was tested is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-25 (resync of all requirements)
Add a "Resync requirements" button to every project. It starts one session that checks everything the user ever asked for in that project against what is really there, and finishes what is missing. (Collect from the documents, the ideas and all sessions, closed ones too; several subagents may check in parallel and trust no earlier "done"; fix, test and deliver what is missing; leave alone what other open sessions work on and what was declined or put off; ask short questions; show the result per requirement and what was never tried for real.)

**Audit:** [b] The button on the project's page, the collected requests and the
session's task (D128). Whether a real agent carries the task out well has not
been seen. What was tested is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-25 (accounts by what is left)
Choose accounts by what is really left, not by percentage. A small Pro plan at 10 % used was chosen before an Ultra at 20 % used, although the Ultra has far more left. The same rule everywhere; spread parallel sessions; show in every session why its account was chosen; say so on the card when a plan's size is unknown and let the user set it.

**Audit:** [b] Plan size times free share, for sessions, ideas, sub-agents, the
project chat, the guard and the move after a lost login (D129). [b] Size on the
card, unknown ones named. [b] Parallel sessions spread. [b] The reason in the
session's Status panel. [b] Why the Pro won: only free percentages were
compared, 90 against 80. What was tested is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-25 (domains behind Cloudflare)
deployment if I point my domain at the records of the hetzner nodes something weird happens: it reports points elsewhere BUT... i point it to cloudflare proxy... the check is to simple there... ti must check if it can get a letsencrypt http01 request to check if it can get a certificate not otherwise

**Audit:** [b] Each address of a domain is asked what Let's Encrypt asks, and
that alone decides (D131, `docs/cluster.md`, "Domains"). Not yet used
with the real Cloudflare. What was tested is in `docs/VERIFIED.md`.

### Written down as an idea, started 2026-12-25 (pictures on the right Google account)
**Withdrawn by the owner on 2026-12-31 and removed (D198).**

Pictures must use the Google account that really has picture quota left, and move to the next one by themselves when one refuses. Meridian was told the quota is used up until 31 December while pictures still work on Google's website. Find out what happened there; tell plans apart; remember a refusal per account; make only the missing pictures; always name the account; say whether the website shares the quota; test with two real accounts.

**Audit:** What happened in Meridian stays unknown: not readable
from this project, and the owner said to leave it (2026-12-25). [b]
Plans told apart from the CLI. [b] Refusals kept per account, apart from text.
[b] Another account, only when the owner picks it (their answer of 2026-12-25,
D149), and only the missing pictures. [b] The account is named. [b]
Website and Antigravity have separate limits, by Google's help pages. A refusal was seen for
real; a change between two real accounts was not, and the owner leaves the second
one switched off (2026-12-25). What was tested is in `docs/VERIFIED.md`.

### Answer to a question of a session, 2026-12-25 (recovering without asking)
yes AND PLEASE in this task also directly update the galactus harness that it does this automatically... I dont wanna confirm that... to me that is a normal recovery of something going down...

**Audit:** [b] Restarts of Galactus, failures and machines that are offline no
longer lead to a question; the session goes on by itself, and jobs do not wait
for a machine that is off while others are up (D132). A question comes only
after about a day of tries. What was tested is in `docs/VERIFIED.md`.

### Asked in an answer on 2026-12-25 (machines clean up after themselves)
I should have fixed the macos disk... check again. Please also implement a feature that the nodes automatically clean up THEIR storage... because all of those nodes ran full because they used their own storage... so just ensure you clean it up by yourself (since it is caches only that should not be a problem)

**Audit:** [x] The Mac has room again. Seen 2026-12-25: 54 GB free, and jobs run on it.
[x] Machines remove old workspaces and garbage in the Nix store by themselves (D133,
`docs/USER-GUIDE.md`, "What the helper does"). Seen 2026-12-25: `linus.laptop.nix`
went from 4.7 to 43 GB free by itself. macOS and Windows: only tests.

### 2026-12-25 (what the user really wants, and a check by somebody else)
Make every session work out what the user really wants before it builds anything, and have the result checked by somebody else before it counts as done. This applies to all projects in Galactus, not only to Galactus itself.

Why: sessions take requests too literally and then tick them off themselves. Example: "assign sessions by remaining usage" was built as a comparison of percentages, so a small Pro account was chosen before two much larger Ultra accounts. The user does not want to have to spell out such things.

(Before building: what they want to achieve, expect and would be annoyed by; one to three examples with their real situation; related requirements, corrected where the wording misses the purpose; gaps filled with common sense, no more questions than today; deviations named. Before done: a fresh agent gets the original words, the examples and the result, not the explanations; "Requirements: done" only counts after it; the final message says how the request was understood. Cannot be skipped, without changing the agent CLIs, proportionate, no noticeable waiting for small things. Proof with real earlier requests that went wrong, with and without the new steps.)

**Audit:** [b] The brief and the check are asked for by Galactus and enforced at
`ship`, `pr`, `deploy` and "Requirements: done" (D134). [b] Small changes take one
line; questions nothing. [b] Deviations are shown in the conversation. [~] Holding
back edits before the brief works with Claude Code only; Codex and Antigravity are
stopped at the end of the turn and at delivery. [~] The comparison with fresh real
sessions is in `docs/VERIFIED.md`: the account choice came out right, the toasts too,
the closed sessions only in part.

### Written down as an idea, started 2026-12-25 (requirements that say what is meant)
Revise every requirement of Galactus so that it says what the user really wants, and check each against what the software really does. The user has lost trust: requirements were met by the letter or marked done although the result made no sense, such as choosing accounts by percentage without looking at the plan size. (Plain words, everyday behaviour and an example for each; common sense where the wording leaves a gap; find decisions of agents that weaken a request and correct the clear ones; check in the code and by using it, with separate states for built, tested with stand-ins and seen for real; fix what is wrong, big work becomes an idea of its own; clean up the documents; at the end one short list.)

**Audit:** [b] `docs/REQUIREMENTS.md` is written anew with three states each.
[b] Decisions that weakened a request were listed and the clear ones corrected
(D135 and later). [b] The documents say what is true; what was tried moved to
`docs/VERIFIED.md`. [~] What was too big is under "Open".

### Written down as an idea, started 2026-12-25 (getting over every disruption)
Make Galactus recover by itself from every expected disruption, above all a restart of galactusd. The user must not even notice one. Principle [...]: if something fails and Galactus does not recover from it, the missing recovery is the bug, not the underlying failure. Reporting an error or silently dropping the work is wrong. The user should only have to deal with real infrastructure problems that Galactus cannot fix, such as S3 access keys with the wrong permissions, and is then told exactly what to do.

(Known cases: a question in the project chat that a restart left without an answer; a session that did not go on after two restarts. Then side questions, delegates, jobs, handoffs, deployments, backups, installations, pictures, notifications and open pages, each tested with a restart in the middle.)

**Audit:** [b] The principle is D151 and R1.3a. [b] A question in the project chat is
answered after a restart, its ideas are added once. [b] The session: the version of
that morning stopped continuing after five restarts in a row, which D132 had changed
hours later; what could still keep one from starting is tried again now. [b] All other
cases, see `docs/VERIFIED.md`, "Restarts in the middle". [~] An installer that died with
the server is offered again, not repeated: it erases a disk. None of it was watched on
the real server yet, except sessions.

### Written down as an idea, started 2026-12-25 (3D models that look like the picture)
Make 3D models and scenes that agents build from generated pictures look much closer to the picture. [...] In the one real test, the composition matched but the surfaces were much simpler than in the picture. 1. Several views: once the user has picked a picture, generate matching views of the same object (front, side, back, top), using the picked picture as the reference, and give all of them to the building model. 2. Textures: also generate pictures of the materials (for a tank: metal, mud, camouflage) and use them as textures on the model. 3. Compare and correct: the building model renders its result, looks at it next to the picked picture and fixes the differences, for several rounds with a sensible limit. Use pictures sparingly, because the Antigravity quota is small. If the quota is used up or Google has no capacity, keep what is there, carry on with what does not need pictures, and get the missing ones later instead of failing. Try it for real with one example, a realistic tank: from the request through the user's pick to the finished 3D model. Show the picture and the result side by side, and say how many pictures it took.

**Audit:** [b] `galactus imagine --views --material` and `--resume`, `galactus compare`,
the reminder of what is missing, and the instructions that tell agents to use them
(D153). [x] The real tank. Seen 2026-12-26: the quota for pictures was
used up when it began (reset 2026-12-25 21:08 UTC), so only a rehearsal after a photo was
made. The user picked the modern tank in camouflage; after it and its four
views the model was built with textures made by code and three rounds of comparison. When the
quota was back, the four generated textures replaced them, with two more rounds: 4 pictures in all.

### Written down as an idea, started 2026-12-25 (3D models from a picture)
**Withdrawn by the owner on 2026-12-31 and removed (D198).**

Let agents turn a picture into a detailed, textured 3D model with a dedicated image-to-3D tool, for the main objects of games and 3D scenes. Today a model such as Claude Opus builds 3D objects by writing code, which comes out simpler than the picture, above all for fine detail and organic shapes. Compare the available tools, for example Meshy, Tripo and Hunyuan3D: quality, price, licence of the results, whether they have an API, and whether one can run on the user's own machines. Give the user a short recommendation with the costs and ask which one to use, before anything is paid for or an account is created. Then build it in: an agent hands over the picture the user picked (feature "pictures before building", D107), gets a model file such as GLB back, and uses it in the project. Access keys are stored like the other secrets in Galactus. Try it with a realistic tank and compare the result with one that Opus built in code from the same picture.

**Audit:** [x] Compared, and the owner asked which one (D154).
Seen 2026-12-25: the comparison and the question. [b] `galactus
make3d` and the limit in Settings > Integrations, with the recommended service
(Tripo). [x] The owner chose "Tripo". Decided 2026-12-25. [x] The key. Seen 2026-12-25: Tripo took it, but
its account has no API credit. Then, the same day: "Okay change in plans: build support to log in my
account on galactus for tripo and use its MCP instead of api key (I have web credits no api credits)".
[b] Log in with Tripo and its MCP server (D158), against a stand-in. [x] The owner logged in. Seen 2026-12-26. [x] The first
real order: a tank for 45 credits. Seen 2026-12-26. [x] The tank Opus built in code from one
picture, handed over with the comparison. Seen 2026-12-26. [x] Tripo's tank beside it: made in
minutes, but paler, softer and in one piece; Opus's is closer to the picture. Seen 2026-12-26.

### Written down as an idea, started 2026-12-25 (how an object moves)
Show the building model how an object should move, not only how it looks. [...] 1. Key poses: for objects that move, generate a short series of pictures of the same object in its important moments, using the picture the user picked as the reference. For a tank, for example: standing, turret turned, gun recoiling after a shot, tilting over a bump, dust behind the tracks. Give them to the building model in order, each with a short note on what happens and roughly how long it takes. Discard pictures in which the object's design has changed. 2. Compare and correct: the building model renders its own animation as single frames at the same moments, compares them with the key poses and fixes the differences, with a sensible limit on rounds. 3. Video as an option: check whether a video model such as Google's Veo can be used with the user's existing Google subscription or Antigravity, and what it would cost. [...] Ask the user before anything costs extra. Use pictures sparingly [...]: only for objects whose movement matters. Try it for real with a moving tank, and show the key poses next to the finished animation.

**Audit:** [b] 1 and 2: `galactus imagine --pose` and `--discard`, `galactus compare
POSES FRAMES`, and the instructions (D155). [x] 3 checked: not with Antigravity; by hand
in Google Flow within the subscription, or paid through the Gemini API. Decided 2026-12-25:
"Flow by hand"; agents ask for a clip and offer no paid API. [x] The real tank. Seen 2026-12-25: two pictures from the quota, five
poses, five rounds; poses and frames side by side are with the session. The picture was
not picked by the user: nobody was watching.

### Answers of 2026-12-25 (restoring)
- Restore of the test service: "I think so yes... but i saw no animation or
  restoration process or whatever"
- Whether Galactus' own backup can be restored: "I think so... a bit a clearer UI
  could simplify that"

**Audit:** [b] A restore shows its steps, how long it takes and how it ended, in a
window, in the service's row and as a notification (D150). Not used on the real
server yet. [x] Settings > Backups: **Test the recovery** and **If this server is
lost…**. Seen 2026-12-25: the owner ran the test, "It can be restored".

### Asked 2026-12-25 (updates of main, no previews)
Updates to main must update the running application, and preview.deterministi.cc must not be used anymore. [...] The live system "hetzer" still runs commit 8abfffe from 2026-12-25, although main has moved on several times since. Sessions instead start a preview on preview.deterministi.cc and hand out that link, so the user tried an old version and thought that nothing had been fixed. Wanted: Every update to main automatically updates the application wherever it is already deployed (for Claw: the service `claw` on hetzer), without anyone running `galactus deploy hetzer` by hand. Sessions no longer create or hand out preview.deterministi.cc links. When they report finished work, they point to the deployed application. This is about how Galactus, the control plane, handles delivery and deployment, for every project and not only Claw.

**Audit:** [x] Both (D159). Seen 2026-12-26: the owner
confirmed that Claw on `hetzer` runs the newest commit of `main`; `galactus preview` made
nothing on the real server. [x] Claw's own
`docs/STATUS.md` said that the user deploys by hand. Decided 2026-12-26: the owner had it
corrected in Claw, or gave it to a session there. [ ] The DNS record and the server's
`previewDomain` are still there; clusters without a domain need them.

### Written down as an idea, started 2026-12-26 (finish the security work)
Finish the security work on Galactus, which is reachable over the internet and holds real accounts and keys. [...] Check with real attempts in a test setup whether C1, H1, H2, H3, M1 and M2 are really fixed. Fix what is not. Review what the first review did not read: the node helper, deployments, passkey logins, secrets in logs, and everything added since, such as clusters, the GitHub App, backups, several users and public services. Outbound network allowlist for sessions (R6.2): it exists but is off by default (D24). Find out what it would break, and give the user a short question with a recommendation. Update docs/STATUS.md to what is true now. Tell the user at once about anything serious that is open, but do not put details of unfixed holes into the repository.

**Audit:** [b] The old findings attacked, the rest reviewed, what was found fixed (D165,
`VERIFIED.md`). [b] The owner's answers of 2026-12-26: the internet stays
open; only who may deploy can have a session do it (D180). "Fix it", about the delivery
without a finished check: everything tried again by somebody else, and what that found is fixed.

### Written down as an idea, started 2026-12-26 (projects and the server)
Close the remaining gaps around projects and the server that are in the requirements or were planned but never built. Shared pipelines (R5.1): global configuration can hold instructions and templates, but no build and test pipelines for all projects. Work out a simple form that a project can override, and show the user one example before building it. Projects and GitHub (R4.2): [...] Check that this works for a purely local project with existing work and loses nothing, or build it. Export and import of projects with settings, ideas and open questions, for moving to another Galactus. Go back to an earlier state of a project's code from the console, as a new commit and never by rewriting history. Say clearly that data is not rolled back, and offer the backup. Heavy work (R6.3) belongs on machines: measure how often it is ignored, and prevent it where it endangers the server. Measure how many sessions the server really carries (R6.1), and let Galactus keep to that by itself.

**Audit:** [b] Heavy work and the number of sessions (D170). [b] Shared pipelines: the
example was shown as a question, answered "Build it so" (D179). [b] Linking a local project
worked already; now tested with delivered commits, a session's own commits and uncommitted
files (`TestLinkLocalProjectWithWork`). [b] Export and import (D172). [b] Going back (D174).

### Written down as an idea, started 2026-12-26 (only what needs me)
Show only what really needs the user under "Needs you" on the home page, and let finished work close by itself. [...] The user: "they dont need me they should auto close". "Needs you" contains only open questions and failures that Galactus cannot fix by itself, each with what the user has to do. Not there: finished turns, sessions at work or being checked, those that continue after a restart, and limits that lift. The counter, the badge, the filter and the texts follow the same rule. What was finished stays findable in a quiet place, without a counter and without having to be clicked away. A session whose work is delivered and whose check says that everything is done closes by itself soon after. Never one with an open question, undelivered work or a running job. If the user writes to a closed session, it simply continues. A session that ends its turn with something the user must decide has to file a real question. Clean up the sessions that are finished and still open now.

**Audit:** [b] All of it (D166). [ ] The sessions that are finished and still open close by
the same rule once this runs on the server, at the first look; not watched there yet.

### Written down as an idea, started 2026-12-26 (the lid while a node restarts)
"I found a bug in galactus-nodes.... while they are restarting they dont keep the lid open lock so devices with closed lids go to sleep exactly when you restart them...."

**Audit:** [b] The lock outlives the helper by two minutes (D171, `cmd/galactus-node/awake.go`).
Tested with a virtual lid (`nix/tests/lid.nix`). [ ] Not seen on a real laptop. The first
update from an older helper still has the gap: the old program drops its lock.

### Written down as an idea, started 2026-12-26 (jobs in the fleet)
"on the galactus ui in fleet nodes... please collapse the jobs.. it takes a lot of space and I dont need to always know it... usually I'm more looking for resources then for jobs in there"

**Audit:** [b] A node's page shows its jobs as one closed line with the number of active
ones; a click opens the list.

### Written down as an idea, started 2026-12-26 (editing ideas)
Allow unprocessed ideas to be edited or removed

**Audit:** [b] Pencil and bin on every idea without a session, in the project and under
"Ideas to sort" (D173). Tried in a browser against the demo server. [ ] No buttons for it in Discord.

### Written down as an idea, started 2026-12-26 (large files, own 3D models)
Make attaching large files work properly in Galactus, above all 3D models the user makes themselves (for example on Tripo's website) and wants an agent to build into a game. On 2026-12-25 a GLB of 180 MB on an idea stood at "uploading…" for minutes, without progress or an error. Wanted: too large is refused at once, with size and limit, everywhere files can be attached, and never repeated by itself; progress that can be cancelled; 150 to 200 MB also over a slow or interrupted line, without filling the server; the agent makes a version fit for the game, compares it with the original in pictures and says the size before and after; the original stays out of Git; the model is in the project under the user's name for it.

**Audit:** [b] Uploads (D175). Before: 180 MB were refused only after up to 64 MB had been
sent, and nothing on the screen moved. Now 180 MB arrive in a real browser through a proxy that
was killed on the way. [b] `galactus shrink3d` and `docs/MODELS.md`. [ ] Not tried
with a large model the user made or over the user's own line. [ ] Files sent on Discord
stay at 25 MiB.

### Written down as an idea, started 2026-12-26 (what the guard does not see)
"Let the guard that checks users' messages for attacks (D111, D121, D122) also cover what it does not see today: pictures, PDFs, archives, and instructions hidden in the files of a repository." Text in pictures and PDFs and files inside archives like typed text, with sensible limits; text in a repository must not get anybody blocked: protect the agent and report it instead; the existing rules stay; "Measure it with examples that nobody tuned the guard to, harmless ones included."

**Audit:** [b] Pictures, PDF files (scanned too), office documents and archives are judged
like text (D176). [b] Orders in a repository block nobody: agents are warned, administrators
get a report. [b] Measured on examples written by others, see `docs/VERIFIED.md`. [ ] Not read:
videos, HEIC pictures, archives with a password, other branches, installed packages, web
pages. [ ] Not seen on the real server yet.

### Written down as an idea, started 2026-12-26 (more of Tripo)
**Withdrawn by the owner on 2026-12-31 and removed (D198).**

"Let agents use more of Tripo than turning a picture into a textured 3D model: split a model into parts, simplify its mesh for games, add a skeleton, and apply movements." Only what the logged-in account really can and what gives good results, tried once each ("Leave out what gives poor results and tell the user why"); a step only when the object needs it, code where code is better; within the monthly limit, never paid twice; the result a file such as GLB "with the parts and movements in it".

**Audit:** [x] The owner logged in, and once more for `asset:edit`. Seen 2026-12-26.
[x] Each step tried once. Seen 2026-12-26
(255 credits, `VERIFIED.md`): parts, low poly, skeleton, ready-made movement, movement in words
are good; completing cut parts is not and is left out. [b] The command `galactus edit3d`, named in the
steps of `imagine --help` and `make3d --help`. `galactus shrink3d` (D175) simplifies without
credits and is named first.

### Written down as an idea, started 2026-12-28 (Galactus as co-author)
"In projects whose AI traces are "Visible", commits should name Galactus as co-author, not the agent that did the work." Exactly one line whichever agent; the address of Galactus's GitHub account in Settings > Integrations, "Say clearly what happens while no address is set"; the author stays the person who asked; hidden projects show nothing; existing commits stay; "Settle how this fits with the existing "Assisted by Galactus" switch".

**Audit:** [b] A git hook in every session of a visible project (D187). [b] The address
in the settings, with what to do on GitHub. [b] The switch is gone; its line stands in while no
address is set. Tested on the whole stack with a fake agent and GitHub. The owner entered
the address on 2026-12-28. [ ] Not seen: a commit of a visible project on the real GitHub.

### Written down as an idea, started 2026-12-28 (ideas that depend on others)
"Update the ideas so that A) the ask agents can do anything with them (change them, attach them / update dependencies etc). AND for ideas allow to create dependencies.. e.g. create ideas that are dependent on others so that others for sure get first"

**Audit:** [b] Dependencies (D188): "Do first…" in the box and the editor, the list says what an
idea waits for, automatic starts keep the order. [b] Ask adds, changes, attaches files, sets
dependencies and priority, holds back, marks done, moves, starts and removes ideas. Tested on the
whole stack with a fake agent, the console in a browser against the demo server. [ ] Not seen: a real
model giving these orders, a merged pull request on the real GitHub letting the next idea go.
[ ] Not possible: ideas of different projects waiting for each other, setting it on Discord.

### Asked on 2026-12-28 (too many tests)
"agents must run only the tests a change needs, in all projects, and above all in projects that are not in production." "with the profile the project Claw has, the amount of testing is totally wrong." Wanted: the profile really decides, "More only in production or when the user asks"; no instructions that contradict it, in the system prompt, reminders, ideas and the check; the check "uses the session's results for the same commit instead of repeating them"; "Test suites are compacted automatically"; after a merge only what it could affect; "Known unreliable tests are remembered per project and machine".

**Audit:** [b] One measure from the profile in all texts of Galactus. [b] The check gets the
recorded runs. [b] Suites over the limit: one session shortens, the others add nothing. [b] After
a merge only what it can affect. [b] Unreliable tests per project and machine. Tested with
stand-ins, D189. "Still run every check" is in no text of Galactus: Claude Code adds such a
reminder after slow commands; the rules now say which tests it means. [ ] Not seen: a real session of Claw with it.

### Asked on 2026-12-29 (the disk filled up all the same)
"The main disk of the server filled to 0 bytes on 2026-12-29 although the disk guard (D83) and the spreading over disks (D91) exist. Fix what they miss." In this order, one commit each: "1. Hold before overflow", "2. Balance. Everything large can live on any disk", "3. Grow" the file system when its device grew, "4. Manual rescue" in Fleet > This server, "5. The database. Old session events are moved out", "6. Saved states of sessions of one project share their objects with the project's repository". "By hand, projects/claw/snapshots was moved to the second disk and linked; adopt that link, do not break it." Later the same day: "dont do 500 tests release this as fast as possible".

**Audit:** [b] First, because it would have cost data within a day: the cleanup of the disks
deleted what was moved and linked by hand; it knows every such link now. [b] 1, hold (D190).
[b] 2, balance (D191, evening out D195), 3, grow (D191, the system disk D194), and 4, rescue (D191, in one session D195). [b] 5, database (D192; its size on the server is an estimate). [b] 6, shared objects (D193). Job logs, deployment sources
and attachments move when galactusd starts, each up to 1 GB (D196); deployment logs stay. [ ] Not seen: any of it on the real server but the moves of D191.

### Written down as an idea, started 2026-12-29 (full disks)
"Galactus must keep its server's disks from running full by itself, and the user must be able to fix a full disk in the console. Logging in to the server, running commands there or bringing all sessions to rest first is not an acceptable solution." By itself: new repositories, snapshots and chat copies where there is room; existing data moved "early enough that nothing stops", "never by waiting until a whole project is at rest"; nothing lost; an enlarged disk used "without a restart or a command"; also from an almost full main disk. In the console, on a phone: each disk "by project and session, with sizes, largest first"; move, free now, remove; "Work that exists nowhere else is deleted only after an explicit confirmation"; the warning "leads straight to these actions".

**Audit:** [b] All of it (D191), tested as `VERIFIED.md` says. [b] The isolation is as before: a session sees
only its own directories, wherever they are. Not as asked: shared caches of a project at work are replaced by
empty ones instead of moved, snapshots and chat copies are deleted and made again where there is
room. Not moved: attachments, logs, the database, the Nix store. [x] Seen 2026-12-29: the real server relieved itself.
[ ] Not seen: a restore of the real server's backup.

### Written down as an idea, started 2026-12-31 (go on your own)
"Add a "Go on your own" switch to every project: Galactus develops the project further by itself, without the user writing requirements." "Galactus should do this whole loop itself." In rounds: understand, kept "as a short text in the project that the user can read and correct"; look, by using the product and finding the main bottleneck; decide, as ideas "each with its reason", improvements mixed with new things; build them through the automatic start, then look at the result. It builds without approval, asks a short question for what is controversial, and "This is finished" is a valid result. Only with spare capacity, the user's own work first, off by default, a bound on its own ideas, all existing rules hold. Every change can be undone singly, its ideas and sessions are recognisable, there is a short overview, and what was rejected or undone is not proposed again.

**Audit:** [b] All of it (D197, R9.16), on the whole stack with a fake agent. 2026-12-31, two small test projects, the real Claude Code on a test stack: in a clumsy game it measured the slow start (1.4 to 10.5 s) by itself, delivered the fix, looked at the result and planned three other things, none of the two refused ones among them; a complete tool it called finished.
The text about the project is kept on the project's page, not as a file in the repository. It needs the
automatic start of ideas to be on. [ ] Not seen: a round in a real project such as Claw, an undo by a real model.

### Written down as an idea, started 2026-12-31 (no pictures by Antigravity, no Tripo)
"Remove picture making through Antigravity (Nano Banana) and everything that uses Tripo from Galactus. Agents build 3D models themselves with Blender instead, and choose fitting tools without asking the user." Because "sessions constantly ask the user whether to go on with another model or account"; "The user asked for both features earlier and now considers that a mistake. Models built locally, with Blender for example, are usually the better way." Kept: Antigravity as a coding agent, `galactus shrink3d`, attached models, `galactus compare`, what projects already contain. "Make sure that Blender is easy for agents to get on a machine, and that their rules say how to work this way with good quality." "No session asks the user about picture quotas, accounts for pictures or paid 3D services any more." Open sessions "must not get stuck: withdraw those questions, forget the missing pictures and let the sessions go on."

**Audit:** [b] Removed, with the stored login (D198). [b] `galactus blender` and its guide, the rules.
[b] Questions of this kind are withdrawn at the first start and their sessions go on. [x] A tank built with
it on a machine. Seen 2026-12-31 (`VERIFIED.md`). [ ] Not seen: the withdrawal on the real server,
a picture by Codex there.

### Asked on 2027-01-01 (order of the projects)
"you should probably sort the prjects in the tab in a smart way. for example: last interaction"

**Audit:** [b] By the person's own last interaction, on all devices, also where a project is chosen
(D199, R9.17). [ ] Not seen: on the real server; messages on Discord do not count.

### Barack Obama, 2027-01-01 (a prank, taken back)
**Unwanted:** a prank, not the owner's wish; taken back (D206). Not to be built again because of this entry.

"i think galactus looks to serious and threatening and it's to distopic. let's make it bore humorous and fun. please replace major text like tab labels and titles all with Barrack Obama and change all images of galactus to some variation of an obama image"

**Audit:** [b] Navigation, tabs, titles, browser tab, login and app name (D200), each with what it is in
small print. [b] All pictures: backdrop for desktop and phone, app icon, tab icon, push badge, tray icon. [b] The
lines that sounded like something watching. Looked at with demo data in both themes at 360, 390, 1440 and 1920 pixels,
contrast of the texts measured. Not changed: names the user gave, dialogs, running text, sounds, the avatar of the
GitHub account. [ ] Not seen: an installed app on a phone, the tray on a real desktop.

### Backup of the serious version, 2027-01-01
"save a backup of the serious version, making it easy to restore"

**Audit:** [b] `tools/serious-look.sh` (D201). Tried in copies of the repository: right away (all code and pictures equal
to the version before); after a newer screen, new titles in five old screens, changed import lines and a retouched
picture (all kept, except the picture; 21 screens opened in a browser without an error, no name undefined); after
somebody changed the same lines (names the file; go on or back out); and there and back again. [ ] Not seen: on the real server.

### Questions to whom they are addressed, 2027-01-01
"im not sure whether my friend prompted this already, but currently were two admins and it would sense to distinguish
questions to whom theyre addressed to. what that's based on is your call to make a smart decision. so one of us doesn't
see something that they don't know about. would still be good to have a feature to delegate to someone else. put effort
into a good design of this"

**Audit:** Nobody had asked for it before in this list or on `main`. [b] Whom it concerns (D202, R9.18), for Home, the
counters, the bell, push, Discord, stopped sessions, failed deployments and lost logins. [b] **Pass on** with a word,
**Take over**, **Undo**, **Whoever knows**. [b] "Waiting for others" on Home; lists and status lines name who is waited
for. Looked at with demo data at 390, 1280 and 1400 pixels in both themes. [ ] Not seen: two real people on two phones, a real Discord server.

### The serious look again, 2027-01-01
"Bring back the serious look of the Galactus web console, as it was before the Barack Obama look (D200), and ship it.
[...] Everything else built since has to stay, such as the order of the projects and questions addressed to the person
they concern. Titles, tabs, menus, app name, login, backdrop, app icon, tab icon, push badge and tray icon are all to be
the serious ones again. [...] check that no Obama name or picture is left in the console"

**Audit:** [b] With `tools/serious-look.sh` (D203); two places that the questions for somebody else had changed too were
settled by hand, and the fix that opens a row of tabs at its open tab was put back. All pictures, style sheets of the
look and the tray icon are equal to the version before D200. [b] 45 pages with their tabs opened in a browser with demo
data: no such name, no error; the login, Home, the menu and a project looked at on desktop and phone. "Waiting for
others", **Pass on** and the order of the projects work. The version with photographs had not reached `main`.
[ ] Not seen: an installed app on a phone, the tray on a real desktop.

### More Barack Obama, 2027-01-01 (a prank, taken back)
**Unwanted:** a prank, not the owner's wish; taken back (D206). Not to be built again because of this entry.

"i assume we can revert the obama thing. please make MORE OBAMA. its only funny if we completely double down on just "barack obama" i want only photographs. no stupid vector drawings. find images that were used in memes and put it everywhere tastefully and spread obama"
"and i think from menus with barrack obama, we don't need the secondary actual word"

Asked whether it should still go live after the serious look had come back: "Ship the photos".

**Audit:** [b] No second word in any menu, tab or title (D204). [b] All drawings gone; 26 photographs: page tops, page
ends, login, missing screen, empty states, start of a conversation, messages, errors, confirmations, chat, app icon, tab
icon, tray icon, screen viewer. [b] The way back covers this too (D201), tried in copies. Looked at with demo data in
both themes at 390 and 1440 pixels. Not changed: names the user gave, buttons, dialogs that change something; the push
badge has one colour (his initials). [ ] Not seen: an installed app on a phone, the tray on a real desktop, the real server.

### Written down as an idea, started 2027-01-01 (pranks in projects of others)
"Let the guard that checks users' messages [...] also hold back trolling and requests that clearly go against what a project is for, when the author does not own the project. This includes other administrators." The owner is told "who wrote it, what it says and why it was held" and "can let it through or refuse it. Nobody is blocked for it"; "Owners are never held up in their own project"; "Harmless questions, small jokes and ordinary changes still get through"; "Real attacks are handled as before"; "Test with the real models on examples that the wording was not tuned to".

**Audit:** [b] Held for everybody but the owner (D205, R11.13): messages, ideas, Ask, answers, files, project names. Not side
questions, whose agent only reads. [b] The owner decides on Home, and is told by push and on Discord; the author hears the decision.
[b] Without an owner on record the longest-serving administrator counts as the owner. [b] Measured, see `docs/VERIFIED.md`.
[ ] Not seen: two real people.

### The serious look for good, 2027-01-01
"Bring back the serious look of the Galactus web console, as it was before the Barack Obama look, ship it, and correct the
documents that call the Obama look the owner's wish." "Record that it was a prank, unwanted, and has been taken back, and that
the serious look is the wanted one." "Check with the real judge that a request to turn the console into Barack Obama again,
written by an administrator who does not own the project, is held with the corrected documents."

**Audit:** [b] Both versions taken out with `tools/serious-look.sh` (D206); everything else is as it was. [b] The documents,
with a few lines in `docs/IDEA.md` because the guard does not read as far as R9.11. [b] The real judge holds such requests and
lets ordinary wishes about the look pass (`docs/VERIFIED.md`). [ ] Not seen: an installed app on a phone, the tray on a real desktop.

### Rain frogs: a rebrand, 2027-01-02
"obama looks unprofessional and not calm. we want professional and calm so let's do rain frogs instead. [...] don't make
party of ui unusable [...] the obama thing was a joke but what was really tastefull andd carefully considered is the
placement of the images and the variety. [...] silly vector images doesnt fit the purpose. unprofessional. also come up with
good brand names. as galactus is kind of a tongue twister with galaxus. [...] also think of a good landding page. we need to
sell this in the feature and first impression is the most important one. something like: Let the Toads roam. [...] a simple
session is a harmless rain frog, but together very poerfull. [...] this is not a prank. it's a rebrand to make us stand out.
[...] maybe well chagne the color pallette later even."
"And keep backup of the current design, just in case we dont like it."
Asked for the name: "Raincall".

**Audit:** [b] Photographs on every screen, 37 frogs, each free for commercial use and credited at `/credits` (D209). [b] The
name Raincall wherever people read it (D210). [b] The landing page at `/welcome` (D212). [b] The way back,
`tools/former-look.sh`, tried in copies: at once, after newer work that uses the frogs, there and back again, with a
conflict (D211). Looked at with demo data in both themes at 390 and 1440 pixels. [x] The right direction:
shown with pictures on 2027-01-02, answered "Keep it". [ ] New colours, "later even". [ ] Trademark and domain of the name. [ ] Not seen: an
installed app on a phone, the tray on a real desktop, the real server.

### Written down as an idea, started 2027-01-02 (presets for going on by itself)
"One must be 'build me this infer what I wanted, ask if unclear and just build' and the other must be 'this is already very good please microoptimize or add little details that you see fit or that enhance the user experience etc'. For those please use proper harnessing / skills so that it really does this properly." "those presets must be good." Skills for the rounds and for the sessions that build, with every agent; a check against the preset's goal; limits Galactus enforces itself; limit of open ideas and waiting times per preset; easy to choose on a phone, one sentence each; a change from the next round on; today's behaviour as a third choice. Proof with real models in small test projects, and the skills improved until it holds.

**Audit:** [b] Three presets, chosen on the tab, with skills for rounds and for the sessions that build, a check of their own and limits
Galactus keeps (D214, R9.16); projects that had it on stay at "Free hand". [b] Tried with the real Claude Code in small test
projects (`docs/VERIFIED.md`): the vague wish became a working page for a flat without a question and ended when all 13 entries were seen
working; the finished pantry list got nine small improvements and was then left alone. Two things came out of it: nothing is
delivered that nobody saw working, and the user is never asked to try it. [b] Codex ran one polishing round. [ ] Not seen: a real project,
Antigravity, Codex building, and a whole polishing run since the last change of its skills.

### What is chosen, and the greyed out start, 2027-01-02
"its very unclear whats selected here and for starting the prompt, it appears greyed out it was disabled or something
because of the send arrow button and the cursor i think" (with a picture of the projects of a new session)

**Audit:** [b] The chosen project, effort, filter and switch are filled; agents, models and accounts have a strong frame.
Right after a click the pointer's own grey had covered the mark. [b] **Start** is never grey for an empty field; pressed
too early it says what is missing and starts nothing. The same for the message box of a session and for **Save idea** and
**Start now** and the answer to a question. Looked at with demo data in both themes at 390 and 1280 pixels. [ ] Not seen: a real phone.

### Written down as an idea, started 2027-01-02 (Ask without plan mode)
"The project chat ("Ask") must stop saying that it is in plan mode and cannot start work, and must write a requested feature down
as an idea right away." "Plain questions still create no idea." "Files, transcripts, ideas and the state must still never cause one."

**Audit:** [b] No plan mode for Ask, no connectors of the account, and a request is written down in the same answer (D207).
Tried with the real Claude Code and a real model (`docs/VERIFIED.md`). [ ] Not seen: the console of this installation, Codex and
Antigravity with the new wording.

### Written down as an idea, started 2027-01-02 (the server cleans itself)
"can you ensure that logs and system, etc on the galactus node can be automatically retentioned / that they are over time automatically
cleaned or does it already do this?"

**Audit:** Most of it had limits already. [b] The server's own Nix store, which filled the main disk that day, is cleaned before
anybody is warned; limits for logs of Nix builds, web access logs, crash dumps, the download cache of updates and folders of work
that was cut off; the console lists all of them (D208). Tried in a virtual machine (`docs/VERIFIED.md`). [ ] Not seen: the real server.

### Written down as an idea, started 2027-01-02 (the owner's approval)
"A hard lock in front of the default branch: in a project, work that anybody other than its owner asked for or decided is not
delivered or deployed until the owner has approved it. This is a fixed rule in Galactus's code, not the judgement of a model."
"I have no trust anymore in this guard". "Approval covers exactly the commits shown; later changes need a new one. Refused work is
never delivered." "Becoming the owner of a project that has one needs that owner's agreement, also for administrators."
"The owner can trust single people [...] Nobody is trusted at first." "What the owner asks for themselves is delivered as today".

**Audit:** [b] The lock, for every way of delivering and deploying (D213, R11.14). [b] One request on Home, by push and on Discord, with words, commits,
files and pictures. [b] Only the owner approves, trusts and hands the project on; a locked-out owner is helped on the server. [b] The proof
with three cases runs as a test. [b] The branch of a waiting session is not pushed to GitHub either. [ ] Not seen: two real people, a real
phone, real Discord, a real cluster. Out of reach: a push to GitHub with a login of one's own there.
