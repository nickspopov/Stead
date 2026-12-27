# CPython kernel protocol v1

`internal/kernel` starts `python/stead_repl.py` with explicit CPython >=3.11, `-I -u`, and a new POSIX process group. Supported hosts are macOS and Linux. No Python dependencies are required. This is **not a sandbox**: Python has the owner's host privileges.

## Descriptors and frames

- Child FD 3: Go-to-worker requests and host-call replies.
- Child FD 4: worker-to-Go results and host calls.
- Each message: unsigned 32-bit big-endian byte length, then that many UTF-8 JSON bytes. Length must be 1..8,388,608 inclusive. No newline framing.
- Protocol descriptors are marked non-inheritable for subsequent execs. Ordinary stdout/stderr, including `os.write(1/2, ...)`, cannot become protocol messages. Deliberate writes to the private protocol FDs are not prevented by a sandbox.
- First worker frame: `{"kind":"ready","version":1}`. Unsupported Python returns `{"kind":"error","error":"CPython >=3.11 is required"}` and exits.
- One operation at a time. Go assigns a positive increasing `id`; every frame during that operation references it. A malformed, incomplete, oversized or mismatched response permanently closes the Kernel.

Requests and terminal replies:

```json
{"id":1,"method":"execute","code":"x = 40\nx + 2"}
{"id":1,"result":{"stdout":"","stderr":"","value":"42","error":""}}
{"id":2,"method":"save"}
{"id":2,"checkpoint":{"version":1,"variables":{"x":40,"_":42},"bindings":{"dumps":{"module":"json","name":"dumps"}},"omitted":["stead"]}}
{"id":3,"method":"restore","checkpoint":{"version":1,"variables":{"x":40},"bindings":{"dumps":{"module":"json","name":"dumps"}},"omitted":[]}}
{"id":3,"restored":true,"unbound":[]}
```

Checkpoint failures return `{"id":N,"error":"..."}` without closing the worker. Python exceptions instead appear in `result.error`; Go transport/cancellation failures are Go errors, never successful results.

## Execution and limits

The namespace, asyncio event loop and future compiler flags persist between cells. Top-level `await` is supported. The last expression produces `repr(value)` unless it is `None`; `_` stores its value. A coroutine/task expression is not implicitly awaited. The whole cell is compiled before any statement runs. All Python `BaseException` subclasses are returned as exception text; `os._exit` or descriptor corruption remains a transport failure.

Code is limited to 262,144 UTF-8 bytes. Each of stdout, stderr, value and error is limited to 65,536 UTF-8 bytes, with an explicit `\n[output truncated]` suffix when truncated. Capture drains raw FD output continuously into bounded prefix buffers; it does not accumulate output on disk. Invalid raw UTF-8 becomes replacement characters. Repr/exception creation and arbitrary Python memory use are not resource-limited.

Async tasks progress while a cell's event loop runs, not while the worker waits for its next request. Detached subprocess/background output after the cell ends is not retained: capture does not wait for inherited writers and closes its pipe. Such writers can receive broken-pipe errors. Long-lived jobs should use host capabilities, not detached stdout writers.

`Execute`, `Save` and `Restore` serialize. A context canceled while waiting for another operation does not cancel that other operation. Cancellation during an operation, or `Close`, kills the whole worker process group with SIGKILL and reaps the worker before returning. The Kernel then returns `ErrClosed`; the caller must explicitly start a new one. No cell is replayed. A deliberately escaped process group is outside this trusted-host process-management guarantee.

## Checkpoints

Go APIs: `Save(ctx) (Checkpoint,error)` and `Restore(ctx,Checkpoint) ([]string,error)`. The caller owns durable, protected storage. Restore requires a fresh worker before any Execute or earlier successful Restore. All variables are validated before any are installed.

Format: version 1, `variables` map of JSON data, `omitted` array of names. A checkpoint is limited to 5,242,880 encoded JSON bytes. Supported values are exact built-in None/bool/int/finite-float/str, lists, and string-keyed dicts. Maximum nesting depth is 32. Subclasses, tuples, cycles, user functions, tasks, sockets and arbitrary objects are omitted, not serialized with hooks. Oversized variables are omitted. If even the omitted-name list exceeds the bound, Save fails visibly. Only valid Python identifier names are saved. Non-string namespace keys stay in the live session but are excluded from both checkpoint fields. `__name__` and `__builtins__` are runtime metadata, not checkpointed; reserved `stead` is omitted and rebuilt.

The optional `bindings` map describes names that restore can bind to the same thing again:

- `{"module":"urllib","submodules":["urllib.error","urllib.parse"]}`: a standard-library module; a package lists its loaded submodules.
- `{"module":"json","name":"dumps"}`: a class or function that its defining standard-library module holds under its own name. The module is the one the object names, so `Path` is `pathlib._local` in Python 3.13.
- `{"path":"/srv","type":"PosixPath"}`: a `PosixPath`, `PurePosixPath` or `PureWindowsPath`.

A module counts as standard library when its name is in `sys.stdlib_module_names` and it was loaded from the interpreter's own library; a local file or replacement with such a name is omitted. So are `__main__` modules and `antigravity`, which act when imported. Everything else that is not plain data is omitted too, including third-party modules, instances such as `os.environ`, bound methods such as `random.choice`, cached functions such as `urllib.parse.urlsplit`, and paths inside containers. Restore finds modules only in the interpreter's own library, never runs saved source, and binds a value only if it matches its description. A binding that this Python cannot provide, or of an unknown form, costs only that name: `unbound` returns it. A reserved name, or one that is also in `variables`, rejects the checkpoint, as for variables. State inside modules is not saved.

The version stays 1: a Stead without `bindings` ignores the field and restores the variables; one that has it accepts checkpoints without it.

Shared object identity, tasks, user functions, compiler flags and executable state are not restored. JSON integer-string limits of the selected CPython still apply. No pickle, arbitrary serializer, or cell replay is used.

## Host capabilities

Install a Go dispatcher with `SetHandler(Handler)`, where:

```go
type Handler func(context.Context, string, json.RawMessage) (json.RawMessage, error)
```

Python receives `stead` in its namespace, also importable with `import stead`:

```python
result = stead.call("memory.read", path="root.md")
result = await stead.acall("memory.read", path="root.md")
```

The Go host chooses method names, validates arguments and supplies the implementation. Use `asyncio.gather` with `stead.acall` for independent calls: Go dispatches them concurrently and replies can arrive out of order. Await dependent changes in sequence. `stead.call` blocks the event loop until its reply arrives but continues to process protocol I/O for outstanding calls.

Calls are accepted only on the active execution thread during cell evaluation. A `ContextVar` identifies the originating cell, so an old task cannot borrow a new cell's permissions. Canceling a Python waiter does not cancel an issued host call. The worker drains outstanding replies before ending the cell; Go rejects an early terminal reply.

Interleaved frames during Execute:

```json
{"kind":"call","id":1,"callId":1,"method":"memory.read","arguments":{"path":"root.md"}}
{"kind":"callResult","id":1,"callId":1,"result":{"text":"..."}}
```

Within one `Execute`, `callId` must be positive and strictly increasing. Replies echo both `id` and `callId`.

- Python rejects invalid method names (empty or over 128 UTF-8 bytes), oversized arguments and more than 128 outstanding calls with `ValueError`. Arguments and result JSON each have a 256 KiB limit, or 3 MiB for `board.*`.
- Host failure replaces `result` with `error` (up to 64 KiB), surfaced as `RuntimeError`. Missing handlers and invalid or oversized results fail the call without destroying Python state.
- Handlers must support concurrent calls, honor cancellation and never recursively Execute/Save/Restore the same Kernel. Canceling an in-progress `Execute` cancels in-flight handler contexts and closes the Kernel. Go cannot forcibly stop a handler that ignores cancellation.

## Environment boundary

Only PATH, HOME, TMPDIR, LANG, LC_ALL, LC_CTYPE and TZ are inherited. In particular KIMI_API_KEY, OPENAI_API_KEY, PYTHONPATH and unrelated tokens are not inherited. `-I` also ignores PYTHON configuration and user site setup. This minimizes accidental inheritance, not access to owner-readable files or host resources.
