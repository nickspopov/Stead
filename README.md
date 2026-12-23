# Stead

Stead is a personal, stateful agent that lives on your machine. It keeps one long-running home: a Git repository of memory, a searchable history of every conversation, its skills, its schedules and its running work. You give it coding and research tasks from a desktop app, a terminal, a browser or Slack; it does the work in a persistent Python environment, delegates to subagents, remembers what it learned, and comes back with results. Over weeks it gets better at *your* work because the facts, conventions and procedures it needs are already in its home.

> **Status: alpha.** Stead is developed and used daily on macOS. Expect breaking changes to configuration and storage between versions. On Linux the daemon, `stead host`, the TUI and the background service run headless (tested on arm64 Debian 12 in containers, see [Headless Linux](#headless-linux-raspberry-pi)); the desktop app is macOS-only. Windows is not supported.

<p align="center">
  <img src="docs/screenshots/goal.png" alt="A conversation with a goal: checkout must answer in under 200 ms. The agent has reported two fixed causes and is working on the third; the goal with its time and turns stands above the composer" width="900">
</p>
<p align="center"><em>Give it a goal, and it keeps working until the goal is reached. You can steer it while it works.</em></p>

| | |
|---|---|
| ![The Resident's chat: a morning overview, a question from Slack with its answer, and a reminder card with Kick off, Mark as done and Snooze](docs/screenshots/resident.png) | ![A live dashboard: checkout latency, orders, charts and a question with two buttons](docs/screenshots/board.png) |
| **Resident.** One long conversation for everything, also from Slack. It reminds you when something is due. | **Boards.** The agent builds live dashboards. What you click goes back to it. |
| ![A finished task: the steps the agent ran, the report of a reviewer subagent and a table with the result](docs/screenshots/conversation.png) | ![A memory file about a project: decisions, lessons and people](docs/screenshots/memory.png) |
| **Real work.** It runs code, edits files, has a subagent review the change and reports the evidence. | **Memory.** Decisions and lessons in Markdown, with every change in Git. |
| ![The Now page: what waits for you, running conversations with their subagents and shells, and scheduled jobs](docs/screenshots/now.png) | ![The start screen: a composer and the last conversations](docs/screenshots/start.png) |
| **Now.** What waits for you, what runs and what is scheduled. | **Start.** Write what you want; that starts a conversation. |

<p align="center">
  <img src="docs/screenshots/phone-goal.png" alt="The conversation with the goal on a phone" width="260">
  <img src="docs/screenshots/phone-resident.png" alt="The Resident's chat on a phone" width="260">
  <img src="docs/screenshots/phone-board.png" alt="The dashboard on a phone" width="260">
</p>
<p align="center"><em>The same agent on a phone, through the <a href="#web-gateway">web gateway</a>.</em></p>

The screenshots show the real interface with invented data (`desktop/frontend/preview/readme.ts`), not a live account.

## Install

On a Mac with Apple silicon and macOS 13 or newer:

```sh
curl -fsSL https://raw.githubusercontent.com/nickspopov/stead/main/install.sh | bash
```

You also need your own Claude (Pro or Max) or ChatGPT subscription: the agent's model runs there, so what it works on is sent to that provider. Its memory and history are stored on your Mac.

The command installs Stead for the current user, starts it, asks you to sign in to Claude or ChatGPT and opens the app. For the sign-in it prints a web address: open it in a browser. Stead brings its own Python and Node. The only other thing it needs is Apple's Command Line Tools, for Git; if they are missing, the installer says how to get them. Nothing needs `sudo`. If the installation is interrupted, run the command again.

| What | Where |
|---|---|
| App | `~/Applications/Stead.app` |
| Agents, memory, history, logins | `~/.stead` |
| Releases, and `current`, a link to the active one | `~/.local/share/stead` |
| `stead` command | `~/.local/bin/stead` |
| Service, starts at login | `~/Library/LaunchAgents/dev.stead.<hash>.plist` |

**The agent works with your permissions.** It can read and change your files and run programs without asking before each step, as you could in a terminal. It is not a sandbox. Its instructions tell it to ask before it publishes, writes to people or deletes what it did not create, but that is an instruction, not a lock. A separate macOS user is a good place to try it.

### First steps

1. Open Stead from `~/Applications` (the installer does it the first time). If you have not signed in yet, choose Claude or ChatGPT under **Connect a model** and finish in your browser.
2. Write what you want in your own words and send it; that starts a conversation. Below the text you can choose another folder for the agent to start in, or another model. Some first messages:
   - *What can you do for me, and what should I try first?*
   - *Remember that I like short answers.*
   - *Look through my Downloads folder and suggest how to tidy it, but do not move anything yet.*
   - *Remind me tomorrow at 9 to call the dentist.*
3. **Memory** shows what the agent noted about you and your work, **Now** what is running or scheduled, and **Board** the tables and plans it made for you. They start almost empty.

Use one conversation per task; all of them share the agent's memory. A *Resident* is optional: one long conversation that you come back to for everything.

If a message ends with **Run failed**, the line below it says why if Stead knows, for example that you have to sign in again; the app then has a button for it. **Settings**, **Model accounts** changes the account. All agents on the Mac share these sign-ins, and you can sign in only in the app on the Mac or with `stead auth login` in a terminal, not from the web page. `stead status` shows whether Stead runs, `stead logs` what the service wrote. If your terminal does not find `stead`, use `~/.local/bin/stead`.

To pause Stead, run `stead host stop`: it stays off, also after a login, until `stead host start`. Closing the app does not stop the agent.

### The web page and other devices

The installer turns on the [web gateway](#web-gateway) for this Mac only, on the first free port from 8787, and prints its address. To sign in there, create a device token with `stead web token create my-browser` and paste it into the page. Every browser gets its own token with its own name. A phone cannot reach this address; see [Web gateway](#web-gateway) for that.

Options for scripts: `--no-web`, `--no-login`, `--no-open`, `--version TAG`; with the piped command they follow `bash -s --`.

**From a file, or for another user of the same Mac.** Get `stead-macos-arm64.tar.gz`, its `.sha256` file and `install.sh` from a release, or [build them](#build-the-release-archive). The checksum shows that the archive arrived undamaged. It is not a signature: the file comes from the same place as the archive, so it does not protect against someone who can replace both. Get them only from a source you trust. The programs are not notarized by Apple. An archive downloaded with a browser carries a quarantine mark, with which macOS would refuse to start them; the installer verifies the checksum and installs without the mark. Start `install.sh` with `bash` as below, not with a double click.

Every user has a separate Stead. Other users cannot read your home folder, so put the three files in a shared one. Then log in to macOS as the other user (fast user switching works; `su` in a Terminal does not, because the service needs a desktop session) and run:

```sh
bash /Users/Shared/stead/install.sh --from /Users/Shared/stead/stead-macos-arm64.tar.gz
```

### Update

Run the install command again. If there is a newer release, it backs up `~/.stead` to `~/.stead/backups`, switches, checks that no message, run or memory commit is missing and that the agents that were running run again, and returns to the old release if anything fails. Without a newer release it only repairs what is missing. Your configuration and the web address stay as they are; if another program has taken the address since, change `web.listen` in `~/.stead/host.json` and run `stead host restart`. Quit and reopen the app afterwards. Backups are kept until you delete them. So are old releases, about 240 MB each: after an update the installer lists the ones older than the previous release for which it finds no use, with the command to delete them. It does not delete them itself, because it cannot see everything, for example an agent home without a service or a project environment made with the Python of an old release.

### Uninstall

If the installer said that it left an app or a `stead` command of yours unchanged, leave that one out of the second line.

```sh
~/.local/share/stead/current/bin/stead host uninstall    # stops the service and removes it from login
rm -rf ~/Applications/Stead.app ~/.local/bin/stead ~/.local/share/stead
```

Your agents with their memory, history and logins stay in `~/.stead`, and a later installation finds them again. Slack tokens and the voice key, if you set them, stay in the login Keychain. Delete them yourself if you want them gone.

## Features

- **One tool, a real environment.** The model has a single tool, `python_repl`: a persistent CPython kernel per conversation. Inside it, `import stead` exposes the host: memory, history search, subagents, schedules, boards, files, skills, MCP servers and Slack. Shell commands run as tracked background processes whose completion wakes the conversation.
- **Memory you can read and diff.** Memory is a Git repository of Markdown files in the agent home. Root files go into every prompt; nested files are listed with a one-line description and loaded on demand. Every change is a commit with a message, and the Memory page compares the versions of a file and shows which files the agent reads. Every 25 completed turns of an ordinary conversation, a reflection subagent reviews it in the background and updates memory; ask the agent to change the interval or turn this off.
- **Recall.** Every conversation is stored in SQLite and searchable across conversations, so the agent can find what it did and promised last week.
- **Subagents.** The agent spawns named child agents in parallel, each with its own model, reasoning level, working directory and memory access. Reusable roles preset those choices. Results arrive as messages; children can report progress and ask questions.
- **Resident.** An optional single conversation that you come back to for everything, instead of one per task. Older history is folded into summaries and the originals stay searchable. **Chat** shows only what was said, **Activity** everything the agent did. You can route your Slack messages to it. Create it with **Resident…** in the agent menu; it runs on Anthropic and OpenAI Codex models.
- **Goals.** Type `/goal` and what must be true, and the agent keeps working until it is reached. A line above the composer shows the time and turns, and why a goal waits or is paused. You can edit, pause or clear it at any time.
- **Work that outlives a turn.** Cron jobs, interval heartbeats and watches on a file, a URL or a command run inside the daemon. Missed runs coalesce; nothing runs while the machine sleeps.
- **Reminders.** Ask the agent to remind you later. It writes the note now, and at that time no model runs: the conversation moves to **Needs you** with the note, and a desktop notification if you enabled them, with a card in the feed: Kick off, Mark as done or Snooze.
- **Providers.** Anthropic (API key or Claude Pro/Max login), OpenAI Codex (subscription login), Kimi (API key), and the official `claude` CLI or Google's Antigravity CLI as a backend. Switch the default model or one conversation's model while the daemon runs, and choose the larger [context size](#configuration) where a model has one.
- **Interfaces.** A macOS desktop app, a web gateway with the same interface for other devices (including a phone layout), a terminal UI, a console chat, a CLI for administration, and Slack (DMs, threads, channels, a slash command, canvases and Lists). What you have read and pinned is the same on the Mac and on the phone. Desktop notifications for replies and failed runs are optional.
- **Voice.** Talk to a conversation or to the Resident in a live [voice call](#voice-calls); the agent does the work and the voice tells you the result. It needs an OpenAI API key.
- **Boards.** Show an interactive view beside the chat or keep named dashboards on the agent’s Board page. Views can share live JSON feeds without waking the model. Your clicks and answers come back to the agent as input. A board can also work with the [files of one folder](#files-in-a-board) that you allow.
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

## Build from source

This is for development and for Linux; to use Stead on a Mac, see [Install](#install).

Requirements:

- macOS (developed on Apple Silicon), or Linux for headless use
- Go (version in `go.mod`), Python 3.13, Node 22.19 or newer, Git
- Credentials for at least one provider
- Optional: Wails CLI v2.17.1 to build the desktop app; a Slack workspace where you can install an app

```sh
git clone https://github.com/nickspopov/stead.git
cd stead
export GOTOOLCHAIN=local

go build -o bin/ ./cmd/stead ./cmd/stead-tui      # stead-tui must sit next to stead
(cd provider && npm ci --ignore-scripts)          # provider bridge dependencies

# Create the agent home (~/.stead/agents/default). Run this from the checkout:
# the home records it as "repository" and loads the kernel and bridge from it.
./bin/stead init --provider anthropic --model claude-opus-5-6 \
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

### Build the release archive

`scripts/build-release` makes the archive that `install.sh` installs, with its checksum and a copy of `install.sh`, from the current commit of a clean checkout on an Apple silicon Mac:

```sh
(cd provider && npm ci --ignore-scripts)
python3.13 scripts/build-release --out /Users/Shared/stead
```

It downloads the official Node and python-build-standalone archives that `scripts/runtimes.json` pins by version, URL and SHA-256, and keeps them in `~/Library/Caches/stead-build`. The archive is about 80 MB, unpacked about 240 MB, of which Node and Python are 170. It holds only what a running Stead needs: no Go sources, tests or npm packages of providers that Stead does not offer.

### Live boards

Ask the agent to build a dashboard. In its Python tool, for example:

```python
stead.board.source.create(name="disk", refresh=30, python="""
import json, shutil
space = shutil.disk_usage('.')
print(json.dumps({'free': space.free // 2**30}))
""")
stead.board.write(name="system", title="System", sources={"disk": "disk"},
                  html="<h1>{{ disk.free }} GiB free</h1>")
stead.board.write(source="disk", html="<p>Free: {{ free }} GiB</p>")
```

The first view lives in `boards/system/` in the agent home. The second stays in the conversation, with no project directory. Both use `sources/disk/source.json`. One visible subscriber is enough to drive refreshes, and opening another shares the cached result. Set `refresh=0` to load once, then refresh manually. Each source keeps its last successful result on a failed run. For a one-off feed, pass an inline `source={"python": code, "refresh": 5}` instead of a name.

HTML runs in a network-isolated frame. Use `SteadBoard.onData(fn)` for custom updates. To push data instead of pulling it, write a board with `data` and no sources, then call `stead.board.publish(data=..., revision=...)` with the revision from the write. Add `name` for a named board. Publishing does not replace the view or reset UI state.

**Source scripts are trusted local programs, not sandboxed HTML.** Only use code you trust to run with your permissions. A command runs as an argument list, without an implicit shell. Keep sources read-only and keep secrets out of their output: JSON is cached locally and sent to the view. Each run defaults to a 10-second timeout and may return up to 256 KiB.

#### Files in a board

A board can work with the UTF-8 text files of one folder if you allow it, and also show its pictures, videos and sound if you allow that too. The agent writes the board and asks:

```python
stead.board.request_files(name="notes", folder="/path/to/notes", mode="read-write",
                          media=True, reason="Edit your notes from this board.")
```

`media=True` asks for pictures, video and audio as well; without it the access is for text files only.

The request appears above the board, outside its frame. **Review…** shows the exact folder, the access and the agent's reason; only you can allow it, in the desktop app or the signed-in web page. Afterwards the folder's name stays beside the board's title: select it to revoke the access. Another folder or a wider access needs a new approval, and media counts as wider: a board that you allowed text files gets no pictures or videos until you allow a new request, whose dialog says so. If such a board tries to use media, the request appears above it by itself. After **Don't allow** the board cannot bring it back; it can appear again after the agent asked for something else and you allowed that.

**What you allow.** Any code in this board can read the text files in that folder and its subfolders and, with `read-write`, change, rename and delete them, without asking again. With media it can also read pictures, video and audio and, with `read-write`, add new pictures. The text calls take any file whose content is text, whatever its name: an SVG picture, for example, counts as text too. The access belongs to this one board. It stays when the agent rewrites the board and ends when you revoke it or the board is cleared or deleted. Stead keeps no backup or older version of the files. The board still has no network, but what it reads can reach the agent and its model provider, and can leave in a link you open from the board. The access limits the board's code, not the agent: the agent's own tools already run with your permissions.

**What stays out of reach.** Everything outside the folder, names that start with a dot (`.env`, `.git`) and symlinks, including those that stay inside. A hard link is an ordinary file here, whatever else it is linked to. A list shows the names, sizes and times of all other files, also of those that are not text. Stead refuses the filesystem root, your home directory or a folder that contains it, macOS's `/System`, hidden folders, and any folder inside or around the data of this Stead installation. If another folder takes the place of the granted one, the access stops and needs a new approval; the same holds when a named board's directory is replaced. Deleting a named board means deleting its directory or its `board.json`; a board that lost only its `index.html` keeps the access, and you can still revoke it. The board's code sees only paths relative to the folder.

In the board, every method of `SteadBoard.files` returns a promise:

| Call | Result |
|---|---|
| `list(folder = "", {recursive})` | `{entries: [{path, type, size, modified}], truncated}`; `type` is `file` or `folder` |
| `read(path)` | `{path, text, version}` |
| `search(query)` | `{matches: [{path, terms, lines: [{line, text}], moreLines}], moreFiles, truncated}`; several words or `"a phrase"`, as in memory search |
| `write(path, text, version)` | `{path, version}`; replaces an existing file in one step and keeps its permission bits, but not ACLs, extended attributes such as Finder tags, or hard links |
| `create(path, text)` | `{path, version}`; never overwrites, and makes missing folders |
| `rename(from, to, version)` | `{path, version}`; never overwrites |
| `remove(path, version)` | `{path}` |
| `readMedia(path)` | `{path, blob}`; a picture, video or audio file as a `Blob` with its type, told by the file extension |
| `createPicture(path, blob)` | `{path}`; a new picture, for example a pasted screenshot; never overwrites, and makes missing folders |

Pass the `version` you got from `read` or the last change. If the text has changed since, the call fails with `conflict` and nothing is written. Another program that saves in the instant between this check and the change can still lose its text. `create` and `rename` never overwrite a file that has the new name. The disk must support this, as APFS and ext4 do; elsewhere they fail with `unavailable`. After a crash during a change, a hidden `.stead-….tmp` file can stay in the folder. A failed call rejects with an `Error` whose `code` is `no_access`, `read_only`, `stale` (the board was rewritten), `invalid` (with the reason, for example a hidden name or a symlink), `not_found`, `exists`, `conflict`, `too_large`, `not_text`, `not_media` (the name is not that of a picture, video or audio file), `text_only` (you allowed text files only), `rate_limited` or `unavailable`.

Limits: 1 MiB per file, 2,000 entries per list, 50 files and 16 words per search, and 60 calls at once per board, then 10 a second; a search counts as five. A search leaves out files over 256 KiB and those that are not text, and reads at most 64 MiB. Media: 50 MiB per picture, 500 MiB per video or audio file, 20 MiB per new picture; two files at a time in each view of a board, the others wait.

Show media with an object URL, the only address besides `data:` that a board may load, and only in `<img>`, `<video>` and `<audio>`:

```js
const { blob } = await SteadBoard.files.readMedia("trip/lake.mp4");
video.src = URL.createObjectURL(blob);
// when it is no longer shown:
const url = video.src;
video.removeAttribute("src"); video.load();
URL.revokeObjectURL(url);
```

The whole file is in the memory of the app or browser, so seeking works at once, and it stays there until the board has called `URL.revokeObjectURL` and dropped the `Blob`, or its document has gone away; the browser frees it when it next collects garbage. In the desktop app that can take longer than a minute after a board that still showed a video was replaced, and several such files can add up; a board that frees its videos itself avoids most of this. If you revoke the access while a file is on its way, the transfer ends and the call fails; the parts of the file that the board has already received, like everything it read before, cannot be taken back. While a large video loads and plays, the browser needs more than the size of the file: 1.3 to 1.5 GB in all for one of 490 MiB in our measurements. Load a large video when it is asked for, not with the page. A phone or tablet does not say how much memory it has: on a device with touch only, a file over 100 MiB fails with `too_large`. Which formats play is up to the browser; H.264 in `.mp4` and `.mov` plays in the desktop app and in Chrome. **Dropping files on a board does not work in the desktop app**: the window gives them to the chat, and the board gets no `drop` event. Use paste or `<input type="file">` there. In a browser the board gets the drop.

**Show text from a file with `textContent`, never as HTML.** HTML in a file can carry a script, which would run in the board with the same access.

### Voice calls

Set one OpenAI API key per host in desktop **Settings → Voice** or from a terminal on the host:

```sh
stead voice set-key     # hidden prompt; run again to replace
stead voice status      # configured or not, never the key
stead voice remove-key
```

Use `--root PATH` for a specific host or `--home PATH` for a standalone home. On macOS Stead uses the login Keychain. On Linux the key is a private file (`auth/openai-voice-key`, mode `0600`) under the root or home. Protect backups too. These interfaces never display a stored key; they do not isolate it from other processes running as your user. The web gateway cannot set or remove the key.

Choose a voice in **Agent → Voice** for each profile. Preview starts a billed OpenAI session without the microphone or chat history. Changes apply to the next call. In a writable local conversation, select **Voice** next to Send. Browser microphone access requires HTTPS or localhost. Calls and previews use GPT-Live; voice usage is billed separately from agent work.

During a call OpenAI receives audio, recent conversation context and delegated replies. Speech is treated as owner input, with the same authority as typing. Mute stops microphone input; End stops the call, not work already submitted. The clock button opens saved transcripts for this conversation. Stead stores text and timing, not audio. Older calls remain readable as plain text.

### Web gateway

The installer sets this up. Otherwise add a listen address to the home's `config.json` (for a host root, to `host.json`) and create a device token:

```json
"web": { "listen": "127.0.0.1:8787" }
```

```sh
stead web token create laptop    # prints the token once
```

Restart the daemon (`stead host restart` for the installed service) and open `http://127.0.0.1:8787`. If another program uses the address, `stead host` runs without the gateway, says so in `stead status` and in its log, and tries again every 15 seconds. To reach the gateway from another device, listen on another address, for example the Mac's Tailscale address. A non-loopback address outside the Tailscale range prints a warning: tokens travel over plain HTTP.

To drive an agent from a script or another program, see [Driving an agent from another program](docs/agent-api.md).

### Headless Linux (Raspberry Pi)

Stead runs without a desktop on 64-bit Linux, for example Raspberry Pi OS (Debian 12) on a Raspberry Pi 5. Use `stead tui` over SSH or the web gateway as the interface.

**Requirements on the device.** Git; Python 3.13 (Debian 12 ships 3.11): `uv python install 3.13`, then `uv python find 3.13` prints its path; Node 22.19 or newer from the nodejs.org `linux-arm64` tarball (Debian 12 apt has Node 18). Go is needed only to build on the device.

**Build.** Stead is pure Go, so cross-build on another machine or build on the device:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o bin/ ./cmd/stead ./cmd/stead-tui
```

**Install a release directory.** Copy the checkout's tracked files (`git archive`) plus `bin/` to `~/.local/share/stead/releases/<revision>` on the device, then install the bridge dependencies there:

```sh
REL=~/.local/share/stead/releases/<revision>
(cd "$REL/provider" && npm ci --ignore-scripts)
```

Create the root and its agents. A release directory made this way has no `runtime/`, so `host.json` needs absolute interpreter paths:

```sh
PY=$(uv python find 3.13); NODE=$(command -v node)
mkdir -p ~/.stead/agents
printf '{"python":"%s","node":"%s","repository":"%s"}\n' "$PY" "$NODE" "$REL" > ~/.stead/host.json
"$REL/bin/stead" init --home ~/.stead/agents/default \
  --provider anthropic --model claude-opus-5-6
"$REL/bin/stead" agent create Coder --model anthropic/claude-opus-5-6
```

**Credentials.** Put API keys (`ANTHROPIC_API_KEY`, `KIMI_API_KEY`, and `SLACK_BOT_TOKEN`/`SLACK_APP_TOKEN` for the default profile) as `KEY=value` lines in `~/.stead/service/env` with mode 0600; the service reads it. Or log in over SSH: `stead auth login --provider anthropic` prints a URL and accepts the pasted redirect URL or code; `stead auth login` (Codex) uses a device code. When copying a home or its `auth/` files from another machine, keep their modes (`rsync -a`): the auth store refuses a directory that is not 0700 or a file that is not 0600, owned by the user. `stead mcp login` prints the authorization URL only in an interactive terminal when no display is available (its callback goes to 127.0.0.1 on the device: forward the port with `ssh -L`); `--device` avoids the callback.

**Service.** `scripts/stead-service` writes a systemd user unit on Linux, enables it and controls it through `systemctl --user`:

```sh
"$PY" "$REL/scripts/stead-service" install --root ~/.stead --binary "$REL/bin/stead"
"$PY" "$REL/scripts/stead-service" start --root ~/.stead       # also: status, stop, restart
sudo loginctl enable-linger "$USER"                           # start at boot without a login
```

The unit (`~/.config/systemd/user/dev.stead.<hash>.service`, the name is printed) runs `stead host`, restarts it 10 seconds after a crash, logs to `~/.stead/service/stdout.log` and `stderr.log` (`stead logs`), and honours an intentional stop across reboots. The unit caps memory at `MemoryHigh=3G` and `MemoryMax=4G`, sized for an 8 GB device shared with other programs. Stead itself is small (about 30 MB for the host plus about 30 MB per live Python kernel; each child agent adds a kernel), so the real load is the builds and tests the agent runs. Change the limits with `systemctl --user edit <unit>`; they take effect only where the memory cgroup controller is delegated to user services. Check with `cat /sys/fs/cgroup/user.slice/user-$(id -u).slice/user@$(id -u).service/cgroup.controllers`; if `memory` is missing, add `cgroup_enable=memory` to the kernel command line (on Raspberry Pi OS, `/boot/firmware/cmdline.txt`) and reboot. With `OOMPolicy=continue` an out-of-memory kill ends only the offending process. Stop and restart signal only the host (`KillMode=process`): it ends its ordinary shells itself, and persistent shells keep running across a restart. Paths with `"`, `\`, `$` or control characters are refused by `install`; it warns when `service/env` is readable by group or others.

The unit's `PATH` is systemd's minimal default, so `claude` in `~/.local/bin` is not found (`claude_cli_missing`): set an absolute `claudeCommand` in `~/.stead/host.json`. `stead restart` restarts an agent inside the running host and does not reread `host.json` or `service/env`; after changing either, run `stead host restart`.

**Update and rollback.** Install the new release directory as above, then stop the service, set `repository` in `host.json` to it, rerun `install` with the new release's `stead-service` and `bin/stead`, and `start`. Rolling back is the same with the previous directory. Optionally point a `~/.local/share/stead/current` symlink at the active release for your shell; `stead status` shows the release name. `stead-service switch`, which automates this with backups on macOS, is not available on Linux.

## Configuration

**Agent home.** `stead` acts on `$STEAD_HOME`, else on the current agent under the root (`$STEAD_ROOT`, else `~/.stead`), else `~/.stead/agents/default`. Most commands accept `--home PATH` or `--agent ID`. A home holds `config.json`, `memory/` (Git), the SQLite stores, `skills/` and an optional `mcp.json`.

**Providers and credentials.** The model is `provider/model`; `stead model list` shows the catalog and `stead model set provider/model` changes the default.

| Provider | Credentials |
|---|---|
| `anthropic` | `ANTHROPIC_API_KEY` in the daemon's environment, or `stead auth login --provider anthropic` (Claude Pro/Max) |
| `openai-codex` | `stead auth login` (Codex device-code login) |
| `kimi-coding` | `KIMI_API_KEY` in the daemon's environment |
| `claude-cli` | the official `claude` CLI, installed and logged in (`claudeCommand` overrides its path: in `host.json` under `stead host`, in `config.json` for a standalone daemon) |
| `agy` | the Google Antigravity `agy` CLI, installed and logged in (`agyCommand` in `config.json` overrides its path; the service's PATH often lacks `~/.local/bin`) |

The background service on a Mac does not see the variables of your terminal, so an installed Stead needs one of the logins; the API keys are for `stead daemon` and for Linux, where the service reads `~/.stead/service/env`.

`stead auth status` shows what is configured. Logins are stored in the home's protected auth file; credentials are never passed to the Python kernel. See `provider/README.md` for details.

**Context size.** Some models have a standard and a larger maximum context, for example 272k and 872k. Choose in the model picker under **Context** or with `stead model context MODEL standard|maximum`. The choice is for all conversations of the agent with this model, from their next run; `config.json` keeps it in `contextMax`. The provider publishes the maximum, and Stead asks for it with your ChatGPT sign-in; other providers have one size per model. When you go back to a smaller size, a conversation that no longer fits is compacted at its next run. A Resident still keeps to its own context budget; when its recent verbatim window does not fit the smaller size, it keeps at most half of the model's limit verbatim. A size of your own goes into `contextWindows` in `config.json` (`{"provider/model": tokens}`, read at start); it wins over the choice and Stead does not check it.

**Environment overrides** (for isolated test roots; neither reaches the Python kernel):

| Variable | Effect |
|---|---|
| `STEAD_AUTH_FILE` | Absolute path of the provider auth file used by `stead host`, `stead daemon`/`slack` and `stead auth login`/`status` instead of `<root or home>/auth/providers.json`. Several roots may name the same file: refreshes are serialized under `<file>.lock`. Do not copy or hard-link the file. The same 0700 directory / 0600 file ownership rules apply; a relative path is an error. |
| `STEAD_SLACK_API_URL` | Absolute `http(s)` base URL of the Slack Web API (default `https://slack.com/api/`) for `stead host` and `stead slack`, e.g. a local fake server. Socket Mode connects to the WebSocket URL that server returns from `apps.connections.open`. |

**Several agents.** The installer sets up a host root. From source, create `~/.stead/host.json` with `python`, `node` and `repository` (the same values as in `config.json`). `python` and `node` are optional when the release named by `repository` has its own in `runtime/`; leave them out and an update moves them too. `stead host` takes these fields only from `host.json`. Then:

```sh
./bin/stead agent create Research --model openai-codex/gpt-6.3-astra
./bin/stead agent list
./bin/stead host                     # runs every agent under the root
```

Each agent lives in `~/.stead/agents/<id>/`. `stead agent switch ID` changes which agent plain `stead` commands address.

**Import a local-code snapshot.** Use an offline, trusted copy of the local storage directory (`agents/`, `memfs/`, `conversations/`), not a running agent or a memory-only export. Leave it unchanged during import. Use a new profile ID and an existing Stead root with a configured default profile.

```sh
./bin/stead agent import --source /path/to/snapshot --source-id agent-local-EXAMPLE --id harbor
# Read the preview, then repeat with --apply to publish a stopped profile.
```

The preview builds a disposable home. Import starts fresh Git history from the memory files on disk. It stages personal skills under `imported-skills/` without activating them. Visible top-level v2 session-entry transcripts become a dated, read-only archive. In Desktop and Web, expand **Imported history** in the sidebar or choose a message from search (⌘K on Mac) to jump to it. This also works for previously imported profiles. The agent can search the archive with `recall`. The importer keeps dialogue, available voice-note transcripts and channel replies, reduces tool activity to text, and omits raw results, reasoning, media and compaction summaries. Check `migration-report.md` for skips and warnings. Review the memory, staged files and any inactive `source-review.json` locally: text may contain sensitive data. No source connections, schedules or permissions are activated.

The new profile uses the default profile's model unless `--model PROVIDER/MODEL` is specified. A running host discovers it on its next start. After review, use `stead agent start harbor` and ask the agent to read `after-migration-cleanup`. There is no automatic cleanup or deadline.

**Shell environment.** Optional `shellEnv` in a profile's `config.json` (empty by default) maps environment variable names to default values added to that profile's Python kernels (so `os.environ`, `subprocess` and `os.system` inherit them) and to every managed shell (`bash()` / `shell.start`) across all conversations and subagents (for example `{"npm_config_offline": "true", "PIP_NO_INDEX": "1"}`). Explicit `env` passed to `shell.start` overrides `shellEnv`.

**Python kernels.** An agent keeps at most 24 kernels (`maxKernels` in `config.json`); when all places are taken, the least recently used idle one goes. The 8 most recently used idle kernels of its conversations, including those that jobs or Slack started, stay for 4 hours, other idle kernels and those of subagents for 30 minutes. What a kernel holds in memory stays with it: 30 to 150 MB is common, large data adds to that. On a small machine set `kernelIdleSeconds`, for example `1800`: it then applies to every kernel, without the 8 longer places. A conversation whose kernel was stopped continues with its saved plain data, standard-library imports and `pathlib` paths. The functions you or the agent defined, other modules and other objects are gone, and the agent is told which names came back.

**Skills and MCP.** Put skill folders in the home's `skills/` (or list more directories in `skillPaths`). Configure MCP servers in `mcp.json`; `stead mcp validate` checks it and `stead mcp login --server ID` handles OAuth.

**Video and audio in the Python REPL.** With `openai-codex/gpt-6.3-astra`, ask the agent to inspect a recording you select. `stead.video.view(path="/path/to/clip.mp4", upload=True, start=0, end=5, fps=1)` uploads the **whole file** to OpenAI using the Codex login, even for a short window. It requires access to the Video Understanding connector. The result includes a `source_ref`: use `stead.video.view(source_ref=ref, start=5, end=10)` in a later cell to inspect another interval without uploading again. The model receives sampled frames, not continuous video; inspect shorter intervals at higher frame rates for brief events. `stead.audio.attach(path="/path/to/clip.wav")` sends a 16-bit PCM WAV (mono or stereo, 8–96 kHz) directly to the model. Frames and audio are saved in conversation history and can appear in the local provider request dump. Neither operation is offline.

**Memory Insights.** Desktop and web show explicit agent reads in Memory → Insights. The agent can use `stead.memory.stats(offset=0, limit=100)` to page through the same file statistics. Successful `memory.read` calls (including subagents) count; searches, listings, human browsing and automatic prompt loading do not. Local SQLite stores daily counts and last-read times by profile and exact path, starting with the first launch that tracks reads. No earlier counts are inferred. The 7- and 30-day windows include today in UTC. The file list follows the selected Git revision; counts are live. Editing or recreating a path keeps its counts. A rename starts a new path. The activity chart includes reads of files that have since been removed.

**Storage.** `python3 scripts/stead-service footprint --root ~/.stead` prints a read-only JSON inventory. Use `--home PATH` for a single agent. CLI session directories are scoped to the target, but release bundles and backups are counted in the current user's standard locations. Sizes are logical file bytes, not recoverable space. The report checks configuration and service references, not private launcher contents or running processes. An empty `referenced_by` does not mean a bundle can be deleted.

## Slack

Stead connects to Slack in Socket Mode, one Slack app per agent. Under a host root:

1. `./bin/stead agent slack default manifest` prints the app manifest; create the app from it at api.slack.com and install it to your workspace.
2. `./bin/stead agent slack default set-tokens` reads the bot and app tokens and stores them in the macOS Keychain.
3. Set `ownerUserId` and `workspaceId` (your Slack user and team IDs) in the agent's `config.json`.
4. Run `./bin/stead host`.

The agent answers the owner's DMs and mentions, follows threads, and accepts `/stead help | status | stop | new | model | resident`. A single home without a host can run `stead slack` with `SLACK_BOT_TOKEN` and `SLACK_APP_TOKEN` in the environment. `scripts/stead-service` installs that as a launchd agent or, on Linux, a systemd user unit (`install --home … --binary …`, then `stead start`).

## Known limitations

- The background service for a single home (`scripts/stead-service --home`) runs the Slack transport (`stead slack`), so it needs a configured Slack app. For a host root (`--root`) it runs `stead host`, which does not.
- Slack tokens for non-default profiles of `stead host` are read from the macOS Keychain. On Linux only the default profile has Slack, with `SLACK_BOT_TOKEN` and `SLACK_APP_TOKEN` in its environment.
- The desktop app is built and tested on macOS only.

## Development

See [AGENTS.md](AGENTS.md) for the layout, the full test suite and the rules for contributions. Acceptance tests in `tests/acceptance/` run the real binary against a deterministic fake provider. Never point a development build at your real home: set `STEAD_HOME` and `STEAD_ROOT` to temporary directories first.

## License

Apache License 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE). Third-party components and their licenses are listed in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md); the license texts of the JavaScript bundled into the desktop and web frontend are in [desktop/frontend/dist/THIRD-PARTY-LICENSES.md](desktop/frontend/dist/THIRD-PARTY-LICENSES.md).
