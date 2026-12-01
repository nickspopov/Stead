#!/usr/bin/env python3
"""Persistent stdlib CPython worker. See PROTOCOL.md; this is not a sandbox."""

import __future__
import ast
import asyncio
import contextvars
from collections import deque
import inspect
import importlib.util
import io
import json
import math
import os
import selectors
import struct
import sys
import threading
import traceback
import types

MAX_FRAME_BYTES = 8 * 1024 * 1024
MAX_CODE_BYTES = 256 * 1024
MAX_CHECKPOINT_BYTES = 5 * 1024 * 1024
MAX_DATA_DEPTH = 32
MAX_OUTPUT_BYTES = 64 * 1024
TRUNCATION = "\n[output truncated]"
FUTURE_FLAGS = sum(getattr(__future__, name).compiler_flag for name in __future__.all_feature_names)


def bounded_text(text, truncated=False):
    data = text.encode("utf-8", "replace")
    if len(data) <= MAX_OUTPUT_BYTES and not truncated:
        return data.decode("utf-8")
    suffix = TRUNCATION.encode()
    return data[: MAX_OUTPUT_BYTES - len(suffix)].decode("utf-8", "ignore") + TRUNCATION


class OutputCapture:
    """Drain raw file-descriptor writes, retaining only a bounded prefix."""

    def __init__(self, descriptor):
        self.descriptor = descriptor
        self.saved = os.dup(descriptor)
        self.read_fd, write_fd = os.pipe()
        self.wake_read, self.wake_write = os.pipe()
        os.set_blocking(self.read_fd, False)
        self.data = bytearray()
        self.truncated = False
        self.stopping = threading.Event()
        self.thread = threading.Thread(target=self._drain, daemon=True)
        self.thread.start()
        os.dup2(write_fd, descriptor)
        os.close(write_fd)
        self.stream = io.TextIOWrapper(
            os.fdopen(os.dup(descriptor), "wb", buffering=0),
            encoding="utf-8", errors="replace", write_through=True,
        )

    def _keep(self, data):
        remaining = MAX_OUTPUT_BYTES - len(self.data)
        self.data.extend(data[:remaining])
        if len(data) > remaining:
            self.truncated = True

    def _drain(self):
        with selectors.DefaultSelector() as selector:
            selector.register(self.read_fd, selectors.EVENT_READ)
            selector.register(self.wake_read, selectors.EVENT_READ)
            while not self.stopping.is_set():
                for key, _ in selector.select():
                    if key.fd == self.wake_read:
                        break
                    try:
                        chunk = os.read(self.read_fd, 8192)
                    except BlockingIOError:
                        continue
                    if not chunk:
                        return
                    self._keep(chunk)
            # No unbounded wait for inherited writers in background children.
            # This much queued data suffices to retain/mark the bounded prefix.
            remaining = MAX_OUTPUT_BYTES + 1
            while remaining > 0:
                try:
                    chunk = os.read(self.read_fd, min(8192, remaining))
                except BlockingIOError:
                    break
                if not chunk:
                    break
                self._keep(chunk)
                remaining -= len(chunk)

    def finish(self):
        try:
            self.stream.close()
        finally:
            os.dup2(self.saved, self.descriptor)
            os.close(self.saved)
            self.stopping.set()
            os.write(self.wake_write, b"x")
            self.thread.join()
            for descriptor in (self.read_fd, self.wake_read, self.wake_write):
                os.close(descriptor)
        return bounded_text(self.data.decode("utf-8", "replace"), self.truncated)


def supported_data(value, ancestors=None, depth=0):
    if depth > MAX_DATA_DEPTH:
        return False
    kind = type(value)
    if kind in (type(None), bool, int, str):
        return True
    if kind is float:
        return math.isfinite(value)
    if kind not in (list, dict):
        return False
    ancestors = set() if ancestors is None else ancestors
    if id(value) in ancestors:
        return False
    ancestors.add(id(value))
    try:
        if kind is list:
            return all(supported_data(item, ancestors, depth + 1) for item in value)
        return all(type(key) is str and supported_data(item, ancestors, depth + 1)
                   for key, item in value.items())
    finally:
        ancestors.remove(id(value))


def json_bytes(value):
    return json.dumps(value, ensure_ascii=True, allow_nan=False, separators=(",", ":")).encode()


class HostBridge:
    def __init__(self, requests, responses):
        self.requests, self.responses = requests, responses
        self.active_id = None
        self.origin = contextvars.ContextVar("stead_execution", default=None)
        self.sequence = 0
        self.owner_thread = threading.get_ident()
        self.module = types.ModuleType("stead", "Host capabilities for the current execution.")
        self.module.call = self.call
        self.module.acall = self.acall
        sys.modules["stead"] = self.module
        client_path = os.path.join(os.path.dirname(os.path.abspath(__file__)), "stead_client", "__init__.py")
        spec = importlib.util.spec_from_file_location("stead_client", client_path,
                                                    submodule_search_locations=[os.path.dirname(client_path)])
        client = importlib.util.module_from_spec(spec)
        sys.modules["stead_client"] = client
        spec.loader.exec_module(client)
        client.install(self.module)

    def begin(self, loop):
        self.loop = loop
        self.pending = {}
        self.buffer = bytearray()
        self.outgoing = deque()
        self.write_offset = 0
        self.failure = None
        self.accepting = True
        os.set_blocking(self.requests.fileno(), False)
        os.set_blocking(self.responses.fileno(), False)
        loop.add_reader(self.requests.fileno(), self._read_ready)

    def end(self):
        self.accepting = False
        self.loop.remove_reader(self.requests.fileno())
        self.loop.remove_writer(self.responses.fileno())
        os.set_blocking(self.requests.fileno(), True)
        os.set_blocking(self.responses.fileno(), True)
        if self.failure is not None:
            raise RuntimeError("host protocol failed") from self.failure
        if self.pending or self.buffer or self.outgoing:
            raise RuntimeError("undrained host protocol")

    def _submit(self, method, arguments):
        if threading.get_ident() != self.owner_thread or self.active_id is None:
            raise RuntimeError("host calls are only supported on the active execution thread")
        if self.origin.get() != self.active_id:
            raise RuntimeError("host calls from a previous execution are not allowed")
        if not self.accepting:
            raise RuntimeError("host calls are not allowed after cell evaluation finishes")
        if self.failure is not None:
            raise RuntimeError("host protocol failed") from self.failure
        if type(method) is not str or not method or len(method.encode()) > 128:
            raise ValueError("host method must be a nonempty string of at most 128 bytes")
        bound = 1536 * 1024 if method.startswith("board.") else 256 * 1024
        if len(json_bytes(arguments)) > bound:
            raise ValueError("host arguments exceed size bound")
        if len(self.pending) >= 128:
            raise ValueError("too many outstanding host calls (maximum 128)")
        self.sequence += 1
        call_id = self.sequence
        future = self.loop.create_future()
        # A canceled waiter must not discard the reply or emit an unobserved
        # exception warning. The protocol owns this future until it is drained.
        future.add_done_callback(lambda done: done.exception())
        self.pending[call_id] = future
        try:
            self.outgoing.append(encode_frame({"kind": "call", "id": self.active_id,
                                              "callId": call_id, "method": method, "arguments": arguments}))
            self.loop.add_writer(self.responses.fileno(), self._write_ready)
        except BaseException as error:
            self._fail(error)
            raise
        return future

    def _fail(self, error):
        self.failure = error
        for future in self.pending.values():
            future.set_exception(RuntimeError("host protocol failed"))
        self.pending.clear()
        self.outgoing.clear()
        self.loop.remove_reader(self.requests.fileno())
        self.loop.remove_writer(self.responses.fileno())

    def _write_ready(self):
        try:
            while self.outgoing:
                try:
                    written = os.write(self.responses.fileno(), memoryview(self.outgoing[0])[self.write_offset:])
                except BlockingIOError:
                    return
                if not written:
                    raise EOFError("host protocol pipe closed during write")
                self.write_offset += written
                if self.write_offset == len(self.outgoing[0]):
                    self.outgoing.popleft()
                    self.write_offset = 0
            self.loop.remove_writer(self.responses.fileno())
        except BaseException as error:
            self._fail(error)

    def _read_ready(self):
        try:
            self._pump()
        except BaseException as error:
            self._fail(error)

    def _pump(self):
        while True:
            try:
                chunk = os.read(self.requests.fileno(), 65536)
            except BlockingIOError:
                return
            if not chunk:
                raise EOFError("host protocol pipe closed")
            self.buffer.extend(chunk)
            while len(self.buffer) >= 4:
                size = struct.unpack_from(">I", self.buffer)[0]
                if not 0 < size <= MAX_FRAME_BYTES:
                    raise ValueError("protocol frame length out of bounds")
                if len(self.buffer) < size + 4:
                    break
                response = json.loads(self.buffer[4:size + 4])
                del self.buffer[:size + 4]
                if (type(response) is not dict or response.get("kind") != "callResult"
                        or type(response.get("id")) is not int or response["id"] != self.active_id
                        or type(response.get("callId")) is not int
                        or response["callId"] not in self.pending
                        or set(response) not in ({"kind", "id", "callId", "result"},
                                                 {"kind", "id", "callId", "error"})):
                    raise ValueError("invalid host response")
                if "error" in response:
                    if type(response["error"]) is not str or len(response["error"].encode()) > MAX_OUTPUT_BYTES:
                        raise ValueError("invalid host error")
                    self.pending.pop(response["callId"]).set_exception(RuntimeError(response["error"]))
                else:
                    # Go validates the original JSON result's byte bound before
                    # framing it. Re-encoding here can change number or Unicode
                    # representations and reject an otherwise valid host reply.
                    self.pending.pop(response["callId"]).set_result(response["result"])

    def call(self, method, /, **arguments):
        """Call host capability method with keyword arguments and return its result."""
        future = self._submit(method, arguments)
        # The event loop cannot run while this synchronous API blocks. Drive
        # the same decoder, also resolving any outstanding async call replies.
        with selectors.DefaultSelector() as selector:
            selector.register(self.requests.fileno(), selectors.EVENT_READ)
            while not future.done():
                if self.outgoing:
                    selector.register(self.responses.fileno(), selectors.EVENT_WRITE)
                for key, _ in selector.select():
                    if key.fd == self.requests.fileno():
                        self._read_ready()
                    else:
                        self._write_ready()
                if self.responses.fileno() in selector.get_map():
                    selector.unregister(self.responses.fileno())
        return future.result()

    async def acall(self, method, /, **arguments):
        """Async stead.call: await it, or gather independent calls (never dependent mutations)."""
        return await asyncio.shield(self._submit(method, arguments))

    async def drain(self):
        self.accepting = False
        if self.pending:
            await asyncio.gather(*self.pending.values(), return_exceptions=True)


class Session:
    def __init__(self, bridge):
        self.bridge = bridge
        from stead_client.skill_loader import SkillLoader
        self.skill_loader = SkillLoader()
        bridge.module.load_skill = self.skill_loader.load
        self.namespace = {"__name__": "__main__", "__builtins__": __builtins__, "stead": bridge.module}
        self.namespace.update(bash=bridge.module.bash, attach_image=bridge.module.attach_image,
                              edit=bridge.module.edit)
        self.used = False
        self.compiler_flags = ast.PyCF_ALLOW_TOP_LEVEL_AWAIT
        self.loop = asyncio.new_event_loop()
        asyncio.set_event_loop(self.loop)

    async def _evaluate(self, code):
        tree = compile(code, "<python_repl>", "exec", flags=self.compiler_flags | ast.PyCF_ONLY_AST)
        expression = None
        if tree.body and isinstance(tree.body[-1], ast.Expr):
            expression = ast.Expression(tree.body.pop().value)
        statements = compile(tree, "<python_repl>", "exec", flags=self.compiler_flags)
        flags = self.compiler_flags | (statements.co_flags & FUTURE_FLAGS)
        final = compile(expression, "<python_repl>", "eval", flags=flags) if expression is not None else None
        self.compiler_flags = flags
        if tree.body:
            result = eval(statements, self.namespace)
            if statements.co_flags & inspect.CO_COROUTINE:
                await result
        if final is not None:
            result = eval(final, self.namespace)
            if final.co_flags & inspect.CO_COROUTINE:
                result = await result
            self.namespace["_"] = result
            if result is not None:
                return bounded_text(repr(result))
        return ""

    def checkpoint(self):
        variables, omitted = {}, []
        size = len(json_bytes({"version": 1, "variables": {}, "omitted": []}))
        if any(type(name) is not str for name in self.namespace):
            raise ValueError("cannot checkpoint non-string namespace names")
        for name, value in sorted(self.namespace.items()):
            if name in ("__name__", "__builtins__"):
                continue
            encoded = None
            if name != "stead" and name.isidentifier() and supported_data(value):
                try:
                    encoded = json_bytes(value)
                except (ValueError, OverflowError):
                    pass
            cost = len(json_bytes(name)) + 1 + (len(encoded) if encoded is not None else 0)
            cost += bool(variables)
            if encoded is not None and size + cost <= MAX_CHECKPOINT_BYTES:
                variables[name] = value
                size += cost
            else:
                size += len(json_bytes(name)) + bool(omitted)
                omitted.append(name)
                if size > MAX_CHECKPOINT_BYTES:
                    raise ValueError("checkpoint omitted-name list exceeds size bound")
        checkpoint = {"version": 1, "variables": variables, "omitted": omitted}
        if len(json_bytes(checkpoint)) > MAX_CHECKPOINT_BYTES:
            raise ValueError("checkpoint exceeds size bound")
        return checkpoint

    def restore(self, checkpoint):
        if self.used:
            raise ValueError("restore requires a fresh kernel before any execution or restore")
        if (type(checkpoint) is not dict or set(checkpoint) != {"version", "variables", "omitted"}
                or type(checkpoint["version"]) is not int or checkpoint["version"] != 1
                or type(checkpoint["variables"]) is not dict
                or type(checkpoint["omitted"]) is not list
                or any(type(name) is not str for name in checkpoint["omitted"])):
            raise ValueError("invalid checkpoint format/version")
        if len(json_bytes(checkpoint)) > MAX_CHECKPOINT_BYTES:
            raise ValueError("checkpoint exceeds size bound")
        for name, value in checkpoint["variables"].items():
            if (not name.isidentifier() or name in ("__name__", "__builtins__", "stead")
                    or not supported_data(value)):
                raise ValueError("unsupported checkpoint variable")
        self.namespace.update(checkpoint["variables"])
        self.used = True

    def refresh_skills(self, modules):
        original_stdout, original_stderr = sys.stdout, sys.stderr
        stdout, stderr = OutputCapture(1), OutputCapture(2)
        sys.stdout, sys.stderr = stdout.stream, stderr.stream
        result = {"warnings": [], "fingerprint": "", "restart_required": False,
                  "stdout": "", "stderr": "", "error": ""}
        try:
            loaded = self.skill_loader.refresh(modules, self.namespace.keys())
            for name, module in loaded.globals.items():
                self.namespace.setdefault(name, module)
            result.update(warnings=loaded.warnings, fingerprint=loaded.fingerprint,
                          restart_required=loaded.restart_required)
            # Warning text originates in trusted imports but is still bounded.
            for warning in result["warnings"]:
                warning["message"] = bounded_text(warning["message"])
            if len(json_bytes(result["warnings"])) > MAX_OUTPUT_BYTES:
                result["warnings"] = [{"code": "skill-warning-limit",
                                       "message": "Skill warnings exceed size bound; inspect configured skills."}]
        except BaseException as error:
            result["error"] = bounded_text("".join(traceback.format_exception(error)))
        finally:
            sys.stdout, sys.stderr = original_stdout, original_stderr
            result["stdout"] = stdout.finish()
            result["stderr"] = stderr.finish()
        return result

    async def _run(self, code):
        try:
            return await self._evaluate(code)
        finally:
            await self.bridge.drain()

    def execute(self, code):
        self.used = True
        original_stdout, original_stderr = sys.stdout, sys.stderr
        stdout, stderr = OutputCapture(1), OutputCapture(2)
        sys.stdout, sys.stderr = stdout.stream, stderr.stream
        result = {"stdout": "", "stderr": "", "value": "", "error": ""}
        self.bridge.begin(self.loop)
        try:
            result["value"] = self.loop.run_until_complete(self._run(code))
        except BaseException as error:
            result["error"] = bounded_text("".join(traceback.format_exception(error)))
        finally:
            sys.stdout, sys.stderr = original_stdout, original_stderr
            result["stdout"] = stdout.finish()
            result["stderr"] = stderr.finish()
            self.bridge.end()
        return result


def read_exact(stream, size):
    data = bytearray()
    while len(data) < size:
        chunk = stream.read(size - len(data))
        if not chunk:
            if not data:
                raise EOFError
            raise ValueError("incomplete protocol frame")
        data.extend(chunk)
    return data


def read_frame(stream):
    size = struct.unpack(">I", read_exact(stream, 4))[0]
    if not 0 < size <= MAX_FRAME_BYTES:
        raise ValueError("protocol frame length out of bounds")
    return json.loads(read_exact(stream, size))


def encode_frame(message):
    data = json_bytes(message)
    if not 0 < len(data) <= MAX_FRAME_BYTES:
        raise ValueError("protocol frame length out of bounds")
    return struct.pack(">I", len(data)) + data


def write_frame(stream, message):
    remaining = memoryview(encode_frame(message))
    while remaining:
        written = stream.write(remaining)
        if not written:
            raise EOFError("protocol pipe closed during write")
        remaining = remaining[written:]
    stream.flush()


def main():
    with os.fdopen(3, "rb", buffering=0) as requests, os.fdopen(4, "wb", buffering=0) as responses:
        os.set_inheritable(3, False)
        os.set_inheritable(4, False)
        if sys.version_info < (3, 11) or sys.implementation.name != "cpython":
            write_frame(responses, {"kind": "error", "error": "CPython >=3.11 is required"})
            return 1
        bridge = HostBridge(requests, responses)
        session = Session(bridge)
        write_frame(responses, {"kind": "ready", "version": 1})
        while True:
            try:
                request = read_frame(requests)
            except EOFError:
                return 0
            if (type(request) is not dict or type(request.get("id")) is not int
                    or request["id"] <= 0 or request.get("method") not in ("execute", "save", "restore", "refreshSkills")):
                raise ValueError("invalid request")
            method = request["method"]
            expected = {"id", "method"}
            if method == "execute":
                expected.add("code")
                if (type(request.get("code")) is not str
                        or len(request["code"].encode("utf-8")) > MAX_CODE_BYTES):
                    raise ValueError("invalid execute request")
            elif method == "restore":
                expected.add("checkpoint")
            elif method == "refreshSkills":
                expected.add("modules")
                if type(request.get("modules")) is not list:
                    raise ValueError("invalid skill refresh request")
            if set(request) != expected:
                raise ValueError("invalid request fields")
            response = {"id": request["id"]}
            if method == "execute":
                bridge.active_id = request["id"]
                origin_token = bridge.origin.set(request["id"])
                try:
                    response["result"] = session.execute(request["code"])
                finally:
                    bridge.origin.reset(origin_token)
                    bridge.active_id = None
            else:
                try:
                    if method == "save":
                        response["checkpoint"] = session.checkpoint()
                    elif method == "refreshSkills":
                        response["skills"] = session.refresh_skills(request["modules"])
                    else:
                        session.restore(request["checkpoint"])
                        response["restored"] = True
                except (ValueError, TypeError, OverflowError) as error:
                    response["error"] = bounded_text(str(error))
            write_frame(responses, response)


if __name__ == "__main__":
    raise SystemExit(main())
