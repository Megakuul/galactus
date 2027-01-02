# Tried for real

What of Galactus was seen working with the real accounts, machines, cluster and
services of this installation, and what was only built. This is the one list for
that question: where another document says "not run" or "not tried", it tells
what its tests covered, and the state here counts.

**The rule.** "Done" (`[x]` in [REQUESTS.md](REQUESTS.md)) may only be written
for what somebody saw working for real, with the date and what was seen. Tests,
stand-ins, virtual machines and the demo server are not that; what only they
speak for is **built, not tried for real** (`[b]`). Whoever sees something work,
or fail, changes the row here in the same commit. `go test ./tools/realcheck`
holds both files to it.

States: `seen`, `partly` (the row says what is missing), `built` (built, not
tried for real).

## The list, worst damage first

| # | Feature | State | Seen, and what is missing |
|---|---|---|---|
| | **Data is lost or somebody gets in** | | |
| 1 | Restoring Galactus itself from its backup | partly | 2026-12-25: its owner ran **Test the recovery** on the real server: "It can be restored", so the newest backup was read to its end from the real storage and its database opened. Not seen: a restore onto another server, which only a virtual machine has done |
| 2 | Restoring the data of a deployed service | partly | 2026-12-25, `hetzer`: its owner restored the test service, thinks that it worked, and removed it. Nothing showed the restore, so nobody can say for sure. Not seen: the steps and the result the console shows since. [Checklist 2](#what-only-the-user-can-do) |
| 3 | Backing up the data of deployed services | seen | 2026-12-25, `hetzer`: before each deployment, before a version that failed, and by `galactus backup`; listed again from the real storage. Not seen: the nightly run |
| 4 | Deleting a project for good, isolated projects | built | Tests look for traces on the server and in the CLIs' directories (D105). Not seen: real subscriptions, a machine that was away |
| 5 | Closing finished sessions and deleting what they leave behind | partly | 2026-12-24: caches and old generations went from the real server. Not seen: that undelivered work is always kept there (tests only) |
| 6 | Login in front of deployed projects | seen | 2026-12-25: a request without a login to the test service got 401 through the cluster's own address. Not seen: a WebSocket, the switch **Public** |
| 7 | The guard against attacks | partly | The real Claude judged hundreds of messages (2026-12-25). Not seen: a real person blocked on the installation, a verdict by Codex or Antigravity |
| 8 | Sandbox of a session | seen | 2026-12-25, from inside a real session: no way to the control plane's own address or private networks, only its own project. The allowlist for the network is off and was not tried with a login |
| 9 | Isolation of jobs | partly | 2026-12-25: containers with limits on the two NixOS desktops and the server node. Not seen: `strong`, bubblewrap in place of podman, macOS's sandbox |
| 10 | Several people: roles, shared projects, invitations | partly | 2026-12-25: a second person uses it. Not seen: what a guest or member is refused, by trying it with their login |
| 11 | Passkeys | partly | 2026-12-22: registered and used on the real server. Not seen: a password manager whose prompt is drawn into the page. [Checklist 10](#what-only-the-user-can-do) |
| | **Running services stop** | | |
| 12 | Deploying to the real cluster | seen | 2026-12-25: a small service with data, live 2 s after the start, 7 s with the backup before it |
| 56 | Every update of the default branch deployed by itself (D159) | partly | 2026-12-26, `hetzer`: the owner confirmed that Claw, several commits behind before, runs the newest commit of `main`. Not seen: an update that fails, a rollback that stands, a server that is away (tests only) |
| 13 | Taking a broken version back | seen | 2026-12-25: the version never got healthy, after 27 s the one before ran again |
| 14 | Rolling back | seen | 2026-12-25, in 1 s |
| 15 | Address under the cluster's domain, with a certificate from Let's Encrypt | seen | 2026-12-25: `galactus-trial` under the cluster's domain, certificate within two minutes of the first deployment. Not seen: a renewal, **Reissue**, a domain of the user's own, a proxy in front |
| 16 | A server of the cluster dies: its services go on elsewhere, also without Galactus (D163) | built | Virtual servers only, which lost power, came back and were cut off. DNS at a provider only against imitations. Trying it stops real services: [checklist 7](#what-only-the-user-can-do) |
| 17 | Servers of the cluster update themselves at night, and Galactus turns that on where it is missing | built | Virtual servers only. [Checklist 7](#what-only-the-user-can-do) |
| 18 | Canceling a deployment | built | Only the user can cancel |
| 60 | Secrets of a project (D162) | built | Virtual servers only. To try it: enter a key for a project under Deploy > Clusters > **Secrets** and deploy an app that uses it |
| 19 | Deploying a project that has no `galactus.json`: a session writes it | built | No real agent has done it from the Deploy dialog |
| 20 | A machine keeps itself alive when memory or disk run short | partly | 2026-12-25: the full Mac got no new jobs, and got them again once its owner had made room. Cleaning up by itself (D133): `linus.laptop.nix`, 99 % full and without jobs for hours, updated its helper and had 43 GB free instead of 4.7 GB about a minute later, and gets jobs again. Not seen: a job ended because memory ran out |
| 21 | The Galactus server updates itself | seen | 2026-12-25: `6d7bd2b` ran within minutes of being pushed. Not seen: a version that is taken back |
| 22 | The disk guard, and caches deleted when the disk is short | built | The server was never that full since |
| | **Work stops or is lost** | | |
| 23 | Sessions continue after galactusd restarts | seen | 2026-12-25, several times: a real Claude session in the middle of its commands went on with its conversation and working tree. Not seen: Codex, Antigravity, a crash |
| 24 | Continuing after a real usage limit | built | Provoking one costs a whole window of a subscription. [Checklist 4](#what-only-the-user-can-do) |
| 25 | Handoff between real models | built | Started from the console only. [Checklist 3](#what-only-the-user-can-do) |
| 26 | Turns with real subscriptions | seen | 2026-12-25: Claude Opus 5.6 (session), Codex and Antigravity (delegates) |
| 27 | A login that runs out is renewed once, or moves the work to another account | built | Not provoked: it can cost the login |
| 28 | Ideas start by themselves with free allowance | seen | 2026-12-25: this very work, beside three other sessions |
| 29 | Pause, and going on from the written state | built | [Checklist 3](#what-only-the-user-can-do) |
| 30 | Sessions at rest are checked and told to go on | partly | 2026-12-25: a real Claude session was checked after restarts had cut it off, went on and delivered. Not seen: `Requirements: down`, the day of tries, and a job that leaves a machine that is off (D132) |
| 31 | An answer reaches a session that has stopped | seen | 2026-12-25: the answer went to a real Claude session that had stopped, which acted on it |
| 32 | A job whose machine is lost runs again | built | Trying it means switching a machine off |
| 33 | Resync of all requirements | built | Uses a lot of allowance |
| 34 | Accounts chosen by what is left, "Keep free for me", starting the next 5-hour window | partly | D129, D96, D57, D157. 2026-12-25: a real Codex Plus window began with the first request and kept its reset five hours later, and the command that starts one ran there. The same evening Galactus itself started the window of a real Claude Pro account at 21:04 UTC; Anthropic's numbers then showed its reset at 02:00. At 23:33 it started one on the Codex Plus account, whose limits had been reset early; its reset is at 04:33. The Claude window ended at 02:00:00 on 2026-12-26, and the next was started at 02:00:13 with its reset at 07:00. Not watched: two accounts of one provider being spread (the account's card and `galactus brief --json` say when) |
| 35 | The account for new work is chosen by what is left, plan size times free share (D129) | built | The real Claude Code with a made-up login calls an Ultra "Claude Max"; it is told by its missing 5-hour limit, not seen with a real one. [Checklist 11](#what-only-the-user-can-do) |
| 67 | A used-up limit of one model stops only that model (D182) | built | The numbers of Fable, Sonnet and Antigravity's two groups were read from real accounts. Not seen: a model of a real account at 100 %, which costs its week |
| | **Machines** | | |
| 36 | Releases of the helper | seen | 2026-12-25: **failed.** Twice in a row GitHub had no macOS machine within 15 minutes, nothing was published and nobody noticed; every fix since 2026-12-24 18:27 was stuck. Now such a release is repeated by itself. The next one, `78cc4db`, got its macOS machine after ten minutes and was published at 12:59 UTC, so the repeating was not needed. For `281f30f` it was: two tries got no machine, the third, started by itself, was published at 14:56 UTC |
| 37 | Helpers update themselves | partly | 2026-12-25: a NixOS laptop changed by itself once its jobs had ended; the others are [below](#helpers-on-2026-12-25-2208-utc). The Windows laptop changed to `78cc4db` and the Mac to `d407fb9` by themselves too. Not seen: going back |
| 38 | Jobs on Windows, with their limits | seen | 2026-12-25: runs as a service. Four busy loops got exactly the one core allowed, memory ended below 512 MB, a canceled job left no process behind, a file came back with `galactus fetch`. The error "The parameter is incorrect" of 2026-12-23 is gone |
| 39 | Jobs on macOS, with their limits | seen | 2026-12-25: with 4.5 GB of disk left the machine rightly got none; since its owner made room (54 GB) the helper's test suites ran on it. 2026-12-26: jobs above their memory limit were ended within half a second with everything they had started, also what had detached itself; one below it was left alone. Not seen: the sandbox (row 9) |
| 40 | `/dev/kvm` for jobs that ask | seen | 2026-12-25: given on `thebeast`. **Failed** on the two machines with older helpers, which promised it and started the job without; they are not chosen for it any more |
| 41 | Graphics cards in jobs | seen | 2026-12-25: the Radeon RX 7800 XT of `linus.desktop.home` in a container, through Vulkan; before that also the one in the laptop. 2026-12-26: that laptop's Radeon 860M again, through Vulkan and OpenGL, not a software renderer. OpenCL 3.1 on it with Mesa's driver from Nix. ROCm (`rocminfo`) names both cards in jobs. No NVIDIA or Intel card under Linux here |
| 42 | `galactus-node setup` on a Mac, the icon in a Linux panel and on Windows, a real lid | built | |
| 43 | Installing a fleet machine or a cluster server from the console | partly | The cluster has three real servers. How they were installed was not recorded; fleet machines only as virtual ones |
| 44 | Windows toolchain from `scoopfile.json` | partly | 2026-12-26: on the Windows laptop a `scoopfile.json` brought Go and, pinned, jq 1.7.1. **Failed** at first for pinned versions and for programs that come as an MSI, which a service may not install; both fixed. A `.vsconfig` was refused with the command to run, as Visual Studio was missing. |
| | **You do not hear about it** | | |
| 45 | Notifications by push | partly | 2026-12-25: through Mozilla's real push service to a real Firefox, shown after 0.6 s and gone 0.4 s after the answer (`TestRealPush`). Not seen: a phone, Google's and Apple's services. [Checklist 6](#what-only-the-user-can-do) |
| 46 | Questions, answered in the console | seen | 2026-12-25: a question with three answers and a recommendation, answered within minutes, reached the working session |
| 47 | Discord | built | A stand-in only. [Checklist 8](#what-only-the-user-can-do) |
| | **Less urgent** | | |
| 61 | Trouble in the background: a service that keeps failing, a failed backup or update, the server's full disk (D164) | built | Nothing of it has gone wrong on this installation since |
| 48 | Pushing to GitHub, commits signed as the person who asked | seen | 2026-12-25: "Verified" on GitHub |
| 49 | GitHub App, several tokens, changing a project's repository | built | A stand-in for GitHub. [Checklist 10](#what-only-the-user-can-do) |
| 50 | Ask (project chat), ideas written by it, side questions, attached files | partly | 2026-12-26, side questions with a picture (`TestRealAside`): the real Codex and Antigravity, on the accounts of this installation, answered in the middle of a turn, knew the conversation, saw the picture, and left files and session alone. It ran in bubblewrap. 2027-01-02, Ask in a test with a real Claude model: requests became ideas, questions did not (D207). Not seen: the same in the console of this installation, ideas changed and put in order by it (D188) |
| 62 | Antigravity projects: another agent starts their ideas, and checks and finishes their stopped sessions (D167) | partly | 2026-12-26: a real Codex account took over a stopped session of a test and finished it (`TestRealStandIn`). To see: a real Antigravity session at rest; an idea with a project whose agent is Antigravity, while ideas start by themselves |
| 63 | Files up to 256 MiB in pieces, and heavy 3D models made light (D175) | partly | 2026-12-26, this installation: `galactus shrink3d` in a session made 5.8 MiB of a made-up model of 144 MiB on `linus.laptop.nix`. Not seen: a large upload to this installation's own address (only a browser against the demo server), a large model the user made, the light model in a game |
| 51 | Models, plans and usage read from the CLIs | seen | 2026-12-25: Claude, Codex, Antigravity with the plan and usage of two accounts |
| 52 | Look before building, and 3D models with Blender | partly | 2026-12-24: pictures to pick from (D107). 2026-12-26: a tank built in code after a picked picture (D153). 2026-12-31: a tank built with `galactus blender` by an agent (D198). Not seen: a picture by Codex on this installation, old questions about pictures being withdrawn at the update |
| 53 | Sessions are refused preview links and give the address of the deployed application (D159) | partly | 2026-12-25: `galactus preview` in a session on the real server made nothing and named the deployed application. Not seen: a session that ships and gives the address |
| 54 | The look of the console, sounds, Safari, screen readers | built | Headless Chromium and Firefox against the demo server |
| 55 | A session works out what is really wanted, and another agent checks it before delivery (D134) | partly | 2026-12-25: real Claude sessions with made-up accounts wrote the brief; one went through check and delivery. Not seen: on this installation, Codex, Antigravity, an objection that was fixed |
| 58 | Programs with a window, watched and operated live (D161) | partly | 2026-12-26 in this installation, on `thebeast` (no monitor) with its installed helper: a terminal window ran with `run --display`, was on the picture and got its link; the machine's own screen was refused; display and link ended with the job. Watched and typed into in Chromium only with a control plane started for the test, on `linus.laptop.nix`. Not seen: the link opened in this installation, a real phone, a machine's own screen |
| 59 | A session writes the project memory of an imported repository (D160) | partly | 2026-12-26: the real Claude Code in a control plane started for the test, with a public Rust program (hexyl) on a stand-in GitHub that had a README and its own `docs/DECISIONS.md`. The three missing files came, nothing else changed. Not seen: the button in this installation, a repository of the owner |
| 64 | The server starts only as many turns as it has memory for (D170) | partly | 2026-12-26, the real server (3.8 GB, 2 processors): four sessions worked and a fifth waited for room; some minutes later five worked and none waited. The room for each is still the assumed 600 MiB, not a measured one. Not seen: the server at the end of its memory, a heavy command stopped there |
| 65 | A local project linked to GitHub with its work, going back to an earlier state, export and import (D172, D174) | built | Tests with a stand-in GitHub, dialogs in headless Chromium against the demo server. Not seen: the real GitHub, two real servers, files of several gigabytes |
| 66 | Checks for all projects before a delivery (D179) | built | The whole stack in a test (`internal/e2e`, `TestChecksBeforeDelivery`): the real control plane and helper, a fake agent and GitHub. The page in headless Chromium against the demo server. Not seen: a delivery of a real session with a check, one on a Mac or on Windows. To try it: Settings > Checks > go-test, then let a session of a Go project deliver |
| 68 | Rules for all projects written in the console (D184) | built | The whole stack in a test (`internal/e2e`, `TestRulesForAllProjects`) with a fake agent; the page in headless Chromium against the demo server. Not seen: a real agent that follows one, a real repository chosen there. To try it: Settings > Rules, write one, and ask a session what your rules are |
| 69 | What was seen on one device counts on the others (D185) | built | Three headless Chromiums against the demo server. Not seen: a real phone and a real laptop. To try it: open a session with new output on the phone and look at its dot on the laptop |
| 70 | "Go on your own" (D197) | built | 2026-12-31, two small test projects, the real Claude Code on a test stack: in a clumsy game it measured the slow start (1.4 to 10.5 s) by itself, delivered the fix, looked at the result and planned three other things, none of the two refused ones among them; a complete tool it called finished. 2027-01-02, its presets (D214): "Build it" made a vague wish into a working page without a question, "Polish it" improved a finished app in nine small steps, and both ended by themselves. Not seen: a round in a real project, an undo. To try it: switch it on for Claw under **On its own** in the evening and read the tab in the morning |

### Helpers on 2026-12-25, 22:08 UTC

| Machine | Helper | |
|---|---|---|
| `linus.laptop.windows` | `1728817`, with the cleanup | changed to it by itself |
| `linus.macmini` | `1728817`, with the cleanup | changed to it by itself |
| `thebeast` | `a3874e5`, of the same day | **No cleanup yet**, with 1 TB free. The NixOS timer updated it at midday and has newer versions built since the afternoon that are not in use. Most likely they wait for its jobs to end, 24 hours at most; the timer's log was not seen. Its Nix store had damaged links; its owner was asked to repair the store and look at the disk (`smartctl`), and answered "Disk is fine" |
| `linus.laptop.nix` | `ef71014`, with the cleanup | changed to it by itself, three times that day. It was full, and cleaned itself up at 16:58 UTC |
| `linus.desktop.home` | `a008561`, with the cleanup | Its helper was from before helpers updated themselves and not part of the NixOS configuration; set up once more by hand, it updates itself now. 34 GB free, after its garbage was deleted by hand with its owner's consent. Not seen yet: an update or a cleanup of its own |

## What only the user can do

In this order; each takes a few minutes. Tell a session what happened, or change
the row above.

1. **Be ready for a lost server.** The backup of Galactus itself was tested on
   2026-12-25. Settings > Backups > Galactus itself > **If this server is lost…** >
   **Save as a file**, next to the recovery password. Test the recovery again now and then.
2. **The next time you restore a service**, watch the window: it must go through the
   steps and end with "has the data from …". Nothing to do before; the test service
   is gone.
3. **Hand a session over.** In any session that is doing something unimportant:
   **Pause**, read what it wrote, continue; then **Switch model or account** to
   Codex. It must go on with the same work, and queued messages must still be there.
4. **When a usage limit comes by itself**, leave it alone. The session
   must say when it continues, and do so without you.
5. **Machines.** Nothing to do now. Only if `thebeast` still has `a3874e5` on
   2026-12-27: `journalctl` of its update timer says why (`systemctl list-timers`).
6. **Phone.** Open the console on the phone (iPhone: add it to the home screen
   first), Profile > Notifications > on, lock the phone, and let a session ask
   something. The notification must come, open the question when tapped, and go
   when you answer on the computer.
7. **Cluster servers.** Deploy > Clusters > `hetzer`: within some hours of
   this version running, every server must stop saying "updates not set up yet". If one says
   "updates not set up", the reason is on its card, and what to do in
   [cluster.md](cluster.md#servers-from-before-there-were-updates).
   Under each service "If its server dies" must name another server within some minutes. To try it, switch
   off one server at the provider at a quiet time: its services must answer again after about four minutes.
8. **Discord**, if you want it: [discord-setup.md](discord-setup.md), sections 1 to
   5. Write an idea into a project's channel and answer a question with its button.
9. **Deployed application.** Open the address of a deployed project, on the phone and logged
   out: it must ask for the login first.
10. **Only if you use them.** Signed commits: Profile > Your commits > create a key,
   see that the prompt of your password manager is in front, and add the key to
   GitHub as a *Signing Key*. GitHub App: Settings > Integrations > GitHub Apps, then
   let a session of a project it covers deliver something.
11. **Sizes of the plans.** Accounts: both Ultra cards must say "Counts as 10×
   Claude Pro" under **Plan size**; if one says 5×, choose 10× there. Then start
   two sessions without choosing an account: neither may be on the Pro while an
   Ultra has more left, and the side panel says why.

## Trying it again

| What | How |
|---|---|
| A deployment, one that fails, a rollback, a backup | `tools/trial/cluster.sh good CLUSTER one`, `… broken CLUSTER`, `galactus rollback CLUSTER`, `galactus backup CLUSTER`. Ask the owner of the cluster first |
| Push through a real push service | `nix shell --inputs-from . nixpkgs#firefox -c nix develop -c go test -tags realpush -run TestRealPush -v ./internal/api/` |
| Real models | `galactus delegate --agent codex "Reply READY"` |
| Side questions of a real CLI | `TestRealAside`, see `docs/CONTRIBUTING.md` |
| Windows limits | `galactus run --on linus.laptop.windows --cores 1 --memory 512M -- …` with more than that |
