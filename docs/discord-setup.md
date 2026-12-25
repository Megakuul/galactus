# Discord bot setup

The bot is the phone fast path: write an idea down, answer the questions
agents queued, start or hand off a session, follow and trigger deployments.
It obeys exactly one Discord user in exactly one server (and that user's
direct messages to the bot). Messages and clicks from anyone else are ignored
without a reply.

> Status: written and tested against a fake Discord API only. It has not yet
> been run against real Discord.

## 1. Create a private server

Use a server only you are in (Discord app: **+** → *Create My Own* → *For me
and my friends*). The bot creates a `galactus` category in it with an
`inbox` channel and one channel per project.

## 2. Create the application and bot

1. Open <https://discord.com/developers/applications> → **New Application**,
   name it (e.g. "Galactus").
2. **Installation** page: set *Install Link* to **None**, and under
   *Installation Contexts* keep only **Guild Install**. The bot is invited
   with the URL below, not installed by others.
3. **Bot** page:
   - **Reset Token**, copy it into a file readable only by galactusd, e.g.
     `/run/secrets/galactus-discord-token` (mode 0400). The token is never put
     in the config file itself.
   - Turn **Public Bot** off, so only you can add it to servers.
   - Under *Privileged Gateway Intents* turn on **Message Content Intent**
     only. Leave *Presence* and *Server Members* off.

## 3. Intents (requested by galactusd)

| Intent | Why |
|---|---|
| `GUILDS` | Notices when you delete a bot channel or thread by hand, so it is recreated instead of posting into nothing. |
| `GUILD_MESSAGES` | Receives your messages in project channels, the inbox and session threads. |
| `DIRECT_MESSAGES` | Receives ideas you DM to the bot. |
| `MESSAGE_CONTENT` (privileged) | Without it Discord delivers messages to bots with empty text and no attachments, so ideas, replies and files could not be read. |

Not requested: presences, members, reactions, typing, voice. Attachments need
no intent of their own: they come with `MESSAGE_CONTENT`.

## 4. Permissions (least privilege)

| Permission | Bit | Why |
|---|---|---|
| Manage Channels | `1<<4` | Create the `galactus` category, the `inbox` channel and a channel per project; move them back into the category if you delete it; set the topic of an archived project's channel. It does not delete or rename channels. |
| Add Reactions | `1<<6` | Acknowledge a captured idea (✅) or a message sent to a session (📨). |
| View Channels | `1<<10` | See the channels it created. |
| Send Messages | `1<<11` | Post replies, questions, turn results, deployment notices and pull request links. |
| Attach Files | `1<<15` | A long agent reply is posted as its first part plus the full text as `reply.md`, instead of a flood of messages. |
| Read Message History | `1<<16` | Required by Discord to react to a message and to reply to it. Galactus also reads with it what you wrote while it restarted. |
| Create Public Threads | `1<<35` | One thread per session in the project channel. |
| Send Messages in Threads | `1<<38` | Post into session threads (this also un-archives an archived thread). |

Sum: **309237746768** (the first version without Attach Files was
309237714000; an existing install keeps working without it, except that long
replies then fail to post, so re-invite with the new URL).

Not needed: Administrator, Manage Messages, Manage Threads, Mention Everyone
(the bot only ever mentions you; `@everyone` in agent text is never parsed),
Embed Links (uploaded files show without it). Reading your attachments needs
no permission: they arrive with your message.

### Attachments you send

Files attached to a message in a session thread, or to a message that
becomes an idea, are passed to the agent. If the session service can take
files, galactusd downloads them and the agent sees a path in its working
tree; otherwise it gets the Discord link. Downloads only go to Discord's CDN
(`cdn.discordapp.com`, `media.discordapp.net`, HTTPS only, redirects
re-checked), are capped at 25 MiB each and time out after a minute. The
control plane therefore needs outbound HTTPS to those two hosts besides
`discord.com` and `gateway.discord.gg`. Files on an idea are fetched when a
session starts from it; Discord's links expire after about a day, so start
it before then or the agent only gets a dead link.

## 5. Invite URL

```
https://discord.com/oauth2/authorize?client_id=<APPLICATION_ID>&scope=bot+applications.commands&permissions=309237746768
```

`<APPLICATION_ID>` is on the application's **General Information** page.
`applications.commands` lets galactusd register its slash commands in your
server. Open the URL while logged in as yourself and pick your private
server. Opening it again for a server the bot is already in updates its
permissions.

## 6. Guild and user IDs

1. Discord → **User Settings** → **Advanced** → turn on **Developer Mode**.
2. Right-click (long-press on the phone) your server icon → **Copy Server ID**:
   that is `guild_id`.
3. Right-click your own name → **Copy User ID**: that is `user_id`.

## 7. Configuration

In the galactusd config (generated by the NixOS module):

```json
{
  "discord": {
    "token_file": "/run/secrets/galactus-discord-token",
    "guild_id": "123456789012345678",
    "user_id": "234567890123456789"
  }
}
```

| Field | Meaning |
|---|---|
| `token_file` | Path to the file with the bot token. Empty disables the bot. |
| `guild_id` | The one server the bot works in. Required when `token_file` is set. |
| `user_id` | The one user the bot obeys. Required when `token_file` is set. |

Quiet hours are not in the config file; set them with `/quiet` (they are
stored by galactusd and survive restarts).

## Using it

- **Project channel**: a plain message becomes an idea for that project, with
  a *Start session* button. A new project's channel appears as soon as the
  project is created; an archived project's channel is kept, marked
  "📦 Archived" in its topic, and gets no new posts.
- **inbox**: a plain message (or a DM to the bot) becomes an unsorted idea,
  with a menu to file it under a project. Morning summaries after quiet
  hours land here too.
- **Session thread** (one per session, in its project channel): the agent's
  final answer of each turn (long ones as a first part plus `reply.md`),
  "waiting for you", failures, usage limits with the time they lift, pull
  request links and deployments the session started. A plain message here,
  with attachments, goes to the agent.
- **Questions** appear in the session's thread and mention you. Answer with a
  button, the *Answer with text* box, or by replying to the question. Answers
  from the web UI update the message too.
- **Deployments** (when there is a cluster): start, live, failure
  (with the reason) and rollback are posted in the session thread, or in the
  project channel when you deployed. Failure and rollback mention you.
- What worked (a finished turn, a pull request, shipped work, a deployment that
  started or is live) is posted as a silent message: no mention and no
  notification.

### Slash commands

Only shown to server admins, only obeyed for `user_id`; replies are only
visible to you.

| Command | Does |
|---|---|
| `/idea text [project]` | Write an idea down. |
| `/new project prompt [agent]` | Start a session (agents: claude, codex, gemini, antigravity). If no account has usage left, says when one frees up and pings you then. |
| `/handoff [account] [model]` | In a session thread: continue the session on another account, provider or model, with its queue. |
| `/usage` | Accounts with window and weekly usage, resets and limits. |
| `/digest [hours]` | Per project, what happened since you last used the bot: turns completed, questions asked and answered, pull requests, deployments. |
| `/quiet [from to timezone]` | Quiet hours, e.g. `/quiet from:22:00 to:07:00 timezone:Europe/Zurich`. No mentions then (messages are still posted); afterwards one message mentions you with the questions still open and a digest of the night. `/quiet from:off` turns it off; no options shows the setting. |
| `/deploy cluster [project]` | Deploy the tip of the default branch, after a confirmation that shows project, cluster and branch. |
| `/rollback cluster project` | Return the project in that cluster to the version before its live deployment, after confirmation. Data is not touched; restoring a backup is a web UI action only. |
| `/clusters`, `/deployments [project] [cluster]` | List the clusters with their servers and services; recent deployments. |
| `/projects`, `/sessions`, `/status`, `/nodes` | Overviews. |
| `/limit node cores memory`, `/pause node`, `/resume node` | Node limits. |
| `/interrupt`, `/pr` | For the session of the thread (or a named one). |

Confirmation buttons work only for you, once, and expire after five minutes.
`/usage` and `/handoff` exist only when the account pool is wired in; the
deployment commands only when deployments are configured.

You can rename the bot's channels freely; it goes by IDs. If you delete one,
it is recreated the next time it is needed (or within five minutes).
