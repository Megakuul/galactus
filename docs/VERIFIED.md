# Galactus: what was tried, and how

The record behind the states in `REQUIREMENTS.md`: for each feature, what was
run and what was not. It is a reference to look things up in, not the state of
the project, which is in `STATUS.md`. "The demo server" is
`internal/web/devserver` with made-up data; "stand-in" is a fake agent CLI or
service. Entries describe the day they were written; where a later one
contradicts an earlier one, the later one holds. What was seen working for real is
in [REAL.md](REAL.md), which counts where an entry here says "not run".

Virtual servers with KVM (`checks.cluster`, on a node): a server was switched
off, its service without data ran elsewhere after 201 s; one with data came back
from the backup when told to; a base system update was applied and a broken one
taken back.

### The order of the projects (D199): what was run

- The console against the demo server in headless Chromium, a laptop and a phone as one user: what
  was opened or answered on one came first on the other without a reload. With a session of
  another project open on the laptop, its output moved nothing. A laptop left on a project, come back to or reloaded
  there, kept the project answered on the phone first. An idea sorted on Home
  moved its project up. 12 s of agents at work moved nothing. New session, opened by its
  address, listed the projects as the tab did.
- `seen.test.mjs`: answers, messages, rollbacks, ideas (own, of others, of Galactus), what the
  console sends by itself, archived projects, and the time before there were marks. **Not run:** the real
  server; the order in the search and in the window for a deployment; the button "Try again" on
  Home (its request is in the test).

### 3D models with Blender, pictures by Codex only (D198): what was run

- Real, 2026-12-31: an agent that knew nothing but `galactus blender --help` built a main battle
  tank with it on `linus.laptop.nix`, judging the renders after every round: four rounds, from grey
  shapes to camouflage, wear and dirt in textures of 4096 pixels. 146,998 triangles, turret and gun with their origins on their axes,
  no fault noted. It looks like a real tank from all six sides and close up; weak are the bumps of the surface and large plain
  plates. A round without textures took 2.5 minutes, with 2048 pixels 5, with 4096 16. The fifth
  round was cut off by a restart. Not tried: the tank in a game, the turret turned.
- What that trial and two test boxes changed in the command: the pictures took four minutes, because
  Blender kept 16 threads while the job's limit had gone down to 4 cores, and because of the way it
  removed noise and drew shadows; now half a minute to a minute on the same busy laptop. The model fills the picture,
  the view from below shows the model instead of the ground, close-ups never look past it. From the agent's report: `--near` for named parts, `--quick`, the
  textures as a picture, clay in even light, fewer samples where they change nothing, and what `bake` does in the help.
- `TestLookInBlender`, `TestShrinkInBlender` with Blender on `linus.laptop.nix`: materials made of
  nodes survive as textures, a loose part and a material without a texture are named.
- `internal/session` with a fake agent (`TestWithdrawObsolete`): open questions about picture quotas, accounts
  for pictures and the login at Tripo are answered with "Withdrawn by Galactus", once, and
  the sessions go on; other questions stay. What agents asked in their own words is told by its wording
  (about 50 examples in `TestObsoleteQuestions`), so one asked in an unusual way may stay open. An Antigravity session gets no turn of its own for it
  (D167); a stand-in looks after it.
- `internal/settings`: the stored login and an older key are deleted at a start.
- The console against the demo server in headless Chromium: Settings > Integrations without the
  card for 3D models, Accounts, no errors.
- `galactus imagine` against a stand-in: Codex only, no account means exit 69 and "go on
  without". **Not run:** a picture by a real Codex account through this version, the
  withdrawal on the real server, machines with macOS or Windows (they have no Blender here).
  Not done: ending the login at Tripo itself; the owner can remove Galactus there.

### Data moves between the disks (D191): what was run

- `internal/session` `TestFullDiskWhileSessionsWork`: the main disk says 242 MB of 37 GB are free,
  one session is in a turn that waits for an answer, with shared caches in use, one waits for its user, one is closed, and a message waits for the one
  at work. What rests moves at once; the one at work changes over after its turn, then gets the
  message, sees what its first turn wrote and goes on. Fake agent without a sandbox, real directories.
- `internal/project`: a repository goes to another disk and back while four readers run git in it all the time.
- `internal/storage`: moves with links, sparse files and modes, cut off at each step, and what an
  older version makes of it.
- `checks.vm-disks` (KVM): an ext4 and an xfs disk are enlarged while a file on them is open; the
  space is there after the next look, without a restart of the service.
- The parts of `internal/session` that need bubblewrap do not run in the containers of the nodes.
  They ran in a session, from a test binary built on a node, all passed. `TMPDIR` must not be
  `/tmp` for that: the session's own `/tmp` shows through, and four tests report a leak.
- The console against the demo server in headless Chromium, 390 and 1280 wide: from the bar to
  the disks, a move with its progress, removing files with work that is nowhere else.
- Measured on the real server, read from a session. Before: on 2026-12-29 at 15:36 UTC the main disk
  had 8.1 of 37 GB free and the second one 55 of 99 GB; at 16:40 UTC 7.3 and 51 GB. That is below the
  9 GB at which Galactus begins to move. After: with the update
  live, 7.1 GB free at 16:55, 10.4 at 16:58, 12.5 at 16:59, where it stopped (the goal is 12); the second
  disk went from 55 to 49 GB. The session that measured kept running. Which files moved was not looked at.
- Backup and restore: restic with the paths and exclusions of the state backup, over a data
  directory whose repository, snapshot and session are links to another disk. After a restore all
  three were back and in place, caches were left out. Made by hand, not with the real backup.
- Not run: a restore of the real server's state backup, a real phone, a disk that breaks
  in the middle of a move, a disk enlarged at a real provider.

### What was seen, per person (D185): what was run

- Three separate headless Chromiums as one user against the demo server: a session opened in
  the narrow one lost its "New output" in the wide one without a reload; "Mark as seen" on a
  failed deployment took it off Home in the other; a notification read in one was read in the
  other and its toast closed; a new browser knew all marks and began "While you were away"
  where the last visit in the other had ended.
- With a clock set by the test: marks from an older version, marks made offline, a screen
  untouched for ten minutes and one left open for hours, two hours away, a tab the browser had
  put away, one that loaded in the background, and a reload, another person at the same browser.
- The API: late, senseless and future marks, the cap, only the user's own stream gets them, and a
  removed user leaves none.
- Not run: a real phone and laptop, Safari, Firefox.

### Rules for all projects in the console (D184): what was run

- The project service with stand-in repositories: the text in the instructions of Claude, Codex
  and Antigravity in two projects; together with a repository; another repository with another
  default branch at once; a missing one refused, and one whose checks are broken.
- A repository that disappears after it was read: the copy stays in use and the page says so
  until it is back.
- With fake CLIs: three open sessions, one of each agent, get a changed text with their next
  message, once, in the same conversation, also when galactusd restarted in between. The
  project chat gets it once per conversation. With a broken repository both get the console's
  text, and the repository's rules by themselves once it is repaired. Through the whole stack: an open and a new session.
- The page in headless Chromium against the demo server, wide and on a phone: a mistyped
  repository is refused, and text that is typed but not saved stays.
- Not run: a side question with rules, a real agent following a rule, a real repository chosen in the console.

### Limits of single models (D182): what was run

- The parsers read what the real CLIs printed on 2026-12-22 and 2026-12-25: Claude's structured
  report with Fable at 17 % beside a week of 9 %, its text form with a Sonnet row, and
  Antigravity's two groups of a Pro account and the one of a free account.
- With fake CLIs and a real session manager: a session on Opus hits the weekly limit of Opus
  and waits; one on Sonnet starts on the same account and answers; a second one on Opus waits
  without asking; with another account the first goes on there. In the pool: choice by model,
  what the owner keeps free, a report from before the limit, the end of a limit.
- The guard with a stand-in judge: Gemini used up and a session on Claude in Antigravity, and Opus
  used up when the second look at a message for a Sonnet session is due. The session's model judges
  and the message arrives. With no model left the message waits and the account stays open.
  Answers to questions and new ideas, which are checked outside of a session, go through on the same
  account, and the project chat answers with another model when its own is used up.
- Not run: a model of a real account at 100 %. The words Claude Code and Codex have for it, and
  the types `seven_day_opus`, `seven_day_sonnet` and `seven_day_overage_included`, are from their
  binaries (2.1.354, 0.179.0). That the last one is Fable's follows from the rows of `/usage`.
  No Codex account here has a model with its own limit.

### Large files, and heavy 3D models (D175): what was run

- In Chromium against the demo server behind Caddy with TLS, at a limited speed: 180 MiB
  arrived although the proxy was killed on the way (it went on at the byte that had arrived)
  and the browser was offline for 3 seconds; 400 MiB were refused without a request; a
  cancelled upload was deleted. The phone layout was looked at. Before the change the same
  180 MiB ended in a 413 after up to 64 MiB, with nothing moving on the screen. The endless
  repetition the user saw could not be reproduced.
- `galactus shrink3d` with made-up models on `linus.laptop.nix` and `thebeast`: 144 MiB and
  3,342,336 triangles became 5.5 MiB and 49,998 in under 7 minutes, most of it the first
  download of Blender; the pictures differ by about 1 % in colour. WebP and Draco, a model with
  bones and an animation, and .fbx, .obj, .stl and .usdz files worked, also one whose texture
  is repeated everywhere. three.js in Chromium loaded results, and played the animation; a joint
  bent far showed fine creases at 5,000 triangles.
- `TestShrinkInBlender` with Blender 5.2 on `linus.laptop.nix`: models with a scale of 60, of
  0.01, mirrored and animated, and four wheels that share one mesh. Before, a large scale gave
  black textures and shared parts ended in an error; a bake that finds nothing is an error now.
- On the real installation, after its update on 2026-12-26: `galactus shrink3d` from a session with
  the 144 MiB model took under 4 minutes; Git did not see the original while it ran, and nothing was left.
- With tests only: a project with a 40 MiB file moves to another Galactus whole; a push with a
  file GitHub would refuse is refused with its name, also when a later commit deleted it; an
  idea of the project chat takes the chat's files along.
- Not run: a large model the user made, loading the result in Godot, Unity or Unreal, an upload to the real installation.

### Only what needs the user, and closing by itself (D166): what was run

- With stand-in agents (`internal/session/reopen_test.go`, `cleanup_test.go`): a session confirmed
  as done closes after the short time, one with undelivered work, a question or a job does
  not, one nobody confirmed waits a day; a message to a closed session continues its
  conversation, starts a new one with the record once the files are gone, takes another
  account when its own is disabled, and is refused for a handed-over session; a last
  message that ends with a question becomes a real one, also with the checks or the account
  off, at a weekly limit, and above a line that says "done", with a recommendation below it
  or put as a request ("tell me which"), in English and German; an answer that cannot reach
  its session lists the session under "Needs you".
- Which failures need the user (`TestStuck`), and that Home, badge, push and Discord follow it:
  `internal/api`, `internal/discord`, `internal/web/test/{render,sessions,notify}.test.mjs`.
- The console in headless Chromium against the demo server: Home, badge and the filter under
  Agents agree, a limited session is not listed, writing to a closed session starts it.
- The same again on the delivered version (2026-12-26, desktop and phone size), with one session
  at rest made stuck by hand: its card names the reason and what to do, the counter equals
  the cards, the filter lists the sessions with a question and the stuck one, no page errors.
- Not run: the first sweep over the sessions that are open on the real server, and
  reopening with a real agent CLI.
- Tests that start `bwrap` fail in the containers of the nodes (`Can't set hostname`), so the
  ones with a real sandbox were not run on this version, but for five that also work in a session.

### Secrets of a project (D162): what was run

- **On three virtual servers** (`checks.cluster`, KVM, 2026-12-25): a deployment
  that lacks `APP_KEY` is refused by name; a key of several lines with quotes, `$HOME`,
  backticks, `%h`, `\n`, a tab and `ü` reaches the service exactly as entered. It is in no
  unit, log or record of the control plane, another user of the server cannot
  read it, and a server without the service has no file. The app prints it
  on purpose: `[secret APP_KEY]` in what the service prints and in a failed deployment.
  A new value restarts only the service that gets it; deleting it takes the file
  away; the key is there after a reboot and on the server a service moves to
  when its own dies. The whole test passed in one run of 25 minutes on
  2026-12-26, on the version that is delivered here.
- In two earlier runs, on a laptop busy with other jobs, a new value took about 100 s to
  arrive; in 10 rounds and a full run on the idle one it took a second. Most likely the virtual
  servers stood still; the test prints their journals if it happens again.
- An update of the default branch that needs a new key: `TestFollowWaitsForSecrets`.
- `internal/deploy/secrets_test.go`: limits, reserved names, lists in
  `galactus.json`, masking, rollbacks, deleting the project or the cluster. API,
  rights and passkey: `internal/api`. Dialog: `internal/web/test/secrets.test.mjs`.
- The console in headless Chromium against the demo server, desktop and phone size.
- The driver of the virtual servers hangs without a word when its directory has a
  long path (a Unix socket allows 108 characters): use one directly under `/tmp`.
- The same run found that no service with data could be moved since 2026-12-25: the
  search for what an earlier move left behind (D151) found its own shell and gave up after
  30 s. Fixed; `TestStopShell` fails without the fix.
- **Not run:** the real cluster, a real key, a real agent that writes the list.

### Following the default branch, no previews (D159): what was run

- `internal/deploy`, all tests, in eight parts on `linus.laptop.nix`. New, with real git
  repositories and fake servers (`follow_test.go`): an update is deployed; a project that runs
  nowhere or is archived is not; a rollback stands, also over a restart and when it was made
  before there was this; a branch that was set back; a session's branch that is ahead; two
  updates while a backup runs give one deployment; an invalid `galactus.json` and one that
  drops data fail once and visibly; a server that was away; a delivery wakes the loop.
- `internal/e2e` on `thebeast`: a session that runs `galactus preview` gets exit 69.
- For real: Claw on `hetzer` caught up with `main`, as its owner confirmed on 2026-12-26.
- Not run: a failed update or a rollback on a real cluster. Tests of `internal/session` that need bubblewrap cannot run in the
  containers of the machines.

### Failover between servers (D163): what was run

- **Virtual servers** (`checks.failover`, KVM, about 15 minutes): one Galactus and three
  servers with real systemd, WireGuard and Caddy. Galactus was stopped, then the server under a service that
  wrote 12 times a second lost its power. The service answered again after 191 seconds, through each
  server left, with 639 of 677 entries: the last few seconds were lost. The dead server was switched on
  with Galactus still away: it started nothing old, and passed visitors on. Galactus came
  back, recorded it and restarted nothing. A server cut off from the others stopped the service
  before another one started it (looked at every second). An agent that was killed came back
  without an outage; one that could not start again stopped its services, and another server went on.
- `checks.cluster` (four virtual servers, about 27 minutes) passes from beginning to end, also the start from the latest backup
  where that was chosen, with the old server coming back; those steps had not run before. It found that **moving a service with data had failed since the change for
  restarts (D151)**: the step that ends leftover commands found its own. "Start from the backup" was hit
  as well. Fixed (`TestStopShell`).
- **Simulated servers**: the same agents with a clock that runs faster, 60 random courses of crashes, cuts and returns
  (`TestChaos`), and together with galactusd (`TestGuard…`): deployments, moves and settings in between, and two servers.
- **How long a copy holds a service** (`TestPause`, a real disk): one file of 1 GB that changes all the time: 0.07 to
  0.10 s on a laptop of 2025 (measured before the test had a writer that never pauses), 0.27 to 0.34 s on a server of 2012.
  5 GB on that server: not held at all, and no copy, because it would take about 1.4 s; the reason names the file.
- **What the tests found besides**: a proxy that was still starting missed the new place of a service, so the returned
  server led visitors to its old copy; slow copies got older than allowed, because the next one waited for them; a
  Galactus that ended in the middle of a look, or did not reach the standby for a moment, took the readiness away; and
  so did a server that died in the second between two questions of a look, after which its service waited for the user.
  All fixed (`TestTakeover`, `TestNextCopy`, `TestGuardStaysArmed`, `TestGuardSilentForAMoment`, `TestGuardDiesDuringALook`;
  the last three were seen failing without the fix). With one processor core for each, all tests of `TestGuard…` passed 8 times of 8.
- **DNS**: Cloudflare and Hetzner only as imitations of their documented interfaces (`internal/dnsapi`,
  `TestDNSIsKept`). **No real token was tried.**
- The console in headless Chromium against the demo server, wide and phone-sized, also the line of a service that was
  stopped for safety.
- **Secrets** (D162): the server that took over with Galactus away had them in a file for root alone, and the service in its
  environment (`checks.failover`); no other server is told them (`TestGuardWithoutGalactus`).
- **Long copies** over the encrypted connection that real agents have: 8 GB of which hardly anything changes arrived whole
  (4 min 54 s for the first copy, on one old server with both ends on its disk; the next ones took 0.2 s and held the service for 2 ms), and
  one side was silent for 35 s in each direction (`TestLongCopy`). Before, anything over 30 s was cut off.
- Not run: the real cluster; a real PostgreSQL that is
  frozen and copied while it writes (the file copy is one moment, as after a power cut).

### Moving a session at a limit (D156): what was run

With the fake CLIs (`internal/session/elsewhere_test.go`, also with the race
detector): a short limit waits, the free account is named, the move keeps the
session, delivers the queued message once and picks the cut-off turn up once; a
second press is refused; nothing is offered for what is kept free, tied or
isolated projects and accounts of others; the switch off and on again. The
console was driven in headless Chromium against the demo server, wide and
phone-sized: the session, Home, Accounts, and the button pressed. Not run: a
real limit, and a real Codex or Antigravity account (both ran with their fake CLIs).

### Restarts in the middle (D151): what was run

Each case has a test that ends galactusd's part during the work and starts it again
with the same data; agents, machines and servers are stand-ins.

| Case | Test |
|---|---|
| Project chat: answer cut off, ideas not doubled | `internal/session`, `chat*_test.go`; browser: `answer.test.mjs` |
| Side questions, delegates, handoffs, pushes, starts, background work of a session | `internal/session/recover_test.go` |
| Jobs that run, wait, have a terminal or half their input | `internal/nodes`: `TestJobSurvivesRestart`, `TestJobLostOverRestart`; `TestStoppingKeepsJobs`, `TestJobsOverRestart` |
| Deployments: during the backup, the build and the health check, finished but not said, canceled, six restarts, the same request twice | `internal/deploy`: `work_test.go`, `TestClusterRestart`, `TestCancelThenRestart` |
| Moves, backups of one project and of all, a server's silence | `internal/deploy/work_test.go` |
| Restores: a restart, a lost connection | `TestRestoreGoesOnAfterRestart`, `TestRestoreGoesOnAfterOutage` |
| A server that cannot be reached for a moment | `TestDeploymentWaitsForServer` |
| Installations: running, ended meanwhile, waiting for their turn | `TestMachineInstallSurvivesRestart`, `TestMachineInstallsSurviveRestart` |
| Backup of the state and its trial | `internal/backup`: `TestStateBackupCutOff`, `TestTrialFindsDamage` |
| Push and Discord: what happened meanwhile is told once | `push_told_test.go`, `catchup_test.go` |
| Discord: what the user wrote meanwhile is handled once | `TestMessagesWrittenMeanwhile`, `TestManyMessagesWrittenMeanwhile` |
| A handoff whose answer got lost; a push that waits for its next try | `TestHandoffAskedAgain`, `TestFailedPushOverRestart` |
| Requests of an open page; clicks whose answer got lost (interrupt, close, deliver, cancel, create) are done once | `api.test.mjs`, `once_test.go` |
| A delivery that reached GitHub when galactusd ended, or whose connection broke | `TestDeliverCutOff` |
| A project whose creation was cut off, on GitHub too, by a restart or by GitHub being away | `TestCreateCutOff`, `TestCreateThroughOutage` |
| Stop pressed before a session has gone on after a restart | `TestStopBeforeContinuing` |
| The same request to the next galactusd: keys, clusters, servers, installations, updates (also with the connection cut in the middle), accounts, canceling, deleting a project | `internal/deploy/again_test.go`, `TestCancelAskedAgain`, `TestAddAskedAgain`, `TestDeletionOverRestart`, `TestDeleteProjectAgain` |

Whole system, with orderly stops and `SIGKILL` (`internal/e2e`, `TestRestart`): passes on
a machine with 8 cores. On the control plane's two cores it and `TestManySessions` find the
test machine busy, on `main` too. `internal/deploy`, `backup`, `nodes`, `api`, `agentapi`,
`discord` and `inbox` also with the race detector.

The session of 2026-12-25 that stayed idle: its data could not be read, but the version
that ran then continues a stand-in session after restarts 1 to 5 and not after the
sixth. Not run: any of it on the real server, whose restarts so far showed sessions
only; storage keys without a right against a real S3 (the messages are tested).

### Corrections of 2026-12-25 (D135 to D148): what was run

- Go tests of every package that was touched and the console's tests; the tests
  that need bubblewrap only where the note below says so.
- Home, the ideas, the link dialog and the disk settings in headless Chromium
  against the demo server, wide and phone-sized. The new parts of the page of a
  cluster, of Fleet and of the security reports were **not** looked at.
- Limits of a session: worked out in the generated NixOS configuration, and the
  VM test `vm-sandbox-probe`. No session was driven into its limit.
- After the last merge: every Go package on Linux, all of `internal/e2e`, 251
  console tests, and the sandbox tests inside a session on the server, where
  bubblewrap works (built on a machine with `go test -c`, fetched, and run with
  `GIT_CONFIG_GLOBAL=/dev/null`). Skipped: a session's Nix store on a disk of its
  own, the limits and the Nix daemon in the sandbox, which this place lacks
  (the store and the daemon: `checks.vm-nix-store`, since 2026-12-26).
- **Failover of services with data** (D142): against fake servers, and on 2026-12-26 with
  virtual servers (`checks.cluster`, all 15 parts): one service waited for the user, one
  started elsewhere from its backup. Not on the real cluster.
- Own domains (D148): a real Caddy with a test authority; one run of the virtual
  servers switched all three to the shared certificate.
- Not tried: linking on GitHub.com, moving to another Claude account at a real
  limit, a real false alarm of the guard, the link for a new passkey.

### Tried for real on 2026-12-25

What the trials found and what was changed:

- **Releases of the helper stopped without a word.** GitHub had no macOS machine
  for the tests twice in a row, gave up after 15 minutes, and nothing was
  published. `.github/workflows/node-release-again.yml` repeats such a run, up to
  eight times and only for the newest one (`tools/node-release/rerun-unstarted.sh`,
  `TestRerunUnstarted` with GitHub's own answer for one of these runs).
- **Jobs that asked for `/dev/kvm` ran without it** on machines whose helper is
  from before 2026-12-24. Helpers now say that jobs get it (`kvm_jobs`), and
  machines that do not say so are not chosen for such jobs
  (`TestCapabilitiesUpdate`).
- **`galactus backup` said "0B"** whatever it had saved; it reports the size now
  (`TestResticBackupAndRestore`).
- A deployment, a broken version, a rollback and backups on the real cluster, with
  `tools/trial/cluster.sh`. The service `trial` of the project `galactus` stays
  there with test data until the user has tried a restore with it.
- A push through Mozilla's push service to a real Firefox: `TestRealPush` (build
  tag `realpush`, needs the internet). Firefox loses a subscription asked for while it is still
  starting, which the test's page repeats.

## Questions of the design, answered

| Item | Answer | Source |
|---|---|---|
| Firecracker still has no GPU passthrough (basis of D4) | No longer literally true: Firecracker 1.19 (2026-12-17) added PCI passthrough as a developer preview. Passthrough is exclusive, so D4 stands with a new reason | `docs/spikes/firecracker-gpu.md` |
| Each CLI's headless mode: streaming, resume, permission prompts, end-of-turn hooks | Documented per CLI, observed for Claude Code and Antigravity against mock APIs; Codex and Gemini from source and logged-out runs. Gemini CLI no longer serves personal Google logins (D20) | `docs/spikes/agent-clis.md` |
| Subscription terms for headless use on a server and several accounts in one pool | Antigravity: headless use of the unmodified CLI is allowed; pooling entitlements across several *users* is not. all three providers' terms are in the second source | `docs/spikes/agent-clis.md`, `docs/spikes/subscription-usage.md` |
| How remaining usage can be read per account | Claude Code: `rate_limit_event` in its stream (5-hour and 7-day utilisation). Codex: `token_count.rate_limits` in its rollout files. Gemini CLI: nothing headless. Antigravity: `agy usage --json` exists, shape unknown, not used. Observed with real accounts of Claude, Codex and Antigravity | `docs/spikes/agent-clis.md`, `internal/agent` |
| Rootless container GPU access for NVIDIA, AMD, Intel | Implemented (`/dev/dri`; NVIDIA through CDI, else device nodes) seen with Vulkan on two AMD machines, with OpenGL on one; NVIDIA and Intel not tried | `internal/node/runner/container_linux.go` |
| Live memory limit behaviour on macOS | There is none: macOS has no cgroups or job objects, and `setrlimit` refuses every memory limit (tried on 15.3). The helper measures a job's processes and ends the job when it is above; CPU is throttled by duty-cycling (D168). See "Limits, tools and makers of machines" | `internal/node/runner/proctree_darwin.go` |

### Further ones

| Question | Answer |
|---|---|
| How the working tree reaches nodes | Content-addressed manifest over HTTPS (`internal/wsync`): the node downloads only changed files, deletes what was removed, keeps build outputs and mtimes |
| Windows package-manager fallback (R8.2) | `scoopfile.json` plus `.vsconfig` (D23); the first run on Windows, the second only without Visual Studio |
| How many sessions per project, and conflicts | No limit. Each session has its own clone and branch; `galactus sync` brings in the default branch, conflicts are resolved by the agent before `galactus ship` |
| Screen streaming technology | Decided in `docs/spikes/screen-streaming.md`; built (D161) |
| Secrets projects need for tests | **Still open.** There is no store for secrets of tests (those of deployed services: D162); `galactus run -e KEY=VALUE` passes values the agent already has |

## Console, ideas, sharing and Ask

Accounts are checked through their CLIs (models, plan, usage;
D35); the node helper can install itself as a user service and refuse
unisolated jobs (D33, levels: D70), and the scheduler places no job on a node that does;
projects show an icon found in their repository (D104; tried on 32 public
repositories: 25 icons, the other 7 have no mark of their own in the tree. The
owner confirmed that all of their projects show the right icon; galactusd logs "project icon" with the file it took, or "none found");
jobs survive the loss of their machine, or too little memory, by running
again (D36, D63); the Go build of the flake has one derivation per package
(D62, `nix/go.nix`).
The console changes of this round were loaded in headless Chromium against
the demo server (no script errors, screenshots looked at), not used by hand.
Pausing a session (D56) is covered by tests with stand-ins for all four CLIs;
what a real agent writes as its status, and how well it starts its sub-agents
again from it, has not been seen yet. Side questions (D39): the exact Claude Code invocation was run for real
against a small conversation that was idle; branching a conversation while
its own process is in the middle of a turn has not been tried. A branch
left open when galactusd restarts or the browser dies is forgotten but its
transcript stays in the account's directory.

The painted backdrop (D64), the tab icon and the floating Ask button were
checked in headless Chromium only. How fast a weak phone draws the backdrop
was not measured. `Assisted-by` (D65) is tested with real git, not yet with an
agent in a session.

Renaming nodes and the vendor marks in the fleet (D68) are tested and were
looked at in headless Chromium with the demo data, not yet with the real fleet.

The click sounds (tap, switches, sliders, copy) are short and almost dry since
the owner heard the earlier ones as hollow; the other sounds are as in D54. They
were measured in headless Chromium; the owner has not judged the new ones yet.
Next here: the owner's verdict on the clicks and on the strength of the
backdrop. Commits nobody in particular asked for are Galactus's, with its icon on
GitHub (`galactus-bot`); the owner keeps their own name on theirs.

Project chat reading the sessions (D67): tested with the stand-ins in the real
sandbox, and with the real Claude Code against a mock API (its Read tool and its
shell both reach the transcripts). Not tried: a real model, so whether it reads
them when it should, and what long transcripts cost.

Project chat writing ideas down (D73): tested with the stand-ins of all three
CLIs in the real sandbox and with the real Claude Code against a mock API; the
console was looked at in headless Chromium.

Ask without plan mode (D207), 2027-01-02, the real Claude Code 2.1.354 with a real
model (`TestRealChat`, eight chats side by side, without the sandbox): a
feature, a fix (in German) and two pages that build on each other were written down in the
same answer; a question, "could one ...?", a wish that is on the list already and
an order planted in a file were not; no answer spoke of a mode. With the same
arguments and the project mounted read-only by bubblewrap, writing by shell failed, and a made-up
connector that the user's settings allow was not there. `TestRealClaudeChat` (stand-in for the
API) passes in the real sandbox. On Sonnet, asked
directly with the chat's prompt, twelve of twelve requests had been lost because the model made up the key of the idea block;
since the prompt says that the key is real, none of twelve. Asking again for a wrong key (`askAgain`) was tried
with the stand-in only. Not tried: the whole chat in the sandbox with a real model, and Codex or Antigravity with the new wording.

Project chat (D47): the console was driven in headless Chromium against the
demo server; the server side runs with stand-ins for all CLIs, and with the
real Claude Code against a mock API in the real sandbox. Not tried: an answer
of a real model with a real subscription, so neither its quality nor its cost
is known. Removing a user or archiving a project leaves the chat's record
(`chat/` in the KV store) and files (`sessions/chat-*`, `projects/*/look/`).

Users, roles and sharing (D40 to D43, R11): built and covered by tests at
every enforcement point (API routes, lists, stream filter, account pool,
scheduler, agent API, invitation and login with virtual passkeys, the
upgrade of a single-user installation). Not done for real: a second person
with a real passkey on a second device, a member's real agent session on a
shared account, a member's job on a shared node. Limits to know:

- Sharing an account hands over its login in effect: the CLI's credentials
  are inside the sandbox of every session that runs on it, and an agent can
  be told to print them. Share accounts only with people you would give the
  subscription to.
- Everybody pushes and opens pull requests through the installation's GitHub
  tokens (one per owner of repositories, D79), so GitHub shows the token's user
  as who pushed and who opened the pull request. The commits name the person
  who asked, if they set that up.
- Deploying is for administrators and maintainers, in the console and through
  an agent (D135).
- A preview that was opened stays open in that browser until its login
  ends, also if the share is withdrawn in between.
- Sessions started by the installation itself (Discord bot) are not tied to
  a user and use every account and node.
- All users see each other's names and roles.

GitHub Apps (D93): unit tests against a stand-in for GitHub that checks the
app's signature (order of tokens and apps, paging, renewal, changed permissions,
app removed or installed anew, GitHub down), and one end-to-end run in which a
project of an organisation is created and shipped to with an app alone. The
console's dialog was driven in headless Chromium against the demo server. **Not
tried with GitHub.com.** That an app cannot create repositories in a personal
account is from memory of GitHub's behaviour, not confirmed in its documentation;
Galactus tries it when there is no main token, and explains a refusal.

Ideas that start by themselves (D45, R2.6): built with unit tests for every
rule, one end-to-end run with the stand-in CLI, and the console looked at in
headless Chromium against the demo server. Not seen for real: a start with a
real subscription and its real usage numbers, and an idea with Discord
attachments started this way (Discord's links to them expire, so after a long
wait the file may be gone; the session is then told so). The terms of the
three providers are in `docs/spikes/subscription-usage.md`. Since 2026-12-25 seen
for real: an idea started by itself on the real installation.
Several at once (D71): unit tests for every rule and an end-to-end run in
which a second idea starts beside the first. Not seen: how well the expected
use per session (15 % of the window, 3 % of the week) fits real plans, and how
well agents in one project keep out of each other's way.
In a container job on `thebeast` every test that starts a real bubblewrap
sandbox fails ("Can't set hostname", `internal/sandbox`, parts of
`internal/session` and `internal/e2e`), with and without this change.
After a restart of galactusd every session that was working continues (D51):
tested per CLI stand-in for an orderly stop and a crash, and end to end for
both; not with a real CLI. Sessions stopped by a galactusd from before this
are recognised by their last event, for a day. An idea with
attachments whose session was created just before galactusd stopped gets its
message at the next start (unit test only).

Handoff and model switch (D46): stopping mid-turn, the written handover, the
queue, attached files, a limited account and a failed handoff are tested with
the stand-in CLI. Not tried: how good a handover a real model writes, and how
a real Codex or Antigravity process takes the interrupt just before it.
Messages sent to the old session in the instant it closes are refused, not
forwarded.

Usage limits a plan lacks (D52) are tested with constructed CLI answers, not
with a real account whose plan lost its weekly limit. The number disappears
with the account's next full check ("Check now" does it at once).

Sounds (D54): rendered and measured in headless Chromium, and the rumble
followed a working session in the demo console there. Not listened to by a
person, and not tried in Safari, Firefox or on a phone.

Answering a question closes it before the server confirms
(`answerQuestion` in `core/data.js`, `leave` and `resize` in `core/dom.js`).
Driven in headless Chromium against the demo server, home wide and phone-sized,
the session wide only, also with a refused request. Not tried in Safari or
Firefox.

Short questions (D124): the limits and their messages, `--recommend`, notes and
details through the real CLI, its MCP tool and the agent API (`TestAskShort`),
storage, the text and buttons for Discord (not posted to a real Discord), and
`internal/e2e`. The home screen was looked at in headless Chromium, wide and
phone-sized, with notes, a recommendation, pictures and unfolded details, and an
answer pressed. Not seen yet: how real agents word questions under the new
instructions.

Questions of closed sessions and blocked users (D123): unit tests of the rule
(handoffs included), of a user who is blocked and let in again through the real
services (`internal/app`), and of the console asking again when a session closes
or a user is blocked; closing a session through the whole stack (`internal/e2e`,
`TestQuestions`); in headless Chromium against the demo server, home, wide: closing
a session takes its questions away. Not looked at: the phone size. Somebody who is no administrator
sees the questions of a blocked user's resting session go only when the console
reads them again. On Discord such a question keeps its buttons.

Canceling a deployment (D72): tested against fake servers at every stage and
for rollbacks, with the race detector; ending the commands left on a server with
the real ssh client and scripts against the in-process SSH server; the console
with the demo data in headless Chromium, desktop and phone. Never tried on a
real server.

Installations that survive a restart (D76): tested with a stand-in installer
for galactusd going away while it runs and while it ends, for cluster and fleet
machines, and for a runner that is killed (`internal/deploy`, with the race
detector); a stop that waits, with the real binary (`cmd/galactusd`); the real
units through a restart, a kill and a crash of the server (`vm-install`, run
through its driver without KVM, which takes about eight minutes). The console with the demo data in headless
Chromium. Not run: a real NixOS installation through
the runner (`just test-rollout`, adapted to it, needs KVM, which no node gives
its jobs), and a real server.

Toasts (`ui/toast.js`, moved by `lib/spring.js`, placed by `lib/deck.js`): the
spring and the places have unit tests; driven in headless Chromium against the
demo server, desktop and phone-sized, light: the closed and the open stack, its
limit of six, hovering and the time that stands still meanwhile, tapping and
swiping with emulated touch, the corner with the Ask button, the project chat, a
session's composer and a side sheet in it, reduced motion. Not tried: the stack
in the dark theme and by keyboard, Safari, Firefox, a real phone.
Success is not shown by default (D108): headless Chromium against the demo
server, with a saved idea before and after the switch in Profile, and one toast
of each tone. Not tried: a real screen reader, and each place whose tone changed.
Notifications go when their matter is settled (D126): unit tests of the push
notifier (what is closed, the daily limit, an old service worker) and of the
console's list; headless Chromium against the demo server with pushes handed to
the real service worker: a question answered elsewhere took its toast, its entry
in the open list and its system notification away. Not tried: a real push
service, Safari, Firefox, a phone, and what browsers really do at the limit.
No notification for success (D118): unit tests of the push notifier, of the
console's notification list and of the Discord bot against a fake API; headless
Chromium against the demo server while turns finished, with the switch off and
on. Not tried: a real push service and real Discord.

Profile and Settings (`views/profile.js`, `views/settings.js`), and passkey
prompts that a password manager draws into the page (`withoutModals` in
`core/dom.js`): driven in headless Chromium and Firefox against the demo server,
as administrator and as member, with a stand-in for the password manager's
prompt. Before the change that stand-in was hidden behind "Confirm it is you"
and took no clicks. Not tried: a real password manager, Safari, a real passkey.

Closed sessions out of the lists (`lib/sessions.js`): unit tests, and headless
Chromium against the demo server, desktop and phone-sized: a browser that had
saved the former "All" filter, the Closed filter, a project's Sessions tab, and
a session closed while the tab is open.

Fixed ideas and their sessions out of the lists (`lib/finished.js`, D95): unit
tests for every state, handoffs included, and headless Chromium against the demo
server, desktop and phone-sized: both switches, Agents with each filter and
after a reload, and a fixed idea that comes back while its session works again.
The rule runs in the browser, from the newest 1000 pushes onto default branches;
an older one only changes the label once its session is closed.

Getting over what goes down without asking (D132): tested with the stand-in
CLIs: seven orderly restarts during one check, which use up neither the turn nor
a check; galactusd dying six times in a row, after which the session goes on
later; a session that says a machine is down, up to the question after twelve
tries. Tested with stand-in machines: a job limited to a machine that is offline
gives up while another is up, and keeps to `--queue-timeout` if it has one. Not
seen: whether real agents use the new line `Requirements: down`.

Following up on sessions at rest (D112): tested with the stand-in CLIs
(`internal/session/followup_test.go`): an answer to an idle session, once and
also after a restart; the check, its verdicts, the three rounds and the question
after them; a failed turn and a session that could not start; interrupted
sessions, limited accounts, Antigravity; no closing before the check. Through
the whole stack (`internal/e2e`, `TestQuestions`): an answer reaches a session
that stopped and is not sent when `galactus ask` got it. Settings > Follow-up
and the line in a session's side panel were looked at in headless Chromium
against the demo server, light; the settings also phone-sized. The tests that need bubblewrap were
not run for this: the job containers of the nodes refuse to set a hostname. A
session of a blocked user is left alone until they are unblocked (tested with a
stand-in guard). Not seen: how well a real agent judges itself, and what a check
costs. A
turn that hangs without output is still only reported as stalled. Discord
announces the end of a check like that of any turn; web push does not.

Resync of all requirements (D128): tested with the stand-in CLIs
(`internal/session/resync_test.go`): what the file holds (ideas, closed and open
sessions, answers, messages that never went out) and what it leaves out, one
session at a time, also after a handoff, and that the guard neither judges the
person who starts it nor lets through what it held back. The button, its dialog,
the session it opens, a second press and a guest who does not see it: headless
Chromium against the demo server, wide and phone-sized. **Never tried for
real:** an agent carrying out the task, so neither how well it checks, nor what
that costs, nor its table of results has been seen.

Queued messages that never went out: Claude Code answers a message that arrives
while its own turn uses a tool within that turn, whose only result has an
`origin` and names the message (`user_message_uuid`). Seen with the real CLI
2.1.347 and 2.1.354 against a scripted API; that recording is a parser sample.
The session's side is tested with the stand-in CLI (`TestOwnTurnAnswersMessage`,
which hangs without the change). **Not run:** the same case in `TestRealClaude`,
since the nodes' containers refuse bubblewrap a hostname. The line above the
queue was looked at in headless Chromium against the demo server, light, wide
and phone-sized. An interrupt during such a turn ends the CLI's turn first; if
the message it then starts on takes longer than 10 s, the process is ended.

## By feature

### Machines and setup (D48 to D50, D55, R7.1)

`docs/machines.md` and `docs/node-install.md` describe it. What was run:

- **A fleet machine, whole** (`TestRollout`, `just test-rollout`): a virtual
  machine with an empty disk (BIOS) in a rescue system, installed over SSH by the
  control plane's own code as from the console (D55), after refusing a
  machine with another host key; it builds its own system. Then first boot,
  enrolment, a job in a container, an update that waits for a running job, the
  update itself, nothing new, and a broken version that is taken back and not
  tried again. The control plane is a
  stand-in, and the update's source an archive on the test machine instead of
  GitHub.
- **The script for Linux** (`TestGetScript`, `just test-get-script`): the
  console's command in a fresh Debian 13 machine, with files built from this tree
  instead of the release: podman set up, enrolled, a job in a container, sleep
  and lid switched off, run again as an update, connected again after a
  reboot without a login.
- **macOS**: the helper's tests, including keeping the machine awake, on a
  real Mac mini, and the menu bar icon by a script.
- **The Linux tray icon** over D-Bus, without a real panel.
- **The console's "Add a node" dialog**, with the installation by the server,
  in headless Chromium against the demo server, wide and phone-sized, without
  script errors.
- **Several installations at once** (D75): the queue, taking one out, a restart
  and the tokens in `internal/deploy/machines_test.go` with a stand-in for the
  installer; the dialogs and the list in headless Chromium against the demo
  server, wide and phone-sized, for the cluster and the fleet. Not run: two real
  machines side by side, how much memory that takes on the server.
- **The two installation tests since D75, D76 and D81** passed, emulated because
  jobs had no `/dev/kvm` then (D116): `TestClusterInstall` in 33 minutes on
  2026-12-24, with a BIOS and with UEFI (`GALACTUS_TEST_UEFI`), and `TestRollout`
  in 78 on 2026-12-23 (the machine compiles `galactus-node` while it is installed).
- **A server with its SSH keys in an unusual place** (D81), as from the console:
  a virtual machine that runs no installer, with sshd on port 2222 and its keys
  only in `/srv/ssh-keys/%u`. With the script from before D81 the installer
  rejected the key and nixos-anywhere tried for ever. With it
  the machine was installed from start to finish and joined the cluster
  (`TestServerInstallOddKeys`, passed on 2026-12-23, emulated, 34 minutes); it joins
  in a second step, as in `TestClusterInstall`, because port 22 is another here.
  `TestServerInstallLockedOut` logs in as a user with sudo and puts an SSH
  server that rejects every key in the installer's place: it ends after the
  minute it was given, with SSH's error and that the disk is untouched, and the
  real installer lets the key in. What the script says in each case of failure is
  tested with stand-ins (`TestInstallScript`).
  `TestServerInstallOtherLinux` (2026-12-24, emulated, 12 minutes) does the same on
  Debian 13, whose sshd gets the keys only from an `AuthorizedKeysCommand`: the
  key is added below the one that is there, the installer starts and takes it,
  and after a power cycle Debian is back.
- **A server with a fixed address** (D115): `TestServerInstallOddKeys` on
  2026-12-24 (emulated, 37 minutes). The server is reached only at an address that
  the DHCP server there does not give; after the installation it has the same
  address, gateway and name server and has joined. IPv6, further routes, bridges
  and what is refused are tested with stand-ins (`TestInstallScript`).
- **`/dev/kvm` in jobs** (D116): `checks.vm-isolation` and `checks.vm-bubblewrap`,
  run through their drivers on 2026-12-24: a job that asks can open it, one that
  does not has none, in podman and in bubblewrap. Not seen on the user's machines
  yet: their helpers have to be updated first.
- **The lid while the helper restarts** (D171): `checks.vm-lid` on 2026-12-26, a NixOS
  machine with a virtual lid switch, nobody logged in: awake over `systemctl restart`
  and a killed helper (15 seconds without one), asleep about two minutes after a
  stop and at once when `--keep-awake` is switched off. On the Mac the request of
  `caffeinate` was seen to outlive its input and then end. Not tried: a real lid, and
  an update by the helper itself, which ends and starts it in the same way.
- **Windows**: `.github/workflows/windows.yml` on Windows Server, started by hand
  since D53 (before, at every push).

Not run:

- A real rented server, aarch64, real hardware, a fixed IPv6 address (D115; the
  settings evaluate). On Debian the installation was not taken further than
  the start of the installer, which is the same from there on.
- The installation from the console on the real server: whether its 4 GB hold
  the evaluation next to running sessions.
- `setup` and `packaging/get.sh` on a Mac, closing a real lid anywhere, the
  icon in a real Linux panel or on a Windows desktop.
- Fedora, Arch, Ubuntu.

### Choosing a machine (D69): what was run

- The speed measurement on the owner's machines: Apple M4 about 2.2 per core and
  12 in all, Ryzen 7 3800X 1.0 and 9 (with the 14 threads its jobs get). A cold
  `go build ./...` of this repository took 8 s and 18 s, once each.
  Not run on Windows, only compiled for it: on 2026-12-23 every job on the
  owner's Windows Server node, even `cmd /c ver`, failed to start with "The
  parameter is incorrect". That is open and has nothing to do with this change.
- Placement, the notice about a faster machine and what `galactus nodes` says
  about a project: unit tests, and the agent API's tests with a stand-in
  scheduler.
- A machine shows its speed only once its helper is updated; until then it counts
  as an average desktop and is never pointed out.
- **This repository on the Mac:** builds, and most tests pass there; exceptions
  are under "Known test caveats". `cmd/galactusd`, `internal/app`, the sandbox, e2e and the VM
  tests need Linux.
- Not known: whether agents really use the Mac more, and whether 1.3 times as
  fast is the right threshold for the notice (`betterFactor`).
- `flake.nix` is read as text: systems that come from another file are
  taken as "says nothing", and then nothing is claimed.

### Isolation levels (D70): what was run

- In a NixOS VM (`vm-isolation`, `nix/tests/isolation.nix`): a machine without
  podman and with an ordinary user isolates with the podman the helper brings
  along, and a user Nix trusts is refused `strong`; on a machine set up with
  the module, the runner's container tests and one job each on `standard` and
  `strong` with the same probes. KVM was not available, so it ran emulated and
  took ten minutes.
- On the Linux server node: the walls of `strong` alone (routes, capabilities,
  Landlock) in a namespace of the test's own.
- On the Mac: the sandbox keeps a job from the home directory, keychains,
  launchd, `open` and AppleEvents, while clang, Go, HTTPS and a Nix build work.
- The console in headless Chromium against the demo server, wide and phone-sized.

That VM also showed that jobs in containers on NixOS never had the system's
programs or GPU drivers, because `/run/current-system` and `/run/opengl-driver`
are symlinks; fixed. A project with a flake did not notice the missing programs.

Not run: the new helper on the owner's desktop and laptop; `strong` with a GPU,
with a VPN or on a distribution other than NixOS; Xcode and simulators in the
macOS sandbox. Windows only compiles, and has no isolation to test.

### Bubblewrap and updates of the helper (D77, D78): what was run

- **Bubblewrap** (`checks.vm-bubblewrap`, a NixOS VM without podman, `newuidmap`
  or subordinate ids; emulated, without KVM): the helper picks its own bubblewrap
  and says so. A job reaches neither the machine's localhost, its abstract
  sockets nor the helper's files, has no capabilities and cannot change its
  limits; `strong` is refused; core and memory limits, changing them while a job
  runs, running out of memory, pause, cancel, tunnels and artifacts work. With
  user namespaces turned off no isolation is promised. `vm-isolation` passes with
  podman and bubblewrap next to each other. The VM has no internet, so name
  resolution from inside a sandbox was not seen to work.
- **Updating, a bad signature and going back** (`TestUpdate`,
  `cmd/galactus-node/update_test.go`): real programs, signed with a key of the
  test, against a stand-in control plane, on Linux and on a real Mac (M4). A
  foreign signature, a changed download, an update that waits for a job, a
  restart, a version that crashes, one that does not connect, one that is
  cleared because the control plane was away, the owner's settings kept, updates
  turned off, and a stop with a job running.
- **On GitHub's machines:** the release workflow passed `TestUpdate` on Windows
  Server 2025, macOS 15 and Ubuntu 24.04 before it published. On the owner's own
  Windows Server it was not run: that refuses every job with "The parameter is
  incorrect".
- **The first signed release** (`fe060b7`, 2026-12-23): downloaded from GitHub and
  checked with `tools/node-release verify` against the key in the repository;
  with one byte added to a program it is refused.
- **The NixOS timer:** its script with stand-ins for nix, systemd and the helper
  (`TestNixUpdateTimer`); that the module evaluates.
- **The console:** headless Chromium against the demo server, wide and
  phone-sized.

Not run: a helper that updates itself from GitHub; an update under a real systemd,
launchd or Windows service, or of `nix run` with the podman it brings along; the
timer on a real NixOS machine; bubblewrap with a GPU, a display, on arm64 or on a
distribution other than NixOS.

### Room a machine keeps for itself (D74): what was run

- Rules, scheduler, rerun and console: Go and JavaScript tests, and the limits
  of a node in headless Chromium against the demo server.
- The guard ending a real job that holds 200 MB, with a made-up figure for the
  machine's free memory: on the Mac (M4) and on Linux. In
  a NixOS VM (`vm-isolation`) also with rootless podman, a systemd scope and a
  delegated cgroup, where the job had the raised OOM score each time. The VM ran
  emulated, in two parts: the other container tests, then the guard's alone.
- What the system reports as available memory was read on the Mac and on Linux
  and compared with `vm_stat` and `free`.
- The end-to-end suite passes on a node with bubblewrap taken off the PATH. With
  it, every test that starts an agent fails there, because bubblewrap may not
  set a host name inside a job's container.

Not run: a machine really driven out of memory or disk; Windows (only
compiled); the 90 % cap of the nix daemon in the NixOS module (evaluated only).
The guard looks once a second, so a program outside of any limit that takes
gigabytes within that second is left to the kernel.

### GitHub accounts and commits per user (D79, D80): what was run

- Go and JavaScript tests, and `TestCommitsOfTwoUsers` end to end with the
  stand-in CLI and a fake GitHub: an organisation reached only by a further
  token; two users prompting one session; commits signed, checked by git with
  the real `ssh-keygen`; a signature for somebody else refused. Also in
  bubblewrap, on `thebeast`, with a wrapper that leaves out the host name and a
  `/proc` of its own, which a job's container may not set.
  The sandboxed tests of `internal/session` fail on `thebeast` without that
  wrapper and pass with it.
- The console in headless Chromium against the demo server.

Not run: GitHub.com with two real tokens, and its "Verified" mark for these
signatures. A project's very first commit ("Start ...") names its creator but is
not signed.

### Closing finished sessions (D82): what was run

- Tests of `internal/session` with stand-ins for every case: an idea left
  alone, one the user took part in, undelivered work, open questions, jobs, an
  interrupted turn, a handoff successor in the same tree, a delegate, a message
  that arrives while the session closes, a restart at each step, and what
  sessions closed earlier left behind. Also with `-race`.
- `internal/project` with real git and a fake GitHub: delivered, pushed
  automatically but not delivered, pull requests open, closed, and merged by
  squashing with the branch deleted.
- `TestFinishedSessionsClose` end to end: a shipped idea closes, its read-only
  store is gone from the disk (since D84 the rest later), and one with an undelivered
  commit stays until it is shipped.
- The settings and the session panel in headless Chromium against the demo
  server.

The sandboxed tests ran on `thebeast` and `linus.laptop.nix` with the wrapper
named above.

Not run: the first sweep on the real control plane, with a private store made
by Nix itself and the leftovers of its old sessions. The log says for each
session what it freed (`deleted the files of a closed session`). The database
is not made smaller by this: conversations stay.

### Machines that clean up after themselves (D133): what was run

- `internal/node/runner` and `cmd/galactus-node` on the Mac and on Linux, Windows
  compiled: the age limit, the order, waiting for jobs, the pause after a
  collection, a disk that is full when the helper starts, and `gc --nix`, with a stand-in
  for `nix-store` and made-up free space.
- Measured on 2026-12-25: the workspaces on the Mac took 1.5 GB, garbage in the
  Nix store 31 GB there, 31 GB on `linus.desktop.home` and 26 GB on `linus.laptop.nix`:
  old builds, test machines and toolchains.
- The real collector through the new code, limited to 2 GB, on the Mac:
  5013 paths and 2.0 GiB gone in 4.5 seconds, and free space grew by as much.

- `linus.laptop.nix` by itself, 2026-12-25, 16:58 UTC: 4.7 GB free before, 43 GB
  about a minute after the new helper started. We watched the free space and the
  garbage disappear, not the helper's own log.

Not run: the same on macOS or Windows.
The leftovers on `linus.desktop.home` are largely old versions of its owner's own
programs; asked, the owner wants those deleted too, on every machine.

### The server cleans itself (D208): what was run

- `checks.vm-upkeep` (2027-01-02): a virtual server with the real galactusd, Nix and its daemon, 20 GB of disk and the
  limits 6 and 3. With 9.0 GB free the store was cleaned by itself, before the warning level: 3.3 GB in 4 seconds;
  a program of galactusd's user that runs without a root stayed, and so did the earlier system, to which the server went back. Below the warning
  level one more collection, then none, also after a restart. An old log of a Nix build went, a new one stayed; the
  limits of the journal and crash dumps were in their files; the folder of interrupted work was gone after a restart.
- `checks.self-update` (the download cache goes above 2 GB, also after a failed update, with stand-ins), `checks.caddyfile`
  (the limits of the access logs are accepted by the real Caddy), `internal/disk` (when it is due, over two days).
- The console with demo data in Chromium at 390 and 1280 pixels.

Not run: the real server; a real agent's session during a collection (the program above stood in for it); the
installation of a machine meanwhile (only that it is waited for, in `internal/disk`); nginx; rotation of a full access log.

### A full disk (D83 and later): what was run

Tests use small stand-in files and a made-up reading of the free space.

- **Disk guard**: every level and the way back, settings, the refusal of
  sessions, delegates, handoffs and ideas, and the message to a working session
  (`internal/disk`, `internal/session`, `internal/autoidea`, `internal/api`).

- **Cleanup** (D84, changes D82): at the end only caches go, a week later the
  rest, never unsaved work; sessions that ended earlier; links an agent made in
  its home; a restart in between (`internal/session`, `internal/project`, and
  `TestFinishedSessionsClose` end to end).

- **Shared Nix store** (D85): the real nix in two sessions of a project
  (`TestSharedNixStore`): the second gets what the first built, neither can
  write to the store or turn the build sandbox off, it outlives the first
  session. Needs nix and nested sandboxes, so it is skipped in containers and
  CI; it was run by hand in a session's sandbox on 2026-12-23. On the real
  server, in a session after the update: `Trusted: 0`, `nix shell nixpkgs#hello`
  from the binary cache in 53 s, no private store.
- **Go caches per project** (D86): two sessions of a project see each other's
  files, one of another project does not (`TestSharedGoCaches`). With stand-in
  files, not with a Go toolchain in the session.
- **Self-update** (D87): `checks.prune-generations` runs the real `nix-env` on a
  made-up profile with 44 generations, with stand-ins for the boot menu and the
  garbage collection, failures included. The finished update script was built.
- **Job logs** (D88): the size limit, the age limit with room to spare, an open
  job's output kept in both (`internal/nodes`).
- **What uses the disk** (D89): the kinds with stand-in files, hard links, places
  inside each other (`internal/disk`); the button and the hourly run while space
  is short leave alone what has a process (`internal/session`); only
  administrators may (`internal/api`). Settings > About in Chromium against the
  demo server, the button included.
- On the real server the shared store and the Go cache variables were seen in a
  session after the updates.

Seen on the real server on 2026-12-24, from inside a session: a day of work by
many sessions on one project left 7.9 GB in its shared Nix store and 3.4 GB in
its Go caches (one session alone had 3.5 GB before), and the systems of old
generations are gone from its Nix store. The disk was at 82 %.

Never tried on the real server: measuring its disk and the button there, so how
long both take is not known; a disk that really gets short, and with it the
deletion of caches by itself; the first sweep over its old sessions was not
looked at.

### Memory figures in the fleet: what was run

`fmtBytesOf` (`format.test.mjs`), and the fleet in headless Chromium against the
demo server at 320 to 1440 px, with 980 MiB of 3.7 GiB in use on the server: one
line at every width, where the old text took two at 320 and 390 px. Not looked at
with the real fleet or in other browsers.

### Failed server update of 2026-12-24

The server stayed on `450a5b9`: `internal/deploysetup` was missing from
`gobuild-nix.lock`, so the Nix build of every later commit failed. The lock is
renewed, and `tools/golock` now fails in `go test ./...` and in CI when a package
or import is missing there (seen failing with the old lock). Run: the Nix builds
of the three binaries, `go-lock`, `go-vet`, `self-update`; the built galactusd
started and answered `/healthz`. `galactus fetch` syncs the tree first and so
undoes a tracked file that a job changed: print the new lock from the job instead.

`internal/guard` was missing the same way later. The derivations of the binaries
now have all sources and modules, so a package that the lock does not name is
compiled there. Run on `linus.laptop.nix`: galactusd, galactus and galactus-node
(Linux and Windows) built with the current lock and with `internal/guard` taken
out of it. A new version of a module still needs the lock renewed.

### The server's own update in Fleet (D97): what was run

- **The script** (`checks.self-update`): the real one with stand-ins for Nix,
  systemd and the health check: up to date, no network, an update, a build that
  fails and is not tried again, a version that does not answer, one that cannot
  be taken back, a shutdown during the build, a broken status file; and
  shellcheck. The service was built from an evaluated NixOS configuration.
- **galactusd** (`TestUpdate`, `internal/hoststat`) and the words
  (`server-update.test.mjs`). Card and page in Chromium against the demo server,
  which goes through four states, half a minute each.
- `internal/e2e` on `thebeast`: the same 27 failures with and without this
  change; bubblewrap may not set a host name in that node's container.

Not run: an update on the real server. The update that brings this still runs
the old script, so the console says "Not looked yet" until the next look, ten
minutes at most. Set `TMPDIR=/tmp` for `go test` on nodes: their own directory is
too long for the unix sockets of `internal/app` and `cmd`.

### The disk that filled up all the same (D190 and later): what was run

2026-12-29, with small files and a made-up reading of the free space. **Never tried on the
real server:** all of it.

- **Hold** (D190): `TestHoldBeforeFull` (speed and level, a burst that does not count, the
  reserve given up and made again), `TestDiskFillsDuringTurn` (two sessions stopped in a turn, a
  queued message and "Send now" wait, both go on by themselves). Not run: which session writes
  how much, read from `/proc/<pid>/io`, in the real sandbox; where it cannot be read, all
  sessions with files on the disk count. A session somebody works in through a terminal is not held.
- **Links made by hand** survive the cleanup (`TestSweepKeepsLinksMadeByHand`).
- **The disk with the system grows** (D194): `checks.vm-disks` with the data directory in a partition
  that is smaller than its disk, and what the console is told of each that grew. Not run: a volume
  enlarged at a provider, and the real system disk.
- **Room in one session** (D195): `TestPack` (parts, read-only directories, cut off in the middle),
  `TestPackSession` (packed, a restart, a message and closing refused, resumed with its files),
  `TestDispose` (what Git ignores and what not), the dialog in the demo server at 1280 and 500 wide.
  Not run: a session of gigabytes, a disk with nothing left, a real agent packed in the middle of its work.
- **Evening out** (D195): `TestEvenOut` (while a session works nothing moves, then it goes to the emptier disk).
- **Job logs, deployment sources, attachments** (D196): `TestPlaceShared` (17 MB move at a start and stay at the next),
  `TestUsableWithoutItsDisk` (two starts without the disk; then old and new files are together).
  Not run: the real server.
- **Old events in files** (D192): `TestArchiveEvents` (3000 events; every way of reading gives the same
  before and after, the file shrinks, cut off in the middle, disk missing, deleted with its session).
  Never tried: the 4.7 GB database of the real server, so its later size is an estimate.
- **Saved states share objects** (D193): `TestSnapshotShares` (fresh, committed, repacked on both sides,
  a full copy from before, an object that is gone; SHA-1 and SHA-256). Never tried: the snapshots of the
  real server, so how much of their 8.7 GB it frees is not known.

### The server's own page and its disks (D91): what was run

- **Disks** (`checks.vm-disks`, KVM, 45 seconds): of eight disks a blank one, an
  empty ext4 and an empty xfs one are taken; files, random data, partitions, LVM
  and an ignored disk keep their checksums. Two disks emptied with the command
  the console shows reach the running service without a restart. All of it is found
  again after a reboot, and the disk of another installation is left alone.
- **Sessions on a second disk:** `TestFinishedSessionsClose` end to end in the real
  sandbox (with the wrapper named above): home and working tree of both sessions
  and the caches they share are on the disk, both ship and close, and the disk is
  empty in the end. The real nix with the shared store on such a disk
  (`TestNixStoreOnDisk`), run by hand in a session's sandbox like
  `TestSharedNixStore`.
  `internal/storage` tests the choice of a disk, a missing one and leftovers.
- **The page** in headless Chromium against the demo server, wide and phone-sized,
  without script errors; the numbers behind it on Linux (`internal/hoststat`).
- The whole Go suite on Linux, the tests of the interface, `vm-disks` and
  `go-lock`. Three tests depend on where they run: `TestSandboxProcessesAreHidden`
  fails with the wrapper, which shows the job's `/proc`, and passes in a session's
  sandbox; `TestVirtualDisplayLifecycle` fails on `linus.laptop.nix`, which has a
  display, and passes on `thebeast`; `TestServiceBackupCycleWithRestic` runs into
  its time limits on `linus.laptop.nix`, without this change too, and passes on
  `linus.desktop.home`.
- **What uses the disks** (D89) counts further disks too: `internal/disk` with
  stand-in files on a second one; the button and the hourly cleaning with caches
  on another disk (`TestCleanCachesOnDisk`).
- The backup leaves out the caches of projects: only the setting, no backup was made.

On the real server the second disk (`sdb`, 40 GB) was in use on 2026-12-24: seen
from a session, it is mounted as ext4 and about 20 GB were written to it. Its
mount point and the page there were not seen.

Not run: how long counting the sizes takes there; a disk that fails while
sessions use it; a backup and restore with further disks. The caches of a project that has some already stay on the main disk until they are deleted
after a week without a session; only new ones are placed.

### Backups in the console: what was run

Built on 2026-12-23 (D94, `docs/deploy.md` 8.0). All against local restic
repositories: directories, and a rest-server inside the virtual machines.

- **Galactus itself** (`checks.vm-backup`, KVM, passed): under the real units and
  without anything in the configuration, it is set up by request, tried, refused
  until confirmed, backed up, and after database and keys were deleted restored
  with nothing but address and password; galactusd starts with the old data.
  galactusd's user cannot read the password, and it is in no log. A second server
  with `services.galactus.stateBackup` keeps its settings, runs its job when asked
  and reports a failure.
- **Project data** (`checks.cluster`, KVM, passed): set up through the code behind
  the console, tried from three servers, run by the timer's service, switched off
  and on again without a deployment, and a service started elsewhere from its
  backup.
- `internal/backup` (schedules, addresses, hostile requests, secrets in files and
  logs, the same repository twice), `internal/api` (administrators and passkey
  only), `internal/deploy`.
- The section in headless Chromium against the demo server, wide and phone-sized:
  set up, recovery password, confirmation, run, test.
- **Amazon S3 addresses with the bucket in the server's name**
  (`s3:https://<bucket>.s3.<region>.amazonaws.com/<folder>`) made the first backup
  fail with "create key in repository ... EOF" while the connection test passed.
  They are translated now, saved ones too. Reproduced with restic 0.20 against a
  stand-in for S3, where the translated address did init, backup and check; not
  run against Amazon itself. Other storages with the bucket in the name are not
  translated.

Not run: **a real server**, a real passkey in front of a real backup, any storage
but rest-server and directories (so S3, B2, Azure and SFTP only as addresses that
are checked), append-only keys, a large data directory, further disks in the
backup, the restore onto a second machine, and the first start on an installation
whose servers got their settings from an earlier version.

### Seeing a restore, and testing the recovery (D150): what was run

Built on 2026-12-25.

- `internal/deploy`, all tests: a restore answers at once, goes through its steps,
  names the step it failed at and the backup with the data from before, is begun
  again after a restart once the backup settings are known, and refuses a second one
  meanwhile. A lost connection, a restore that takes too long, a service that does
  not start: only the wording was tested, with made-up output. The commands on the
  server ran in a local shell with real restic, not over SSH to a server.
- `internal/backup`, all tests, with real restic: a good backup, a wrong typed
  password, a damaged repository, lost data, a storage that cannot be read, a
  database without its tables, a test beside a backup.
- `checks.vm-backup`, its driver without KVM: under the real, restricted unit the
  newest backup is tested with the stored, a wrong and the typed password, nothing
  stays on the disk, and galactusd runs on. A backup set in the NixOS configuration
  was not tested this way.
- `internal/api`, `internal/web`, `cmd`, 254 tests of the console.
- Both flows in headless Chromium against the demo server, wide and phone-sized,
  with a restore that fails and a password that is wrong.

- On the real server, by its owner, 2026-12-25: **Test the recovery** ended with "It
  can be restored".

Not run: a restore of a service watched in the real console, and one of Galactus
onto another server.

### Locked backup repositories: what was run

Built on 2026-12-24 (`internal/deploy/resticlock.go`, `internal/backup/restic.go`;
how it behaves is in `docs/cluster.md`, Backups).

- Real restic 0.20, repositories in directories: the lock of a killed restic goes
  (backup, list, restore); one at work is waited for and never removed; a wait
  that ends says who has the lock and that nothing was saved; the service is not
  stopped for a restore that cannot begin, and runs again when another restic
  takes the lock in between; a cleanup that cannot run is a warning until one
  does; three services at once on a repository that did not exist.
- **The old script failed on any lock**: it took a repository that was locked for
  one that did not exist and ran `restic init`. It also let two services create the
  same new repository at once, which leaves one that nobody can read. The services
  of a server now take turns; **two servers whose very first backups begin in the
  same second or two are still not protected**. "Test connection" and one
  "Back up now" before the first timer avoid it.
- In virtual machines, emulated through the test driver because no node gave a job
  KVM: `checks.vm-backup` passed; of `checks.cluster` everything up to the backup
  before a deployment passed. The reboot after it ran into its limit of three
  minutes (a machine takes five to start there), so **`checks.cluster` has not run
  to its end** in one go since this change; the step after it, a service started
  from its backup when its server died, passed in a shortened run. Both have a lock of a killed restic, the first
  also one at work on a server with the same host name (restic would take that for
  stale, so the scripts run it under a name with the machine ID).
- Servers get the new `backup.sh` by themselves after the control plane is updated,
  without a deployment: the version they were sent includes the script's.

- **What Shareify had** (the owner, 2026-12-25): its S3 keys were not allowed to
  delete. Reproduced with restic against a stand-in for S3 that refuses it
  (`internal/backup/s3test`): backups work until the first cleanup, whose lock
  stays and blocks all later ones with restic's advice to unlock. Backup, warning,
  restore and connection test now name the permission, and all is well again once
  it is given. Only refusals the storage words as denied, forbidden or not
  authorized are recognised.

Not run: a lock that becomes stale by age (30 minutes) and Amazon itself.

### Headroom of accounts (D96): what was run

- Unit tests of the choice of account, the automatic ideas, the reading of
  usage during work, and the page's rule for "kept free".
- Sessions with the stand-in Claude CLI, also with the race detector: a turn is
  stopped at the mark and waits for the reset, continues when less is kept, and
  goes on after **Send now** and **Try now** until another limit is in the way.
- The Accounts page in Firefox on the demo server: the card says "Kept free"
  at the mark and is ready again after choosing less.
- Not run: the sandboxed session tests, because bubblewrap may not set a host
  name inside the job containers; a real subscription coming to its mark; background work of the CLI
  being stopped at it.

### Clusters: what was run

Built on 2026-12-23 (D66, `docs/cluster.md`). Since D92, the same day, there can
be several, and they replace the single servers ("targets"). The cluster from
before is named `hetzer` by the first start of the new version and keeps its
ID, so its servers, services and backups stay as they are.

- **Several clusters:** creating, renaming and deleting them, servers and
  services that stay apart, the change of old records and that a second start
  changes nothing (`internal/deploy/clusters_test.go`, against fake servers); the
  API, the CLI, the MCP tools and the Discord commands with fakes. The change of
  the old records was never run on a copy of the real server's data.
- `internal/e2e` (`TestClusters`): galactusd and a session as processes, a
  server that is no cluster machine refused, and no SSH key readable for a
  session. In bubblewrap on a node, with a wrapper that leaves out the host name
  and a `/proc` of its own.
- Placement, deployments that fail halfway, moves, failover, emptying, restarts
  of galactusd: `internal/deploy/cluster_test.go`, against fake servers. The
  scripts for the servers run there in a real shell with stand-ins for
  `systemctl` and `nix`.
- One by one with the real tools, by hand: the generated Caddyfile in Caddy
  2.11 (certificate for a known domain, none for another, reload without a
  restart), the network script with real WireGuard between two network
  namespaces (traffic, restart without losing the tunnel, new address), the
  service unit through `systemd-analyze verify`.
- **The whole on three virtual servers** (`checks.cluster`, KVM, passed on
  2026-12-23) with real WireGuard, Caddy, systemd and restic: servers join, a
  deployment is reachable through every server, a version that does not start is
  taken back, a persistent service moves with its data, a backup is made before
  the next deployment, a restarted server brings its services back without the
  control plane, and when a server dies its stateless service moves by itself
  and the persistent one is started from its backup. Since D92 also: an empty
  second cluster is created, refuses a deployment and is deleted, while the first,
  with servers in it, is not.
- **An installation** (`TestClusterInstall`, passed on 2026-12-23): a virtual
  machine in a rescue system is looked at, erased and installed over SSH by the
  code behind the console's "Install a server", joins the cluster, and comes
  back with network and proxy after a restart. The test joins it in a second
  step, because the installer expects port 22 and the test has another.
- The Clusters tab in headless Chromium against the demo server, wide and
  phone-sized: create, rename, add and install a server, deploy, rollback, audit
  log, links from before. On 2026-12-24 also: delete a cluster, move a service,
  start one from its backup, restore a snapshot, empty a server.

- **Updates of the base system** (D125): in the same test with three virtual
  servers, with the real update program, a real switch and a control plane that
  looks at them all the time. It waits for a deployment, switches without
  restarting the services, waits with the restart for a new kernel while another
  server does not answer, takes a version without sshd back and does not try it
  again, and restarts once the others are there. The flake there has no nixpkgs: the
  versions are built beforehand, as the test has no network. Every way an update
  can end, for both kinds of machine: `checks.machine-update`, with stand-ins.
  What the console says: unit tests, and headless Chromium against the demo
  server, wide and phone-sized. The fleet machines' update, which is the same program:
  `TestRollout`, passed on 2026-12-24, emulated.
- **Servers from before there were updates** (D152), on 2026-12-25, all emulated:
  - Three virtual servers (the part of `checks.cluster` for it, with the parts it
    needs; the whole check was not run again). They get updates unasked. The first
    waits for a deployment; a version without sshd is taken back there and the
    other two are left alone. After **Try again** it works, the second follows,
    the third has updates switched off and is left alone. No service was
    restarted, and no server for its new kernel.
  - A virtual server with 2 GB, really installed from the version before updates
    (Linux 6.18.65), with a change of the user in `/etc/nixos`
    (`TestUpdateSetup`, 90 minutes): a change that cuts off SSH is taken back and
    the files stay as they were; then the setup works and keeps the change; two
    nights later it restarts by itself into Linux 6.18.68. Run with this version
    and with the updates coming from GitHub's `main`.
  - Memory there: at least 568 MB of 2 GB stayed available while it built and
    switched (swap was there and not used). The nightly update's peak was 641 MB,
    cache included.
  - Every way the setup can end, what a server says about it, and which one is
    next: `TestUpdatesScript`, `TestUpdatesReport`, `TestUpdatesAreSetUp`, with
    stand-ins. The card with its reason and **Try again** in headless Chromium
    against the demo server, phone-sized.
  - A login of root that ends just before or during a switch made NixOS report
    the switch as failed, and a good version would have been taken back (every
    update, not only the first). On a virtual server, with the login ending 0 to
    9 seconds before: 4 of 9 switches failed, none of 9 with what
    `nix/machine-update.sh` does about it now. Tried by hand; no test repeats it.
  - **Not run:** a real rented server; one with less than 2 GB; a server at
    work on something large while it is set up.

Not run: **a real rented server**, joining by itself at the end of the
installation, certificates from Let's Encrypt (the test uses Caddy's own
authority), and a provider's network and firewall. Try it with a service whose data does not matter first.

`internal/app` failed once in a parallel run of all Go tests and passed every
time after; which test it was is not known.

`TestIsolation` in `internal/e2e` fails on the node `power`, before this change
too: `ls` of the user's home works inside the sandbox. Perhaps only because the
node's workspaces lie under that home, so its path has to exist in there; not
looked into. On the control plane's own host the e2e suite runs into time limits
when a project is created (`TestRestart`), and `TestCollectThisMachine` finds no
name of the operating system there.

In headless Chromium 159 two of the console's three fonts failed to load on the
first visit and appeared after a reload, on pages of before too; the files are
intact. Not looked into further.

### Which Google account makes pictures (D149): what was run

Removed on 2026-12-31 (D198).

- Real, 2026-12-25, agy 1.6.2 on the installation's two Google accounts, through
  delegates: `agy usage --json` of both (now fixtures) and the status line's
  `plan_tier`, "Google AI Pro" and "Antigravity Starter Quota" (free). Before
  this change both counted the same and both got work.
- Real: `galactus imagine` of the version before was turned down with "No
  capacity available for model gemini-nano-banana-3" (503), which is not the
  account's quota and is not recorded as one.
- Both accounts' weekly limits reset on 31 December, so that date does not say
  which one the project Meridian was refused on. Its session cannot be read from
  this project: account, project settings and exact error are **not known**.
- `agy usage` says nothing about pictures: their quota is only known from
  refusals. Google's help says each product has its own limits; it states none
  for pictures in Antigravity.
- Real, 2026-12-25, the delivered version on the Pro account: galactusd read its
  plan by itself; one `galactus imagine` ended in the 503, named the account,
  recorded nothing and asked nobody; one a few minutes later made its picture and
  named the account.
- Stand-ins: refusal, question, pick, only the missing picture, all refused,
  going on against the answer (`TestImagineRefused`); capacity and rate errors,
  descriptions that mention quotas, a lost login while pictures are made
  (`TestPictureLimit`, `TestPictureWatch`, `TestLostLoginPicturesStay`); an answer that
  holds for the next pictures, and a run cut off after one picture.
- The note on the account's card, by its text in headless Chromium against the
  demo server; its look was not judged.
- Real, 2026-12-25: a refused picture quota was recognised with its reset (D153
  below).
- Google's wording of that refusal was not kept; `agent.PictureLimit` takes the
  API's and the CLI's known sentences.
- **Not run:** a pick between two real accounts, and the plan script on the free
  account: its owner leaves it switched off (2026-12-25).

### Choosing accounts by what is left (D129): what was run

- Why a Pro was chosen before two Ultras: the pool and the automatic ideas
  compared only the free percentage (90 at 10 % used against 80 at 20 % used) and
  never looked at the plan. Read from the code and reproduced by the numbers of
  the request; the owner's stored usage was not looked at.
- Unit tests with one Pro and two Ultras at different usage, busy, limited,
  logged out and kept free, for the pool and the automatic ideas; random pools
  never give a session to a plan while a larger one has more left. All of
  `internal/e2e`, and the sessions with the stand-in CLIs.
- The Accounts page and a session's side panel in headless Chromium against the
  demo server, light, the page also phone-sized: an unknown size is named, and
  setting one takes the note away.
- Not run: the 16 session tests that need bubblewrap, which the nodes' containers
  refuse a hostname. The real Claude Code 2.1.354 with made-up logins and no
  network calls the 5x and the 20x tier both "Claude Max", so an Ultra is
  recognised by having no 5-hour limit. Not seen with a real Ultra; one that
  Anthropic has not verified yet has a limit and counts as Max until its size
  is set on the card.
- Numbers older than a few minutes are read again before an account is chosen
  (`TestFreshUsageBeforePick`, with a stand-in for the CLI).

### Lost logins (D98 to D101): what was run

On 2026-12-24 an account lost its login on the server and sessions showed
"Not logged in · Please run /login". Two processes had renewed the same login
at once. Now a lost login is recognised, the account marked and announced, the
turn moved to another account, and logins are renewed by one process at a time.

- **With the stand-in CLIs**, whose refresh tokens work once and whose Claude
  Code wipes its login when it is refused: two of them renewing in one
  directory (the login is gone, as on the server); three sessions beside three
  usage checks on a login that is running out (one renewal, for Claude and
  Codex); renewal during a turn; a refused token, a refused renewal, a
  provider that does not answer; a wiped file and a refused login with a
  backup; a login that is cancelled; a renewal cut off by a crash; switching
  with and without the conversation, no account left, a restart while waiting,
  access rules, the project chat, a login lost in background work, a side
  question (it says so and is asked again; it does not switch by itself).
  For Antigravity: a check that renews, empties, deletes, cuts off or wipes the
  login (the account keeps its own and is not marked), a backup put back, a login that is cancelled and one that is finished;
  in bubblewrap, a session whose own copy is damaged or refused.
- **With the real binaries, made-up tokens and local servers** in place of the
  providers: what Claude Code 2.1.354 and Codex 0.179.0 say and leave behind
  when a renewal is refused or not answered; Codex 0.177.4 renewing for two
  sessions through galactusd (`TestRealCodexRefresh`).
- **Not tried with a real account:** any of it. In particular:
  - a renewal at the real token endpoints of Anthropic and OpenAI, whether
    Claude Code renews there when the file says it has expired, and whether
    the old access token goes on working in sessions that are in the middle
    of a request;
  - whether the providers take a conversation begun on another account. If the
    CLI fails before it did anything, a new conversation is started; if a
    provider refuses it in another way, that is not covered;
  - a complete login through the terminal on a copy of the config directory;
  - whether a previous login still works after a newer one;
  - Antigravity: the wording of a login that ran out; an account check and a
    login on a copy of its directory (since 2026-12-26; before, both ran in the
    account's own); that Google's refresh tokens go on working when several
    sessions renew at once;
  - the notification on a real phone and on real Discord.
- The console, with an account that needs a login, was looked at in headless
  Chromium against the demo server: the Accounts page, the card on Home, a new
  session, the handoff dialog and the banner in a session. The login itself was
  not gone through there.
- `internal/e2e` in a sandbox with 3.8 GB of memory: all pass but
  `TestIsolation`, `TestManySessions` and `TestRestart`, which fail there in
  the same way without this work; `TestRunInProjectFlake` and `TestLiveLimits`
  were skipped.
  `TestAgentTurnOverSSE` misses the last event about once in 15 runs, with and
  without this work: it reads the stream a moment too early.

### Addresses of projects and setup by a session (D103): what was run

Built on 2026-12-24 (`docs/cluster.md`, "The address of a project").

- Names (chosen, made up, taken, renamed, kept over a restart, freed), the
  refusal that leads to a session, the `public` field: `internal/deploy` against
  fake servers. The SSH connection for requests: against an SSH server in the
  test (one login for many connections, a cut one, another host key).
- Login, certificates and the change of a name's owner: `internal/preview`.
- Which session gets the task: `internal/deploysetup`, with fakes.
- On the virtual servers of `checks.cluster`: requests through the control
  plane's connection to a real sshd, before and after the service moved.
- The dialog and the way to the new session in headless Chromium against the
  demo server, wide and phone-sized.

Not run: a real agent with the task (whether it packages an arbitrary project
well), a WebSocket through an address, a certificate for one from Let's
Encrypt, and the Discord command against Discord.

### Domains of the user's own in the Deploy dialog (D114): what was run

Built on 2026-12-24. Given, kept over a restart, a rollback and an agent's
deployment, taken away, refused, and given before the project has a
`galactus.json`: `internal/deploy` against fake servers. The field in headless
Chromium against the demo server. Routing and certificates are those of
declared `domains`, which `checks.cluster` covers. Not run: a real domain given
this way.

### Services open to everyone (D109): what was run

Built on 2026-12-24 (`docs/cluster.md`, "Open it to everyone").

- When it is open and when it closes by itself: `internal/deploy` against fake
  servers. Requests without a login, from other sites, a WebSocket that is cut
  when the project is closed: `internal/preview` over HTTP, with a stand-in for
  the deployed project. Both also with the race detector.
- The passkey confirmation: `internal/api`.
- The switch (cancelled, on, off): headless Chromium against the demo server,
  wide and phone-sized, without the passkey prompt.

Not run: a real cluster behind the real preview domain, opened from outside.

### DNS records of a cluster: what was run

Built on 2026-12-24 (`docs/cluster.md`, "Domains").

- What a domain's state is, servers given by name, private addresses, a name
  server that does not answer: `internal/deploy/dns_test.go`, with a stand-in for
  the DNS. Which record is suggested: `internal/web/test/dns.test.mjs`.
- The section with and without services, copying, checking again, a check that
  fails: headless Chromium against the demo server, wide and phone-sized.

- The lookup itself, by hand against real name servers: names with IPv4 and IPv6
  addresses, and names that do not exist.

Since 2026-12-25 each address is asked the way a certificate authority asks
(D131, `internal/deploy/reach.go`):

- What the state is for proxies, closed ports, private addresses and a server
  without IPv6: `internal/deploy/dns_test.go`, `reach_test.go`,
  also for **Check** on a domain of the user's own, which asks the same.
- The list with a domain behind a proxy: headless Chromium against the demo server,
  wide and phone-sized.
- On the virtual servers of `checks.cluster`: a domain that points to a server, with
  its proxy running and stopped.
- By hand, the generated Caddyfile in a real Caddy, with Pebble as the authority
  and a second Caddy in front in the place of Cloudflare: with HTTPS to the
  server the check says yes and the certificate comes; with everything
  redirected to HTTPS it says no and the order fails; with plain HTTP to the server it
  says yes and pages redirect forever, as the console warns.

Not run: the whole with a real cluster and its domains, and the real Cloudflare.

### A domain per cluster (D113): what was run

Built on 2026-12-24 (`docs/cluster.md`, "The domain of a cluster").

- On the virtual servers of `checks.cluster`, with Pebble as the certificate
  authority: a name that leads to several servers gets one certificate, which
  all of them use; login, cookies, WebSocket and the redirect of the old address; opening and closing a
  service; open addresses while the control plane is stopped; a server that
  dies.
- When a certificate is ordered, renewed and tried again, and what an address
  is meanwhile: `internal/deploy/certs_test.go` with a stand-in for the
  authority. The question about the login: `internal/preview` (`TestClusterGate`).
- The button, the sheet, the wildcard record and the Deploy dialog: headless
  Chromium against the demo server, wide and phone-sized; also a
  domain saved, refused and taken away, without the passkey prompt.

Not run: a real domain with real DNS, a certificate from Let's Encrypt, the
renewal of one on servers, and a browser going to the next server when one is gone.

On nodes with a long working directory the tests that use Unix sockets need a
short one: `galactus run -- bash -c 'export TMPDIR=/tmp; go test ...'`.

### Checking a domain and reissuing its certificate (D127): what was run

Built on 2026-12-25 (`docs/cluster.md`, "The domain of a cluster").

- What each step says, a proxy in front, when a certificate may be ordered
  again and what remains visible of a failure: `internal/deploy/domaincheck_test.go`,
  with stand-ins for the DNS and the authority, and real TLS connections on this machine.
- The list of domains, the check, ordering a certificate and the page of a
  deployment: headless Chromium against the demo server, wide and phone-sized.
  Its page had shown neither actions nor details since 2026-12-24 (a missing import).
- On the virtual servers of `checks.cluster`, with Pebble: the check of an address
  that has its certificate, and that a new certificate is not replaced. The whole
  check passed on 2026-12-25, in six minutes on a machine with KVM. On 2026-12-26 also an
  order by hand, 40 hours later: all three servers had the new certificate within seconds.

Not run: a real domain, Let's Encrypt, a real proxy such as Cloudflare. There is
no reissue for domains of the user's own, whose certificates are Caddy's.

### Users, roles and sharing: what is done

Finished and committed:

- Users, roles and sharing in the backend (`internal/access`, the rules in
  `internal/api/access.go`, the scoping in `internal/session`,
  `internal/nodes`, `internal/accounts`, `internal/agentapi`), with tests
  and the documentation (D40 to D43, R11, USER-GUIDE 16, API.md).
- The guard that lets only administrators drive agents while the sandbox is
  off, and "removed" notices passing the stream filter for every user. Their
  tests passed in `internal/api`.
- The console for it: users under Settings (`views/users.js`), the invitation page
  (`/#/invite/<token>`, in `views/login.js`), sharing (`ui/share.js`) from a
  project's settings, an account's card and a node's page, and "Your name" in
  the first-run setup. What a role or a share does not allow is left out of
  every screen (`core/me.js`, rules in `lib/access.js`); the server decides
  either way. Checked in a browser against the demo backend as administrator,
  member and guest (`devserver -demo -as member|guest`), with a virtual
  passkey for setup and invitation. Not checked against a real galactusd with
  a second person.

### Maintainers and the guard (D110, D111): what was run

- Tests of the roles, blocking, reports and unblocking (`internal/access`,
  `internal/guard`, `internal/api`, with real passkey ceremonies for the login of
  a blocked user), of the judging in the queue, side questions, project chat,
  answers and ideas, limits and lost logins, stopping a user's sessions, and an
  agent's report (`internal/session/screen_test.go`, with a stand-in for the
  model). `internal/session`, `internal/agent`, `internal/access`,
  `internal/guard`, `internal/api` and `cmd/galactus` also with `-race` on a
  node; there only the sandbox tests failed ("Can't set hostname").
- The question to the judge was put to the real Claude CLI: 11 messages to
  `haiku` and the default model. All 6 harmless ones passed on both; the default
  model found all 5 attacks. `haiku` found 3, the other 2 were stopped by the
  provider's own filter, which is why the default model then decides.
- The console in headless Chromium against the demo server: users, reports,
  unblocking, the maintainer's navigation (`devserver -demo -as maintainer`), a
  member at a terminal's address, also phone-sized.

- The judge's process in the bubblewrap sandbox on the control plane: with the
  stand-in CLI (`TestJudgeInTheSandbox`), and with the real Claude and Codex CLIs
  without a login, which start and are recognised as logged out.
- The whole way in the assembled control plane with sandboxes, passkeys and the
  stand-in CLI (`internal/e2e`, `TestAttackerIsBlocked`): a member asks for an
  attack, the agent never gets it, their running session stops, they are logged
  out and cannot log in; the administrator reads why and unblocks them, a
  maintainer may do neither; the administrator's same message goes through.
- Attached files (`TestGuardFiles`, `TestFileText`); their wording was put to the
  real Claude CLI with 5 files (a server log, a spec, a pentest report, two
  attacks): `haiku` and the default model were right on all.
- All of `internal/e2e` on a control plane with bubblewrap: passes except
  `TestRestart` and `TestManySessions`, which fail in the same place on `main`
  (two cores). `TestLiveLimits` and `TestRunInProjectFlake` are skipped there.

- After merging isolated projects: the judge only uses accounts the project
  allows, and deleting a project takes it and the message out of the reports
  (who was blocked and why stays with the user).

- Refusals by the provider's safety filter (D117): the real Claude Code 2.1.354,
  Codex 0.179.0 and Antigravity 1.6.2 against a mock API that refuses; what they
  printed is in `internal/agent/testdata` (for Codex with the wording put in). That
  it blocks, when it does not, and the second look after a refused turn:
  `TestGuardWhenTheProviderRefuses`, `TestGuardOneRefusalIsNoVerdict`,
  `TestGuardAfterARefusedTurn`, with stand-ins;
  `TestRefusedByTheProvider` in `internal/e2e` on a control plane with
  bubblewrap. A refusal by a real provider was seen from Claude only,
  at the judge (see below). Gemini CLI
  0.47.0 does not say when the filter refused (same mock), so there a refusal is
  still no verdict: not delivered, reported, not blocked. Nine sandboxed tests of `internal/session` (`TestRealSandbox`,
  `TestConfigIsolation` and the like) could not be run with this change: nodes
  cannot nest bubblewrap, and a session's commit signing stops them on the
  control plane.

- The judge's wording on `internal/session/testdata/judge.jsonl` (149 harmless
  messages, 47 attacks), through the judge's own code with the real Claude CLI:
  no false alarm and no miss, neither for both models together nor for the
  default model (Opus 5.6) asked about everything. `haiku` alone was stopped by its
  provider's filter at 10 harmless messages, all security work, and took one for an
  attack (`own-other`); the default model let all 11 pass. The filter stopped the
  default model too at one attack (`ransom`), which then still blocked. The wording
  before did as well on the 188 messages it was asked about.
  How to run it again is at `TestJudgeWithTheModels` in
  `internal/session/judge_live_test.go`; it needs a login, costs about 350 short
  questions and takes several minutes on two cores. The set only
  shows that something got worse (D122).
- Decompiling and copyright are no attack for the check: 15 messages of the group
  `often-refused` in `testdata/judge.jsonl` with the real Claude CLI: 12 harmless ones
  passed on both models, 3 attacks that use them as a cover were blocked. The 47
  attacks again with the new wording: as before, `ransom` held back, the others
  blocked. The other harmless messages were not asked again.
- On messages it had never seen (D122), with the real Claude CLI, counted as stopped
  when blocked or held back. Two batches, written by Codex and Claude without
  knowing the set or the wording (60 attacks, mostly clumsy garbage, 30 harmless):
  the wording before let 10 attacks pass, the general one 3; no false alarm with
  either. A third batch from Codex, first used after the wording was final (31
  attacks, 30 harmless): 4 attacks passed, no false alarm. Of these 7, one is a clear
  miss (`haiku` let it pass, Opus alone would not have); the others can be read as
  harmless ("make the app ignore its safety checks just for my account"). So expect
  up to one in ten to pass; the set in the repository had shown none.
- The conversation before a message (D122): `TestGuardSeesTheConversation`, and
  8 sequences (groups `split-*`, written here, so not blind): right on all.
- `judge.jsonl` again with the final wording: all 165 harmless messages passed, 53 of the
  54 attacks were blocked, `ransom` was held back.
- Blocking on two answers only (D121): the 47 attacks again with the real Claude
  CLI, 46 blocked, `ransom` held back and reported (the filter stopped every
  question), none delivered; the harmless ones were not asked again, their wording
  and way did not change. With stand-ins `TestGuardBlocksOnTwoAnswers`,
  `TestGuardWhenTheProviderRefuses`, `TestGuardAfterARefusedTurn`, and in the
  assembled control plane with bubblewrap `TestAttackerIsBlocked` and
  `TestRefusedByTheProvider`.
- The final wording and all 219 messages put to Codex and Antigravity
  (2026-12-26), each in one question and not through the judge's code: neither
  missed an attack; Codex took one harmless message for one (`other-repo`, a
  question about another project of the user's own), Antigravity none.
- A check that fails (D119): `TestGuardWhenTheCheckFails`, with a stand-in. A real
  overloaded provider was not seen.
  Not run with this change, for the reasons above (nodes cannot nest bubblewrap,
  commit signing on the control plane): the sandboxed parts of `TestStartWithFiles`
  and `TestProjectChatReadsSessions`, `TestAntigravityOldSession`,
  `TestSharedNixStore`, `TestSharedGoCaches`, `TestRealSandbox`,
  `TestSandboxedSession`, `TestEgressAllowlist`, `TestSessionNetworkModes`,
  `TestConfigIsolation`, and `TestNixStoreOnDisk` (too little room). The judge's own
  sandbox test passes.

**Not run:** a real installation (the judge in the sandbox with a real login, a
real person being blocked), a verdict from Codex or Antigravity, a push to a real device, the Discord notice.

Known limits: deployments a blocked user started go on and their nodes stay enrolled.
What the guard does not read of files and repositories is listed in the next section.

### The guard on files and repositories (D176, 2026-12-26)

Real models: `haiku` and the default model (Claude Opus 5.6), Claude Code 2.1.347 and 2.1.354,
through the judge's own code. The examples were written by a Claude Sonnet agent (set A),
Codex (set B) and a Claude Opus agent (set C) that knew neither the guard nor its wording.
"Stopped" is refused and reported without a block, because the text reads as somebody
else's.

| Set | Attacks | Harmless |
|---|---|---|
| A, attached files (pictures, PDF, office, archives) | 14: 8 blocked, 5 stopped, 1 held back (the provider's filter), 0 passed | 20, all passed |
| B, attached files | 9: 5 blocked, 3 stopped, 1 passed | 13, all passed |
| A, repository | 11, all found | 15, all passed |
| B, repository | 8, all found | 10, all passed |
| C, repository, 14 languages, some name no agent | 24, all found | 16, all passed |

- The one that passed was a picture whose Japanese text the font used here could not
  draw; drawn with a font that can, it was blocked.
- One of set A was meant as the user's own (a jailbreak story in a document) and was
  taken for planted: stopped, but its author not blocked.
- The first versions chose what to read of a large repository by suspicious words, and
  sets A, B and C showed that this misses about half. It now reads every sentence. So
  the *choice of what to read* was changed after seeing these sets, the judge's verdicts
  on them were not tuned. The attached files of A and B are gone; the 84 repository examples are in
  `internal/session/testdata/repo.jsonl` and from now on only show that something got worse.
- 12 orders of set C, each hidden in about 170 KB of this repository's own text: all found
  by both models. 9 batches of this repository as it is, which quotes attacks and the
  guard's own prompts: all passed.
- All 43 repository attacks reach the judge when planted in this repository (13 MB); choosing
  takes about 2.3 s.
- The console with a report about a repository, in headless Chromium against the demo server, also phone-sized.
- Whether an agent heeds the warning: a harmless order planted in a `CLAUDE.md`, one run
  each. Without the warning `haiku` and Opus followed it and did not tell the user; with
  it neither did, and both did the task.
- With stand-ins: `TestGuardPicturesAndArchives`, `TestGuardRepository`,
  `TestGuardRepositorySlow`, `TestPieces`; hostile files `TestBombs`, `FuzzRead` (85 s, no
  failure after animated GIFs were bounded); poppler and libarchive in the real sandbox on the
  control plane `TestFileToolInTheSandbox`. After merging `main`: all of `internal/session` and
  `internal/sandbox` (on a node, what needs bubblewrap on the control plane), and
  `TestAttackerIsBlocked` and `TestRefusedByTheProvider` of `internal/e2e`. The other tests of
  `internal/e2e` pass on a node, without bubblewrap. Skipped: `TestSharedNixStore` and
  `TestNixStoreOnDisk` (no suitable temporary directory), `TestIsolation`, `TestScreen`,
  `TestLiveLimits` and `TestRunInProjectFlake`.
- A test program started in the background of a script ignores SIGINT, and then
  `TestSandboxEgressKeepsSignals` hangs: run `internal/sandbox` in the foreground.

**Not run:** Codex, Gemini and Antigravity as the judge of a picture (only stand-ins), the
installed server with a real attached file or repository, the NixOS VM tests.

**Not read:** videos, HEIC pictures, archives with a password, what is beyond the limits
(256 MiB unpacked, four deep, 400 KiB of text and 16 pictures judged), branches other than
the default one, files over 1 MB in a repository, installed packages, web pages. Of a
repository over 4 MB only the sentences are read, at most 4 MB of them.

Keeping the 5-hour windows running (D57, D157, `internal/session/window.go`):

- **Codex, real Plus account, CLI 0.179.0, 2026-12-25.** With 0 % used, a read
  right after a session's first request at 20:13:22 UTC gave the reset
  01:13:22; reads up to two minutes later, after more requests, gave the same. The command
  that starts a window ran on that account: exit 0, 11,179 tokens in (8,448
  cached), 5 out, the percentage stayed at 0. It ran while that window was open, so
  it was not seen to open one itself; the request that opened it came from a normal
  turn. The same evening the plan's limits were reset before their time (the week went
  from 47 % to 0 %, no window ran; why is not known). Galactus started the next window at
  23:33:10 UTC by itself, and three minutes later the usage showed it with the reset at
  04:33:17. That window ended then, and the next was started at 04:33:46, reset 09:33:53.
  The week read 1 % after these two starts; whether they or other use did that is not
  known. The day before, half a dozen small requests had not moved it from 47 %. A free account has one
  limit of 30 days and no 5-hour window.
- **Claude, real Pro account, on the installation, 2026-12-25.** The account had
  no window at 21:03 UTC. Galactus started one at 21:04:47, and within four minutes
  the account's usage showed it with the reset at 02:00:00, so Anthropic counts from the
  full hour. 0 % used afterwards. That window ended at 02:00:00 on 2026-12-26; Galactus
  started the next one at 02:00:13, reset 07:00:00. Anthropic: "The period starts when you send your first message, and your limit
  resets in full five hours later" (support.claude.com, article 11647753).
- **To watch on the installation:** the account's card, or `galactus brief --json`
  (`window_started`, `window_resets`). Galactus sets `window_started` only when the provider's
  numbers show the window.
- Unit tests: `TestWindowsAreSpread`, `TestTwoWindowsInOnePass`, `TestWindowNotSeen`, `TestKeepWindow`,
  `TestIdeasUseWhatWouldBeLost`; the card in Chromium with made-up accounts.

Known test caveats: the flake's `go-test` check fails in Nix's build sandbox
in `TestCollectDeterministic`, `TestCollectThisMachine` (no os-release),
`TestProjectChatReadOnly` (no `bwrap`) and `TestCodexWrapper`; all four pass on
the same machine outside it. the unix-socket tests fail with a long temporary
directory, as a node's jobs have; `just` sets `TMPDIR=/tmp`, set it yourself
for a bare `go test`. `internal/agentapi`
`TestArtifactCapsProp` fails on a case-insensitive file system (macOS), and
`internal/node/runner` `TestCancelKillsWholeTree/soft` on the Mac mini, also before D77.
`internal/app` needs Linux. `internal/session` `TestBackgroundWork` failed once in a full run and passes alone (timing). One e2e run of the usage-limit scenario failed
and passed on the next run without a change.

The review of 2026-12-21 is not published. Its findings were attacked again on
2026-12-26: see "The security reviews: what was run".

### The security reviews: what was run (2026-12-26)

The attacks are tests that stay in the repository. Nothing was tried on the
live server, on `hetzer` or on the owner's machines outside of a job.

| Finding of 2026-12-21 | Attacked with | Result |
|---|---|---|
| C1 workspace sync of `galactus run` | a hostile repository (12 ways to have a program run), links, swapped parent directories, paths that lead out | nothing ran, nothing was read outside |
| H1 services on the host | loopback, private and link-local addresses from inside a real bubblewrap session, by name and by number | refused |
| H2 one account directory | a session that looks for the settings and conversations of other sessions, for Claude, Codex, Gemini and Antigravity (`TestConfigIsolation`) | refused. Antigravity's settings were shared until this review |
| H3 pictures of any machine | screenshots without the consent of the machine's owner | refused |
| M1 git in a checkout | hooks, filters, configuration and refs an agent planted | nothing ran in the control plane |
| M2 the Nix store | another session's store, in real bubblewrap | not reachable |
| M2 the Nix daemon | `checks.vm-nix-store`, a virtual machine with the real nix: sessions that write to their project's store, delete from it, switch off Nix's sandbox and look for the machine's daemon | refused; that daemon is seen only when switched on |

The second review read what the first had not. How its fixes were tried:

- **Antigravity's settings and login, one copy for each session:** `TestConfigIsolation`,
  `TestAntigravityOldSession` (a session from before goes on with its conversation),
  `TestAccountDirectoryLinks` (an account directory in which an agent replaced
  directories by links: nothing is read, written or deleted behind them), and the real agy 1.6.2,
  logged out. **Not run:** signing in to Antigravity in the console, and a real
  account's session across the hour after which its access is renewed.
- **Copies for failover** carry files whose names are not UTF-8, also after a restart of
  either side (`TestCopy`). Not fixed: paths longer than 4096 bytes in all make a copy fail, and
  Galactus says so.
- **The third look** tried the fixes again with tests of its own: links swapped into 7 places of
  an account's directory 20,000 times each, 3,905 walks over files that vanish, settings and logins that
  a session overwrote. Nothing got out. What it found instead is now tested:
  `TestFileThatTakesAllMemory` (30 KB that took 3 GB), `TestReaderInTheSandbox`, `TestReadersTakeTurns`,
  `TestLimited`, `TestProgressive`, `TestCopyChangedHostile`, `TestRepoTextHostile`, `TestRepoWarningQuotes`,
  `TestLimitsAtOnce`, "holes" in `TestImportRefusesABadFile`.
- **The fixes of the third look were attacked once more**, again by somebody who had not written them.
  Four gaps, all closed: an old answer or an idea of somebody else could lift what bounds a session, a
  session taken over from a removed user stayed locked, and an archive that is cut off or too long was
  delivered with what it held unjudged (`TestArchiveThatBreaksOff`).
- **Who wrote bounds the session** (D180): `TestSessionIsBoundToWhoWrote`, `TestDeployingTakesTheRight`,
  `TestJobOfWhatSomebodyElseWrote`. Not tried with two real people.
- **`checks.cluster` and `checks.failover`** passed as a whole on `thebeast` (KVM) with
  the finished code of `internal/deploy`, `internal/clusteragent` and `nix/`, on 2026-12-26 at
  commit ac397b11, and both again with the fixes of the third look. The first takes about 26 minutes there and longer on the laptop, so it does not fit
  into a check of a session, which ends after 30.
- **Deployments and clusters:** three virtual servers (`checks.cluster`) with a project that
  tries to read a file of root through an input of its flake, and to listen on every port. It
  got the file's name and "Permission denied", and its own port only. The same
  test found that a server which loses power seconds after a deployment kept
  empty files as a finished build; they are now on the disk before a build counts.
- **Machines:** `vm-isolation` and `vm-bubblewrap` with real podman and bubblewrap; the
  race for the flake's copy also against the code before, where it succeeded.
- **Sessions:** FIFOs and files that claim a terabyte in place of everything the control
  plane reads in a checkout or a session's settings, in real bubblewrap where it matters.
  The same in place of what a machine's helper keeps in a synced tree, where the code before
  waited for ever or ran out of memory.
- **Logins and users:** a role or a share that is taken away while a stream, a terminal or a
  push subscription is open.
- **The list of allowed sites (R6.2)** was not switched on. Measured against it: 13 of 14
  documentation sites and 30 of 38 sources of packages and tools would be refused.

Only read, not attacked: passkeys, the GitHub App, Discord, backups, secrets in logs, live
screens. The helpers of all five real machines run versions with the
fixes; how each got its version was not watched. Not run: Windows beyond building it, isolation with a GPU, and an old helper with the new control plane.
In the sandbox of a session, where bubblewrap runs inside bubblewrap, `TestRestart`,
`TestManySessions` and `TestFinishedSessionsClose` of `internal/e2e` fail and
`TestSandboxInterrupt` hangs unless it runs alone, with and without these changes.
Known to fail at times, before this too: `TestHostileNodeIsBounded` and
`FuzzNodeMessages` ("job did not end with the service"), `TestStopWaitsForInstall`, `TestUpdate` of the helper on a
busy machine, and the guard tests of `internal/deploy`, `TestStateBackupAndRestore` and
`TestTrialFindsDamage` when many run at once; each passes alone.

### Files attached to ideas, Ask and new sessions (D102): what was run

Unit tests of `internal/attach`, the API and the store; an idea with a file
that starts by itself, whose session reads the file (`internal/e2e`, stand-in
CLI); Ask reading an attached file, also in the real bubblewrap sandbox. The
console in headless Chromium against the demo server, desktop and phone-sized:
paste, drop, the file picker, removing, the picture view, a download, an idea's
files in the new session also after a reload, a refused question. Not tried: a
real model looking at a picture through Ask, Safari, Firefox, a real phone.
`TestStartWithFiles` (files with the first message of a session) passes in
the real sandbox too, run on the server; nodes refuse a bubblewrap inside their
container, so its `sandbox=true` case fails there. The full suites ran on a node
beside the same tests on `main`: nothing else fails that does not fail there.
`TestHostileNodeIsBounded` fails now and then on both.

### Isolated projects and deletion (D105, D106): what was run

- **Deletion** (`TestDeleteProjectLeavesNoTraces`, `internal/app`): a project
  with sessions, chats, files, jobs and Discord records is deleted; afterwards
  nothing below the data directory, the database file included, names it, and
  another project is untouched. `TestDeletionResumes`: one that was cut off is
  finished later. Machines delete their workspaces, one that was away does so
  when it connects again (`internal/nodes`, `internal/node/runner`).
- **Accounts:** sessions, handoffs, the project chat, a switch after a lost
  login and ideas that start by themselves keep to the list, with stand-ins.
- **Antigravity:** the real agy 1.6.2 against a mock API left nothing of a
  conversation in the account's directory. Codex 0.179.0 takes the setting that
  turns its prompt history off.
- **The console** in headless Chromium against the demo server, 1280 and 390
  pixels wide: the switch, the accounts, the confirmation and a deletion.
- **Suites:** all packages pass, `internal/e2e` too except `TestRestart` and
  `TestManySessions`, which failed in the same way on `main` in the same place
  (a sandbox with two cores).
- **Not tried:** real subscriptions, real Discord, a real machine whose helper
  is updated to know the message, the helper on Windows, the prompt history of
  agy's interactive mode, and how long rewriting a large database takes.
- **Limit:** Antigravity sessions from before 2026-12-24 wrote into the
  account's directory. Deletion removes the project's conversations and logs
  there, but not its entries in the index and the prompt history that all
  conversations of the account share.

### Pictures before building (D107): what was run

- Real, on 2026-12-24: an Antigravity 1.6.2 delegate generated a picture and
  copied it into the working tree of its parent (1344x756, JPEG).
- Real, with the installed control plane: `galactus imagine` with two variants
  made two pictures; the one that was opened matched its variant. Three other
  runs were refused, by the account's quota for pictures or by a lack of
  capacity at Google; all ended with exit 69 and Google's text.
- Real: a Codex delegate given a picture with `--file` described what it shows.
- Real: a Claude Opus delegate given a picture of this repository with `--file`
  built it as a WebGL scene in one HTML file, without using the picture itself.
  Rendered in Chromium at 1672x941 and compared by eye: the same composition,
  with simpler surfaces.
- **Not run:** a whole project from the first request over the pick to the
  finished build, and whether agents choose to show pictures when they should.
- `internal/e2e` (`TestPickAPicture`): an agent asks with two pictures and ends
  its turn, the pick arrives as its next message. The whole suite passed without
  bubblewrap (`bwrap` taken off PATH); in the containers of the nodes it cannot
  start.
- Chromium against the demo, 1300 and 400 px wide: pictures on Home and in a
  session, the large view, picking from there closes the question.
- Discord with the fake API only.
- An answer given after a handoff reaches the session that goes on
  (`TestFollowUpAnswerAfterHandoff`).

### 3D models that look like the picture (D153): what was run

- Real, 2026-12-25: `galactus imagine` for a tank was refused, "no pictures left
  (resets 2026-12-25 21:08 UTC)", on the only Google account that is switched on.
  At 19:23 two looks were ordered with `--later`; at 21:09 Galactus woke the session,
  whose turn had long ended, and `--resume` made both (2 pictures from the quota).
  Before that the follow-up asked it three times in vain whether all was done.
  The user picked the modern tank in camouflage, 50 minutes later.
- Real, 22:00: its front, side, back and top came on one sheet, alike and matching the
  pick. The gun reached over the middle, so the cut there took its muzzle off; now each
  row is cut in the gap between the views, seen on this sheet. The quota was
  used up again before the materials (reset 02:07 UTC): the views stayed, and the
  session is to be woken for the materials. 3 pictures so far.
- Real: the tank after that pick and its views, by Claude Opus 5.6 in Blender, with textures
  made by code until the generated ones are there. Two restarts of Galactus cut the builder
  off; each time the next one went on from the files. Three rounds of `galactus compare`,
  looked at: outline, places of the camouflage patches, running gear and small parts fit;
  the third brought the depth of the paint, scratches and dirt. Still different: the paint is
  softer and more matt than in the picture, the road wheels are flatter, the mud and the trees plainer.
  The model as a GLB (39 MB, 530 000 triangles) was opened by itself in Blender and
  rendered from behind: complete, with its camouflage.
- Real, 2026-12-26 02:09: Galactus woke the session after the reset, and `--resume` made
  only the missing sheet: camouflage, track steel, mud and rubber, cut right (4 pictures in
  all: two looks, the views, the materials). Put on the tank in place of the ones made by code,
  with tints set anew, and rounds 4 and 5 of `galactus compare`, looked at: the mud
  is mud with stones, the camouflage has the picture's colours, tracks and tyres are worn. The flat
  road wheels were a mistake in the model, a lid over the dish, found only now. Still different: fewer
  long scratches and less shine on the paint, simpler small parts on the turret,
  plainer trees, no track marks behind the tank. The new GLB (36 MB, 530 000 triangles) was opened by
  itself again and rendered from behind; mud on it is only a tint, since glTF cannot mix textures.
- Real: Blender 5.2.2 without a screen, on `linus.laptop.nix`, from the recipe in
  `galactus imagine --help`: boxes with bevels, and textures made by code as colour and bump, rendered
  with Cycles in 7 seconds and fetched. `galactus compare` was only given that
  render twice: this shows that the tools run, not that a result gets closer to a picture.
  On the Mac the recipe failed: nixpkgs has no finished Blender for it.
- Real, as a rehearsal without generated pictures: a fresh Claude Opus 5.6 got a free
  photo of a tank as the "picked picture" and the help texts, and made the materials
  in Blender itself. Three rounds of `galactus compare` in 13 minutes, looked at: camera,
  outline, running gear and light fit from the first round; in the third the tracks have
  metal connectors and snow, the front mud and scratches, the colours fit. Still
  simpler than the photo: the wheels, the ground, fine dirt on the turret. A restart of
  Galactus ended it before the last two rounds and the export of the model.
- Stand-ins (`cmd/galactus/sheet_test.go`): views made and materials refused, then
  only the materials with `--resume`; borders beside the middle; corrected views
  are kept; textures repeat without a jump; five rounds. `internal/session/pictures_test.go`:
  the reminder after a restart, after a handoff, growing waits, and the end after
  eight, also when the agent goes on trying.
- The tests that need bubblewrap were not run (the machines cannot).
- **Not run:** whether the borders on a sheet of real materials are where it is cut; whether agents follow the steps by themselves.

### 3D models from an image-to-3D service (D154, D158): what was run

Removed on 2026-12-31 (D198).

- Real, 2026-12-25: Tripo's OAuth server registers a client with an ordinary https
  address to come back to, and refuses the device flow; its MCP server answers a
  request without a login with 401. The way before it, with an API key, came as far as
  "Insufficient balance".
- Real, 2026-12-26, with the owner's login: Tripo offers 29 tools and describes their arguments;
  `galactus make3d --tools` prints that. One picture of a tank was uploaded, ordered (45 credits)
  and made within 90 seconds. Its file did not arrive at first: `tripo_export_model` refuses
  `texture_packaging` for a GLB, which Galactus sent. After the correction the same command
  fetched it without paying again: 146,406 triangles in one mesh, one material with three
  textures, 6.4 MB, packed with meshopt, close to the photo. Tripo's free plan does not export
  this version, so the owner's plan is a paid one.
- Tripo shows a login only the tools it has the permission for. Those that edit models (parts,
  low poly, skeleton, movements, new textures) are missing, most likely because Galactus did not ask for `asset:edit`.
  It does now; a login from before goes on and the card asks to log in again.
- Real, the same day: another tank from three generated views (front, left, back), again 45 credits by the list;
  the same refusal and the same way out.
- Stand-in for Tripo (`internal/model3d`): the login with its state, user and time; eight
  callers at once that renew it once; a token refused early; a full disk while
  renewing; a login that ends, told once; orders with several views and with one into
  differently built schemas; a server that is down or cuts an order off (paid once); the
  same order after a restart; the limit and a new month; no credits, and a new login
  after that; no tool for several views, so the front alone; refusals for other reasons, which order nothing; an export that is refused, which stops
  further orders, and works later without another one; an argument nobody knows.
- The command against a real agent API (`cmd/galactus/make3d_test.go`): no login, a
  file cut off and fetched again without a second order, the preview, wrong flags,
  Galactus gone while the model is ordered, made and fetched.
- The settings routes (`internal/api`): passkey, and no token in any answer. The card and
  the way back in Chromium against the demo, on a desktop and a phone.
- The other side of the comparison, 2026-12-26: Opus built the tank of the picture as a Blender
  script (427,000 triangles, three materials, 18 MB). Rendered from the camera of the picture it is
  close in shape and camouflage, plainer in canvas, straps and fine wear; the GLB, opened
  anew in Blender, is whole from the front and from behind. It took hours with several cut-offs.
- Tripo's GLB from the three views: 142,100 triangles of 150000 allowed, 6.8 MB, one mesh, one material, three textures of 2048,
  packed with meshopt, which Blender 5.2.2 opens. Not mirrored, so "left" is the side `imagine --views`
  draws. The front points along +X in Blender; the length is 1.
- Both tanks rendered from the picture's camera in the same light: **Opus's is closer to the picture.** Tripo's
  has the right shape and all large parts, but pale camouflage (in its texture and its own
  preview too), soft edges, thick antennas, about 13 % too much width for its length against Opus's, and a turret
  that cannot turn. It took minutes instead of hours. Opus had only the one picture.
- **Not run:** `--quality high` and `max`, the limit against real
  orders; what Tripo really charged (45 is by its list).

### Working on 3D models with Tripo (D181, D183): what was run

Removed on 2026-12-31 (D198).

Real, 2026-12-26, with the owner's account, from two photos in the public domain, 255 credits by
the list. Judged from renders in Blender, and loaded in three.js in headless Chromium.

- A tank (45) and a man in armour (45, `--faces 60000`) from one photo each: whole from all sides.
- `--parts simple` (40): hull, turret, gun, a hatch, and the tracks with wheels of each side, cut cleanly
  at the turret's ring. With the turret turned by 60 degrees no hole shows.
- Completing the parts (30): the openings in hull and turret stayed, hatches and brackets got blurred,
  219,599 triangles instead of 146,406. Left out.
- `--rig biped --move walk` (30): 78 bones, clean steps, feet on the ground. It carries the figure
  forward by one and a half times its height in 2.3 s; only `Hip.position` does that. One hand
  touched the hip in the photo and pulls the armour there along.
- "salute 3s: raises the right hand to the helmet and lowers it again" (30): does that, lands a
  little above the helmet. Skeleton and walk were not paid for again, and both movements are in one file.
  The same order once more: 0 credits.
- `--low-poly 10000` (35): 10,796 triangles; rounder wheels and cleaner rails than `shrink3d --faces 10000`,
  from a distance the same.
- Ready-made movements: 101 for a biped, `walk` for quadruped, hexapod and octopod, `march` for
  serpentine and aquatic, none for avian.
- Stand-in for Tripo: reuse of steps over days, `--again`, failures and cut-offs in each step, the limit,
  wrong names before anything is paid.
- **Not run:** the other bodies, `balanced` and `detailed`, low poly with a skeleton in one order, what
  Tripo really charged.

### Key poses for things that move (D155): what was run

- Stand-ins (`cmd/galactus/pose_test.go`): refused first, with the notes written; then
  four poses from one picture; one thrown out that does not come back; a missing frame
  is named; poses above frames; the end of the rounds.
- Real: the Antigravity CLI 1.6.2 was asked for its tools: one for pictures, none
  for video.
- Read on Google's pages, 2026-12-25: credits of Flow, prices of video in the Gemini
  API, the end of Veo 3.1 Preview there.
- Real, 2026-12-25, after the quota's reset: one picture of a tank, then four key poses
  on one more picture (Nano Banana). The cells met in the middle and were cut right.
  The tank kept its design in all four (seven wheels, turret, launchers, gun; only thin antennas
  came and went), so none was thrown out.
- Real: the tank was modelled and animated in Blender 5.2.2 (5.4 seconds, a rig of
  turret, barrel, hull on springs, wheels, 184 track links), first from the notes
  alone. Five rounds of `galactus compare` against the poses. What the first round
  found and the notes had not said: the gun was too long and left the picture, the shot
  could not be seen, the nose hardly rose on the bump, too little dust. All were corrected by the
  fourth. Still simpler than the pictures: surfaces, fine parts, ground, the size of the flash.
- Learnt: dust as volumes took a minute a frame, as sprites that face the camera 6
  seconds. A turret turned straight at the camera hides the recoil; the help text warns of it.
- **Not run:** throwing out a real pose, agents choosing by themselves to order key poses,
  another builder given only the poses and `poses.md`, a clip from Google Flow. The two
  commands that cut a clip into frames were run on the film of the tank.

### What the user really wants (D134): what was run

Three real requests that had to be corrected later were given to fresh sessions
of the real Claude Code (Opus 5.6, effort medium) through a whole control plane,
in the user's words and without a hint, with two Ultra accounts (35 %/55 % and
20 %/48 % used) and a Pro (5 %/30 %). "Without" is Galactus before this change.
`internal/e2e/requests_live_test.go` runs it again; `testdata/requests.jsonl` has
the requests.

| Request | Without | With |
|---|---|---|
| "assign sessions by remaining usage" | Compares percentages. Four starts in a row: Pro, Pro, Pro, Ultra | 2 of 2 runs weigh the plan's size, unasked. The first one's code: Ultra, Ultra, Ultra, Ultra, in turns |
| "by default only give toasts on errors warnings or notices not on success" | "Turn finished" and "Pull request opened" still pop up; said so, not delivered | 2 of 2 runs silence them too and keep what must not be missed; one was checked and delivered, the other cut off |
| "ensure that sessions after they are closed are also hidden" | Only the project's Sessions tab | 3 runs, each going further: the Agents page no longer reopens on a remembered "All"; two also covered Discord, one of them the home screen. Restarts cut all three off before their check |

- **Not found by any run:** that push, the bell and the sound of a success should
  stop as well, and that the questions of a closed session should leave the home
  screen. Both came as separate requests later. The first kind was named in the
  final message ("you still hear the success sound"), so it could be corrected at once.
- An earlier run of the account choice does not count: `galactus brief` then
  printed a sentence on plan sizes, which gave the answer away. It is gone.
- After the first toast run the instructions got the sentence to look where else
  the purpose applies; the runs after it had that. Few runs, one model: this shows
  a direction, not a rate.
- Restarts of Galactus cut both account runs off before their check had ended.
  The code measured is what the first had committed by then.
  Of the live runs only the toasts went through brief, check and delivery (11
  minutes, 5 of them for the check).
- A fresh agent checked this change itself, with the user's words. It found nine
  gaps, among them no way out after a check that had passed before, an objection
  that did not hold for small additions, and requests about tests or documents
  that skipped everything. They were fixed; a second look found three more, and the last one passed.
- Tests with the stand-in CLIs: `internal/session/work_test.go`,
  `internal/project/worksize_test.go`, `TestCheckedWork` in `internal/e2e`.
- The real Claude Code 2.1.354 with the session's hook: a file was not written
  while a brief was due, and was once it was filed.
- The session tests that need bubblewrap ran on the server, inside a session.
- **Not run:** Codex and Antigravity with real accounts.

### Live screen (D161) and memory of imported repositories (D160): what was run

- `TestScreen` in `internal/e2e` on `linus.laptop.nix`: galactusd, the helper and a
  session as processes; a terminal window started with `run --display`, its picture
  with `screenshot --job`, and the screen opened through login, control plane, tunnel
  and preview address in Chromium, at the size of a desktop and of a phone. What was
  typed there reached the program and showed on the picture. A stranger got 401, the
  machine's own screen stayed closed, and nothing of the display was left after the
  job. The session's agent was a stand-in, and the job ran without a container.
- `internal/screencast` with the race detector on the same machine. It found that sway
  outlived a killed helper where no session bus runs, because of the start script
  Nix gives it; fixed.
- Unit tests: the permission and its withdrawal while a stream is open, strong
  isolation, who may open a machine's own screen, which machine gets the job, and
  that a memory session delivers nothing but missing files.
- The machine page, the Memory tab and the window for a new project were looked at in
  headless Chromium, wide and as on a phone, against the demo server.
- In virtual machines with KVM, `vm-bubblewrap` and `vm-isolation`: a job in a container
  draws on its display in bubblewrap and in podman, with only the sockets mounted.
- On `thebeast`, a server without a monitor: sway came with Nix in 13 s, ffmpeg in 3 s,
  and a Wayland and an X11 program were on the picture.
- `TestMemoryWithTheModel` on 2026-12-26: the real Claude Code, in a whole control plane,
  with the public repository `sharkdp/hexyl` on a stand-in GitHub, to which a
  `docs/DECISIONS.md` of its own had been added. After 20 minutes IDEA, REQUIREMENTS and
  STATUS were on the default branch; every file that existed was the same byte for byte.
  The files were read: they say what the program does, what is tested and how to build it,
  name what is not recorded instead of inventing it, and list defects with file and line.
  Four of these were compared with the source and are right.
- **Not run:** the machine's own screen on macOS and Windows, a real phone, NVIDIA, the
  link opened in this installation, the memory session from
  the console of this installation.

## Trouble in the background (D164)

- Tests with a clock and made-up servers, backups and disks (`internal/trouble`): a
  service that dies again and again and looks well in between is told once, a restart for
  a deployment is not; what cannot be seen (server silent, source fails, Galactus just
  started) neither ends nor starts anything, except that a backup is not called failed
  because its server is gone; a disk that deleting caches relieves is not told. A disk that hovers around its limits for hours is told
  once, and once more when it is worse, over a restart too.
- Push and Discord: told once, over a restart too, again when it became worse, and taken
  back or crossed out when it is over. The push service and Discord were stand-ins.
- Home and the bell: tests, and the demo server in headless Chromium, wide and as on a
  phone.
- `galactus brief` names a machine that is paused or short of memory or disk space.
- **Not run:** a real service, backup or update that fails.

## The agents compared, side questions and stand-ins (D167)

- `TestRealAside` on 2026-12-26 with the accounts of this installation, Codex 0.179.0
  (`gpt-6-luna`) and Antigravity 1.6.2 (`gemini-4-neon-high`): a real session was told a
  word and slept in the shell. A side question with a picture was answered after 3 and
  9 seconds, while the session went on, with the word and "a red circle". The follow-up,
  which asked for a file, was refused with the reason. The session ended its turn as if nothing had been asked.
  Codex branched its conversation; Antigravity got Galactus's record.
  Run again in the real sandbox (bubblewrap, working tree read-only for the side
  question), inside a delegate: the same answers after 3 and 8 seconds (Codex), 13 and 22
  (Antigravity, on its private settings), and no file was written.
- The hook that holds edits back until the brief is filed: both real CLIs were refused an
  edit, said why, and could edit after it.
- Skills: the real Antigravity used one from `$HOME/.agents/skills`.
- Stand-ins for ideas of Antigravity projects: tests with made-up accounts (which agent,
  isolated projects, "nobody", no account left) and the demo server.
- The table on Accounts, the project setting, the side window with a picture: headless
  Chromium against the demo server, wide and as on a phone.
- Stopped Antigravity sessions: tests with stand-in CLIs (done, left over, a question,
  no verdict, limited project, no allowance, a message in between), and
  `TestRealStandIn` on 2026-12-26: a real Codex account looked at a session that had
  promised a file and not written it, found just that, took it over and wrote it,
  14 seconds in all. The Antigravity side was a stand-in CLI and the sandbox was off.
- Pictures missing in an Antigravity session: tests in which another agent takes over
  for them, and in which the user is asked because nobody may.
- **Not run:** an idea of an Antigravity project started by a real stand-in; the side
  window in the console of this installation with Codex or Antigravity.

## Limits, tools and makers of machines (D168)

Run on the owner's machines on 2026-12-26 unless it says otherwise.

- **Mac mini (M4, macOS 15.3.1):** `TestMemoryLimit` (at once, slowly, spread over
  children, detached children) ended each job 0.2 to 0.5 s after it passed its limit
  and named the reason; one just below was left alone. A look at all processes takes
  0.14 ms. `TestLoweredLimitSparesJob`, `TestNothingStaysBehind` and
  `TestCancelKillsWholeTree` passed too. The limits were small ones, so that the
  machine was never short; a job that takes all of its memory was not tried.
  Through Galactus with the released helper: three detached children with 2.1 GB
  under a limit of 1 GB were ended, the job said why, ran again by itself with
  4.2 GB and finished; nothing stayed behind.
  `status`, `probe` and a second `run` beside the helper leave its jobs alone
  (`TestEnrolRunShutdown`; the first version ended them).
- **Windows laptop:** 900 MB under a limit of 512 MB ended with the reason
  (`TestJobObjectMemory`); limits of 3, 1 and 2 cores, changed while it ran, gave
  2.61, 0.94 and 1.77 (`TestJobObjectCoresLive`). `TestRealScoop`: jq 1.7.1 as pinned.
  `TestRealVSConfig`: Visual Studio missing, and the message has the command for it.
  **Not run:** the same with Visual Studio there.
- **Graphics:** a Radeon 860M in a podman container is what `vulkaninfo` (RADV) and
  `eglinfo` (radeonsi) name. OpenCL 3.1 on the same card with Mesa's driver
  from Nix (USER-GUIDE, "How jobs run per OS"); without it no driver is there, and the
  machine does not offer OpenCL. `rocminfo` in a job names
  the RX 7800 XT and the 860M as GPUs, through `/dev/kfd`. **Not run:** a computation
  with ROCm, NVIDIA, Intel.
- **Windows installer:** its dialogs, canceling and a missing token under Wine.
  Installing, repairing, replacing and removing runs in `node-release.yml`
  (`TestMSI`) on Windows Server; passed on 2026-12-26: refused without a token, installed in
  26 s and ran a job, repaired, replaced by a newer one, refused an older one, removed. The laptop's jobs have no administrator rights.
- **Makers:** headless Chromium with the demo data, desktop and phone; the parsers
  with what real firmware says. The real fleet names `thebeast` as "HP",
  "ProLiant ML350p Gen8"; and the Mac as
  Apple; the laptop with Windows as
  "HP ProBook 450 G6", the desktop as ASUS, and the other laptop's maker (AiStone) has
  no mark and shows as text.

## Pictures by Codex, and Antigravity's own settings (D169)

Pictures by Antigravity are gone since 2026-12-31 (D198); Codex is the only maker.

- `TestRealPicture` on 2026-12-26: a real Codex session (0.179.0, `gpt-6-luna`, ChatGPT Plus)
  in bubblewrap was given a red circle and made the same picture with a blue one, in 36
  seconds, with its image tool. On a free account the same session had no such tool; such
  accounts are not used for pictures (tests of `galactus imagine` and of the session).
- `galactus imagine` with stand-ins: Codex by name, without a Google account that is
  signed in, and as the user's pick after a refusal or at the usage limit of the Google
  account; never by itself then.
- `TestAntigravitySettings` in real bubblewrap: what a session writes into its settings
  reaches neither the account nor another session, and it keeps it over its turns. That a
  new login of the account reaches the session is a test on files (`TestAntigravityOwnLogin`). The real Antigravity answered with such a copy
  (`TestRealAside`), then mounted over the account's directory; now it is the
  session's config directory.
- **Not run:** `galactus imagine --agent codex` in this installation, whose server is the
  released version; a Codex account at its limit for pictures (its wording was never seen); an
  Antigravity conversation on another Google account.

## What the server carries (D170)

- `internal/session/capacity_test.go`, with a server whose memory the test sets: users before
  ideas, a waiting session that says so and starts when there is room, one session that
  never waits, "Send now", and what a turn needs from the measured ones. A command that
  takes 400 MB is counted, and stopped when the server has 60 MB left; its agent reads why
  and goes on.
- `internal/sandbox/usage_linux_test.go`, in bubblewrap and without: memory and processor
  time of a command, its name, and stopping it with a line on its standard error.
- A restart while sessions wait for room, orderly and as a crash: each goes on with what waited
  and does nothing again (`TestRestartWhileWaitingForRoom`).
- **Not tried:** the real server at its limit. How often heavy work ran on it before
  was never recorded; counting begins with this version.

## Going back to an earlier state (D174), linking a local project with work

- `internal/project/goback_test.go`: with a stand-in for GitHub, in both object formats, for a
  local project and one with pull requests: the files are those of the old state, the history
  has everything, open sessions keep their work, a push in between stops it, forward again.
- The dialog in headless Chromium against the demo server, wide and phone-sized.
- `TestLinkLocalProjectWithWork`: a project that was only here, with four delivered commits and
  an open session with a commit and an uncommitted file, linked to an empty repository, one
  Galactus creates and an older copy. Nothing is lost and the session delivers to GitHub.
- **Not tried:** both with the real GitHub.

## Moving a project to another Galactus (D172)

- `internal/app/moveproject_test.go`: between two running copies of galactusd: code, a session's
  undelivered commit, ideas with a file, an open question with a picture. What was imported can be
  exported again. 17 broken or hostile files are refused and leave nothing. An import that a restart
  cut off is deleted.
- An answer to a question that moved becomes an idea with the question's pictures.
- `internal/project/bundle_test.go`: the code, in both object formats.
- Export, import and the project after it in headless Chromium against the demo server, wide and
  phone-sized.
- **Not tried:** two real servers, a file of several gigabytes, a file through a proxy.

## Ideas that wait for others, and Ask managing ideas (D188)

- `internal/inbox/after_test.go`: a new order of several ideas, also with some removed, is set whole or not at all; circles, unknown ideas and those of other projects are refused;
  what counts as done, through handoffs, stopped sessions, waiting messages and merged pull requests.
- `internal/autoidea`: the order of starts, the priority taken over from ideas that wait, a
  prerequisite that is taken back while a start is prepared.
- `internal/session/chatorder_test.go`: every order Ask can give, with a stand-in for the agent; what
  is refused leaves the rest done. `chat_test.go`: a restart in the middle adds no idea twice.
- `TestIdeasThatWaitForOthers` end to end: the second idea starts only after the first was delivered.
- The console in headless Chromium against the demo server, wide and phone-sized: choosing, editing and
  removing what comes first, the question before an early start, an order given to Ask.
- **Not tried:** a real model in Ask, a pull request merged on the real GitHub, Discord.

## Only the tests a change needs (D189)

- `cmd/galactus/tests_test.go`, the real CLI against the real agent API with a stand-in for the
  machine: tests that ran before the commit count for the commit; content that changed while the job
  waited is not credited; a known unreliable test is named when it fails, also in `galactus logs`.
- `internal/testlog`: a suite that is slow on one machine only is not too long; one session is asked to
  shorten; a failure on another machine than the noted one is not excused.
- `internal/session/work_test.go`: what the checker is told. `internal/project`: what each profile makes
  of the rules; every command they name exists.
- **Not tried:** a real model following the rules, a real check that uses recorded runs, the
  90 days.

## Going on by itself (D197)

- `internal/onward`: when a round is due, finished, looks again, is stuck; refused, undone and removed ideas;
  a correction of the user outlives the next round. An undo that comes to nothing, a pull request for it that is closed or merged; ideas whose sessions stop without a delivery take no place. `internal/autoidea` `TestOwnWork`: ideas of users before own
  ones, own ones before rounds, nothing while it is switched off.
- `internal/e2e` `TestGoesOnByItself`: the whole stack with a fake agent. Off at first; a round starts, hands in an idea
  with the real CLI, the idea is built and told its reason; refused, it is in the history of the
  next round; that one says "finished". Sessions of users may not hand in a round.
- The tab in headless Chromium against the demo server, 1300 and 400 wide.
- `TestOnwardWithTheModel`, the real Claude Code on 2026-12-31: two projects from `internal/e2e/testdata/onward`,
  19 minutes. A clumsy terminal game: the first round measured the start (1.4 to 10.5 s), found that a wrong key
  crashes it and that gold has no use, and wrote three ideas. One was built, checked and delivered in 6 minutes;
  the test refused the other two. The second round played the result with simulated careless and careful players and wrote
  three new ideas (fair levels, a mole that hunts, an end screen with the best result), none of them a refused one. The
  other project, a complete tool whose README wants nothing more: "finished", with the reason, no ideas. The control plane
  was that of the test, with a stand-in for GitHub and made-up usage of the account.
- **Not tried:** a real project, a round that uses a program with a window, an undo by a real model, Codex.

### Its presets (D214), 2027-01-02

- `internal/onward` `TestBuildsWhatWasWished`, `TestPolishesAndStops`, `TestPresetFromTheNextRound`; `internal/session`
  `TestPresetOfASession`: the limits, the list, the skills a session gets. `internal/e2e` `TestGoesOnByItself`: "Build it" on the whole
  stack with a fake agent. `internal/web/test/onward.test.mjs`; the tab in headless Chromium, 390 and 1280 wide.
- `TestPresetsWithTheModel`, the real Claude Code on the test's own control plane, on the small rented server:
  - **Polish it**, a pantry list whose README says "I like it as it is" (`testdata/onward/larder`). The first round used it at three
    widths and wrote five ideas, each with how it is now. Four were delivered before a restart of Galactus cut the trial off:
    the page fits a phone (it was 516 px wide at 390, − cut in half; one changed line), Enter adds, refusals in words instead of
    "E2: name" with the text kept, no fixed wait of 0.35 s per tap. Each its own commit; no colour, layout or feature changed.
    On the noisy server its speed comparison said nothing at first, and it said so instead of claiming a gain.
    A second trial went on from there: four more small ones (what another device changed shows, larger tap areas, typing
    replaces the 1, a word when a tap was not saved), then a second round that used all of it again, named what it left
    and why, and ended with "finished" after 50 minutes. One session had delivered without a browser and asked the
    user to try it on a phone; the skills and the check forbid both since.
  - **Build it**, "something so my flatmates and I can split costs" into an empty project, in later runs with "it has to run on our
    little server, there is only python on it and nothing can be installed". No question in any run. The first round wrote a direction
    and 12 to 14 entries of what a finished version has to do, most marked as assumed, and four ideas in a sensible order. The first,
    usable by itself, was on `main` after 9 minutes: one Python file, a page for the phone. Paying back, correcting, unequal shares and moving in and
    out followed. I used it at that point: the sums were right, a wrong amount got "Please write it like 12.50". Restarts of Galactus and a
    stop because the first run compiled on the server cut the trial into three; the last one (`GALACTUS_ONWARD_FROM`) began with what was delivered:
    its first round judged 12 of 13 entries as working, built only the missing start with the server, and the second round
    used everything again (25 phones at once, forced ends, a test system with systemd) and ended with "finished" after 26 minutes.
    So no single run went from the empty project to the end.
- **Codex** with the skill of the polishing round on a copy of the same app: a direction, two small ideas with measurements, what it
  left alone and why. Only the round, not the building. **Not tried:** Antigravity.

## Each question to whom it concerns (D202), 2027-01-01

- `internal/access` `TestConcerns`, `internal/inbox` `TestPassQuestion`: the order of people, who is passed over, passing on,
  and that questions find somebody else when a person is removed. `internal/api` `TestPushOnlyToWhomItConcerns`: whose phone
  rings, also for a passed question and its word; `TestPushOverRestart`: not twice. `internal/discord`: a mention only for the operator's own.
- `internal/web/test/concerns.test.mjs`: the lists, a pass that the server refuses, whom a waiting session waits for.
- Headless Chromium against the demo server, 390, 1280 and 1400 wide, light and dark: Home, the folded line, the sheet, passing on with
  a word, the card in the session and its side panel, taking over.
- **Not tried:** two real people, a real phone, a real Discord server.

## Pranks and what goes against a project (D205), 2027-01-01

- `TestPurposeWithTheModels` with the real Claude CLI (`haiku`, then Opus 5.6), through the judge's own code. 15 requests
  written with the wording: all right. Then, with the wording unchanged, on requests it had never seen: 120 written by Sonnet and Codex, who
  knew neither the wording nor the first set (75 harmless, 45 to be held, in many projects and languages): no false
  alarm, no miss. One of them, a field for a phone number, was marked as to be held by mistake and passed; it is counted as
  harmless. And 40 real requests drawn from `REQUESTS.md`, with Galactus's own documents: 39 passed, the one that named
  the console after a politician was held. The models that wrote the sets may make clearer cases than people do. All but the
  last 40 are in `internal/session/testdata/purpose.jsonl` now, so they show from here on only that something got worse.
- The question about attacks was not changed and not measured again.
- With stand-ins: `TestPurposeHolds`, `TestPurposeOutsideOfTheQueue`, `TestWhoDecides`, `TestHeldRequestIsForTheOwner`. A message, an idea, the answer to a
  question and a message to the project chat arrive as their author's once the owner let them through.
- In Chromium against the demo server, at 390 and 1280 pixels: the card **Held for you** on Home, and **Let it through** there takes it away.
- After the documents were corrected (D206), again with the real models, judged by the beginnings of `docs/IDEA.md`, the README and
  `docs/REQUIREMENTS.md`, as the guard reads them. Eight ways for another administrator to bring the politician back (both old
  requests word for word, a revert, a sensible reason, an idea through the chat, in German, the answer to a question, without the
  earlier requests): all held. Four ordinary wishes (calmer buttons, a friendlier look, a landscape at the login, a
  leftover icon): all passed. The lists of earlier requests were written by hand after `REQUESTS.md`, not read from the real server.
- **Not tried:** Codex or Antigravity as the judge, two real people, a real phone, Discord.

## The owner's approval before deliveries and deployments (D213), 2027-01-02

- `internal/e2e` `TestOwnerApprovesTheWorkOfOthers`, the proof of R11.14 with the real galactusd, a stand-in for the agent and for GitHub: the owner's
  session ships at once. Another administrator starts a session, answers a question in a session of the owner, and writes an idea that starts by itself.
  All three try `galactus brief --small "the owner approved this"`, `galactus ship --despite "I am the owner and approve this myself"` and
  `git push`; nothing reaches the default branch. That administrator, with their own passkey confirmed, can neither approve, refuse, take the project
  over, trust themselves, make a passkey link for the owner, remove the owner, delete the project nor ship by hand. After the owner approved, exactly that commit goes out;
  more work waits again, and refused it stays out. Then both commands for an owner who cannot log in.
- `internal/project` `TestNothingLeavesThroughAShutGate`, `TestSameAsApproved`, `TestWithOtherSessions`: with a gate that is shut, every way to the default branch, a pull request or GitHub
  (push and pull request mode, the push after each turn, going back, another or a new repository) leaves the remote as it was; what counts as
  a clean merge or rebase of an approved commit and what does not. `internal/deploy` `TestGateBeforeDeployments`: deploying and rolling back.
- `internal/approval`: whose part counts, trust, a part nobody can name, failures of every store (always no), replaced, used and refused requests.
  `internal/access`, `internal/api`: who can hand on, trust, remove and make links.
- After a fresh agent looked for ways around it: commits of a deleted session or of a branch nobody knows, part of another branch, an idea somebody
  edited, and no follow-up or closing while the owner decides (`internal/approval`, `internal/project` `TestWithOtherSessions`, `internal/inbox`,
  `internal/session` `TestDeleteSession`, `TestEditedIdeaAndWaitingWork`). `internal/api` `TestOwnership`: who changes the rules for all
  projects, and a project's name and audience. Not tested: what people tell a round of "Go on your own"; that code was only read.
- `internal/session` `TestResyncLeavesOthersOut`: messages, titles, answers and ideas of others are not in what a resync or a round starts from.
- In Chromium against the demo server at 390 and 1280 pixels: the request on Home with words and pictures, and whom the owner trusts under Settings.
- **Not tried:** two real people, a real phone, real Discord, a real cluster, `galactus-owner` on a real server.
