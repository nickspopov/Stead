package engine

func init() {
	registerCapabilities(
		Capability{"capabilities.describe", "Inspect one host capability's description and exact argument names before calling it.", map[string]string{"method": "exact capability name required"}},
		Capability{"capabilities.search", "Search registered host capabilities by name or description; empty query lists all metadata.", map[string]string{"query": "optional case-insensitive search text"}},
		Capability{"files.send", "Queue a local file for delivery through the current conversation's configured transport; unavailable without a file delivery adapter or conversation route. Slack requires a staged regular file <=32MiB inside runtime.info's advertised artifactDirectory. Keep the file bytes unchanged until delivery; queued is not delivered.", map[string]string{"path": "local file path required; for Slack, stage inside runtime.info artifactDirectory before calling", "message": "optional delivery caption"}},
		Capability{"runtime.info", "Inspect authoritative current model, host, working directory, loaded project instruction files, Python executable and optional transport-configured absolute artifactDirectory for file staging; execution uses owner permissions, not a sandbox.", map[string]string{}},
		Capability{"cache.retention", "Show this conversation's effective prompt-cache retention (conversation setting, else spawn argument, role or parent at spawn, else home default (long)); with retention, set this conversation's setting from its next run, like a model switch; the reported effective value is what the next run uses. long caches 1 h on Anthropic at a higher write price.", map[string]string{"retention": "optional none, short or long; empty string clears the conversation setting"}},
		Capability{"models.list", "List supported provider/model metadata for agent selection; entries do not prove configured credentials or account entitlement.", map[string]string{}},
		Capability{"memory.read", "Read a committed agent memory file at the current request's memory revision when available.", map[string]string{"path": "memory-relative Markdown path required"}},
		Capability{"memory.list", "Browse one committed memory directory at the current request's pinned memory revision; returns its MEMORY.md index and up to 50 direct children with descriptions and commit recency.", map[string]string{"dir": "optional memory-relative directory; omit or use empty string for root; a trailing slash is ignored"}},
		Capability{"memory.write", "Write a Markdown memory file and commit it; returns {revision, path} of the commit.", map[string]string{"path": "memory-relative Markdown path required", "content": "complete file content", "message": "optional Git commit message"}},
		Capability{"memory.search", "Search committed agent memory at the current request's memory revision when available.", map[string]string{"query": "search text required"}},
		Capability{"memory.log", "List commits (hash, ISO time, message clipped to 500 bytes) touching a memory path, newest first, at the current request's pinned memory revision; read-only.", map[string]string{"path": "optional memory-relative file or directory; empty for all", "limit": "optional 1..50, default 20"}},
		Capability{"memory.delete", "Delete a memory file and commit the deletion.", map[string]string{"path": "memory-relative Markdown path required", "message": "optional Git commit message"}},
		Capability{"recall", "Search SQLite conversation history (literal, ASCII case-insensitive, newest first, unranked) across conversations; returns conversation_id, message_id, role, created_at and a ~300-byte snippet around the first match. Separate from committed memory; use recall.around for context.", map[string]string{"query": "search text required", "limit": "optional 1..50, default 10"}},
		Capability{"recall.around", "Read one message and its neighbours in its conversation, chronologically, each field clipped to 2000 bytes (less for windows over 9 messages); no provider data or image bytes.", map[string]string{"message_id": "message ID from recall required", "before": "optional 0..10 earlier messages, default 3", "after": "optional 0..10 later messages, default 3"}},
		Capability{"session.notes.read", "Read working notes for the current conversation; these are not committed agent memory.", map[string]string{}},
		Capability{"session.notes.write", "Replace working notes for the current conversation.", map[string]string{"content": "complete notes text, at most 16000 bytes"}},
		Capability{"kernel.checkpoint", "Inspect the saved data-only Python checkpoint, including omitted unsupported values; does not replay code or force a save.", map[string]string{}},
		Capability{"reflection.settings", "Show reflection settings, the active run and recent per-conversation cursors; with any argument, validate and save the settings for the home. Root conversations only.", map[string]string{"trigger": "optional off, compaction-event or step-count", "step_count": "optional completed turns per reflection, 1..500", "model": "optional provider/model selector for the reflector; empty inherits the root conversation's model", "thinking": "optional reasoning level for the reflector"}},
		Capability{"reflection.run", "Start a reflection of this root conversation now, ignoring the trigger; fails while reflection is off or another run is active. Returns the admitted run, not its result.", map[string]string{}},
		Capability{"context.inspect", "Inspect current conversation context usage and assembly without compacting it.", map[string]string{}},
		Capability{"context.compact", "Queue context compaction for a safe turn boundary; returns pending status, not an assembled context. Operational history remains in SQLite.", map[string]string{"instructions": "optional summary focus, max4096 UTF-8 bytes; does not override summary safety policy"}},
		Capability{"context.dump", "Return the path of a private JSON file holding the last request the provider bridge sent for the current conversation, captured just before sending: provider, model, capturedAt and the body (every system block including provider-added ones, tool schemas, messages). Anthropic differs from the wire in two fields: betas travels as a header and pi adds thread after capture. No auth headers or tokens, but everything the model saw, unredacted. Not available for claude-cli.", map[string]string{}},
		Capability{"context.status", "Inspect queued context compaction state and its last error without running compaction.", map[string]string{}},
		Capability{"agents.spawn", "Admit a named child task and return its receipt, not its eventual answer; omitted model/thinking inherit from the parent.", map[string]string{"name": "unique child name required", "prompt": "child task instructions required", "provider": "optional provider with a bare model; otherwise use provider/model selector in model", "model": "optional validated bare model plus provider, or provider/model selector", "thinking": "optional reasoning level supported by the selected provider/model, such as minimal, low, medium, high, xhigh or max; validated before admission, omitted inherits", "role": "optional subagent harness entry ID (session scope, then global); its content precedes prompt, its model/thinking/cwd/memory/cacheRetention fill omitted arguments; omitted cacheRetention inherits the parent's effective value", "cwd": "optional absolute existing directory for the child; omitted inherits", "cache_retention": "optional prompt-cache retention none, short or long for this child; beats the role, omitted inherits role then the parent's effective value; short suits one-shot children that will not be continued", "memory": "optional full (default: memory snapshot, memory.*, recall) or none (no memory in the prompt; those methods rejected; project instructions and skills still load)"}},
		Capability{"agents.list", "List the current conversation's direct child task snapshots without waiting.", map[string]string{}},
		Capability{"agents.collect", "Collect selected direct child snapshots; optionally wait until settled or the bounded deadline. Task workers must use nonblocking collection to avoid starving children.", map[string]string{"targets": "optional array of direct child IDs or names; omitted selects all", "timeout_ms": "integer 0..30000, default 0 (nonblocking)"}},
		Capability{"agents.rename", "Rename the current subagent or an owned direct child; names must remain unique among siblings.", map[string]string{"name": "new name required, 1..128 bytes", "child_id": "optional direct child ID; omitted renames self"}},
		Capability{"agents.delete", "Cancel and delete an owned direct child and descendants, purge their operational history, and retain minimal identity tombstones to prevent new work.", map[string]string{"child_id": "direct child ID required"}},
		Capability{"agents.broadcast", "Durably admit a message to each visible family member and return per-recipient receipts/errors; partial delivery is possible.", map[string]string{"dedup_key": "caller-chosen stable idempotency key required", "text": "message text required, 1..16KiB", "delivery_mode": "optional steer or follow_up, default steer"}},
		Capability{"agents.family", "List the current agent's visible parent, siblings and direct children.", map[string]string{}},
		Capability{"agents.observe", "Inspect one visible family member's task state; unrelated conversations are not visible.", map[string]string{"target": "visible family conversation ID required"}},
		Capability{"agents.recent_messages", "Read bounded recent messages for a visible family member, excluding provider-native private metadata.", map[string]string{"target": "visible family conversation ID required", "limit": "integer 1..50, default 8", "max_chars": "per-item character budget 80..2000, default 800"}},
		Capability{"agents.progress", "Save the current agent's brief progress note for its parent.", map[string]string{"text": "progress note required, 1..512 bytes"}},
		Capability{"agents.send", "Durably admit a message to a visible family member; inspect the receipt rather than assuming execution completed. A message to your child makes its next result return where your current run answers (locally or Slack); it is rejected while the child still has unfinished work answered elsewhere.", map[string]string{"recipient_id": "visible family conversation ID required", "dedup_key": "caller-chosen stable idempotency key required", "text": "message text required, 1..16KiB", "delivery_mode": "optional steer or follow_up, default steer"}},
		Capability{"agents.cancel", "Request cancellation of an owned direct child; effects already performed are not undone.", map[string]string{"child_id": "direct child conversation ID required"}},
		Capability{"jobs.schedule", "Create a durable once, interval, cron, heartbeat or watch schedule for this conversation. Missed work coalesces; overlapping work is skipped.", jobArguments(false)},
		Capability{"jobs.update", "Replace a job's future schedule specification; in-flight work keeps its admitted snapshot. Supply the full specification, not a partial patch.", jobArguments(true)},
		Capability{"jobs.list", "List durable schedules and their current enabled/cancelled states.", map[string]string{}},
		Capability{"jobs.pause", "Pause future admissions for a schedule without cancelling active work.", map[string]string{"job_id": "schedule ID required"}},
		Capability{"jobs.resume", "Resume a paused, non-cancelled schedule.", map[string]string{"job_id": "schedule ID required"}},
		Capability{"jobs.cancel", "Cancel a schedule and queued occurrences; active occurrences may still run.", map[string]string{"job_id": "schedule ID required"}},
		Capability{"jobs.occurrences", "List durable occurrence receipts for one schedule.", map[string]string{"job_id": "schedule ID required"}},
		Capability{"jobs.cancel_occurrence", "Request cancellation of one active occurrence without cancelling unrelated work in its conversation.", map[string]string{"occurrence_id": "occurrence receipt ID required"}},
	)
}

func jobArguments(update bool) map[string]string {
	args := map[string]string{
		"name":             "schedule name required",
		"prompt":           "task instructions required except for watch",
		"kind":             "once, interval, cron, heartbeat or watch; default interval if interval_seconds > 0, otherwise once",
		"at":               "RFC3339 timestamp required for once; optional first occurrence for recurring jobs",
		"interval_seconds": "number >= 0.001 required for interval and watch, default 300 for heartbeat; omit for once/cron",
		"cron":             "five-field cron expression required for cron; no embedded timezone or @ shortcuts",
		"timezone":         "IANA timezone, default UTC",
		"destination":      "optional destination for failure, stop and watch-error notices, default current conversation; a job's final text is not posted (use slack.reply); a job scheduled by a locally answered run stays local",
		"delivery_mode":    "optional follow_up or steer; steer only for heartbeat; default steer for heartbeat, follow_up otherwise",
		"watch":            "required for watch: object with kind file or http and target absolute file path or http(s) URL; a state change wakes this conversation as [watch TARGET], an observation error is posted",
	}
	if update {
		args["job_id"] = "schedule ID required"
	}
	return args
}
