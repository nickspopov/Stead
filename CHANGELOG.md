# Changelog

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
