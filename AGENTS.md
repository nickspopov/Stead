# Stead — notes for contributors and coding agents

## Principles
- Go owns the loop, history, context, tasks and cancellation. CPython is the single model-visible tool (`python_repl`). Node is provider-only (`provider/`).
- Authority: Git = memory facts, SQLite = operational state, filesystem = skills. Do not add a second source of truth.
- Minimal dependencies. No new subsystem without a concrete requirement and an acceptance test. No fallbacks or compatibility shims; reading state that an installed release wrote is not a shim.
- Owners roll back: an older release must open the state that a newer one wrote. Some stored records are read strictly, so one new field, also with `omitempty`, makes an older release refuse the whole record; keep new data in a new record of its own (`goalRecord` in `internal/engine/goals.go` began as one and is now as strict), or write the field only when the releases that owners can go back to already read it.
- An effect with an unknown outcome is never repeated. After Stop, a crash or a lost answer, a tool call, run or outgoing message is reported as interrupted or unknown. Only input without a stored record goes back to the queue (`requeueUnstored` in `internal/tasks/runtime.go`), and a client repeats a request under the same request ID.
- Where an answer goes is fixed when its work is admitted, and the work that a run starts inherits it (`internal/tasks/origin.go`). What local input causes never reaches Slack by itself; do not look the destination up from the conversation at delivery time.
- Credentials and raw provider error text never reach the Python kernel, the model, Slack, logs or a page: show a fixed text or a known failure label. A stored login that fails never falls back to a paid API key.
- State that a running turn also changes is checked and written under one lock or in one transaction. Never call the task service while holding `Engine.mu`: steering in `internal/tasks` takes that lock inside its transaction.
- Clients (desktop, web, TUI) talk to the daemon through the local API only, and Stead works with none of them open.
- No credentials, personal memory, transcripts or absolute personal paths in the repository. Scan new fixtures before committing.
- All user interfaces (TUI, desktop, memory palace HTML, CLI output) are in English.
- Unknown facts stay unknown. In reports, separate observed fact, inference and recommendation.

## Never touch a real home
`stead` acts on `$STEAD_HOME`, else `~/.stead/agents/default`; `stead host` acts on `$STEAD_ROOT`, else `~/.stead`.
Before running a development build by hand, point both at temporary directories:

```sh
export STEAD_HOME=$(mktemp -d)/home
export STEAD_ROOT=$(mktemp -d)/root
```

Go tests in `cmd/stead` set these in `TestMain`. Never open the desktop app window from tests; the frontend tests run headless.

## Layout
- `cmd/stead` — core binary (daemon, CLI, host); `cmd/stead-tui` — Bubble Tea TUI, a separate binary so the core links no TUI code.
- `internal/` — engine, store, tasks, kernel, memory, providers, Slack, local API, TUI.
- `python/` — the REPL kernel (`stead_repl.py`, `stead_client/`), imported in the REPL as `import stead`.
- `provider/` — Node provider bridge. `desktop/` — Wails desktop app (own Go module) with the Preact frontend in `desktop/frontend/`.
- `install.sh`, `scripts/stead-setup` — macOS installer: system checks and download in shell, everything else in Python. `scripts/build-release` — release archive with the runtimes pinned in `scripts/runtimes.json`.
- `scripts/stead-service` — service install/switch helper. `tests/acceptance/` — end-to-end tests with a deterministic fake provider.
- `third_party/wails/` — vendored Wails v2.17.1 with one patch (`third_party/wails/STEAD-PATCHES.md`).

## Toolchain
Go (version in `go.mod`, `GOTOOLCHAIN=local`), Python 3.13, Node 22, git. The Wails CLI v2.17.1 is needed only to build the app bundle.

```sh
export GOTOOLCHAIN=local
export STEAD_TEST_PYTHON=$(command -v python3.13)   # cmd/stead and acceptance tests run Python
```

## Tests
```sh
go build ./... && go vet ./...
gofmt -l cmd internal tests                       # must print nothing
go test -race -count=1 ./...
(cd desktop && go test -count=1 ./...)            # desktop is its own Go module
(cd desktop/frontend && npm ci --ignore-scripts && npm run build && npm test)   # committed dist/ must match the build
(cd provider && npm ci --ignore-scripts && npm run check && npm test)
"$STEAD_TEST_PYTHON" -m unittest discover -s python -v
"$STEAD_TEST_PYTHON" -m unittest discover -s tests/resident -v
"$STEAD_TEST_PYTHON" -m unittest discover -s scripts -p 'test_*.py' -v
go build -o /tmp/stead-candidate ./cmd/stead
"$STEAD_TEST_PYTHON" tests/acceptance/run.py --stead /tmp/stead-candidate --python "$STEAD_TEST_PYTHON" -v
```

Pitfalls:
- Use `-race` for packages with goroutines, locks or channels and `-count=1` so results are not cached.
- TUI golden files (`internal/tui/testdata/*.golden`) carry significant trailing whitespace. Regenerate only on purpose with `go test ./internal/tui -update` and review the diff.
- Wails needs Go and the Wails CLI on `PATH`: `cd desktop && wails build -skipbindings -clean`, then `rm -rf frontend/wailsjs`.
- Never run `go fmt ./...` on the whole tree; format the files you changed.
- Install Node dependencies with `npm ci --ignore-scripts`; lifecycle scripts stay disabled.
- Acceptance tests use a fake provider. They prove orchestration, not real Slack or model behaviour.

## Contributions
Small focused changes with tests. Describe what changed, how it was verified (commands and exit codes) and open questions. No AI trailers in commit messages.
