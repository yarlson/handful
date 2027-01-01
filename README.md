# Handful

**A handful of bots that stay.**

Handful is an open-source app that runs personal AI agents, called bots, on your own Mac or Linux computer. Each bot keeps its own chat, memory, routines and files from one conversation to the next. Put a few bots in a team, and a lead decides what they do next.

Handful runs [Claude Code](https://code.claude.com), [OpenAI Codex](https://developers.openai.com/codex) or [Google Antigravity](https://antigravity.google) on your own subscription. There is no Handful account and no Handful cloud: the server, the database and the bots all run on your machine.

![A bot's chat in Handful: the tools it used, its reply, and its memory in the side panel](assets/screenshot.png)

Not affiliated with or endorsed by Anthropic, OpenAI or Google.

## Install and start

You need macOS or Linux, and the Claude Code CLI, version 2.1.319 or later. Sign in to it, and make sure that `claude` is on your `PATH`. For bots on Codex, also install the Codex CLI and its ACP adapter (`npm install -g @agentclientprotocol/codex-acp`, version 2.13.0 or later) and sign in with `codex login`. For bots on Antigravity, install the Antigravity CLI (`agy`), version 1.5.1 or later, and sign in to it.

### Mac app

1. Download `Handful-universal-mac.zip` from the [latest release](https://github.com/yarlson/handful/releases/latest), unzip it, and move `Handful.app` to `/Applications`.
2. Open the app. If macOS asks, turn on Handful in System Settings › General › Login Items & Extensions.

The app runs on Apple silicon and Intel Macs, and keeps the server running from login on. [More about the Mac app](https://handful.dev/docs/mac-app/).

### From source

This works on macOS and Linux. You also need [mise](https://mise.jdx.dev), which installs the Go and Node.js versions that build Handful.

```sh
git clone https://github.com/yarlson/handful.git
cd handful
mise install
make build
./bin/handful
```

Then open <http://127.0.0.1:7777>.

## First steps

1. **Start with Builder.** On the first start, Handful has one bot, Builder. Tell it what you want help with, or pick one of its starts: a personal assistant, a software team, a research desk or a writing studio. Builder asks a few questions, then shows the setup on a card. **Create** makes all of its bots, teams and rooms at once.
2. **Talk to a bot.** Write a message and send it. While the bot works, the chat shows each tool that it uses. Then the bot answers. You can send files, such as images, videos, PDFs, text and code files, and Word, Excel and PowerPoint files, and so can the bot.
3. **Answer when a bot asks.** A bot reads files and searches the web without asking. Before it runs a command, changes a file or calls a connector tool, it shows an approval card: **Allow once**, **Always allow** for that tool, or **Deny**.

[First steps](https://handful.dev/docs/first-steps/) has the first ten minutes in full, and how to make a bot by hand.

## What a bot keeps

Each bot keeps its memory, routines, skills, artifacts and a folder of its own, `~/.handful/bots/<bot id>`. [More about bots](https://handful.dev/docs/bots/): [memory](https://handful.dev/docs/bots/#memory), [routines](https://handful.dev/docs/bots/#routines), [skills](https://handful.dev/docs/bots/#skills) and [artifacts](https://handful.dev/docs/bots/#artifacts).

## Rooms

A room is a group chat with you and several bots.

Your message wakes the bots that it @mentions, or every member when it mentions no one. The members answer one at a time, so each one sees the earlier replies. A bot's message wakes only the bots that it @mentions.

That is enough to hand work around. In this room, four bots ship a change, and each one @mentions the next:

![A room in dark mode: Implementer, Reviewer, Fixer and Merger ship a change by mentioning each other](assets/screenshot-dev-dark.png)

## Teams

A room is for conversation. A team is for work. It has a lead, a shared folder, a memory of its own, and a working agreement with your rules, for example "Tests pass, and another member checks each change."

Send the team a task in its chat:

```
/task Add CSV export
```

1. **The lead decides.** The task lands in the team's inbox. The lead takes it, asks a question, puts it off, passes it to another team, or pushes it back with a reason.
2. **The members do the steps.** The lead splits the task into steps. Each step has an owner and acceptance criteria. Steps that do not depend on each other run at the same time.
3. **Another member checks.** When your working agreement asks for a check, a second member reviews each step before it is done.
4. **You approve.** When the steps are done, you approve the result or ask for changes.

![A team in Handful: the lead's plan in the chat, and the Work tab with the Now task, its steps and what comes next](assets/screenshot-team.png)

You do not have to watch a team:

- A lead has 30 minutes to decide on a task. After that, the task comes to you.
- A team can have a budget of turns per day. At the limit, it pauses until midnight or until you raise the limit.
- **Across teams** has one list, **Needs you**: results to approve, decisions that a lead missed, and budgets that ran out.

Teams can also send tasks to each other. [More about teams](https://handful.dev/docs/teams/).

## Make it yours

Rules for every bot, [connectors](https://handful.dev/docs/connectors/) to external MCP servers, model and effort, and settings: see [Configuration](https://handful.dev/docs/configuration/). It has the [flags](https://handful.dev/docs/configuration/#flags), `config.json`, the [data folder](https://handful.dev/docs/configuration/#the-data-folder) and the rules for [model and effort](https://handful.dev/docs/configuration/#model-and-effort).

## Good to know

You install Claude Code, and Codex or Antigravity if you want them, and sign in to them yourself. Handful starts the bot's engine on your machine for each turn. Your own Claude Code settings do not reach the bots. Bots on Codex load your personal Codex config, `AGENTS.md`, skills and MCP servers from `~/.codex` and `~/.agents`. Your personal Antigravity rules, skills, MCP servers and hooks in `~/.gemini` do not reach the bots. After a restart, turns that were running are marked interrupted. Handful keeps all its data in `~/.handful`. [First steps](https://handful.dev/docs/first-steps/#good-to-know) lists these and the usage-limit rules.

## Security

Handful has no login. It is safe only on a computer that one person uses, and only because of these limits:

- It listens on loopback only.
- It rejects requests whose `Host` is not loopback, to block DNS rebinding.
- It rejects requests from another web origin, to block cross-site request forgery.
- It rejects API POST requests whose body is not JSON.
- Every change through the API needs Handful's key, from the file `~/.handful/ui-key`. Without it, the request gets 401. Reads need no key. [Handful's key](https://handful.dev/docs/configuration/#handfuls-key) says how to enter it, how a script sends it and how to rotate it.

The key stops only code that doesn't know about it, such as a plain request that a prompt slipped into a bot's command. Bots run as your user, so a bot on Claude Code or Antigravity can read the key file, and so can any script that its approved command runs, without showing on any card. Such a command can also change Handful's database directly.

Bots run as your user. On Claude Code and Antigravity, a command that you approve can do anything that you can do. On Codex, it stays in a sandbox: it can still change and delete your files, but it has network access only when its card asks for it. Read each approval card before you allow it.

Bots are not isolated from each other. Reading files needs no approval and has no path limit. Claude Code's file tools (Read, Grep, Glob) skip Handful's own secrets in the data folder: `ui-key`, `connectors.json`, the tokens in `oauth/`, the per-turn tokens of running bots in `run/`, and the database with its copies (`*.db*` files and `backup/`). A bot on Claude Code or Antigravity can still read them, and any other file, with an approved command, or through a program that such a command runs. Handful also keeps these files from the file reads of bots on Antigravity. Bots on Codex run their commands in a Codex sandbox that cannot read these files, not even with a command that you approve.

A team keeps its members' work focused on the team, but it is not a security boundary: a member can still read any file, including other teams' folders.

Phone access is off by default. Turned on in **Settings › Phones**, it opens a second loopback address for a proxy on this computer, and every request needs a paired phone. A phone is paired for one of three scopes: **View**, **Chat**, or **Chat and approve once**. A phone never chooses Always allow. A phone paired for Chat can message your bots, and a bot can then use any tool you have already always-allowed for it, with no approval card. With a Cloudflare Tunnel, Cloudflare sees your chats and approvals. [Phone access](https://handful.dev/docs/phone/) has the keys and the limits.

## Not built yet

Routines that start on events (only schedules work now), per-bot Claude Code plugins, a vault for secrets, voice, and bots that run on other machines.

## Development

`make build` builds the UI and embeds it in `bin/handful`. `make test` runs the tests, and `make check` runs every check of CI. [Development](docs/development.md) explains the UI, the Mac app, the website, releases, the checks, and how a turn runs.

## License

[MIT](LICENSE)
