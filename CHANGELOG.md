# Changelog

## v0.2.50-alpha

### Changes by default

- Stead switches `state.sqlite` to SQLite WAL mode on startup. Close external database connections before the first upgrade. Use SQLite backup rather than copying the main file alone: recent changes may still be in `state.sqlite-wal`.
- In ordinary desktop and web chats, the shared read marker now advances when the end of a reply is visible. Resident Chat is unchanged.

### Fixed

- A read transaction left open in Python no longer blocks messages and scheduled runs. Close readers promptly to avoid a growing WAL file. A write transaction can still block other writers.
- Reading older messages no longer clears unseen replies on other devices. A clipped preview or a reply behind a modal dialog does not count as a displayed answer.

## v0.2.49-alpha

### Changes by default

- Reading command output or its tail no longer suppresses `[bash-done]`. A terminal `await` or `poll` still prevents a duplicate notification.

### Fixed

- A command that finishes between the status and output reads of `await` now wakes the agent if `await` returned `running`.

## v0.2.48-alpha

### Changes by default

- Resident keeps the original images in history but sends only a recent selection to the model. Older images give way to a reference. Attachments from people have priority over older tool results. A fold can include images from people, not screenshots or video frames from tools. Existing folds are unchanged.
- The recent verbatim window now measures text. The context budget remains a target for the whole request. Older media may use up to 1/32 of the target beyond the space left by text, subject to the model limit. The first request after upgrading may omit many older screenshots at once.
- The request limit for decoded images and audio across history is now 12 MiB, up from 10 MiB. Individual file limits are unchanged.
- Relative paths in `edit`, `stead.files.read`, `write`, `edit`, `list`, `search`, `attach_image` and `stead.artifacts.publish` now refer to the Python working directory, including after `os.chdir`. Use an absolute path to address a file elsewhere.

### Added

- `stead.recall.image(message_id, index)` shows the model a stored image or video frame again. It uses the same access rules as `recall.read`, returns no image bytes to Python and does not upload the source video.

### Fixed

- Accumulated screenshots could make Resident fold unrelated text in a series of blocking model calls. If required media alone exceed the request limit, Stead reports the problem instead of folding text to free image bytes.
- Resident can recover from an oversized request by omitting older media or shortening the text. A smaller model window or an unexpectedly high usage report could previously cause repeated failures.
- When Claude rejects a sign-in renewal with HTTP 400 `invalid_grant`, Stead now asks you to sign in again instead of suggesting a network problem.
- The Python tool description distinguishes inspecting an image from showing it to the owner in Desktop.

## v0.2.46-alpha

### Changes by default

- None. No port is open for an iPhone until you pair one.

### Added

- Pair one iPhone that runs the Stead app with a host over the local network: `stead phone pair` shows a QR code in the terminal and asks you to approve the iPhone after comparing a code. It then reaches every agent of the host, asks for Face ID to connect, and stays paired after restarts. `stead phone status` shows it. `stead phone revoke` ends its access at once, also while the host is stopped. See [iPhone on the local network](docs/interfaces.md#iphone-on-the-local-network) for what it can do, the network and backups.
- The pairing is stored in `~/.stead.phone`, beside `~/.stead`, so that a restored backup never brings back a revoked iPhone.
- **Rollback:** older releases ignore the pairing and open no port. It works again after you return to this release. To end it while an older release runs, delete `~/.stead.phone`.

## v0.2.45-alpha

### Changes by default

- Agents can discover installed Antigravity models before using one. `models.list()` and a `models.search` with no local matches may now start the CLI and contact its service for the catalog. This does not send a prompt. Startup and searches with a local match stay local. Search for `agy` to include that provider when names overlap. If the installed CLI fails, a missed search reports the failure instead of returning an empty list. Listing still returns the other providers.
- Chat shows pending messages from the owner, not scheduled work or messages from agents. The full queue remains in Now. With an older host, messages queued from another device appear in Chat once they start.
- During recovery, Stead checks every page of outstanding steered inputs before starting workers. Startup can take longer with large queues.

### Fixed

- Corrected the documented `stead auth status --home` command for an agent.
- If a child receives a question mid-turn and saving the steering decision fails, Stead recovers the parent notification from the recorded turn without asking the model again. This does not resend notifications already settled by older versions.

## v0.2.44-alpha

### Changes by default

- Deleting a subagent still withdraws unread messages it sent. A recipient can now finish work it has already taken, including reporting the result to its own parent. The message and result can remain in the recipient's task history after the sender is deleted.
- Claude CLI sign-in advice now covers both default and separate logins. Session cleanup errors no longer print the directory.

### Added

- Set `claudeConfigDir` to an absolute path in an agent's `config.json` to select a separate Claude CLI login. Restart that agent after changing it. This does not change API logins. Changing directories starts a new CLI session with the existing Stead conversation history. The old CLI transcript stays in its original directory.
- **Rollback:** stop any agent using a separate login before going back to an older release. Older releases ignore this setting and use the default account.

### Fixed

- A waiting subagent whose sender was deleted can now wake when a command is lost on restart or a child is cancelled. This also covers earlier waits with a missing source record, without replaying the original message.
- Withdrawing the last queued message restores an idle recipient’s previous outcome. If its first turn was stopped before it ran or the outcome cannot be recovered, it shows as interrupted rather than pending.

## v0.2.43-alpha

### Changes by default

- On a phone, Back dismisses a job or heartbeat cancellation dialog, or a board's folder access dialog, without leaving the screen behind it. Back does not confirm an action or undo one already sent.

### Fixed

- A delayed reply to a board folder access request no longer dismisses a newer dialog.

### Documentation

- Clarified concurrent host calls, cancellation and payload limits in `python/PROTOCOL.md`. The protocol itself is unchanged.

## v0.2.42-alpha

### Changes by default

- No automatic uploads. Local memory Git commands now disable transport protocols, so a partial clone cannot fetch missing objects implicitly.

### Added

- Optional one-way memory backup to a private GitHub repository. `stead memory remote status`, `set` and `off` take an explicit `--home`. Setup requires confirmation of the full local main history, including deleted content. The daemon checks repository identity and privacy before each push, retries after outages and never force-pushes. See [configuration](docs/configuration.md#private-memory-backup-optional) for prerequisites and privacy limits.

## v0.2.41-alpha

### Changes by default

- None. The new Instructions field starts empty. If you roll back to an older release, it ignores any instructions you saved here without warning.

### Added

- **Agent → Instructions** on desktop and web lets you add up to 8,000 characters to an agent's system prompt. From the next run, its conversations, the Resident and all subagents read them, even subagents without memory. The Resident's own prompt follows them. The text is not added to prompts for reflection, summaries, folds or voice calls.
- If another window saved different text, compare it with your draft before deciding which to keep. Save before quitting or reloading the page: drafts live only in the open client.
- Local API: `GET` and `POST /v1/profiles/{profile}/instructions` (`owner.instructions`). Send `text` and the previously read `base` text; use `base: null` only to replace a damaged record.

## v0.2.40-alpha

### Changes by default

- None are intended. This release rearranges the engine: the run of a conversation is split into phases, and the rules of the Resident are in one place. Requests to the model, stored records and events are meant to stay as they were in v0.2.39, and no stored format changes, so you can go back to v0.2.39.

### Added

- `docs/clients.md`: how to build your own client on the local API, with Hearth as an example. The API can change in any release without notice.

### Internal

- The run loop is in `internal/engine/run.go`, `run_step.go`, `run_tools.go` and `resident_turn.go`. Recordings in `internal/engine/testdata` hold what a run sends, stores and reports in about 100 scenarios, and a table holds what each kind of conversation may do.

## v0.2.39-alpha

### Changes by default

- An empty `--conversation`, such as an unset shell variable, is an error in `stead ask`, `chat`, `events`, `deliver` and `context dump`, and so is an empty `--name` in `ask`, `events` and `deliver`. Until now `ask` and `chat` started a new conversation, and `context dump` named the newest request of any conversation.
- A message of yours that arrives on `claude-cli` while Python runs goes to the running CLI process beside the result; until now it started a new process and wrote the whole conversation to the prompt cache again. The CLI puts "The user sent a new message while you were working" above it. Because of that heading, host events and messages of other agents still start a new process, and so do a message that begins with `/` and one that arrives while the model is writing.
- An error of the claude CLI is now shown as a fixed text with its status and class; the CLI's own sentence is dropped.
- A board that is open in two places, such as the page and its own window or a phone and a Mac, follows the other copy: after two quiet seconds it starts again with the saved state, but not while you work in it. Until now the older copy could overwrite ticks made in the newer one. If you change both copies at almost the same time, the last change still wins.

### Added

- `claude-cli/fable`: Claude Fable through the claude CLI. The activity of a run names the real model behind an alias of the CLI, such as `claude-cli/opus→claude-opus-5-6`.
- The Board page has a list on the left instead of a row of tabs: search, pinned boards first, then the others by their last change, with a dot on what changed. A button hides the list. On a phone the list comes first, and Back returns to it. Pins are kept by the daemon and are the same on every device.
- In the web page a board opens in a window of its own (`?board=SCOPE&profile=ID`). Signing in leads back to the page that you asked for.
- In the macOS app, a button above a global board opens it in its own window, one window per board. Its pin keeps the window on top of the others, Cmd+W closes it. The board windows close when you quit Stead, close the main window or switch homes; an edit made in the last half second before that can be lost.
- Local API: `POST /v1/profiles/{profile}/boards/{scope}/pin` (capability `board.pin`), `updated_at` and `pinned` fields in the board list, and event `board.state` (`scope`) for board UI state updates.

### Fixed

- A conversation on `claude-cli` that fills the model's window is compacted once and goes on in the same step, like on the other providers. Until now the run failed.
- A short overload (429, 5xx) or a lost connection on `claude-cli` is repeated with the same waits as on the other providers, about eight minutes in all, if the model had not begun to answer. The CLI's process and its prompt cache stay. Until now the run failed at the first one.
- The usage limit of your Claude plan on `claude-cli` is shown as a limit, not as a general error, and is not retried. The error in the local diagnostics has the reset time.
- On a phone, Back closes the text viewer, the stop sheet and the sheet for queued input instead of leaving the conversation behind them.

## v0.2.38-alpha

### Changes by default

- A change of a server's tools, of `disabled` or of its name in `mcp.json`, by hand or with the new switches, no longer cuts off a call that is running there: it ends normally. Calls that have not begun are refused while their tool or server is off. A server that is turned off closes after its call. A change of the connection itself, such as its URL or command, still ends a stdio server when Stead next reads the file; a call that waits is refused instead of going to the new one.
- A tool whose name contains a value from the server's credential is not listed.
- `GET mcp/connections` of the local API says what is known and no longer contacts every server in turn, so a server may be `pending` there until its tools are read. `mcp.list_connections` of the agent verifies as before.
- Stop and `kill()` of a shell also end the processes that the shell started in other process groups, on macOS and Linux: SIGTERM first, SIGKILL after the same grace. Until now, a command under `timeout` inside a compound command went on running, and the shell could stay listed as running until that command ended. This holds also after the shell itself has ended, while a command that it left behind still holds its output: until now nothing could stop such a shell, and a stop of the host waited for it. A process that has detached itself, with a new session and a parent that had ended before the stop, survives; when the processes cannot be listed, only the shell's own group is ended, as before. A shell that ends by itself leaves the same processes as before, and Stop still leaves persistent shells alone.
- `agents.list`, `agents.family` and `shell.list` are bounded: they return everything still at work, children with queued work or a completion notice still to come, and the 100 other entries that ended last. A finished child with a queued job shows as `pending` there. A child's result and a command over 300 characters are cut there, with a note that names the call that returns the whole text (`agents.collect` with `targets`, `agents.observe` or `shell.poll`).

### Added

- The MCP tab of the Agent window turns servers, groups of tools and single tools on and off, for all conversations of the agent from their next call. A group is the part of a tool name before its first dot; one that is partly on goes off first. The tab marks tools that read and tools that change something, as far as the server says so, and has a search for long lists. One server that does not answer no longer holds the tab; it can still be turned off. If the answer to a change is lost, the tab says that the outcome is not known and can repeat the same request, which does not apply twice.
- Once you have chosen about a tool or a group of a server, a tool that appears there later is off and marked as new; turning a whole server off and on is not such a choice. The choices are in the lists `enabledTools` and `disabledTools` of `mcp.json`, which earlier releases read the same way. Unknown fields, the order of keys, the file mode and a symlink stay; the indentation becomes two spaces.
- Known limits: the current choice decides, so a call that waited while its tool was off and is on again runs, and a server turned off and on again during a call is not restarted. An edit of `mcp.json` by hand in the instant of a switch can be lost. The switches guide the agent and are no security barrier: it can edit files that you can edit.
- Local API (capability `mcp.switch`): `POST mcp/switch` names one tool, one group or the server and the `revision` that the client has read; with another one nothing changes and the answer is `conflict`. `GET mcp/connections/{id}/tools` lists the tools that are off too, with `on`, `new`, `group` and `effect`, without their schemas.

### Fixed

- In a conversation with many children or commands these lists failed with "host result is invalid JSON or exceeds size bound", so an agent could no longer see its running children. `agents.collect` without `targets` still returns every full result; when they do not fit it says to name targets. Any other result that is too large now names the method and the size.

## v0.2.37-alpha

### Changes by default

- A conversation on `claude-cli` shows a Tools chip beside its model, in the desktop app and on the web page: the claude CLI's own tools that it may use. Its list is empty until you choose one, so nothing changes in what runs. Conversations on other providers show nothing.
- Another Claude Code session on the same machine could send a message into a conversation on `claude-cli`. The model read it and could follow it in its answer, but the history did not show it, and a request that it caused while the conversation waited was not counted. Such messages are now refused. This applies only to the claude processes that Stead starts, not to your own Claude settings.
- Stop, a new message, the idle limit or a stop of the host while Python ran in a conversation on `claude-cli` made the claude CLI ask the model once more, uncounted, before it exited. Stead now ends such a process at once. After a crash of the daemon the CLI can go on asking the model until the model stops calling tools; nothing it asks for runs; Stead does not count it; earlier releases do the same.
- A conversation whose goal cannot be read, for example after a rollback to an earlier release, no longer makes the whole list of conversations fail. The list marks that goal as unavailable (`goal_unavailable` in the local API) and the reason is logged once, not with every read of the list.
- Memory commits made while the Resident is idle reach it as one `[host memory-update]` message with the net change of each file, just before the next input, not as one message per commit. A change that was undone in between is not mentioned.
- A memory-update message names every kind of writer of a path, not only the newest, and gives the time of its last edit with the time zone. Commits by reflection carry a `Stead-Writer: reflection` trailer, so they are still named after the reflector is deleted.

### Added

- Conversations on `claude-cli` can use native tools of the claude CLI beside `python_repl`, such as `Artifact` (Claude artifacts and Claude Design), `WebSearch` or a connector of the owner's claude.ai account. Each conversation has its own list, empty by default; a subagent gets one with `native_tools` in `agents.spawn` and inherits none. A change applies from the next run. On another provider the list has no effect and stays for the way back.
- The Tools menu turns these tools on and off, for a conversation, for a subagent on `claude-cli` while it works or later, and on the start screen before the first message, whose run then already has them. The CLI's own tools come within about a second; the connectors of your Claude account take several, and one that waits for a sign-in says so. A change names one tool, so it keeps what another device has changed meanwhile. While a conversation is on another provider its choice is kept and hidden. If the answer to a change is lost, the menu says that the outcome is not known and can repeat the same request, which does not apply twice.
- A named tool may read and change without asking, except that it cannot delete an artifact. Tools that are known to work outside their call, because they start agents or wake the model later (`Task`, `Agent`, `Workflow`, `SendMessage`, `SendToProject`, `RemoteTrigger`, `Monitor`, `ScheduleWakeup`, `CronCreate`) are refused, and `Bash` has no background mode, because the CLI would then ask the model outside every budget. A native call ends the step like a `python_repl` call, so budgets, step limits and new messages apply before the calls of a response run. If a version of the claude CLI goes on without waiting for Stead, the step fails; conversations without native tools are not affected. Tokens that a tool such as `WebSearch` uses inside its own call are not counted. Stop also ends the commands that a running call started, on macOS and Linux; when their processes cannot be listed, the history says that the work may still be running. A command that has fully detached itself is not found. After a crash of the daemon a call that was already allowed runs to its end. The history shows each call as requested (it has not run), allowed (without a result its outcome is unknown) and finished or failed; a native call in one response with `python_repl` does not run, and the model is told so.
- Local API (capability `native_tools.set`): the command `native_tools.set`, which turns one tool on or off, `native_tools` on conversations, and two reads that make no model request: `GET native-tools` lists the tools of the claude CLI, and `GET native-tools/connectors`, which takes several seconds, the connectors of the owner's account and whether they need a sign-in. `conversation.create` takes `native_tools` too: the list is stored together with the conversation, or neither is.

### Fixed

- The desktop app, the web page and the TUI say that such a goal is unavailable, not that there is none. A goal that was shown stays, marked as last read, with an edit in progress; until it can be read again, an unfinished one can only be cleared; `/goal` with a new text is refused and stays in the input. The history of such a conversation still cannot be loaded, and its turns can fail, until a release that can read the goal runs again or the goal is cleared.
- A cancelled subagent could stay out of the finished ones in Now until something else happened: its run stops a moment after the cancel, and nothing told the clients that its end could be read. The host now says so.

## v0.2.36-alpha

### Changes by default

- Input that a worker had taken from the queue, but the host had not yet stored in the history when it stopped or crashed, goes back to its place in the queue and runs after the next start. This holds for messages, scheduled runs and notices; an overdue Resident heartbeat is still skipped. After a crash it happens once per input. Input that is already in the history is still never repeated.
- Retry of a refused message repeats the same request, so it can never arrive twice; until now it was a new one. A message that a Resident refused before it was switched off and on again is still sent as a new one, after the host has confirmed that it did not arrive.
- A refused goal with files stays in the conversation as "Not sent" instead of going back to the message field, where a reload would lose the files.
- After a rollback to an earlier release its page shows only the newest unconfirmed message of a conversation; older ones are lost when it writes there. Close pages of an earlier release that are still open: they can overwrite unconfirmed messages.

### Fixed

- A message sent just before the host stopped or crashed could be lost: it was marked as interrupted and never appeared in the conversation.
- A message without a known outcome ("Not confirmed") was forgotten when you sent another one: it lost Check status and Send again, and after a reload of the page its text was gone. Every sent message now stays, with its text, quote and files, until it is in the history, its work is settled, or you dismiss or edit it.
- A refused message ("Not sent") disappeared with a reload of the page. It now stays with its reason, Retry and Edit.
- Check status or Send again could delete a draft with the same words.
- Typing in one window no longer overwrites the unconfirmed messages of another window on the same conversation. The draft is still the one written last.

## v0.2.35-alpha

### Changes by default

- A message that starts with `/goal` sets a goal, in the desktop app, on the web page, in the TUI and in `stead ask`. Until now it was sent as ordinary text. The text of the goal can have many lines, also when pasted.
- While a conversation has a goal, a line above the composer shows it, also for a goal that the agent set on your word. Goals reached before this release are not shown.
- Clearing a goal while the model works no longer fails the running turn.
- The limit of 1000 conversations per agent counts only conversations that exist, no longer deleted ones. As before, subagents and conversations started from Slack do not count.
- When the catalog of conversations is full, the entries deleted longest ago leave it. They still answer as deleted, and `sessions.get` finds them, but `sessions.list` with `include_deleted` no longer shows them. An earlier release opens the catalog after a rollback, but does not know these entries as deleted; input for one of them fails there because the conversation is missing.

### Added

- Goals, on the desktop and on the web page: `/goal` and what must be true sets one, in a conversation and as the first message on the start screen. The agent starts at once and keeps working until it marks the goal as reached. The line shows the text, time and turns, and why a goal is paused or waits (for you, or for a schedule that wakes the conversation), with Pause and Resume. A press on it opens the whole text with Edit, Pause or Resume, and Clear; an edit keeps time, turns and tokens, and a turn that has not seen the new text cannot mark the goal as reached. `/goal` alone opens the same card, `/goal pause`, `/goal resume` and `/goal clear` act on the goal. A goal that is not reached is replaced only after a question. A reached goal stays until you close it.
- The goal exists from the moment its message is in the history. A message that is cancelled in the queue sets none.
- Time runs from setting the goal until it is reached, without its pauses. Turns are the turns that worked on it. For a goal set by an earlier release both are unknown and left out.
- `stead ask "/goal ..."` sets a goal; with `--name` or `--conversation`, `/goal`, `/goal pause`, `/goal resume` and `/goal clear` show it or act on it. The same words work in the TUI. The plain console chat refuses `/goal` with words instead of sending it as text.
- Local API (capability `goal`): `input.submit` takes `goal`, new commands `goal.edit`, `goal.pause`, `goal.resume`, `goal.clear` and `goal.close`, and `goal` on conversations. After a rollback to an earlier release goals stay; a goal message still in the queue then arrives as an ordinary message.

### Changed

- In Python cells, `stead.memory.write(path, content)`, `memory.append(path, text)`, `memory.edit(path, old_str, new_str)` and `jobs.cancel(job_id)` also take these arguments without names, like `memory.read(path)`. The error for arguments that need a name now lists the names.

### Fixed

- An agent that had created 1000 conversations in its lifetime could create no more, even after deleting some: "catalog entry limit reached".

## v0.2.34-alpha

### Changes by default

- The limit for starting a subagent (`maxAgents`, 1000 by default) counts only subagents that are working or waiting for their commands or children, no longer every subagent ever started.

### Fixed

- A refused subagent start, for example at the depth or count limit, left an empty conversation in the list of conversations.
- A reflection subagent whose record could not be written, or was lost in a crash right after its start, ran as an ordinary subagent: its memory changes were not limited and its report woke the conversation. It is now recorded before it starts.
- Deleting a subagent with an active goal while a finished reflection was being cleaned up could block both for good, and then no conversation of the agent could finish a turn.
- An agent that had started 1000 subagents in its lifetime, reflections included, could start no more: "maximum agent count reached".

## v0.2.33-alpha

### Changes by default

- With a ChatGPT sign-in, each agent asks the ChatGPT service for its model list at start and once a day. This is no model request, and a failure changes no run.
- The model picker says whom a setting is for: the effort is for this conversation, or for the new one on the start screen. The picker is wider, so that six effort levels fit; on a phone they no longer need scrolling.
- The selected segment of a switch, for example in Memory and in the picker, is easier to see in the dark theme.
- Local API: `GET /v1/models` has the standard context sizes, no longer those of the default agent.

### Added

- Model picker: a model with more than one context size has a **Context** row under **Effort**, on the desktop and on the web page. It offers the standard size and the provider's maximum, 272k and 872k for GPT-6.3 Astra. The choice is for all conversations of the agent with this model, from their next run, without a restart. Nothing changes until you choose: the default stays the standard size. While the chosen size reaches a higher API price, a line under it says so; its tooltip or a press shows the factors.
- The maximum comes from the provider, not from a list in Stead: with a ChatGPT sign-in, each agent asks the service for its model list at start, once a day, and when the picker opens and the last answer is older than an hour. This is no model request, and a run never waits for it. A chosen maximum follows the provider when it changes; an answer without a usable size changes nothing.
- `stead model context MODEL [standard|maximum]` shows or changes the same choice for a running agent.
- `contextWindows` in `config.json` works as before and is shown in the picker as it is. Choosing a size in the picker replaces it.
- Local API: `GET` and `POST /v1/profiles/{profile}/models/context`, with the sizes of one agent.

### Fixed

- On the start screen the model picker could reach below the window and hide its settings.
- The model picker, the agent's list of models and `stead model list` showed the default agent's context sizes for every agent of a host.
- A Resident whose recent verbatim window (`tailTokens`) does not fit the model failed every run with "no smaller layout fits the protected windows", for example after a change to a model with a smaller context. When nothing else fits, the recent window now takes at most half of the model's limit. A Resident whose context fits is not changed, and the settings stay as they are.

## v0.2.32-alpha

### Changes by default

- The app opens on a composer instead of a **New conversation** button. Write the first message and send it: that creates the conversation and names it after the message, no longer after an adjective and an animal. The working directory and the model are small choices below the text. A new agent offers three first messages; a click puts one into the field and does not send it. An agent with conversations offers the last three you used instead. Pasted, dropped and attached files wait there too and go with the message. An unsent text stays with its directory and model, also after a reload; the files have to be attached again then.
- ⌘N, the pencil and `/new` open this screen with the working directory of the conversation you came from; Esc in the empty field goes back. The form with a name and a directory is behind **Set a name first**, a second ⌘N and `/new NAME`.
- When the agent's model has no sign-in, the desktop app shows **Connect a model** with Claude and ChatGPT. After the sign-in the agent gets a model of that provider if its own cannot be used. A model that works is not changed.
- Under a run that failed for its sign-in, the desktop app has a button to sign in again. Stead never sends the failed message again by itself.
- The form for a new Resident shows the name and the model, with the agent's default model chosen when a Resident can use it. Everything else is under **More**, with the same defaults.
- The web page, also on a phone, has the new first screen but cannot start a sign-in; it still shows the command.

### Added

- Settings in the desktop app: **Model accounts** shows which sign-ins are stored, and signs in again, for example with another account. Replacing a stored sign-in asks first. All agents of a Mac share the sign-ins.
- Local API: `/v1/signin` starts, shows and cancels the host's subscription login, one at a time, on the owner's Unix socket only; the web gateway answers 403. `provider/login.mjs --events` is the login behind it. It opens the browser itself: neither the address nor the credential reaches the host, the app, a log or the event history.
- Local API: `details.reason` is `sign_in` when a command is refused because the model's provider has no usable sign-in.

### Fixed

- A new conversation opens at once. On an agent with many conversations or much activity, the form often said "Created ..., but the list could not be refreshed. Retry to open it." after it had created the conversation. The new Resident had the same fault.
- The list of conversations no longer waits for a quiet moment: an event during a read delays only the row it concerns, not the whole list.
- A notification no longer says that its conversation is gone when the list could not be read; it offers to try again.

## v0.2.31-alpha

### Changes by default

- A failed run now says why when Stead knows it, under **Run failed** and in its details: a missing, expired or revoked sign-in with the command to sign in again, a usage or rate limit, a refusal, an error of the model provider, or a Python process that did not start. Before, an expired login and most other failures only said "The run ended with an error." Slack and subagent reports name the two new classes `model/sign-in` and `model/limit` instead of `model/provider`. Runs that failed before the update keep their old class.
- Creating a conversation or choosing a model without a sign-in to Claude or ChatGPT shows one sentence with the command, without the internal error prefixes.
- The composer has the focus after you create a conversation, except on a phone.
- The installer no longer calls Stead "ready" when you are not signed in: it says that one step is left and ends with the commands, also with `--no-login` and when the new model could not be selected. After a sign-in it names the first step. After an update it says "installed". It also shows how to stop Stead.

### Added

- Local API: `failure` and `failed_model` in the run summaries of a transcript and in `run.finished`, for failed runs.
- README: first steps, what the agent may do on your Mac, how to pause Stead, and that the macOS service does not see API keys from your terminal.

### Fixed

- New conversation: after a refused attempt, changing the name or directory and trying again failed with "request_id already used for a different command" until the sheet was reopened. An edited form is now a new request; an unchanged one is still the same, so it cannot create twice.
- Esc did not close a sheet after its focused button had been disabled, for example after a refused creation.
- New conversation: the directory field fills its row, the rows no longer touch, and an empty directory reads "Your home folder" instead of "Agent default".
- The run details counted failed model calls and failed host steps as failed tool calls.
- The agent tile kept an old number of subagents after a failed read or for a stopped agent.
- `stead tui` could not attach to an agent of an installed Stead and told you to start a second daemon. It now connects to the host and shows the selected agent.
- Choosing a ChatGPT model before the first login said that the login storage has wrong permissions. It now asks for the sign-in.
- `stead ask`, `stead tui` and the other commands that need a running Stead say that it is not running and how to start it, instead of naming a missing socket file. `stead chat` says that Stead already runs instead of "agent home already has an owner".
- The web sign-in page and `stead web token create` say where to run the command and where to paste the token.

## v0.2.30-alpha

### Changes by default

- `memory.write` can now be refused, with nothing written. It replaces a whole file, so until now two conversations that worked on the same file at once could silently undo each other's change. A write is accepted when the path was never used or the file still holds the text this conversation last got from `memory.read` or committed itself. If another conversation changed or deleted the file since, the error names the commit; the agent reads the file again in its next step and redoes the change. An existing file the conversation has not read is refused too, root files included, and so is every existing or deleted file until it is read again after the host restarts. `memory.delete` is unchanged.
- `memory.write` refuses a new path that names an existing file on disk, such as `Notes.md` beside `notes.md` on a Mac. Before, both were committed over one disk file and every later memory change failed.
- The system prompt says when to use the new methods, and that a kernel restart also keeps paths and most standard-library imports. Every conversation therefore writes its prompt cache anew once after the update.
- The background reflector is told about the new methods.
- If a Resident changes a file that another conversation changed moments before, its memory update now says so and shows the difference, instead of only "changed by you".

### Added

- `memory.edit(path=..., old_str=..., new_str=...)` replaces one exact, unique piece of text, and `memory.append(path=..., text=...)` adds lines at the end or creates the file. Both apply to the file as it is at that moment, so changes others made elsewhere in it stay, and neither needs a `memory.read` first, except an append that would bring back a deleted file. The limits, the protection of `AGREEMENT.md` and the commit record are those of `memory.write`.
- `memory.write`, `memory.edit` and `memory.append` return the size of the file in `characters`, and the error for a file that is too long says how long it would be.

## v0.2.29-alpha

### Changes by default

- A conversation whose own run has ended but whose subagents or shells still run is now shown as active in the list, as it already was in Now: its dot has the halo and it moves to Active; pinned conversations, the Resident and those in Background keep their place. The agent tile and the number beside Now count it too. An unread reply or a failure still comes first.

## v0.2.28-alpha

### Changes by default

- The installer creates a new agent with `anthropic/claude-opus-5-6` instead of `anthropic/claude-opus-5-5`. Existing agents keep their model.
- Images in the context of `anthropic/claude-opus-5-6` are estimated by their size, like those of 5.5, not at a flat 4096 tokens each.
- A Resident is now asked, when it writes folds and merges, to keep every qualifier, condition and hedge in quoted decisions and permissions, to mark its own paraphrase, to say what a reply answered, not to judge by later knowledge, and to use the language you speak with it. Existing folds stay as they are.
- What you have read is now shared by all your devices. The host keeps it for each agent: read a conversation on the phone and its mark clears on the Mac at once, or when the Mac reconnects. What marks a conversation is the same as before: a local reply or an unseen failed run or job, the Resident only for its replies in Chat and for failures, nothing in Background; a due reminder stays until you answer it.
- Pinned conversations are shared the same way, in pin order. After the update each device hands over the pins it kept, once: they are merged, and a device that comes late does not bring back what you unpinned meanwhile. Pinning now needs a connection.
- A conversation counts as read only while its page is visible and, with a mouse and keyboard, focused. A window left open behind others, or a page covered by the side panel, no longer reads for you.
- At the first start of this version everything that exists counts as read, on every device. "Finished while away" is gone: the host knows whether a run answered, so a run without an answer marks nothing.
- With notifications on, the desktop app waits 1.5 seconds before it posts a banner for a reply or a failed run, and posts none if you have seen it on another device by then.
- The dot of a conversation no longer shows how the last run ended or depends on the day. Running: accent with a halo. Needs you: accent. An unseen failure: red. Everything else: neutral.
- `state.sqlite` gains five columns in `conversations` and `tasks.sqlite` one in `work` when the agent starts. An older version ignores them. An older desktop app or open web page keeps its own read marks and pins until it is updated; a newer desktop app shows neither for an older host and keeps its old pins. If you go back to an older version after a device handed over its pins, that device shows none until you update again; then the pins of the host return, and what you pinned or unpinned here before counts over later changes in the older version. Answers in ordinary conversations and failed jobs from the time on the older version count as read after that.
- The 8 most recently used idle Python kernels of an agent's conversations now stay for 4 hours instead of 30 minutes, so a conversation you come back to after a break still has its functions and objects. Other idle kernels, and those of subagents, still stop after 30 minutes, and the limit of 24 kernels is unchanged. Idle kernels therefore hold their memory longer, commonly 30 to 150 MB each. An explicit `kernelIdleSeconds` in `config.json` still applies to every kernel; on a small machine, `1800` brings back the old behaviour.
- A Python kernel that was stopped comes back with most of its standard-library imports (`import json`, `from pathlib import Path`; not, for example, `from random import choice`) and `pathlib` paths, besides plain data. Functions defined in the kernel, third-party modules and other objects are still lost and named as before. The restore notice lists the new names separately and says that `os.chdir`, `os.environ` and changes inside modules were reset. After going back to an older version, conversations continue with their plain data; imports and paths are lost there, and the notice does not name them one by one.
- Boards keep the folder access you allowed so far, for text files only. A board that then tries to open a picture or video shows a request for the same folder above itself; after "Don't allow" only the agent can ask again.

### Added

- A board can show the pictures, videos and sound of its folder, and store a pasted picture there, if you allow it: `board.request_files(..., media=True)`, then `SteadBoard.files.readMedia(path)` and `createPicture(path, blob)`. A board with access to text files has to ask again, and the dialog says what is new. A video can have 500 MiB; it is in memory while the board shows it. Boards may now load `blob:` addresses in `<img>`, `<video>` and `<audio>`; they still have no network. An older version ignores the media part of an access and treats it as one for text files.

### Fixed

- One named board whose file access row does not parse no longer empties the whole board list. That board is left out, and reading it reports why.
- The one-line install command finds the latest release. It compared the repository name in GitHub's links with the wrong letter case and reported "no published release".

## v0.2.27-alpha

### Changes by default

- A host whose web address is busy or does not exist yet now runs without the web gateway instead of exiting. `stead status` and the log name the address, and the host tries it again every 15 seconds.
- `python` and `node` in `host.json` and `config.json` are optional. Unset means the interpreters inside the release that `repository` names (`runtime/python`, `runtime/node`), so an update cannot leave a stale path. Explicit paths work as before.
- Commands that run on an agent under a host root while the host is stopped (`stead chat`, `stead model`, `stead skills install`) take `python`, `node`, `repository` and the CLI paths from `host.json`, like the host itself, not from the agent's `config.json`. `stead init` under a host root no longer writes these fields.
- `stead chat` on an agent under a host root uses the root's provider logins, where `stead auth login` saves them, not a separate file in the agent home.
- `stead web token` for an agent under a host root uses the root's tokens, the only ones the host accepts. Without `--root` it used to write a token file in the agent home that nothing read.
- `stead-service switch --root` without `--launcher` rewrites the launchd job to run through `~/.local/share/stead/current`. If the job runs a launcher script, `switch` now asks for `--launcher` before it stops anything. A stopped host can be switched too.
- `stead-service switch` changes the configuration last. If it dies before that, repeat the same command; if `repository` already names the new release, start the service. The receipt field `install_skipped` is now `job`.
- `stead desktop` no longer mistakes another user's open Stead window for yours.
- Agents can set reminders for the owner that wake no model: `reminders.create(text, at)`, `reminders.list()`, `reminders.done(reminder_id)` and `reminders.cancel(reminder_id)`, in root conversations. When a reminder is due, its conversation goes to **Needs you** with the text, also when it is pinned, running or in Background; the Resident keeps its row at the top and shows the text there. In the conversation, each due reminder is a card among the messages at the time it was shown, with three actions. **Kick off** sends "Let's do this: …" as your message, which closes the reminder; one showing sends one message, however often or wherever you click, and a message that is refused or stopped before it reaches the conversation brings the card back. **Mark as done** closes it. **Snooze** brings it back in 1 hour, tomorrow at 9:00 or at a custom time. Opening the conversation or writing a message closes nothing by itself. A small button by the composer leads to cards that are off screen.
- No run starts when a reminder is due; only Kick off starts one. Your next message tells the model which reminders were shown, and it closes one that you clearly took up or dismissed in words. A reminder that came due while the host was off or the machine slept is shown once on return. With desktop notifications on, a banner follows your preview setting, and an open reminder is announced again after the app restarts. Desktop and web show the same state; Slack does not show reminders. Reminders of a stopped agent wait until it runs again.
- `jobs.schedule` still runs a model turn at each occurrence. Its description now says so and points to `reminders.create` for a note to the owner, and the house prompt names `stead.reminders` in one clause, so existing conversations rewrite their prompt cache once.
- `sessions.delete` refuses a conversation with open reminders and lists them. The root that created the conversation may cancel them first.
- `state.sqlite` gains a `reminders` table when the agent starts. An older version ignores it, but cannot delete a conversation that has reminders in it.
- None for boards: a board has no access to files until you allow a request. An older version ignores allowed folders and does not end the access when it clears a board; revoke it before going back.

### Added

- `install.sh` installs and updates Stead on Apple silicon Macs with one command, from a published or a local archive, without Homebrew, Go, npm or uv. An existing agent root is only changed through `stead-service switch`, with its backup and automatic return.
- `scripts/build-release` builds the self-contained archive with its own Node and Python, pinned in `scripts/runtimes.json`. Without these two a release is 66 MB instead of 185: only the files a running Stead reads, only the npm packages the provider bridge imports, and programs without debug symbols. Stack traces stay readable.
- `stead host start|stop|restart|uninstall` control the background service of a root. `uninstall` removes only the service.
- `stead auth status --json`.
- A board can work with the text files of one folder. The agent asks with `stead.board.request_files(folder, mode, reason)`; you see the exact folder and access above the board and allow, refuse or later revoke it. Board code then uses `SteadBoard.files` to list, read, search, write, create, rename and remove files by relative path, with a version check against overwriting someone else's change. Hidden files, symlinks, your home directory itself and Stead's own data stay out of reach. See "Files in a board" in the README for what the access means.

## v0.2.26-alpha

### Changes by default

- A structured refusal now stops the model step with `provider_refusal` and marks the run `model/refusal`. Local diagnostics show a known category when available. Stead does not retry the refusal or switch models. The input stays in history. If a provider or CLI declines only in words, Stead keeps that text as an ordinary reply.

## v0.2.25-alpha

### Changes by default

- `memory.search` takes several words at once and returns matching lines instead of whole files. Whitespace separates terms, `"double quotes"` keep a phrase as one term, and each term is a case-insensitive substring of the path or text, so a word stem finds its other forms. A file matches if any term does; files that match more distinct terms come first. A query of several words used to match only as one literal phrase: put it in double quotes for that.
- The result of `memory.search` is still a list, `[]` for no matches, but its shape changed. Each file has `Path`, the `Terms` that matched and up to 5 matching `Lines` (`Line` number and `Text`, clipped to about 240 characters around a match), with `MoreLines` counting the matching lines left out. `Text` and `Next` are gone, and so is the `next` argument. Open a file with `memory.read(path)` for its text. A search returns at most 50 files; `MoreFiles` on the last one counts the rest, so use more specific terms instead of paging.
- Memory search in the desktop and web palette uses the same matching. A broad query now shows the best files, up to 50, instead of an error, and a file matched only by its path shows no text beside it.

## v0.2.24-alpha

### Changes by default

- The result of awaiting a `bash` handle can also be read as `r["output"]`, like the dicts that `stead.call` returns, and awaited again to keep waiting on the same command. Both used to end the cell with a TypeError after the command had already run.

### Fixed

- `board.read` returns the data and time of the last `board.publish`, which the owner already saw on the board. It used to return the data of the last `board.write`.

## v0.2.23-alpha

### Changes by default

- The deferred memory listing in the system prompt now shows the whole tree: every directory at any depth, with its files and their descriptions under it. Before, a group of more than 10 files showed only a file count. Prompts grow for agents with many nested notes, by up to about 10,000 tokens, and existing conversations rewrite their prompt cache once. Outside Resident conversations, the hard input limit counts one token per byte, so a full listing takes up to 30,000 tokens of it. If a model with a small context window then reports that root memory and system text cannot fit, use a larger window or keep fewer nested notes.
- A file without a frontmatter `description:` is now described by its first heading or prose line, as in `memory.list`. A directory is described by its `MEMORY.md`: frontmatter description, else first prose line, else heading.
- The listing has its own budget of 10,000 estimated tokens. Over it, the directories whose files take the most space fold first to one line with a file count. The 64,000-character limit on core memory now covers root files only. When names alone exceed the budget, the first folds go by name length, so the number of files read stays bounded. Folded directories no longer show a date range.
- `memory.list` and the memory views describe a directory by the first prose line of its `MEMORY.md` before its heading. Derived descriptions skip fenced code blocks and wrapped list lines, and read frontmatter with CRLF line endings.
- An agent has 16 general task workers by default, instead of 4, besides the existing coordination worker. Each running queued turn, including a subagent's, takes one worker; the rest wait. The default limit of live Python kernels rises from 16 to 24, so that a full pool leaves room for direct turns; an idle kernel still closes after 30 minutes. `stead agent create` and the desktop no longer write `taskWorkers` into a new agent's `config.json`; a value already there, including the 4 written by earlier versions, still applies until you change or remove it and restart that agent.

## v0.2.22-alpha

### Changes by default

- Resident cache maintenance now supports `anthropic/claude-opus-5-6` alongside `anthropic/claude-opus-5-5` (exact allowlist, no other models). If a Resident on `claude-opus-5-6` already has long cache retention, a stored Anthropic subscription login, and an owner-granted daily allowance, cache maintenance becomes available; defaults, grants, and other models are unchanged.

## v0.2.21-alpha

### Changes by default

- None. Existing defaults, prewarm behavior (Anthropic Opus 5.5 only), and user settings are unchanged.

### Added

- Opt-in `anthropic/claude-opus-5-6` (`Claude Opus 5.6`) in the provider adapter catalog with 1M context window, 128K max output, adaptive thinking (`low` through `max`), and mid-conversation controls, automatically yielding to the native provider catalog when a future dependency update includes it.

### Tests

- The prewarm bridge test waits for each response instead of assuming it arrives within 50 ms.

## v0.2.20-alpha

### Changes by default

- Board links now open outside the board. On macOS, confirm the destination to open it in your default browser. On the web, choose Open in the link bar to open a new tab, or copy or dismiss the link.

### Fixed

- Clicking a link or pressing Enter no longer navigates the board frame away from its content. Only absolute HTTP and HTTPS links without embedded credentials are supported. The board sandbox and content security policy are unchanged.

## v0.2.19-alpha

### Changes by default

- Existing conversations keep their notification settings. The conversation store adds two nullable timestamps for Background mode and its attention cutoff. No background job is required.

### Added

- Background conversations (`background: true`): opt-in per-conversation mode via `sessions.create(background=true)` or the Desktop/Web conversation menu (`Move to Background` / `Move out of Background`). Background conversations remain searchable, openable and writable with unchanged scheduling and delivery, while suppressing native notifications and `Needs you` attention (including on failures) across sidebar, command palette, Now and cross-agent badges.
- Desktop and Web sidebar `Background` section immediately before `Earlier`: collapsed by default with remembered expansion, hidden when empty, showing only a muted active count (`N active`) when active runs exist, and aging idle conversations into `Earlier` after a rolling 24 hours from the later of moving to Background or last activity while retaining `background: true`.

## v0.2.18-alpha

### Changes by default

- Resident fold and merge prompts now tell the author "If a memory change mattered, mention what changed and when." instead of restricting `[host memory-update]` mentions to changed paths only.
- Cumulative and zero-net reset `[host memory-update]` headers now state at the start that the message is a restatement of current memory state rather than a new edit, and that its timestamp is the restatement time rather than the edit time.

### Fixed

- Resident fold transitions (ordinary and overflow) that hide a live `[host memory-update]` message now append the cumulative restatement and rebuild the step's layout before calling the model, keeping the pinned snapshot intact and failing closed with a budget error if the restatement cannot fit. Reverts back to the pinned snapshot also emit a superseding reset message so an earlier visible update cannot remain unopposed.

## v0.2.17-alpha

### Changes by default

- A watch interrupted by a crash or forced stop no longer posts an "execution interrupted" notice to its destination after restart, matching a graceful shutdown. The run stays marked interrupted and the watch observes again at its next interval.
- `shellEnv` is empty by default, so shells and kernels see no new variables.
- Live voice calls and previews now use `gpt-live-1.2` instead of `gpt-live-1.1`.

### Added

- Per-profile `shellEnv` in `config.json`: adds default environment variables to the profile's Python kernels (so `os.environ`, `subprocess` and `os.system` inherit them) and to every managed shell (`bash()` / `shell.start`); explicit caller `env` overrides `shellEnv`.

### Fixed

- The task store opens SQLite with its busy timeout and synchronous mode in the connection string, so they hold on every connection, and a home path containing `?` opens the intended file.

## v0.2.16-alpha

### Changes by default

- The Resident's system prompt pins committed memory and session notes. A memory or notes commit by any writer no longer rewrites the prompt: it reaches the Resident as a `[host memory-update]` message appended to its history, so the cached prefix stays valid. The message is written when the commit lands if the Resident is idle, otherwise at its next step; it starts no run. Off writes nothing.
- The pinned snapshot moves only when the prefix is rebuilt anyway: a new epoch, another base prompt, model or thinking level, a new binary, or a cache older than its retention (5 minutes short, 60 long) with no prewarm hit since. The first message after such a rebase names what changed.
- Prewarm is armed after every completed Resident turn, including turns that wrote memory, and a later commit no longer cancels it.
- Memory commits made through Stead carry a `Stead-Conversation: <id>` trailer.

### Added

- A memory-update message names each changed path with its writer as a class (you, another conversation, a subagent, reflection, an unknown writer). Changes by others carry their diff or new text; your own are named by path. When a fold covers such a message, the next one restates every change since the snapshot. One message is at most 12,000 characters; what does not fit is named with a pointer to read it.

## v0.2.15-alpha

### Changes by default

- None.

### Fixed

- Mermaid diagrams render in the macOS app. The sandboxed diagram page now allows the app's own scheme for its scripts, which WebKit did not match to 'self'. A diagram first drawn in a hidden card now renders at its real size once shown.

## v0.2.14-alpha

### Changes by default

- Notifications remain off until enabled. On macOS 12 or later, Desktop offers **Show previews** checked before first enable. If notifications were already on, previews stay off until you select them in Settings.
- Desktop and web refresh the conversation lists of other running agents on connection and on relevant changes. The attention indicator counts only conversations you can open. It does not poll or read their transcripts.

### Added

- A line below the agent tile shows other agents with conversations that need attention. Select a name to switch agents, or expand the count to see what happened and jump directly to a chat. Expanding the list does not mark anything as read.
- With previews on, macOS receives the agent and conversation names plus up to 180 characters of the specific reply. Failed runs show the conversation name without error details. macOS can keep previews in Notification Center and show them on the lock screen. With previews off, Desktop does not request the text and keeps banners generic.

### Fixed

- Hidden subagents and conversations no longer listed cannot keep the attention dot lit. Opening the conversation clears the failure signal without hiding the failure in the transcript. Watching a run start does not mark its outcome as seen.
- Tool output and child results are not new replies. A run that ended while the app was closed can show as finished without claiming it replied.

## v0.2.13-alpha

### Changes by default

- Desktop notifications are off by default. The live `run.finished` event can now include a local reply or failure hint. No new service runs in the background.

### Added

- On macOS, enable Notifications in Desktop Settings for local replies and failed runs across agents while Stead is open. Banners show the agent name, not message text, and stay quiet while you are reading the latest messages in that chat. Clicking a recent notification opens the chat in the same running app and attached home. Slack-only replies, reactions and silent background runs do not notify.

## v0.2.12-alpha

### Changes by default

- None. The fix is confined to the terminal client.

### Fixed

- The terminal client no longer crashes when a history update confirms one of several pending messages. It matches submissions by request or work ID, so identical text from another message cannot clear a pending entry.

## v0.2.11-alpha

### Changes by default

- Desktop and web use larger chat text, more space between controls and a visible search shortcut. A labeled Board button highlights a board already present in the conversation.
- Desktop and web have a new conversation outline, a redesigned model picker, a photo viewer with pan, zoom and paging, and more detailed Context and Conversation panels. The Now page groups live work and offers a route back to conversations with new activity.
- Resident settings group controls by task and keep save actions visible.
- Reply is also available on visible agent text in writable ordinary conversations. The host passes a linked excerpt to the model. The link does not change delivery: local replies stay local. Desktop and web clients use the new submit argument together with the matching host.
- The Memory reader can show earlier revisions of a file and compare them, including text since removed. The read-only history and version endpoints use the selected profile's memory repository.

## v0.2.10-alpha

### Changes by default

- The local provider bridge accepts requests up to 64 MiB instead of 16 MiB. Response, attachment and model token limits are unchanged.

### Fixed

- Large histories with images or provider metadata could fail before reaching the model with a misleading response correlation error. Stead now checks the encoded request size before sending it. An oversized chat request triggers the existing one-time compaction retry. If the retry is still too large, the error reports the request size and limit.

## v0.2.9-alpha

### Changes by default

- Resident context views now show the provider's input count for the last accepted step when available. They label estimates separately. The percentage still uses the model's input limit.
- Small edits to Resident memory or session notes no longer discard the previous measurement of unchanged history. They still invalidate the prompt cache prefix. The next request reserves space for the edit until a new count arrives. Existing conversations keep their layout policy. Ordinary conversations are unchanged.

## v0.2.8-alpha

### Changes by default

- Each streaming model request through the Node bridge now gets its own first-output timer. After 60 seconds without progress, Desktop and web show a delay. After five minutes Stead ends that request without retrying it. Reasoning, tool calls and text count as progress. Time in the queue, tool execution, ongoing generation and CLI providers are not subject to this limit. Run details explain a first-output timeout.
- `files.send` on a local run returns a `stored` receipt with the path of the local copy. It does not deliver a chat attachment. Use `artifacts.publish` on the original supported image or video for a preview. Slack still returns `queued for delivery`, not a delivery confirmation.
- MCP connection checks use tool discovery rather than a separate ping. Successful discovery and tool responses refresh verification. A tool refusal is distinct from a lost connection.
- `memory.read`, `memory.list` and `memory.search` see writes and deletes committed by the same model step, even in one Python cell. Other writers remain outside the step’s pinned view. History and statistics still use the base revision.
- `memory.search` still matches a single case-insensitive substring in the path or text. It returns `[]` for no matches and pages of complete files for broad queries. When the last match includes `Next`, pass it as `next` with the same query. Restart the search if the memory view changes.

## v0.2.7-alpha

### Changes by default

Resident conversations now choose which parts of history to show verbatim and which to show as earlier memories. This changes the provider request, not the archive. An existing folded layout is reconsidered on the first full turn and can rewrite the prompt cache. Further changes are possible as history grows. An older segment spanning the protected opening remains verbatim. Back up before upgrading: older versions cannot consume a mixed layout. Ordinary conversations are unchanged.

### Resident context

- Resident planning estimates individual images and video frames from their fitted pixel dimensions on GPT-6.3 Astra and Claude Opus 5.5. This is a planning estimate, not a billing rate. Other models retain the fixed allowance. The decoded media limit remains 10 MiB. Fold calls sample across each video's timeline, share slots with ordinary photos and identify omitted frames by original message, index and time. No video is fetched again.

- New Residents start with a budget of up to 300,000 tokens fitted to the chosen model, a recent window of 40%, a 3,000-token text segment, a 2,000-token fold target and six folds per merge. Existing settings are not converted. Set `foldTargetTokens` to 0 to use `foldTokens` as a hard UTF-8 byte limit. Edit the byte limit separately while the target is off. Clients sending complete settings must include the target.
- Preparation uses the conversation model, its system context, committed memory, notes, opening and up to 40,000 estimated tokens of earlier context. It has no tools. The first merge revisits original messages; higher merges revisit the sources of their children. Up to ten images can accompany a request, subject to byte and context limits; audio is described by metadata only. This extra context can increase provider usage.
- Media no longer closes text segments. Background preparation holds back the newest complete segment. The opening gets its own record when a new tree first needs a fold, but stays verbatim. Under hard pressure shorter segments are possible.

- Raw exchanges and selected folds appear in chronological order. The opening, recent exchanges and the latest request stay verbatim. Each fold identifies its model, dates and source messages. Showing a past permission again does not renew it.
- The selector weighs detail, age, cache reuse and the cost of changing an accepted layout. Preparing a summary or merging several does not by itself change what the agent sees. Discarded steps do not advance the layout.
- Resident inspection shows raw ranges and selected folds separately. In `context.inspect`, `historyIDs` may have gaps and `summaryThrough` is the latest selected fold endpoint, not a claim about every older message.

## v0.2.6-alpha

### Changes by default

In the Resident's Chat, the quote above a reply is now a button that opens the quoted message directly in Chat. Chat pages accept `around=<key>` and `after=<cursor>` and carry `has_newer`, `next_after` and, on replies, `quote`. Owner input accepts `reply_to` (`f:<message id>` or `a:<action seq>`) in a Resident conversation only. `resident.reply` accepts `artifacts`, and the Resident gains a read-only `resident.action(id)`.

### Resident Chat: replies and video

- Clicking the quote on a reply opens the original message in Chat, even when it is far older than the loaded pages. Only a window around that message is loaded, not the whole history. The message is highlighted. Back, or Escape, returns one step at a time and finally to where you were reading. Activity and its position are not touched. A message that is not part of Chat says so instead of jumping.
- Reply on an agent message puts a quote above the composer, which you can cancel. The quote is kept with the draft and sent with Send, Steer or Queue, with or without attachments, and is kept on retry. Your message then shows the quote. A reply to a message the agent sent to Slack is a local message and is marked as not sent to Slack.
- The agent learns which of its messages you replied to from a host note that stays visible after older history is summarized. The note names a message ID or, for an explicit reply, its action ID, and is never shown as your words. `resident.action(id)` returns the full text of the agent's explicit replies.
- When the agent passes a published video or image in `resident.reply(text, artifacts=[id])`, it plays inside that message in Chat. Only media published in the same conversation is accepted, and up to four items. Other publications stay in Activity. Removed media shows as unavailable. A reply to Slack with media is refused before anything is sent, so Slack messages remain text only. Voice context is unchanged.

## v0.2.5-alpha

### Changes by default

`resident.react` now stores and sends a standard emoji character as its Slack name (👍 becomes `+1`) and accepts `:name:`; an unknown character is refused before anything is queued, with a hint. Emoji names, custom ones in any script, are kept as given; a skin tone is accepted only on emoji that take one. Resident Chat items carry `attachments` (inputs and published finals) and reactions carry `emoji`, the character to show.

### Resident Chat: attachments and reactions

- Images and files sent from the desktop or Slack now show in the Resident's Chat at their message, as in Activity, including messages without a caption and older messages that stored their files. The agent's published replies show their images too.
- Chat shows only what the sender wrote: no lines the host appends for attachments (with their staged paths), no Slack location header or thread history, and no host notes on Slack peer messages. Text whose Slack envelope cannot be read is not shown.
- Reactions show as chips on the message they answer instead of a separate row; a Slack reaction shows its delivery state until it is delivered. A reaction to a message not yet loaded stays a short row until Load earlier brings the message.
- A reaction queued for Slack as a character before this version is sent by its name; reactions Slack already rejected are not sent again.
- Voice context is unchanged: reactions, attachment details and Slack messages stay out of it.
- The emoji table comes from emojibase-data 16.0.3 and emoji-data (both MIT); see `internal/emoji/LICENSE-DATA`.

### Smaller release backups

- `stead-service switch --root` accepts `--backup-exclude NAME` (repeatable) to leave a directory of the host root, such as a folder of your own reports, out of the pre-switch backup. Without it the backup still copies the whole root except `backups/`.
- NAME must be a directory listed directly in the root under exactly that name (not a path, a symlink or another case); `agents`, `archive`, `auth`, `backups`, `service` and `skills` are refused in any case. Directories of the same name deeper in the root, including inside agent homes, are still copied. If NAME is replaced by a file or symlink before the copy, it is copied.
- `--dry-run` shows the names, and the receipt lists what was actually left out in `backup_excluded`. Existing backups are not touched.

## v0.2.4-alpha

### Changes by default

The conversation list now starts with the agent's Resident, shown under the agent's name, followed by pinned conversations; the other groups follow as before. After a restart the desktop opens each agent's last conversation instead of the empty start page, unless that conversation needs you. The remembered agent is now stored per agent home; the first start after the update opens on the host's default agent.

### Everyday navigation (desktop)

- New shortcuts: ⌃⇧Tab returns to the previous agent, ⌥⌘1…⌥⌘9 open an agent by its place in the agent list, ⌘0 opens the agent's existing Resident (it never creates one), ⇧⌘P pins or unpins the open conversation and ⇧⌘A switches the Resident between Chat and Activity. ⌃Tab, ⌥⌘↑/↓ and the other shortcuts are unchanged; ⌥⌘↑/↓ follow the new list order.
- The agent menu, conversation menus and ⌘K show these shortcuts; ⌘K lists the new commands.
- Pinned conversations keep their order regardless of activity. Pins are stored on this machine, per agent home and profile, and are not shared with other browsers or the web page.
- Switching agents returns to that agent's last conversation with its draft and scroll position.
- While a voice call is live, the agent shortcuts do not switch agents; switching from the agent menu ends the call.
- The Resident's Chat / Activity switch stays visible while scrolling, and each view keeps its own scroll position and the chosen view while you visit other conversations.
- Find, search and voice-history jumps into the Resident open Activity at the message and leave Chat's position as it was.
- Shortcuts no longer act behind the open command palette (except ⌘K, which closes it).
- The window keeps working when local storage is full or unavailable; positions, pins and drafts then last until it closes.
- On the web page, ⌘0 opens the Resident instead of resetting the browser zoom; on a phone the page still opens on the conversation list.

## v0.2.3-alpha

### Changes by default

Ordinary voice calls are unchanged. Clients must send `settings.voiceInstructions` with every Resident settings write; existing Resident settings read it as empty. Voice input submitted to the Resident must carry the epoch of its call.

### Resident voice

- Live voice is now available in the Resident conversation on desktop and web while it is On. A call belongs to the epoch it started in: Stop, Off or a new epoch refuses its requests and transcript, cancels a session request still in flight, and the client closes the call, as it does when it loses its connection to Stead. Stead cannot end a WebRTC session that is already connected, and text already sent to OpenAI cannot be recalled.
- A call starts with the recent visible local Chat as conversation history (`session.input`): your local and voice messages, selected replies and explicit local messages, up to 128 messages and 16,000 bytes. Activity, unsent drafts, reactions, Slack, channel and agent messages are never sent.
- Spoken requests reach the Resident as your direct messages. The voice speaks only local replies addressed to them, including Manual replies sent later during the call. Reactions and no reply are noted quietly.
- New optional **Voice instructions** setting (up to 8,192 bytes), editable by the owner and by the Resident through `resident.settings`. It applies from the next call. The Resident settings preview shows the exact call instructions and the starting history as of now.

## v0.2.2-alpha

### Changes by default

Resident tail and segment sizes now use estimated tokens rather than serialized bytes. Existing settings keep their numbers, so more recent history generally stays verbatim and background folds are usually prepared later. Existing folds and original messages are preserved. The maximum length of a fold is still measured in UTF-8 bytes.

### Fixed

- Provider metadata no longer crowds conversation text out of the Resident tail or causes tiny segments to be summarized separately.

## v0.2.1-alpha

### Changes by default

During a Resident turn, Enter now sends text as **Steer**. If the current turn cannot take it, the message runs next. Use **Queue** to request a separate turn. Attachments stay queued, and local messages cannot steer a Slack turn.

### Fixed

- The desktop and web clients now preserve the selected delivery mode when submitting Resident messages.

## v0.2.0-alpha

### Changes by default

No Resident is created on upgrade. Existing conversations, Slack routing and reflection settings stay in place. Stead updates its SQLite schemas on first open, including a one-time scan for unfinished tools. Subsequent turns read the active context rather than replaying the full archive.

### Resident (opt-in)

- Choose **Resident…** in the agent menu to create or reopen one long-running conversation per profile. It shares the agent’s memory and has its own model, prompt and optional instructions. Creating it starts no model turn. Background summaries can use provider quota once there is history to fold.
- Chat shows communication. Activity keeps the full history, including unsent text. Turn off automatic replies to publish only explicit actions. The Resident board shows activity, context and usage on demand.
- Route owner Slack DMs and mentions separately, or address an enabled Resident once with `stead resident message "…"` or `resident message …` under the configured Slack slash command in a DM.
- Heartbeats require separate scheduling. Turning the Resident off keeps history readable, stops new work and clears its Slack routing. Turning it back on does not restore routes or replay missed heartbeats.
- Automatic reflection skips the Resident. Optionally guard the profile’s `AGREEMENT.md` so only the active Resident can edit it through memory tools. This does not restrict direct filesystem or Git access.
- Resident supports Anthropic and OpenAI Codex models. Live voice is unavailable.
- Optional cache maintenance for Anthropic Opus 5.5 with long retention and a stored subscription login reuses a recent request without generating a reply. It can consume quota and is off by default. Only the owner can grant a daily allowance. Codex uses normal prompt caching without background requests.

### Recall

- Search by source or message range, page through matches and opt into Unicode case folding. Browse summaries by source period and level, then read the original messages by ID.

## v0.1.37-alpha

### Changes by default

Background reflection no longer wakes the parent conversation or delays its goals. When a review needs multiple slices, the reflector continues automatically up to the original history boundary. The default trigger remains 25 completed turns. No configuration or database migration is required.

### Fixed

- Keep reflection completion notices out of the parent conversation. Other subagent notifications are unchanged.
- Preserve failure status and retry backoff when a background review cannot finish.
