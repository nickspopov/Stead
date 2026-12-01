# Provider-only bridge

This project imports only the Pi AI Codex, Kimi and Anthropic provider entry points. It does not run Pi's agent loop, coding-agent CLI, TUI, extensions or credential discovery.

## Install and verify

Requires Node >=22.19.0 and CPython 3 with POSIX `fcntl` for Codex credential locking. Current target is macOS. Dependencies live only in this directory's `node_modules`.

```sh
cd provider
npm ci --ignore-scripts
npm run check
npm test
```

`@earendil-works/pi-ai` is pinned to **1.6.1**. The committed npm lockfile fixes transitive package resolutions and integrity hashes. `.npmrc` disables lifecycle scripts; retain the explicit `--ignore-scripts` flag when installing. Do not run Pi's bundled CLI.

## Bridge command

```sh
node /absolute/path/to/stead/provider/bridge.mjs
```

Kimi takes **only** `KIMI_API_KEY` from the bridge environment. Model IDs must be in the pinned catalog; `k3` is the host's default integration choice. Other current catalog IDs are `kimi-for-coding`, `k3-256k`, `kimi-for-coding-highspeed`. A catalog entry is not proof that an account can use that model.

Codex and Anthropic subscription logins use an explicit `--auth-file /absolute/private/auth.json` argument or `STEAD_AUTH_FILE` environment variable. No default path and no search of other applications (no Claude Code, Pi or Keychain import). Kimi does not require an auth file. Never pass provider credentials to the Python REPL.

Anthropic resolves credentials in this order: a stored subscription login in the auth file, else nonblank `ANTHROPIC_API_KEY` (API billing). If a stored login exists but cannot be refreshed or read, the request fails; it never falls back to the paid key. An OAuth-looking token in `ANTHROPIC_API_KEY` is rejected. `ANTHROPIC_OAUTH_TOKEN`, `ANTHROPIC_AUTH_TOKEN` and similar variables are not credential sources.

## Explicit login

Normally run `stead auth login [--provider codex|anthropic] --home PATH`. The underlying entry point is:

```sh
node provider/login.mjs [--provider codex|anthropic] --auth-file /absolute/private/auth.json
```

The directory must be owned by the current account with permissions 0700, outside this repository. Codex is the default and uses device-code OAuth: open the displayed official verification URL and enter the short code.

Anthropic (Claude Pro/Max) uses Pi's browser PKCE flow. The command prints a `https://claude.ai/oauth/authorize?...` URL to stdout. Open it and sign in. The browser then redirects to a local callback on `127.0.0.1:53692` (a free port if that one is busy). If the browser runs on another machine, paste the final redirect URL (or the shown code) into the terminal and press Enter. Caveat: with a stored subscription login, pinned Pi sends Claude Code identity headers (`claude-cli` User-Agent, `x-app: cli`, OAuth/Claude Code beta flags) and prepends "You are Claude Code, Anthropic's official CLI for Claude." as a separate system block before Stead's system prompt. The model sees system blocks concatenated, so the bridge starts Stead's block with a newline. Stead adds no further masquerading. API-key mode has no such preamble. Login stops after **10 minutes** (`login_timeout`); `SIGINT` gives `auth_cancelled`. Both exit nonzero and save nothing.

Login writes the 0600 auth file only after success and holds the auth lock only to save. It never opens a browser itself, reads other applications' tokens, or prints access/refresh tokens. Tests use synthetic credentials and a fake token endpoint; no real login was performed.

The auth file is `{"version":1,"codex":{...},"anthropic":{...}}`; each key is optional. Older Codex-only files are read unchanged. Saving one provider keeps the other. Unknown keys or malformed credentials fail closed with `auth_storage`.

Expired Codex and Anthropic credentials refresh under an advisory OS file lock and are atomically replaced. Refresh begins within 60 seconds of expiry. The lock covers only credential read/login/refresh/storage, never a model completion. Parallel readers wait, then reread the protected file; one expired refresh rotates credentials and waiting readers reuse that token.

The tiny isolated CPython helper receives only PATH plus a lock FD, not credentials. Lock contention now waits for at most **30 seconds** (`AUTH_LOCK_TIMEOUT_MS`), checking at most every **50 ms** and using monotonic time. These bounds replace fail-fast contention. Waiting is cancellable: Node terminates and reaps the helper and closes its lock FD before returning `auth_cancelled`. Owner stdin EOF also stops a waiting helper or releases a held lock, including after Node SIGKILL. Set `STEAD_AUTH_LOCK_PYTHON` to an explicit interpreter path if needed. Timeout is `auth_lock_busy`; helper startup/protocol failures are `auth_lock`; insecure paths, permissions or ownership remain `auth_storage`. An observed `auth_storage` alone does not prove contention.

The 0600 sibling `.lock` file is intentionally persistent: **never delete it while a bridge/login process may be running**. No stale lock cleanup command is needed.

## NDJSON protocol

Standard input/output carries one JSON frame per newline. Standard output contains no banners or diagnostics. There is no startup handshake. At most one request may be in flight; concurrent requests get `busy`. Every request has `id` (nonempty string, maximum 256 characters).

`{id,method:"models"}` returns `{id,ok:true,result:[{provider,id,name,contextWindow,input,reasoning},...]}` from the actual pinned Pi catalog. Only `openai-codex`, `kimi-coding` and `anthropic` are exposed. This method needs no credentials or network and uses the normal frame bound. Catalog capabilities do not prove account entitlement or service availability.

`{id,method:"validateModel",provider,model,thinking?}` validates model identity and optional thinking using the same checks as completion, without credentials, streaming or network. Success returns `{id,ok:true,result:{}}`. Unknown models and unsupported levels fail before authentication.

`{id,method:"validateAuthorization",provider,model,thinking?}` uses the same model/thinking checks, then checks configured authorization through the same key resolver as completion. Success returns only `{id,ok:true,result:{}}`, never a token. Kimi requires a nonblank `KIMI_API_KEY`. Anthropic is ready with a stored subscription login (checked locally, no refresh or network, even if expired) or a nonblank `ANTHROPIC_API_KEY`. Codex checks the explicit private auth file and may perform the normal expired-token OAuth refresh under the bounded, cancellable auth lock. This method never starts a paid/model request. It proves local credential readiness, **not** account entitlement, model access, a valid remote Kimi key or service availability. `validateModel` remains credential-free; authorization failures do not change that method.

A completion request has `method: "complete"`, `provider`, `model`, `system`, and `messages`. Optional `toolsDisabled: true` removes the tool declaration and rejects returned calls. Optional `thinking` maps to Pi `streamSimple`'s `options.reasoning`. Omit it to retain provider defaults. Explicit values must be one of `minimal`, `low`, `medium`, `high`, `xhigh`, `max` **and** pass Pi's `getSupportedThinkingLevels(model)`; unsupported values fail with `unsupported_thinking` before credentials or provider streaming. `off`, empty strings, null and nonstrings are rejected; `off` is not part of the pinned `SimpleStreamOptions.reasoning` contract. No unsupported level is silently clamped.

In Pi 1.6.1, Codex accepts all six explicit levels, with `minimal` mapped to provider effort `low`. Kimi `k3`, `k3-256k` and `kimi-for-coding` accept `low`, `high`, `max`. `kimi-for-coding-highspeed` accepts `minimal`, `low`, `medium`, `high`, but Pi only enables thinking for these values; it does not send distinct effort levels for that model. These are SDK mappings, not a claim of six distinct provider behaviors.

User and tool-result messages can include `images: [{mimeType,data}]` with base64 bytes, never URLs. JPEG/PNG/GIF/WebP only; at most ten images per user row and two per tool row, 5 MiB decoded per image and **one shared 10 MiB decoded budget across all user and tool images in the entire request, including history**. Assistant images are rejected. The selected catalog model must accept images. Image bytes become Pi image content blocks (including `toolResult.content`), not base64 text. The Go host stores tool images outside the 2 MiB kernel RPC envelope and attaches stored `Message.Images` to provider history.

Optional `dumpFile` (absolute path) makes the bridge write `{provider,model,api,capturedAt,payload}` there (0600, atomic replace). `payload` is Pi's request body from its `onPayload` hook, after Pi adds its own system blocks (the OAuth Claude Code block) and tool schemas, immediately before sending. It has no auth headers or tokens, but holds everything the model saw (memory, history, tool output), unredacted. For Anthropic it differs from the wire in exactly two fields: `betas` is sent as the `anthropic-beta` header, and Pi adds `thread` afterwards (`{type:"create"}` when a session id is sent and retention is not `none`; a thread rejection makes Pi resend without it; a `continue` body without system/tools needs Pi's in-memory thread state, which the bridge's one process per request never has). Codex and Kimi bodies are sent as dumped. A failed write is best-effort: a warning on stderr, the file is removed, and the request proceeds. The Go host sets `dumpFile` to `<home>/requests/<conversation>.json` for conversation turns, not summaries; it removes the file when the conversation is deleted, when a turn goes to claude-cli (not captured), and at daemon start when older than 7 days. Read it with `stead context dump` or `stead.context.dump()`.

Messages use `role`, `text`, `toolCallId`, `toolName`, `arguments`; `arguments` in history is a JSON-encoded string. Supported roles: user, assistant, tool. The only model-visible tool is `python_repl` with exactly one string argument, `code`.

Success is `{id,ok:true,result:{text,toolCalls,providerData,usage?}}`. Optional `usage` is `{input,output,totalTokens}` copied from actual Pi terminal usage, never context estimates or cost calculations. `input` is Pi's **uncached** input count; cache reads/writes are not folded into it. `totalTokens` is copied exactly from Pi, not recomputed from normalized input/output. Pi's Codex adapter retains service `total_tokens`; its Kimi adapter computes the terminal total from reported prompt/completion/cache counters. Native cache, reasoning, cost and other usage metadata remain unchanged inside `providerData`.

Pi initializes zero usage even when a service reports none. The bridge therefore observes raw stream metadata before normalization. It exposes `usage` only when the service reports complete input/output/total counters (`input_tokens`, `output_tokens`, `total_tokens` for Codex; `prompt_tokens`, `completion_tokens`, `total_tokens` for Kimi). Missing or partial reports omit normalized usage, including when Pi filled zeros; complete reported zeros remain known zero. Reported counts must be nonnegative safe integers, or completion fails with `invalid_usage`. No raw stream payloads are persisted or returned. Tool-call arguments in the result are objects. `providerData` is `{version:1,provider,model,message}`; `message` is the complete native Pi AssistantMessage, including reasoning and signatures. Persist this opaque object on the **first** assistant row of the completion (even when text is empty), followed by canonical call rows with no extra `providerData`. On replay, native tool calls suppress matching canonical rows; tool results remain canonical. Attach state once, never once per call. For same-model replay, the bridge requires native provider/model/API identity to match exactly. Before cross-model replay, the Go engine projects history to canonical rows without foreign `providerData`; text, calls, results and images remain canonical. The bridge still rejects mismatched native state rather than silently dropping signatures. Direct bridge clients must also project canonical history before changing provider/model. Calls and results must match; interrupted pending calls require explicit interrupted tool results from the engine, not replay.

Only full terminal `stop`/`toolUse` outcomes succeed. Length limits, malformed tool JSON, unknown tools, provider errors, cancellations, missing terminal events, and post-terminal events fail. Partial output never returns as successful tool execution. Requests and responses are limited to 16 MiB per JSON frame (including base64 image overhead). Errors use `{id,ok:false,error:{code,message}}`; arbitrary upstream bodies/stacks are not returned because they may contain credentials. The parent owns retries and cancellation fencing; the bridge sets provider retries to zero and forces SSE.

## agy (Google Antigravity CLI)

The Go provider `agy` (`internal/provider/agy.go`) is not part of this bridge. It runs the owner's logged-in, unmodified `agy` CLI over ACP (`agy acp`) so that a Stead conversation, typically a child agent (`stead.agents.spawn(model="agy/gemini-4-neon", thinking="medium")`), runs on Google Antigravity. agy owns the model loop and the authoritative conversation; Stead offers `python_repl` as an MCP tool and keeps a mirror of the conversation in its history. This is the supported shape: an unmodified agy configured through a custom agent and an MCP server, not a model endpoint behind Stead's loop. Stead never calls Google endpoints itself, never reads agy credentials and passes no API keys (`AgyEnvironment` keeps only PATH, HOME, USER, LOGNAME, LANG, TMPDIR, SSL_CERT_FILE).

- **Process and isolation.** One `agy acp` process and session per Stead conversation, parked between steps (at most 4, reaped after 10 idle minutes or at daemon stop, whole process group). Each process gets a private temporary directory with its workspace, its own `--gemini-dir` (agy keeps the login; its settings, conversations and logs land there), the MCP socket and an owner pid file. The directory, and with it agy's conversation files, is deleted when the process is reaped; at daemon start, directories whose owner process is gone are removed. Flags: `--gemini-dir`, `--disable-telemetry`, `--include-default-customizations=false`, `--agent stead`.
- **Custom agent.** `<workspace>/.agents/agents/stead.md` with `excludeDefaultComponents: true`, `inheritCustomizations: false`, `tools: []` and `inheritMcp: true`; the body is Stead's system prompt. The only MCP server is `stead` in `<gemini-dir>/config/mcp_config.json`. A plugin-declared server, or one without `_meta["antigravity/alwaysLoad"]`, was not visible to the model on the first turn. agy keeps its built-in `manage_task` (list, status, input or kill agy background tasks); it runs without a permission request and could not be removed with `disallowedTools` or `PreToolUse` hooks. With no other agy tool, no background task can exist for it to act on.
- **python_repl.** agy starts `stead agy-mcp --socket PATH`, a hidden byte relay from its stdio to the provider's unix socket. The provider serves MCP itself (`initialize`, `tools/list` with the same `python_repl` schema as other providers, `tools/call`). The model sees `mcp_stead_python_repl`; the provider allows ACP permission requests only for that tool and rejects all others.
- **Steps.** `Complete` returns when a `tools/call` arrives (text streamed so far plus one `python_repl` call with a generated id; the MCP call stays open) or when the prompt turn ends with `end_turn`. The next request must extend the previous one by exactly the recorded step: its assistant row, then the call row and its tool result (served as MCP text and image content), or new user rows after a finished turn. Anything else, such as a step the engine discarded after steering, extra rows next to a tool result, or a changed system prompt, model or thinking level, starts a fresh session. Parallel calls are served one per step. agy abandons an MCP call after 3 minutes and continues the turn without it: a parked process holding a call is retired before that, and when the run that owns the call ends, even if that happens while it is being parked. Other stop reasons fail as `provider failed (agy_max_tokens|agy_max_turn_requests|agy_refusal|agy_cancelled|agy_stopped)`; agy's own error texts are not passed on. Cancellation and `Close` stop the process group, which also unblocks a stalled write; the session start is bounded to one minute.
- **Fresh start.** agy cannot load native history, so the first prompt of a new session carries the earlier rows as a labeled plain-text transcript followed by the newest user rows. Earlier images are not replayed.
- **Models and thinking.** The catalog comes from ACP `session/new` `availableModels` in a throw-away session (no prompt, no model request). Selecting each model there makes agy report its context window (observed: 1048576 for `gemini-*`, 1000000 for `claude-*`). The catalog is loaded on first use of an agy model (an `agy/<model>` selector, validation, or the first context build of a conversation on an agy model, also after a daemon restart) and then joins the engine catalog used for model lists, context windows and image support; select agy models as `agy/<model>`. Effort suffixes (`-low` ... `-max`) become thinking levels of the base model; thinking is set with `session/set_config_option` `thought_level`, the model with `model`. Images in user rows go to agy as ACP image blocks and cell images as MCP image content.
- **Readiness.** `ValidateAuthorization` runs the same throw-away session: a missing binary is `agy_missing`, ACP error `-32000 Authentication required` is `agy_logged_out`.
- **Usage.** ACP reports usage once per prompt turn (all of agy's model calls since the user input). It is attached to the step that ends the turn; tool steps report a known zero, so goal budgets keep counting.
- **Compaction.** Stead does not compact agy conversations: a `summary` request fails with `agy_summary_unsupported`, and the run that needed compaction fails visibly. agy compacts its own session; switch the conversation to another model to compact Stead's mirror.
- **Request dumps.** Not captured; a conversation's older bridge dump is removed when a turn goes to agy.

Opt-in live test: `STEAD_TEST_AGY=1 go test -count=1 -run TestAgyReal ./internal/provider`.

## Security and evidence

The bridge is not a sandbox. The Go host must minimize its environment. Credential files require current ownership, a 0700 parent directory, and 0600 regular files; symlink final components are rejected. Writes use a temporary 0600 file, fsync and atomic rename. No live credentials are in fixtures.

Pi AI still brings broad provider SDK dependencies despite narrow imports. Pinning, lockfile integrity and disabled install scripts reduce supply-chain risk but do not eliminate malicious runtime dependencies. Upgrades must be deliberate and rerun the protocol/auth fixtures. npm audit returning no advisories is not a security guarantee.

Source reference: https://github.com/earendil-works/pi/tree/8ffea8a1bfdc32523ab056549b26141018c1e700/packages/ai, inspected 2026-10-31. Installed npm artifact: https://www.npmjs.com/package/@earendil-works/pi-ai/v/1.6.1 (bumped from 1.4.0 on 2026-11-27). Tests cover deterministic adapters, credential-free catalog discovery, unsupported thinking rejection, shared image budgets, and actual Pi Codex/Kimi adapters through fake HTTP. Tool-result image serialization and reasoning mappings are checked on both providers (including Codex zstd request bodies). No live credentials or provider calls are used. Real account entitlement, login interaction, visual understanding and service reliability remain live acceptance gates.
