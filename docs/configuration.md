# Configuration

## Agent home

`stead` acts on `$STEAD_HOME`, else on the current agent under the root (`$STEAD_ROOT`, else `~/.stead`), else `~/.stead/agents/default`. Most commands accept `--home PATH` or `--agent ID`. A home holds `config.json`, `memory/` (Git), the SQLite stores, `skills/` and an optional `mcp.json`.

## Providers and credentials

The model is `provider/model`; `stead model list` shows the catalog and `stead model set provider/model` changes the default.

| Provider | Credentials |
|---|---|
| `anthropic` | `ANTHROPIC_API_KEY` in the daemon's environment, or `stead auth login --provider anthropic` (Claude Pro/Max) |
| `openai-codex` | `stead auth login` (Codex device-code login) |
| `kimi-coding` | `KIMI_API_KEY` in the daemon's environment |
| `claude-cli` | the official `claude` CLI, installed and logged in (`claudeCommand` overrides its path: in `host.json` under `stead host`, in `config.json` for a standalone daemon) |
| `agy` | the Google Antigravity `agy` CLI, installed and logged in (`agyCommand` in `config.json` overrides its path; the service's PATH often lacks `~/.local/bin`) |

The background service on a Mac does not see the variables of your terminal, so an installed Stead needs one of the logins; the API keys are for `stead daemon` and for Linux, where the service reads `~/.stead/service/env`.

`stead auth status` shows what is configured. Logins are stored in the home's protected auth file; credentials are never passed to the Python kernel. See `provider/README.md` for details.

### A separate Claude account for one agent

By default `claude-cli` uses the same Claude configuration as the environment of the Stead process: `CLAUDE_CONFIG_DIR` if it is set there, else `~/.claude`. To give one agent another one, set `claudeConfigDir` in that agent's `config.json`, also under `stead host`, to an absolute path:

```json
"claudeConfigDir": "/absolute/path/to/claude-work"
```

Log in once with `CLAUDE_CONFIG_DIR=/absolute/path/to/claude-work claude auth login`, then restart the agent. `stead auth status --home /absolute/path/to/agent` checks the login for that agent. Use the directory containing the agent’s `config.json`, not the Claude configuration directory. Other agents, your terminal and the other providers do not change, and all agents still share one `claude` executable.

- Stead passes the directory to every `claude` process of the agent and never tries the default one instead. An empty, relative or `null` value stops only this agent from starting; remove the field to return to the default. How `claude` itself stores and separates logins is up to that CLI.
- `host.json` has no such field, and `stead agent create` does not copy it from another agent.
- After a change, conversations go on from Stead's own history in a new CLI session. A session made with another directory is not resumed, and its transcript stays in that directory, also when you delete the conversation later.
- Releases without this setting ignore it and use the default configuration. Before you go back to one, stop the agent or move it to another provider.

## Private memory backup (optional)

By default, memory commits stay local. To back up one agent, create a **dedicated, empty private repository on github.com** without a README. Use a separate repository for each agent. Both the CLI and the background service need `gh` on PATH and a stored GitHub CLI login with push access. On macOS, Stead also looks in `/opt/homebrew/bin` and `/usr/local/bin` after PATH. Stead checks repository access and visibility, not whether the repository is empty or shared with others. Do not put credentials in the repository name.

**Review the entire history first.** Enabling this sends all commits reachable from memory's `main`, including old versions, deleted files, author information and commit messages. Anyone with access to the repository can read them. It is not a backup of chats, credentials, the whole home or uncommitted files. The daemon checks the repository's name, numeric ID, private visibility and write access before each push. The check and the transfer are separate: do not change visibility or transfer the repository. Making it public later exposes previous backups too.

```sh
home="$HOME/.stead/agents/example"
stead memory remote status --home "$home"
# After reviewing the history, use the full local main SHA shown by status:
stead memory remote set --home "$home" --repo OWNER/NAME --confirm-history SHA
stead memory remote status --home "$home"
stead memory remote off --home "$home"
```

Use an explicit absolute home path. The daemon checks for configuration changes every 30 seconds. Local writes never wait for the network. The daemon checks for missed commits at startup and retries failures with increasing delays up to five minutes. It only pushes fast-forward updates to `main`; it never pulls, merges or forces an update. If histories diverge, inspect them manually. Status reports the last attempt, not a live check of GitHub. Turning backup off prevents new attempts; an attempt already underway can finish, and remote data is not deleted. A copy at a different path cannot start uploading with the copied configuration. A restore at the **same path**, even on another computer, can resume backups. Remove `memory-remote.json` from a restored home before starting it if that is not intended.

## Owner instructions

Each agent home has an optional **Instructions** text (up to 8,000 characters, edited in **Agent → Instructions** on desktop or the web gateway). When non-empty, Stead inserts it as `# Instructions from the owner` directly after the house prompt on every run of root conversations, subagents at any depth (including memory `"none"`, roles, `claude-cli`, and `agy`), and the Resident (before `# Resident prompt`). Background house tasks — the reflector, compaction summaries, Resident fold and merge authors, and voice calls — do not read it. Changes apply from the next run, and the agent has no command to read or edit this text; what it learns itself stays in Memory. If you roll back to an older release that predates this feature, it opens the home normally and ignores the text without saying so.

## Context size

Some models have a standard and a larger maximum context, for example 272k and 872k. Choose in the model picker under **Context** or with `stead model context MODEL standard|maximum`. The choice is for all conversations of the agent with this model, from their next run; `config.json` keeps it in `contextMax`. The provider publishes the maximum, and Stead asks for it with your ChatGPT sign-in; other providers have one size per model. When you go back to a smaller size, a conversation that no longer fits is compacted at its next run. A Resident still keeps to its own context budget; when its recent verbatim window does not fit the smaller size, it keeps at most half of the model's limit verbatim. A size of your own goes into `contextWindows` in `config.json` (`{"provider/model": tokens}`, read at start); it wins over the choice and Stead does not check it.

### Images in a Resident's requests

A Resident's context budget is a soft target for the whole request. Text is chosen first; older images and audio get what it leaves, but at least 1/32 of the budget, so a request can end slightly above the target. The images of your current message, any the model has not answered yet and, while it is in the recent verbatim window, those of the latest tool result are sent even above the budget, within the model's limit. Past that window an answered tool result folds with its exchange like other text. For the rest, a line in the request names the message and how to see it again: `recall.image` for an image, `video.view` with its `source_ref` for a video, `audio.attach` with the file's path for a WAV. History keeps every original.

## Environment overrides

For isolated test roots; neither reaches the Python kernel:

| Variable | Effect |
|---|---|
| `STEAD_AUTH_FILE` | Absolute path of the provider auth file used by `stead host`, `stead daemon`/`slack` and `stead auth login`/`status` instead of `<root or home>/auth/providers.json`. Several roots may name the same file: refreshes are serialized under `<file>.lock`. Do not copy or hard-link the file. The same 0700 directory / 0600 file ownership rules apply; a relative path is an error. |
| `STEAD_SLACK_API_URL` | Absolute `http(s)` base URL of the Slack Web API (default `https://slack.com/api/`) for `stead host` and `stead slack`, e.g. a local fake server. Socket Mode connects to the WebSocket URL that server returns from `apps.connections.open`. |

## Several agents

The installer sets up a host root. From source, create `~/.stead/host.json` with `python`, `node` and `repository` (the same values as in `config.json`). `python` and `node` are optional when the release named by `repository` has its own in `runtime/`; leave them out and an update moves them too. `stead host` takes these fields only from `host.json`. Then:

```sh
./bin/stead agent create Research --model openai-codex/gpt-6.3-astra
./bin/stead agent list
./bin/stead host                     # runs every agent under the root
```

Each agent lives in `~/.stead/agents/<id>/`. `stead agent switch ID` changes which agent plain `stead` commands address.

## Import a local-code snapshot

Use an offline, trusted copy of the local storage directory (`agents/`, `memfs/`, `conversations/`), not a running agent or a memory-only export. Leave it unchanged during import. Use a new profile ID and an existing Stead root with a configured default profile.

```sh
./bin/stead agent import --source /path/to/snapshot --source-id agent-local-EXAMPLE --id harbor
# Read the preview, then repeat with --apply to publish a stopped profile.
```

The preview builds a disposable home. Import starts fresh Git history from the memory files on disk. It stages personal skills under `imported-skills/` without activating them. Visible top-level v2 session-entry transcripts become a dated, read-only archive. In Desktop and Web, expand **Imported history** in the sidebar or choose a message from search (⌘K on Mac) to jump to it. This also works for previously imported profiles. The agent can search the archive with `recall`. The importer keeps dialogue, available voice-note transcripts and channel replies, reduces tool activity to text, and omits raw results, reasoning, media and compaction summaries. Check `migration-report.md` for skips and warnings. Review the memory, staged files and any inactive `source-review.json` locally: text may contain sensitive data. No source connections, schedules or permissions are activated.

The new profile uses the default profile's model unless `--model PROVIDER/MODEL` is specified. A running host discovers it on its next start. After review, use `stead agent start harbor` and ask the agent to read `after-migration-cleanup`. There is no automatic cleanup or deadline.

## Shell environment

Optional `shellEnv` in a profile's `config.json` (empty by default) maps environment variable names to default values added to that profile's Python kernels (so `os.environ`, `subprocess` and `os.system` inherit them) and to every managed shell (`bash()` / `shell.start`) across all conversations and subagents (for example `{"npm_config_offline": "true", "PIP_NO_INDEX": "1"}`). Explicit `env` passed to `shell.start` overrides `shellEnv`.

## Python kernels

An agent keeps at most 24 kernels (`maxKernels` in `config.json`); when all places are taken, the least recently used idle one goes. The 8 most recently used idle kernels of its conversations, including those that jobs or Slack started, stay for 4 hours, other idle kernels and those of subagents for 30 minutes. What a kernel holds in memory stays with it: 30 to 150 MB is common, large data adds to that. On a small machine set `kernelIdleSeconds`, for example `1800`: it then applies to every kernel, without the 8 longer places. A conversation whose kernel was stopped continues with its saved plain data, standard-library imports and `pathlib` paths. The functions you or the agent defined, other modules and other objects are gone, and the agent is told which names came back.

## Skills and MCP

Put skill folders in the home's `skills/` (or list more directories in `skillPaths`). Configure MCP servers in `mcp.json`; `stead mcp validate` checks it and `stead mcp login --server ID` handles OAuth. The MCP tab of the Agent window turns servers and tools on and off; it writes `disabled`, `enabledTools` and `disabledTools` there. `disabledTools` wins; with an `enabledTools` list, only the tools in it are on (`"*"` means all).

## Video and audio in the Python REPL

With `openai-codex/gpt-6.3-astra`, ask the agent to inspect a recording you select. `stead.video.view(path="/path/to/clip.mp4", upload=True, start=0, end=5, fps=1)` uploads the **whole file** to OpenAI using the Codex login, even for a short window. It requires access to the Video Understanding connector. The result includes a `source_ref`: use `stead.video.view(source_ref=ref, start=5, end=10)` in a later cell to inspect another interval without uploading again. The model receives sampled frames, not continuous video; inspect shorter intervals at higher frame rates for brief events. `stead.audio.attach(path="/path/to/clip.wav")` sends a 16-bit PCM WAV (mono or stereo, 8–96 kHz) directly to the model. Frames and audio are saved in conversation history and can appear in the local provider request dump. Neither operation is offline.

## Memory Insights

Desktop and web show explicit agent reads in Memory → Insights. The agent can use `stead.memory.stats(offset=0, limit=100)` to page through the same file statistics. Successful `memory.read` calls (including subagents) count; searches, listings, human browsing and automatic prompt loading do not. Local SQLite stores daily counts and last-read times by profile and exact path, starting with the first launch that tracks reads. No earlier counts are inferred. The 7- and 30-day windows include today in UTC. The file list follows the selected Git revision; counts are live. Editing or recreating a path keeps its counts. A rename starts a new path. The activity chart includes reads of files that have since been removed.

## Storage

`python3 scripts/stead-service footprint --root ~/.stead` prints a read-only JSON inventory. Use `--home PATH` for a single agent. CLI session directories are scoped to the target, but release bundles and backups are counted in the current user's standard locations. Sizes are logical file bytes, not recoverable space. The report checks configuration and service references, not private launcher contents or running processes. An empty `referenced_by` does not mean a bundle can be deleted.
