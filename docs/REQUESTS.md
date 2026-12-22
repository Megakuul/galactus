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
