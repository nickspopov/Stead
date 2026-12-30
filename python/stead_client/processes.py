"""Managed shell handles backed by the host process service."""
import math
import os
import time
from datetime import datetime
from types import SimpleNamespace

MAX_GRACE_SECONDS = 300
# A cell that waits longer holds the turn; the host wakes the conversation with
# [bash-done] instead.
MAX_YIELD_SECONDS = 15


def _seconds(value, name, maximum=MAX_GRACE_SECONDS, hint=""):
    if (isinstance(value, bool) or not isinstance(value, (int, float)) or not math.isfinite(value)
            or not 0 <= value <= maximum):
        raise ValueError(f"{name} must be a finite number between 0 and {maximum}{hint}")
    return value


def _yield(value):
    return _seconds(value, "yield_after", MAX_YIELD_SECONDS,
                    "; for longer work end the turn: [bash-done] wakes this conversation when the command finishes")


class ShellResult(SimpleNamespace):
    """What awaiting a handle returned. Read fields as r.output or r["output"], like the
    dicts of stead.call; awaiting it again waits on the same command."""
    def __getitem__(self, name):
        return vars(self)[name]

    def __await__(self):
        return self.handle.__await__()


class ShellHandle:
    """A managed bash process started by bash().

    Fields: id, pid, command; running (polls the host). Methods: output() and tail(n) read
    bounded captured output, poll() returns a result once finished else None, kill(grace=5)
    terminates the command and its descendants. `await handle` (or handle.wait(yield_after=...)) waits at
    most yield_after seconds, 10 by default and 15 at most, and returns a result with running, status,
    exit_code, output, stdout, stderr, truncated, duration and handle; a command still
    running keeps running.

    When the command finishes unobserved, a [bash-done] host event later starts or joins a
    turn here with status and exit_code but not output: read output with the handle or
    stead.call("shell.output", id=...)["combined"]. No [bash-done] comes when a cell
    already saw the command finish (await, poll or running), or after kill or Stop; reading output()
    or tail() alone does not suppress [bash-done].
    """
    def __init__(self, call, snapshot, yield_seconds=10, acall=None):
        self._call = call
        self._acall = acall
        self._snapshot = snapshot
        self._yield = _yield(yield_seconds)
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
        return ShellResult(**values)

    async def wait(self, yield_after=None):
        seconds = self._yield if yield_after is None else _yield(yield_after)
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
        """Start command in a fresh bash process and return a ShellHandle immediately.

        Each call is a new process: the kernel's current os.getcwd() and os.environ (so earlier
        os.chdir and os.environ changes) apply, unless cwd or env (merged over os.environ) is
        given. Await the handle to wait at most yield_after seconds (default 10, at most 15; for
        longer work end the turn and let [bash-done] wake you). Use bash, not
        subprocess or os.system: those block the kernel and hide processes from the host.
        persistent=True only for jobs that must survive a runtime restart.
        """
        seconds = _yield(10 if yield_after is None else yield_after)
        # The worker environment is credential-filtered before this module runs.
        # Explicit cell exports and cwd changes apply to subsequent shells.
        variables = dict(os.environ)
        if env is not None:
            variables.update(env)
        snapshot = call("shell.start", command=command, persistent=persistent,
                        cwd=os.getcwd() if cwd is None else cwd, env=variables)
        return ShellHandle(call, snapshot, seconds, acall=acall)
    return bash
