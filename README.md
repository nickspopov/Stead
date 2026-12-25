# Stead

**An agent that remembers what you decided in March.**

With most agents every session starts almost from zero: you explain the project, the conventions and last week's decision again. Stead is one agent that lives on your Mac and stays. It keeps your decisions and its own lessons in a Git repository of Markdown, finds what was said in any earlier conversation, and works on while you are away. You bring your Claude or ChatGPT subscription; its memory and history stay on your machine.

<p align="center">
  <img src="docs/screenshots/conversation.png" alt="The agent fixed a flaky test and says that it kept to a decision from March, which it found in its memory; a reviewer subagent found nothing blocking" width="900">
</p>
<p align="center"><em>Asked to fix a flaky test, it finds the decision from March in its memory, keeps to it, has the change reviewed and shows the numbers.</em></p>

- **It remembers.** Decisions, conventions and lessons are Markdown files that you can read, diff and correct. After every 25 turns of an ordinary conversation it reviews the work in the background and notes what it learned.
- **It finishes.** Give it a goal, such as "checkout answers in under 200 ms and every test passes", and it keeps working until that is true. Schedules, subagents and long commands run on without an open window.
- **It is where you are.** The same agent in a Mac app, a terminal, on your phone and in Slack.

> **Status: alpha.** Stead is developed and used daily on macOS. Expect breaking changes to configuration and storage between versions. On Linux the daemon, `stead host`, the TUI and the background service run headless (tested on arm64 Debian 12 in containers, see [Headless Linux](docs/linux.md)); the desktop app is macOS-only. Windows is not supported.

## Install

On a Mac with Apple silicon and macOS 13 or newer, with a Claude (Pro or Max) or ChatGPT subscription:

```sh
curl -fsSL https://raw.githubusercontent.com/nickspopov/stead/main/install.sh | bash
```

The command installs Stead for the current user, asks you to sign in and opens the app. It brings its own Python and Node, needs Apple's Command Line Tools for Git, and never `sudo`. Run it again to update: it makes a backup first and returns to the old release if anything fails.

**The agent works with your permissions.** It can read and change your files and run programs without asking before each step, as you could in a terminal. It is not a sandbox. Its instructions tell it to ask before it publishes, writes to people or deletes what it did not create, but that is an instruction, not a lock. A separate macOS user is a good place to try it. The model runs at your provider, so what the agent works on is sent there.

[What is installed where, the web page, updating and removing](docs/install.md) · [Linux and Raspberry Pi, without the desktop app](docs/linux.md) · [Build from source](docs/building.md)

### First steps

1. Open Stead. If you have not signed in yet, choose Claude or ChatGPT under **Connect a model**.
2. Choose a project folder below the text field and send a first message:
   - *Read this repository and note in your memory how to build and test it, and which conventions it follows.*
   - *This test fails about once in twenty runs. Find the cause and fix it; keep the change small.*
   - *`/goal` All tests pass on Python 3.13, without new dependencies*
   - *Every Monday at 10, check our dependencies for security advisories and tell me only what matters.*
3. Correct it when it gets something wrong, and say "remember that". Then look at **Memory** to see what it wrote.

Use one conversation per task; all of them share the memory. If a message ends with **Run failed**, the line below it says why if Stead knows. `stead status` shows whether Stead runs, and `stead host stop` pauses it until `stead host start`. If your terminal does not find `stead`, use `~/.local/bin/stead`.

## What it looks like

| | |
|---|---|
| ![A conversation with a goal: two causes are fixed and the agent works on the third; the goal with its time and turns stands above the composer](docs/screenshots/goal.png) | ![A memory file about a project: decisions, lessons and people](docs/screenshots/memory.png) |
| **Goals.** It works until the goal is reached. You can steer it meanwhile. | **Memory.** Decisions and lessons in Markdown, with every change in Git. |
| ![A live dashboard: checkout latency, orders, charts and a question with two buttons](docs/screenshots/board.png) | ![The Resident's chat: a morning overview, a question from Slack with its answer, and a reminder card](docs/screenshots/resident.png) |
| **Boards.** The agent builds live dashboards. What you click goes back to it. | **Resident.** One long conversation for everything, also from Slack. |
| ![The Now page: what waits for you, running conversations with their subagents and shells, and scheduled jobs](docs/screenshots/now.png) | ![The start screen: a composer and the last conversations](docs/screenshots/start.png) |
| **Now.** What waits for you, what runs and what is scheduled. | **Start.** Write what you want; that starts a conversation. |

<p align="center">
  <img src="docs/screenshots/phone-goal.png" alt="The conversation with the goal on a phone" width="260">
  <img src="docs/screenshots/phone-resident.png" alt="The Resident's chat on a phone" width="260">
  <img src="docs/screenshots/phone-board.png" alt="The dashboard on a phone" width="260">
</p>
<p align="center"><em>The same agent on a phone, through the <a href="docs/interfaces.md#web-gateway">web gateway</a>.</em></p>

The screenshots show the real interface with invented data (`desktop/frontend/preview/readme.ts`), not a live account.

## Features

**It knows your work**

- **Memory in Git.** Root files go into every prompt; nested files are listed with a one-line description and opened when needed. The Memory page compares versions and shows which files the agent reads.
- **Recall.** Every conversation is stored in SQLite and searchable, so the agent can find what it did and promised last week.
- **Your rules.** It reads `AGENTS.md` and `CLAUDE.md` from the working directory up to the repository root, and skills: folders with a `SKILL.md`.
- **Resident.** An optional single conversation that you come back to for everything. Older history is folded into summaries; the originals stay searchable.

**It gets work done**

- **One tool, a real environment.** The model works in a persistent Python kernel per conversation. Shell commands run as tracked background processes, and their end wakes the agent. MCP servers are available there too.
- **Subagents.** Children work in parallel, each with its own model, reasoning level, directory and memory access: for example, one model writes and another reviews.
- **Goals.** `/goal` and what must be true. You see time and turns, and can edit, pause or clear it.
- **Schedules, watches and reminders.** Cron jobs, heartbeats, and watches on a file, a URL or a command. Reminders wait for you as a card and use no model when they are due. Nothing runs while the Mac sleeps.
- **[Boards](docs/boards.md).** Interactive views and live dashboards, which can also work with the files of one folder that you allow.

**You choose how**

- **Models.** Claude and ChatGPT subscriptions, API keys for Anthropic and Kimi, and the `claude` and Antigravity CLIs as backends. Switch the model of one conversation or of the agent at any time.
- **[Web, phone, voice and Slack](docs/interfaces.md).** What you have read and pinned is the same on every device. Voice calls need an OpenAI API key.
- **Several agents.** Each has its own memory, model and Slack app, under one service.
- **[Scripts](docs/agent-api.md).** `stead ask` lets another program give the agent work and wait for the result.
- **[Your own client](docs/clients.md).** The interfaces are separate from the daemon, so yours can be anything. [Hearth](https://github.com/nickspopov/hearth) shows agents as houses on a winter street; it is a native macOS app in its own repository and uses only the local API.

## How it works

```mermaid
flowchart LR
    subgraph Clients
        D[Desktop app]
        W[Web gateway]
        T[TUI / chat / CLI]
        S[Slack]
    end
    subgraph Daemon["stead daemon (Go)"]
        E[Engine: loop, history,<br/>context, cancellation]
        Q[Tasks: jobs, heartbeats,<br/>watches, goals, shells]
    end
    K["Python kernel<br/>python_repl + import stead"]
    P["Provider bridge (Node)"]
    M[("Home: Git memory,<br/>SQLite history, skills")]
    Clients -->|local API| E
    E <--> K
    E <--> P
    P --> L[Model APIs]
    E <--> M
    Q --> E
```

- **Go** owns the agent loop, conversation history, context compaction, tasks and cancellation (`cmd/stead`, `internal/`).
- **CPython** runs the model's only tool, one kernel per conversation (`python/stead_repl.py`, `python/stead_client/`).
- **Node** is used only as the provider bridge (`provider/`).
- Each source of truth has one owner: Git for memory, SQLite for operational state, the filesystem for skills.
- Clients talk to the daemon over a private Unix socket; the web gateway adds HTTP with device tokens.

## Documentation

| | |
|---|---|
| [Install, update, remove](docs/install.md) | Files, the web page, other users of the Mac, backups |
| [Configuration](docs/configuration.md) | Providers, context size, several agents, import, kernels, skills and MCP |
| [Boards](docs/boards.md) | Live data, access to files, limits |
| [Web, phone, voice and Slack](docs/interfaces.md) | Setting up each of them |
| [Linux and Raspberry Pi](docs/linux.md) | Headless installation and service |
| [Driving an agent from another program](docs/agent-api.md) | `stead ask`, `stead events` |
| [Build your own client](docs/clients.md) | The local API, which is not stable, and what is easy to get wrong |
| [Building from source](docs/building.md) | Development build, desktop app, release archive |

## Known limitations

- The background service for a single home (`scripts/stead-service --home`) runs the Slack transport (`stead slack`), so it needs a configured Slack app. For a host root (`--root`) it runs `stead host`, which does not.
- Slack tokens for non-default profiles of `stead host` are read from the macOS Keychain. On Linux only the default profile has Slack, with `SLACK_BOT_TOKEN` and `SLACK_APP_TOKEN` in its environment.
- The desktop app is built and tested on macOS only.

## Development

See [AGENTS.md](AGENTS.md) for the layout, the full test suite and the rules for contributions. Acceptance tests in `tests/acceptance/` run the real binary against a deterministic fake provider. Never point a development build at your real home: set `STEAD_HOME` and `STEAD_ROOT` to temporary directories first.

## License

Apache License 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE). Third-party components and their licenses are listed in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md); the license texts of the JavaScript bundled into the desktop and web frontend are in [desktop/frontend/dist/THIRD-PARTY-LICENSES.md](desktop/frontend/dist/THIRD-PARTY-LICENSES.md).
