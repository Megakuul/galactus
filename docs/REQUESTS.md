# Owner requests not yet done

Requests the owner made on 2026-12-22 that were still waiting in the queue of
the first Galactus session when its work was moved to this repository. They
are recorded here in the owner's words so that none is lost. That session
kept running afterwards and may have started on some of them; check the code
and `docs/STATUS.md` before starting one. Take them one per session.

The larger items planned earlier (project export and import, roll back and
forward from the console, the build cache for self-updates, the second
security review) are in the backlog of `docs/STATUS.md`.

1. oh and also implement a concept that ensures that galactus automatically continues working after a limit reset and plans the 5 hour windows properly
2. and all changes should be recorded in conventional git commits if that makes sense. For a project by default auto push but allow me to toggle it on projects
3. oh and can you make the primary buttons like New on the ui of galactus a bit more subtle?
4. oh and use astra to generate new icon and also a new background galactus effect it is not epic and detailled and mystical enough (should still be very cthul hidden style though)
5. oh and also please ensure that you by default on claude and astra and gemini if possible disable training of data etc
6. ensure that if I queue work while the agent is rate limited that it does not retry but store the request in the queue and just hands it ot the agent AFTER it is ready again.
7. Then ALSO ensure the galactus github pipeline builds the windows binary for the agent
8. Then Also ensure the queue is reordered by priority so that higher priority things of galactus are done first
9. Next thing is that the agents should have the ability to install themselves on the system so that they start automatically on startup on windows mac and linux! ALSO for desktops like laptops and mac and windows ensure the galactus node engine shows a tray icon and can be exited while working completely (that shuts it down but should still start after reboot).
10. On the agents for desktop devices please also ensure that they allow with a flag that is by default there to aslo change settings to prevent hibernation or sleep while they run does that make sense?
11. also create a pause mechanism to pause a session. This should shutdown all subagents and make them write their exact status down so that I can stop the session but then pick of exactly where I left of does that make sense?

Also asked for the same day and not built:

- Change the repository of an existing project from the console (behind the
  passkey confirmation).
- Make the difference between a session's message box and the idea box
  obvious in the console; requests typed into a session join that agent's
  queue, ideas wait until a session is started from them.
- A queued message must be delivered even while the agent keeps background
  work running, and messages must not overtake older ones.

## Requests the first session received

These reached the first Galactus session (2026-12-22) before its work was
moved here. Some were built, some partly, and nobody has checked each one
against the code. They are the owner's words. **Audit them before assuming
anything is done**: for each numbered point decide done / partly / not done
from the code and tests, and record that here.

Known so far:

- Point 7 of the first message asked for something like gobuild.nix, where
  every Go package is its own Nix derivation. What was built instead is
  `nix/go.nix`: four shared layers (modules, dependency cache, own-package
  cache, link). That is not what was asked. Not done as requested.
- Multiple users and roles: backend done; console and demo backend not (see
  "Where the work stopped" in `docs/STATUS.md`).
- Official provider logos (point 2): not done. The console uses original
  glyphs because the vendors' brand terms were read as requiring permission;
  the owner has now asked for the real icons twice.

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

### Sent 13:20 UTC
please also on the chat UI where you talk to me right now please ensure that it has a little buffer so that if the chat writes json {"command"... that it does not write this to the output until the full json is retreived if that makes sense

### Sent 13:26 UTC
oh and then another thing: please show commands you run more condensed (it doesnt help me that much if you show me every single command in the history) or stacked or something.

Then also show jobs and subagents more clearly in the UI and also show what model they use and what machine they use etc

### Sent 13:28 UTC
and please also ensure that this whole system is very resilient and retries etc if e.g. a fleet machine goes down mid work or has less resources mid work or whatever, I think you get  it

### Sent 14:44 UTC
the same I told for commands please also do it for descriptions in general for everything in json... I dont want to retrieve raw json on the UI that is what I mean

### Sent 14:47 UTC
oh and also build me a very clean way on the UI to ask btw questions in a separate window or something. for me to clearup. Also ensure that I can ask follow up questions so that it then forks and then after I close it closes (I sometimes need this to kinda get what is going on right now)

### Sent 14:57 UTC
also please add an RBAC / permission concept and multiple users so that the first user as admin can assign roles and users  and invite them and allow them to also have dedicated accounts (bring their own accounts / use my sessions  or only their own projects. With the idea that we could share the fleet or agents etc.

