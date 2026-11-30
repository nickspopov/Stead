"""Managed shell handles backed by the host process service."""
import math
import os
import time
from datetime import datetime
from types import SimpleNamespace

MAX_WAIT_SECONDS = 300


def _seconds(value, name):
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        raise ValueError(f"{name} must be a finite number between 0 and 300")
    if not math.isfinite(value) or not 0 <= value <= MAX_WAIT_SECONDS:
        raise ValueError(f"{name} must be a finite number between 0 and 300")
    return value


class ShellHandle:
    def __init__(self, call, snapshot, yield_seconds=10, acall=None):
        self._call = call
        self._acall = acall
        self._snapshot = snapshot
        self._yield = _seconds(yield_seconds, "yield_after")
        self._started = time.monotonic()

    @property
    def id(self):
        return self._snapshot["id"]

    @property
    def pid(self):
        return self._snapshot.get("pid")

    @property
    def command(self):
        return self._snapshot["command"]

    @property
    def running(self):
        self._snapshot = self._call("shell.poll", id=self.id)
        return self._snapshot["running"]

    @property
    def truncated(self):
        """Whether the service discarded capture bytes or shortened the return."""
        return self._call("shell.output", id=self.id)["truncated"]

    def output(self):
        """Return bounded combined output; inspect truncated for lost bytes."""
        return self._call("shell.output", id=self.id)["combined"]

    def tail(self, n=50):
        if isinstance(n, bool) or not isinstance(n, int) or n < 0:
            raise ValueError("n must be a nonnegative integer")
        result = self._call("shell.tail", id=self.id, lines=n)
        self.tail_truncated = result["truncated"]
        return result["output"]

    def poll(self):
        self._snapshot = self._call("shell.poll", id=self.id)
        return None if self._snapshot["running"] else self._result()

    def kill(self, grace=5):
        grace = _seconds(grace, "grace")
        self._snapshot = self._call("shell.kill", id=self.id, grace_seconds=grace)
        return self._result()

    def _duration(self):
        created = self._snapshot.get("created_at")
        finished = self._snapshot.get("finished_at")
        if created:
            start = datetime.fromisoformat(created.replace("Z", "+00:00"))
            end = (datetime.fromisoformat(finished.replace("Z", "+00:00"))
                   if finished else datetime.now(start.tzinfo))
            return max(0.0, (end - start).total_seconds())
        return time.monotonic() - self._started

    def _result(self, output=None):
        if output is None:
            output = self._call("shell.output", id=self.id)
        values = dict(self._snapshot)
        values.update(output=output["combined"], stdout=output["stdout"],
                      stderr=output["stderr"], truncated=output["truncated"],
                      duration=self._duration(), handle=self)
        return SimpleNamespace(**values)

    async def wait(self, yield_after=None):
        seconds = self._yield if yield_after is None else _seconds(yield_after, "yield_after")
        if self._acall is None:
            raise RuntimeError("Awaiting shell handles requires the host async bridge (acall)")
        self._snapshot = await self._acall("shell.wait", id=self.id, yield_seconds=seconds)
        output = await self._acall("shell.output", id=self.id)
        return self._result(output)

    def __await__(self):
        return self.wait().__await__()

    def __repr__(self):
        return (f"ShellHandle(id={self.id!r}, pid={self.pid}, "
                f"status={self._snapshot['status']!r})")


def bind(call, acall=None):
    def bash(command, persistent=False, yield_after=10, cwd=None, env=None):
        """Start a fresh managed bash process. Await waits at most yield_after seconds."""
        seconds = _seconds(10 if yield_after is None else yield_after, "yield_after")
        # The worker environment is credential-filtered before this module runs.
        # Explicit cell exports and cwd changes apply to subsequent shells.
        variables = dict(os.environ)
        if env is not None:
            variables.update(env)
        snapshot = call("shell.start", command=command, persistent=persistent,
                        cwd=os.getcwd() if cwd is None else cwd, env=variables)
        return ShellHandle(call, snapshot, seconds, acall=acall)
    return bash
