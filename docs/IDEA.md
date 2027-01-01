# Galactus: idea

Galactus is a self-hosted control plane for coding agents. It runs on one cheap,
always-on server. You talk to it from any device, it keeps your projects and
what was decided about them, and it borrows compute from machines you plug in.

## The problem

Working with a coding agent today means sitting in front of it while it works.
Your time and the agent's time are coupled. The agent also only has the machine
it happens to run on.

## The idea

- **Decouple the time.** You spend a short window writing ideas, answering the
  agent's questions and testing results. The agent works in the background the
  rest of the day and queues its questions for your next window.
- **Decouple the compute.** The control plane is small. Laptops, PCs and servers
  join as *nodes* through a small helper. Each reports exactly what it can do,
  and the agent runs builds and tests on whichever node fits.
- **Keep the agent whole.** Claude Code, Codex and Antigravity CLI (Google's
  successor of Gemini CLI for personal subscriptions) are used unmodified.
  Galactus wraps them and extends them only through their own extension
  points. Nothing may reduce what the raw agent can do.
- **Keep the knowledge.** Every project carries its current idea, requirements,
  status and decisions as plain files in its repository, so any model can pick
  the project up, and the work reaches GitHub: on the default branch, or as pull requests if the
  project is set so.

## The look

Galactus is a serious tool and looks like one: calm, professional, its own name, and
titles and tabs that say what they are. Making the console a joke, such as
naming everything after a politician or filling it with pictures of one, was done as a prank on
2027-01-01, was not wanted, and has been taken back.

## Priorities

Efficiency, performance and quality of the agents' work come first. Any
isolation or structure that makes the agents slower or less capable than the raw
CLI is up for discussion and may be dropped.
