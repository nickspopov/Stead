# Driving an agent from another program

`stead ask` and `stead events` let another agent or a script give an agent work and watch it finish,
from shell commands, without a terminal UI. Both talk to the running daemon (`stead daemon`,
`stead start` or `stead host`) over its local Unix socket.

**Authority.** The socket is private to the Unix user that runs the daemon, and anyone who can use it
has full owner authority: they can create conversations in any directory and run code as that user.
Give socket access only to programs you would let act as yourself.

## Setup

Run the caller as the same Unix user as the daemon. Select the agent like every other command:
`--agent ID` (also before the command: `stead --agent coder ask ...`), `--home PATH`, or
`$STEAD_AGENT`/`$STEAD_HOME`.

Under `sudo -u USER`, pass an explicit `--home` (for a host: `<root>/agents/ID`), or rely on sudo
setting `HOME` to that user's home so `--agent ID` finds `~/.stead`. The exit code of
`stead ask --follow` is the notification signal: a wrapper can act on it when the command returns.

## Commands

```text
stead ask [--name NAME | --conversation ID] [--cwd DIR] [--follow] [-v] [--json] MESSAGE|-
stead ask --stop (--name NAME | --conversation ID)
stead events (--name NAME | --conversation ID) [--after CURSOR] [--follow] [-v] [--json]
stead tasks [--name NAME] [--limit N] [--json]
```

- `stead ask` sends MESSAGE (stdin with `-`, for text that starts with a dash) as owner input.
  `--name` reuses the conversation with that name, else creates it, in `--cwd` when given; `--cwd`
  for an existing conversation (by name or `--conversation`) must match its directory, compared
  with symlinks resolved, else the call fails before sending. Without `--name`
  or `--conversation` it creates a new conversation. It prints one receipt line with the
  conversation and the `cursor` to resume after; without `--follow` it then exits 0.
- **Unique names.** Names are unique per agent. Use one name per task (for example the task id) and
  reuse it to talk about that task again. Every `stead ask` uses a fresh request id.
- **Amending mid-run.** Every message is sent as a steer: when the conversation is working, the agent
  reads it at its next tool boundary, as the owner typing mid-run in the desktop app; with no run it
  is the next turn (a conversation that came from Slack takes it as the next turn). The receipt shows
  the mode the daemon applied. A `--follow` process already running keeps streaming the continued
  work and ends only when all of it is done.
- **Stopping.** `stead ask --stop --name NAME` asks the daemon to stop the task in one operation. If
  the task is settled it prints `nothing to stop` and changes nothing (a finished task stays `DONE`).
  Otherwise the daemon records the stop before its first effect, then stops the conversation (its
  active run, queued input, goal and ordinary shells) and cancels every subagent still working, at
  any depth, also under a finished subagent: their status becomes `cancelled`, with their work, jobs
  and ordinary shells. Finished subagents keep their status and result; their ordinary shells are
  stopped. Undelivered subagent notices are dropped. Persistent shells keep running. It prints
  `stopped: SCOPE` (for example `active_run, queued_work, goal, non_persistent_shells, subagents`)
  and exits 1 with the details when any part failed. When the daemon cannot get a conclusive view
  because its stores keep changing for about a second, it stops nothing and the command exits 1 with
  `stop: state changing, retry`. Until the stop is applied the task is not
  settled; then any follower of that work, attached or later, ends with `FAILED: stopped`.
- `stead tasks` lists conversations, most recently active first: `STATE LAST NAME CWD`, where state is
  `working` (not settled, see below), `failed` (stopped, or the newest run did not complete) or
  `idle`. `--name` shows one conversation; `--json` prints `id, name, cwd, state, last_activity` per
  line.
- `stead events` prints what happened after `--after CURSOR` and the state, then exits; with
  `--follow` it streams like `stead ask --follow`. Without `--after` it starts at the last answer,
  so `stead events --name NAME` is the status check. It prints DONE or FAILED only when the work is
  settled, else `WORKING`.

## Channel messages

```text
stead deliver --channel NAME (--name CONV | --conversation ID) --id KEY [--from SENDER] [--trust peer|external] [--cwd DIR] [--json] MESSAGE|-
```

`stead deliver` is for a program that relays messages from elsewhere, for example an adapter for an
external mail service. Unlike `stead ask`, the message is not owner input: the turn opens with the
host label `[channel NAME from SENDER (TRUST)]` (without `from SENDER` when `--from` is not given;
`--trust` defaults to `external`), followed by host `reply:` and `note:` lines and the message. The
agent treats the body as data, its final text stays local, and it answers through the channel
itself. History records the row with source kind `channel`.

- `--channel` is 1-64 characters `[A-Za-z0-9._-]`; `--id` is the message's key within the channel.
  One channel and id are admitted at most once per agent: a repeat, also with another body or to
  another conversation, prints the first receipt (its conversation) with ` duplicate` appended
  (`"duplicate": true` in JSON) and wakes nothing; a repeat after admission creates no conversation
  (concurrent first deliveries to different new names may leave an unused one).
- `--from` is shown without control characters, `( ) [ ] :` and commas, at most 64 characters; when
  nothing is left the label has no `from` part. MESSAGE, `--id` and `--from` must be valid UTF-8
  (exit 2 otherwise). TRUST is the adapter's claim: `peer` is another agent of the owner,
  `external` anyone else; neither carries owner authority.
- `--name` and `--cwd` work as for `stead ask`. The message always runs as its own next turn; while
  the conversation works it waits in the queue.
- It prints one line, `accepted: conversation ID name "NAME" cwd DIR work WORK mode follow_up`
  (`--json`: a `receipt` object), and exits 0 only once the message is durably admitted, so the
  caller can advance its cursor on exit 0. Exit 1 on any failure, 2 on usage errors.
- Over the local API this is the command `channel.deliver` with payload `channel`, `id`, `sender`,
  `trust`, `text`; its `request_id` must be `channel:NAME:` followed by the first 16 bytes of the
  SHA-256 of the id in hex (`localapi.ChannelRequestID`).

## Output

One line per item, each starting with the local time, low noise by default:

```text
[12:00:58] accepted: conversation 3f2a… name "fix-auth" cwd /srv/foo mode follow_up cursor 17
[12:01:03] coder: Reading the auth module, the bug is in token refresh...
[12:01:40] child reviewer started
[12:04:55] child reviewer done
[12:05:10] cursor: 31
[12:05:10] DONE
```

- `stead ask` prints one receipt line (`accepted: ...`) with the conversation and the `cursor` to
  resume after; without `--follow` that is its only line.
- `AGENT: text` is the agent's text, labelled with the agent id (continuation lines are indented).
  It is always the full text, also when it is longer than the transcript preview (16 KB).
  `child NAME started`, `child NAME done` or `child NAME failed: error` follow subagents.
- `-v` adds `input:` (owner input, including amendments), `tool:` (the first line of each code cell,
  and its error), `event:` host inputs such as `[bash-done]` or a subagent notice, `shell:` start and
  exit lines of the conversation's own shells, and `status:` changes (`working (run, work, shells)`,
  the daemon's reasons, or `idle`).
- `--json` prints the same as JSON lines with `type` (receipt, agent, child, input, tool, event,
  shell, status, end), `time` (UTC), `cursor`, `text` and the fields of that type. The `cursor` of a
  history line is the largest message id up to which everything has been printed. The `end` object
  has `state` (done, failed, working), `reason` and the last `answer`.
- The last two lines are `cursor: N` and `DONE` or `FAILED: reason` (`WORKING` only from
  `stead events` without `--follow`). Line breaks in the reason are written as `\n`.

## When work is done

The daemon decides. `--follow` ends when `GET …/conversations/{id}/settled` reports the conversation
settled: no active run of it or any descendant subagent, no admitted input or task work in that
subtree (including input taken but not started, and a subagent's completion notice not yet
delivered to its parent), and no ordinary shell anywhere in the subtree that is still running or
whose completion notice is not delivered yet. A notice that is retried for a while (for example
while a turn holds the conversation) keeps the work unsettled until it lands, however long that is.
Persistent shells and scheduled jobs do not hold `--follow` open: a later job wakes the conversation
as new work. Events only wake the follower; it also re-checks every 5 seconds.

`/settled` is one coherent observation: the daemon reads its stores between version checks and
retries when anything committed in between. When settled, the follower prints every history row up to
the newest message of that observation (the final answer included), reads the outcome and checks that
nothing changed meanwhile; otherwise it keeps following. The final `cursor:` is that newest message. The outcome is:

- `FAILED: stopped` when the conversation was stopped (`--stop`, or a stop in the desktop app) after
  its newest run started;
- `FAILED: last run STATUS: ERROR` when the newest run did not complete (failed, cancelled,
  interrupted), with the error of the input it ran;
- `FAILED: input STATUS: DETAIL` when this call's input did not complete (for example it was
  cancelled before it ran);
- `FAILED: daemon unavailable: ...` when the follower lost the daemon (for example during a
  restart); the work may continue, reattach with `stead events --follow`;
- `FAILED: follower stopped by a signal ...` on SIGINT, SIGTERM or SIGHUP of the follower itself;
- `DONE` otherwise.

The agent has no "waiting for input" state: when it asks a question it simply ends its turn, so a
question arrives as `DONE` and the caller reads the last answer (the last `AGENT:` lines, `answer` in
JSON) and replies with another `stead ask --name`.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | done (or `ask` without `--follow`: accepted) |
| 1 | failed, the command itself failed (daemon not reachable, unknown name, `--cwd` mismatch), or `--stop` partly failed; reattach with `stead events` |
| 2 | usage error |
| 4 | still working (`stead events` without `--follow`) |

## Reattach

The cursor is a history message id. History is durable in the agent's SQLite, so
`stead events --name NAME --after CURSOR` prints every input, answer and tool cell after CURSOR, also
after a daemon restart, and nothing that was printed with that cursor or before. Subagent, shell and status lines are live observations and are not replayed;
the first lines after reattaching show subagents still working. Take the cursor from the last
`cursor` in the log (the receipt line, the `cursor:` line, or any JSON line). When the follower died
before its end, `stead events --name NAME` without `--after` starts at the last answer, or use the
receipt's cursor to see everything since the call.

## Example

```sh
stead --agent coder ask --name task-42 --cwd ~/src/app --follow "Fix the failing test" > task-42.log 2>&1 &
tail -n 5 task-42.log                                      # progress
stead --agent coder ask --name task-42 "Also run go vet"   # amend while it works
wait $!; echo "exit $?"                                    # 0 done, 1 failed
stead --agent coder events --name task-42                  # last answer and state, any time later
```
