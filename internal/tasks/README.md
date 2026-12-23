# Durable tasks V1

`tasks` owns its own SQLite database: agent relationships, admissions, schedules,
occurrences, observation baselines, and delivery receipts. Conversation histories
remain in the injected engine. No provider, Slack, or Python implementation lives
here.

## API

- `Open(Config{Path, Engine, Workers, PollInterval, Deliver})`, `Start(ctx)`,
  `Stop(ctx)`, `Close()`. Open takes a nonblocking process lock for this database.
- `Spawn(ctx, parentID, name, prompt)` returns a pending normal engine conversation.
  A child name is unique under its parent. Work starts only on background workers.
- `Send(ctx, senderID, recipientID, dedupKey, text)` admits only direct parent/child
  messages. An identical key/payload returns the original admission; a different
  payload is an error. `Admission(ctx, id)` inspects its durable outcome.
- `Collect(ctx, parentID)` returns durable child status, latest result and error.
  `Cancel(ctx, parentID, childID)` cancels the direct child's entire descendant
  tree, its pending/active work, and schedules targeting those descendants.
- The initial child kickoff creates one transactional, deduplicated completion
  notification when completed, failed or interrupted. Agent messages and notices
  join the recipient's active run at a tool-safe boundary if the reply destination
  matches. Otherwise they start a separate turn. A
  child's later host-event work (for example `[bash-done]`) notifies the parent once as
  `Subagent "NAME" (id) update: ...`. A child's own jobs, heartbeats and watches never
  wake the parent; their results stay in the child conversation and occurrences.
  A failed notice adds `This child's provider failures in a row: N.` (failed engine/A2A
  runs with a `provider ...` error since the child's last completed run, within the last
  15 minutes). At N>=2, `Send` to that child is rejected until a run completes or
  the failures age out; a child sending upward gets a neutral "wait or ask the owner" error.
  A subagent's continuation of its own child's notice also reports upward once, so
  nested results reach the root; only the root conversation answers the transport.
  A parent's A2A message to its child notifies the parent once with the child's
  final (a steered message moves that duty to the absorbing run). Child→parent,
  sibling and root-peer messages never notify: the recipient must Send back, so
  there is no reply/echo loop.
- `HasUnsettledChildren(ctx, conversationID)` reports active descendant work or a
  finished child item whose parent notice is not yet admitted. `HasPendingInput(ctx,
  conversationID)` reports admitted, unanswered input for the conversation itself.
  Nested completion continuations have no transport destination; an internal
  parent conversation is never mistaken for a Slack route.
- `Schedule(ctx, JobSpec)` and `Jobs(ctx)` create/list definitions.
  `Occurrences(ctx, jobID)` lists execution and delivery status.
  `UpdateJob(ctx, jobID, fullSpec)` edits future occurrences, preserving a paused
  state, omitted conversation ID, and omitted destination. Admitted work keeps
  its original prompt/destination/observation snapshot.
- `PauseJob` prevents future admissions, not already admitted work. `ResumeJob`
  applies the missed-run policy. `CancelJob` permanently disables the schedule
  and cancels pending work, **not an active occurrence**. `CancelOccurrence`
  cancels only that occurrence. Active cancellation is briefly `cancelling`
  until its worker drains, then `cancelled`; it fences new same-conversation work.
- `LastError()` exposes the latest background persistence/delivery error.

`JobSpec` fields: `Name`, `Prompt`, `ConversationID`, `Destination`, `Timezone`,
`At`, `Interval`, `Kind`, `Cron`, `Watch`, `MissedPolicy`, `OverlapPolicy`,
`DSTPolicy`. All times are real absolute instants; `Timezone` is an IANA name.

Kinds:

| Kind | Required values | Behavior |
| --- | --- | --- |
| `once` | At, Prompt | One admitted execution; disables itself |
| `interval` | Interval, Prompt | Elapsed-duration recurrence |
| `cron` | five-field Cron, Prompt | Wall-clock recurrence in Timezone |
| `heartbeat` | Interval, Prompt, ConversationID | Durable existing-agent continuation |
| `watch` | Interval, Watch | State observation; no model execution |

An omitted Kind infers `once`/`interval`. Missing At on a recurring interval sets
its first run one interval ahead. Cron starts at its next matching instant when
At is omitted. A supplied At explicitly seeds the initial due instant.

## Scheduling policies

- Default `MissedPolicy=run_once` coalesces missed occurrences into one, never a
  burst after sleep/restart. `skip` drops occurrences more than MisfireGrace late.
- `OverlapPolicy=skip` is the supported policy. A pending/running/cancelling
  occurrence blocks another occurrence of that job. Other due occurrences become
  inspectable `skipped` records. Different jobs sharing a conversation serialize.
- `DSTPolicy=cron_standard`: nonexistent local clock times are skipped; a repeated
  local time can run twice, one per real instant. If the host missed both, normal
  missed-run coalescing applies. Intervals/heartbeats are elapsed time, not a local
  clock rule.
- Cron uses only the parser/Next function from `github.com/robfig/cron/v3 v3.0.1`.
  There is no second scheduling loop. Embedded timezone prefixes/descriptors are
  rejected: the expression is five fields and timezone is separate.
- There is no execution while the host is asleep/off.

## Watch contract

A watch periodically observes declared state and notifies only on a change.
The first successful observation quietly establishes a persisted baseline.
The first observation failure is visible; repeated identical errors are quiet;
recovery is a change. Checks run without a model. A successful change queues a
conversation turn, not an outgoing message. Exec can override the first/empty rules.

- `WatchSpec{Kind:"file", Target:"/absolute/path"}` observes existence, SHA-256 and
  byte length. Missing files are valid state; symlinks/nonregular files are rejected.
  A file is capped at **16 MiB** and is read with cancellation checks.
- `WatchSpec{Kind:"http", Target:"https://..."}` uses GET and observes HTTP status,
  SHA-256 and body length. All response statuses are observations, not transport
  errors. The body cap is **1 MiB**; the request timeout is **10 seconds**, including
  redirects. Standard net/http TLS/proxy/decompression/redirect behavior applies
  (10-request redirect limit). Embedded URL credentials are rejected. Raw bodies
  and headers are not persisted. No host allowlist/private-network block is
  claimed: this is an owner-trusted host.
- `WatchSpec{Kind:"exec", Target:"/absolute/path"}` runs a trusted executable
  directly, with no arguments, shell expansion or stdin. Use an executable bit
  and a shebang for scripts. The working directory is the executable's directory;
  the environment is the kernel worker allowlist, not the interactive shell.
  The path is checked on every tick (regular file, not a symlink). This is not a
  sandbox: the current file runs with the owner's permissions. Keep it in an
  owner-controlled directory. Use short, read-only checks, not background daemons.
  Nonzero exit, timeout (30 seconds), invalid UTF-8 or stdout over 64 KiB fail
  the check. Stderr is discarded. Exact stdout including whitespace is compared
  via a SHA-256 digest. Only wake inputs include the actual output,
  as JSON data (`{"stdout":"..."}`), retained in history. Never print secrets.
- `Config.Observe` can replace observation without introducing another scheduler.
  Return raw stdout for exec and canonical state otherwise (overall cap **1 MiB**). Built-in WatchSpec validation
  still applies. Observer functions must honor cancellation.

For example, with the owner's approval, check a queue every five minutes:

```python
stead.jobs.schedule(name="queue", kind="watch", interval_seconds=300,
    watch={"kind": "exec", "target": "/absolute/path/check-queue",
           "notify_initial": True, "notify_empty": False})
```

Print a stable task ID when ready and zero bytes otherwise. `notify_initial`
(default false) includes the first observation; `notify_empty` (default true)
can suppress an empty success even on the first check or recovery. Suppressed
results still update the baseline, so the same ID after an empty check wakes
again. A newline is not empty. This detects transitions, not every queued item:
recheck availability and claim the task atomically when woken.

## Durability and lifecycle

Defaults: **16 workers** plus **1 coordination worker**, **250 ms poll**, **1 minute
missed grace**; Workers is limited to 1..64, CoordinationWorkers to 1..16. A
coordination worker claims only parent notices, host-event work (`Enqueue`, for
example `[bash-done]`; not `session-create:` first prompts) for any conversation, and
work for conversations with pending/running children, so long child turns cannot
starve them. The lane prefers parent notices, then active-children work, then host events; poll/recurring interval minimum is 1 ms. Delivery retry delay is
1 second. These are implementation defaults, not always-on timing guarantees.
SQLite uses WAL, FULL synchronous mode, 5-second busy timeout, transactions, and a
single connection. DB/lock files use mode 0600; a new containing directory is 0700.

Optional `RecoverableEngine` adds `RespondInput(ctx, conversationID, inputKey,
text)` and `CompletedResponse(ctx, inputKey) (answer, completed, error)`. Every
engine admission uses **`task:<workID>`** as its stable correlation key. On startup,
prior running/interrupted work checks that engine receipt before recovery marks
anything unknown. A known committed final answer becomes completed work and durable
delivery/initial-child notification **without any model execution**. A lookup error
fails startup visibly so it cannot silently discard a committed answer. A lost live
return acknowledgement also checks the receipt. Unavailable live receipt lookups retain nonterminal `receipt_unknown` work for
startup reconciliation, blocking same-job/conversation work and suppressing premature
parent/delivery failures; they do not finalize a potentially committed answer as failed.

This is a recoverable bridge across separate engine/tasks databases, **not an atomic
cross-database transaction**. Unknown executions become visible `interrupted`
failures and are never replayed. The exception is engine and a2a work whose input
the engine provably never stored (`InputReceipts` answers `unknown`): it returns to
the queue with its priority, expiry and cancellation, once per work at startup.
A shutdown that cannot read the receipt leaves the work for the next start. An interrupted initial child can notify its parent.
Pending work survives restart. Cancelled/cancelling work never restores a committed
answer for delivery. Without RecoverableEngine, unknown work stays interrupted;
there is no claimed cross-database final-answer recovery.
Delivery is separately at-least-once: a crash during acknowledgement may redeliver
**the same delivery ID**, without rerunning the model. The injected destination
must deduplicate that ID. A successful callback records `delivered`, meaning the
destination accepted it, not that a human read it.

`Delivery` includes ID, JobID, ConversationID, Destination, Text, Error. Explicit
schedule destinations are immutable per occurrence. Parent-notification replies
snapshot the root destination at Spawn and inherit it through nested children.
Without `ResolveDestination`, root conversation IDs are destinations; ordinary
messages to internal subagents have no external destination. An injected resolver
can override root mapping. Empty/nondeliverable results stay internal.

Start owns a derived context and joins scheduler, delivery and worker goroutines.
Stop cancels active run contexts, preserves pending admissions and waits for drain;
a caller deadline returns visibly while shutdown continues. Close waits for drain
before closing SQLite/unlocking. Injected engine/observer/delivery callbacks must
honor cancellation. In particular, engine conversation-lock admission itself must
be context-aware if a foreign run can occupy the same conversation.

Tests use real SQLite plus fake engines, temporary files and local HTTP servers.
They cover bounded concurrency, cancellation fencing, restart at claim/delivery
crash boundaries, scoped A2A/dedup, completion arrivals, phase-preserving coalescing,
cron DST, pause/resume/edit/cancel distinctions, stable destinations/receipts, and
watch baseline/change/error behavior.
