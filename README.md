# Stead

Stead is a personal, stateful agent that lives on your machine. It keeps one long-running home: a Git repository of memory, a searchable history of every conversation, its skills, its schedules and its running work. You give it coding and research tasks from a desktop app, a terminal, a browser or Slack; it does the work in a persistent Python environment, delegates to subagents, remembers what it learned, and comes back with results. Over weeks it gets better at *your* work because the facts, conventions and procedures it needs are already in its home.

> **Status: alpha.** Stead is developed and used daily on macOS. Expect breaking changes to configuration and storage between versions. Linux is untested; Windows is not supported.

<p align="center">
  <img src="docs/screenshots/conversation.png" alt="A conversation: the agent ran tests, searched memory, edited a file, spawned a reviewer subagent and reported the fix" width="900">
</p>

| Now: running work and schedules | Memory: committed Markdown in Git |
|---|---|
| ![Now view with running conversations, subagents, shells and scheduled jobs](docs/screenshots/now.png) | ![Memory view with a project file open](docs/screenshots/memory.png) |
| **Board: the agent's side panel for tables, charts and questions** | **Phone layout (web gateway)** |
| ![Board panel with a comparison table and a chart](docs/screenshots/board.png) | <img src="docs/screenshots/phone.png" alt="The same conversation on a phone-sized screen" width="260"> |

The screenshots are rendered from fixture data (`desktop/frontend/preview/readme.ts`), not from a live account.

## Features

- **One tool, a real environment.** The model has a single tool, `python_repl`: a persistent CPython kernel per conversation. Inside it, `import stead` exposes the host: memory, history search, subagents, schedules, boards, files, skills, MCP servers and Slack. Shell commands run as tracked background processes whose completion wakes the conversation.
- **Memory you can read and diff.** Memory is a Git repository of Markdown files in the agent home. Root files go into every prompt; nested files are loaded on demand. Every change is a commit with a message. After a context compaction, a reflection subagent reviews the conversation and updates memory.
- **Recall.** Every conversation is stored in SQLite and searchable across conversations, so the agent can find what it did and promised last week.
- **Subagents.** The agent spawns named child agents in parallel, each with its own model, reasoning level, working directory and memory access. Reusable roles preset those choices. Results arrive as messages; children can report progress and ask questions.
- **Work that outlives a turn.** Cron jobs, interval heartbeats, watches and goals with budgets run inside the daemon. Missed runs coalesce; nothing runs while the machine sleeps.
- **Providers.** Anthropic (API key or Claude Pro/Max login), OpenAI Codex (subscription login), Kimi (API key), and the official `claude` CLI as a backend. Switch the default model or one conversation's model while the daemon runs.
- **Interfaces.** A macOS desktop app, a web gateway with the same interface for other devices (including a phone layout), a terminal UI, a console chat, a CLI for administration, and Slack (DMs, threads, channels, a slash command, canvases and Lists).
- **Boards.** The agent can put HTML or ready-made templates (questionnaire, actions, options, to-do, kanban, table, chart) next to a conversation. Your clicks and answers come back to it as input.
- **Several agents, one host.** `stead host` runs multiple agent profiles under one root. Each has its own home, memory, default model and Slack app.
- **Skills and project instructions.** Skills are folders with a `SKILL.md` (optionally Python modules). `AGENTS.md` / `CLAUDE.md` files from the working directory up to the repository root are read as project instructions.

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

## Requirements

- macOS (developed on Apple Silicon)
- Go (version in `go.mod`), Python 3.13, Node 22.19 or newer, Git
- Credentials for at least one provider
- Optional: Wails CLI v2.17.1 to build the desktop app; a Slack workspace where you can install an app

## Build and run

There are no prebuilt packages; build from source.

```sh
git clone https://github.com/nickspopov/stead.git
cd stead
export GOTOOLCHAIN=local

go build -o bin/ ./cmd/stead ./cmd/stead-tui      # stead-tui must sit next to stead
(cd provider && npm ci --ignore-scripts)          # provider bridge dependencies

# Create the agent home (~/.stead/agents/default). Run this from the checkout:
# the home records it as "repository" and loads the kernel and bridge from it.
./bin/stead init --provider anthropic --model claude-opus-5-5 \
  --python "$(command -v python3.13)" --node "$(command -v node)"
```

Give the provider credentials (see below), then start the daemon in the foreground and attach a client from a second terminal:

```sh
./bin/stead daemon     # terminal 1; Ctrl-C stops it
./bin/stead tui        # terminal 2
./bin/stead status     # service, daemon and model state
```

`./bin/stead chat` is a console chat that runs the agent itself, for when no daemon is running. `./bin/stead help` lists every command; each command takes `--help`.

### Desktop app

```sh
cd desktop && wails build -skipbindings -clean && rm -rf frontend/wailsjs
cp -R build/bin/Stead.app ~/Applications/
cd .. && ./bin/stead desktop       # opens Stead.app for the current agent home
```

The app is a thin window: it attaches to the running daemon and never starts one.

### Web gateway

Add a listen address to the home's `config.json` (for a host root, to `host.json`) and create a device token:

```json
"web": { "listen": "127.0.0.1:8787" }
```

```sh
./bin/stead web token create laptop    # prints the token once
```

Restart the daemon and open `http://127.0.0.1:8787`. A non-loopback address outside the Tailscale range prints a warning: tokens travel over plain HTTP.

## Configuration

**Agent home.** `stead` acts on `$STEAD_HOME`, else on the current agent under the root (`$STEAD_ROOT`, else `~/.stead`), else `~/.stead/agents/default`. Most commands accept `--home PATH` or `--agent ID`. A home holds `config.json`, `memory/` (Git), the SQLite stores, `skills/` and an optional `mcp.json`.

**Providers and credentials.** The model is `provider/model`; `stead model list` shows the catalog and `stead model set provider/model` changes the default.

| Provider | Credentials |
|---|---|
| `anthropic` | `ANTHROPIC_API_KEY` in the daemon's environment, or `stead auth login --provider anthropic` (Claude Pro/Max) |
| `openai-codex` | `stead auth login` (Codex device-code login) |
| `kimi-coding` | `KIMI_API_KEY` in the daemon's environment |
| `claude-cli` | the official `claude` CLI, installed and logged in (`claudeCommand` in `config.json` overrides its path) |

`stead auth status` shows what is configured. Logins are stored in the home's protected auth file; credentials are never passed to the Python kernel. See `provider/README.md` for details.

**Several agents.** Create `~/.stead/host.json` with `python`, `node` and `repository` (the same values as in `config.json`), then:

```sh
./bin/stead agent create Research --model openai-codex/gpt-6-astra
./bin/stead agent list
./bin/stead host                     # runs every agent under the root
```

Each agent lives in `~/.stead/agents/<id>/`. `stead agent switch ID` changes which agent plain `stead` commands address.

**Skills and MCP.** Put skill folders in the home's `skills/` (or list more directories in `skillPaths`). Configure MCP servers in `mcp.json`; `stead mcp validate` checks it and `stead mcp login --server ID` handles OAuth.

## Slack

Stead connects to Slack in Socket Mode, one Slack app per agent. Under a host root:

1. `./bin/stead agent slack default manifest` prints the app manifest; create the app from it at api.slack.com and install it to your workspace.
2. `./bin/stead agent slack default set-tokens` reads the bot and app tokens and stores them in the macOS Keychain.
3. Set `ownerUserId` and `workspaceId` (your Slack user and team IDs) in the agent's `config.json`.
4. Run `./bin/stead host`.

The agent answers the owner's DMs and mentions, follows threads, and accepts `/stead help | status | stop | new | model`. A single home without a host can run `stead slack` with `SLACK_BOT_TOKEN` and `SLACK_APP_TOKEN` in the environment. `scripts/stead-service` installs that as a launchd agent (`install --home … --binary …`, then `stead start`).

## Known limitations

- The background service (`scripts/stead-service`, macOS launchd) currently runs the Slack transport (`stead slack`), so it needs a configured Slack app. Without Slack, run `stead daemon` or `stead host` in a terminal.
- Slack tokens for `stead host` are read from the macOS Keychain; the desktop app is built and tested on macOS only.
- There are no prebuilt releases or packages yet.

## Development

See [AGENTS.md](AGENTS.md) for the layout, the full test suite and the rules for contributions. Acceptance tests in `tests/acceptance/` run the real binary against a deterministic fake provider. Never point a development build at your real home: set `STEAD_HOME` and `STEAD_ROOT` to temporary directories first.

## License

Apache License 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE). Third-party components and their licenses are listed in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md); the license texts of the JavaScript bundled into the desktop and web frontend are in [desktop/frontend/dist/THIRD-PARTY-LICENSES.md](desktop/frontend/dist/THIRD-PARTY-LICENSES.md).
