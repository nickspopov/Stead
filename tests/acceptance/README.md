# Independent acceptance tests

Build and run through the project toolchains:

```text
go build -o /tmp/stead-acceptance-cli ./cmd/stead
python3 tests/acceptance/run.py --stead /tmp/stead-acceptance-cli --python /path/to/python3.13 -v
go test -race ./tests/acceptance -count=1 -v
```

`run.py` uses only Python standard library. Every journey gets an isolated clean home, actual compiled CLI/Go engine, SQLite, Git memory and Python worker. Only the provider bridge is replaced. No owner credentials, live network or archived state are read.

`fake_provider.py` uses the shared NDJSON provider protocol. It answers `models` with `kimi-coding/fixture` and `anthropic/resident-fixture` (the Resident accepts only API providers) and accepts `validateModel` / `validateAuthorization` only for those. When `$HOME/provider-calls.jsonl` exists, every call appends its method, provider, model and conversation there. A user message is a JSON fixture instruction (a subagent's `[task from parent]` label is skipped). Modes: `echo`, `tool` / `batch` (`code` / `codes`), `malformed`, `eof`, `wait`, `error`, `invalid_arguments`, `invalid_tool`, `wrong_id`, `missing_result`. A user message that is a reflection brief (`reflection.run`) makes the fixture a reflector: one `memory.write` of `reflected.md`, then `REFLECTION: committed`. Optional `capture` records requests to a test-owned JSONL file; `ready` writes a readiness file for deterministic cancellation.

Go integrations use actual Python/Git/SQLite plus injected provider and Slack HTTP/WebSocket transports. They cover checkpoints, compaction coverage, Slack dedup/unknown sends, schedules and watches. `STEAD_TEST_PYTHON` overrides their interpreter path.

Do not claim fixture success proves provider or Slack interoperability; real-provider and Slack checks are separate live tests.
