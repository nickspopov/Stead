"""Native unittest fixture for the managed-shell host bridge contract."""
import asyncio
import os
import unittest
from unittest.mock import patch

from stead_client.processes import bind


class HostFixture:
    def __init__(self):
        self.calls = []
        self.snapshot = dict(id="receipt-1", owner_id="owner", pid=1234,
                             command="printf hello", running=True, status="running",
                             exit_code=None, created_at="2026-11-01T00:00:00Z")
        self.capture = dict(combined="hello\nwarning\n", stdout="hello\n",
                            stderr="warning\n", truncated=True)

    def __call__(self, method, **arguments):
        self.calls.append((method, arguments))
        if method == "shell.output":
            return dict(self.capture)
        if method == "shell.tail":
            n = arguments["lines"]
            return dict(output="" if n == 0 else "".join(self.capture["combined"].splitlines(True)[-n:]), truncated=self.capture["truncated"])
        if method == "shell.kill":
            self.finish(-9, "cancelled")
        return dict(self.snapshot)

    def finish(self, code=0, status="completed"):
        self.snapshot.update(running=False, status=status, exit_code=code,
                             finished_at="2026-11-01T00:00:02.500000Z")


class ShellTests(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        self.host = HostFixture()
        async def acall(method, **arguments):
            return self.host(method, **arguments)
        self.bash = bind(self.host, acall)

    async def test_repeated_awaits_and_terminal_results(self):
        handle = self.bash("printf hello", yield_after=0.01)
        first = await handle
        self.assertTrue(first.running)
        self.assertIsNone(first.exit_code)
        self.assertIs(first.handle, handle)
        self.assertGreaterEqual(first.duration, 0)
        self.assertEqual(self.host.calls[-2], ("shell.wait", dict(id=handle.id, yield_seconds=0.01)))
        self.host.finish(7)
        second = await handle
        third = await handle
        self.assertFalse(second.running)
        self.assertEqual(second.exit_code, 7)
        self.assertEqual(second.duration, 2.5)
        self.assertEqual(third.duration, second.duration)
        self.assertEqual(second.output, "hello\nwarning\n")
        self.assertEqual(second.stdout, "hello\n")
        self.assertEqual(second.stderr, "warning\n")
        self.assertTrue(second.truncated)
        self.assertEqual(second.handle.id, handle.id)

    async def test_result_reads_like_a_dict_and_can_be_awaited_again(self):
        result = await self.bash("printf hello")
        self.assertEqual(result["output"], result.output)
        with self.assertRaises(KeyError):
            result["missing"]
        self.host.finish(0)
        again = await result
        self.assertFalse(again.running)
        self.assertIs(again.handle, result.handle)

    async def test_wait_override_zero_and_maximum(self):
        handle = self.bash("printf hello", yield_after=None)
        await handle.wait(0)
        self.assertEqual(self.host.calls[-2][1]["yield_seconds"], 0)
        await handle.wait(15)
        self.assertEqual(self.host.calls[-2][1]["yield_seconds"], 15)
        await handle
        self.assertEqual(self.host.calls[-2][1]["yield_seconds"], 10)

    async def test_invalid_yield_rejected_before_admission_or_wait(self):
        for value in (-1, 15.01, 60, float("inf"), float("nan"), True, "10"):
            with self.subTest(value=value):
                with self.assertRaises(ValueError):
                    self.bash("printf hello", yield_after=value)
        with self.assertRaisesRegex(ValueError, r"between 0 and 15; for longer work end the turn: \[bash-done\] wakes"):
            self.bash("printf hello", yield_after=60)
        self.assertEqual(self.host.calls, [])
        handle = self.bash("printf hello")
        for value in (-1, 16, float("inf"), float("nan"), False, "1"):
            with self.assertRaises(ValueError):
                await handle.wait(value)
        self.assertEqual(len(self.host.calls), 1)

    async def test_wait_without_async_bridge_fails_explicitly(self):
        handle = bind(self.host)("printf hello")
        with self.assertRaisesRegex(RuntimeError, "requires the host async bridge"):
            await handle
        self.assertEqual(len(self.host.calls), 1)

    async def test_async_bridge_keeps_event_loop_free(self):
        host = self.host
        calls = []
        async def acall(method, **arguments):
            calls.append(method)
            await asyncio.sleep(0.02)
            return host(method, **arguments)
        handle = bind(host, acall)("printf hello")
        async def ticker():
            await asyncio.sleep(0.005)
            calls.append("tick")
        result, _ = await asyncio.gather(handle.wait(0.01), ticker())
        self.assertTrue(result.running)
        self.assertEqual(calls, ["shell.wait", "tick", "shell.output"])

    def test_cwd_and_environment_are_forwarded_at_start(self):
        with patch.dict(os.environ, {"CELL_EXPORT": "inherited"}, clear=True):
            handle = self.bash("printf hello", persistent=True, cwd="/explicit",
                               env={"CELL_EXPORT": "override", "OTHER": "yes"})
        method, args = self.host.calls[0]
        self.assertEqual(method, "shell.start")
        self.assertEqual(args, dict(command="printf hello", persistent=True,
                                   cwd="/explicit", env={"CELL_EXPORT": "override", "OTHER": "yes"}))
        self.assertEqual(handle.pid, 1234)
        self.assertEqual(handle.command, "printf hello")
        self.assertIn("receipt-1", repr(handle))
        self.bash("printf hello")
        self.assertEqual(self.host.calls[-1][1]["cwd"], os.getcwd())

    def test_poll_output_truncation_tail(self):
        handle = self.bash("printf hello")
        self.assertIsNone(handle.poll())
        self.assertTrue(handle.running)
        self.assertEqual(handle.output(), "hello\nwarning\n")
        self.assertTrue(handle.truncated)
        self.assertEqual(handle.tail(1), "warning\n")
        self.assertTrue(handle.tail_truncated)
        self.assertEqual(handle.tail(0), "")
        self.host.finish()
        result = handle.poll()
        self.assertFalse(result.running)
        self.assertEqual(result.duration, 2.5)
        for n in (-1, True, 2.5):
            with self.assertRaises(ValueError):
                handle.tail(n)

    def test_kill_bounds_and_result(self):
        handle = self.bash("printf hello")
        for grace in (-1, 301, float("nan"), float("inf"), True, "5"):
            with self.assertRaises(ValueError):
                handle.kill(grace)
        result = handle.kill(grace=0)
        self.assertFalse(result.running)
        self.assertEqual(result.status, "cancelled")
        self.assertEqual(result.exit_code, -9)
        self.assertEqual(result.duration, 2.5)
        self.assertEqual(self.host.calls[-2], ("shell.kill", dict(id=handle.id, grace_seconds=0)))
        handle.kill(grace=300)
        self.assertEqual(self.host.calls[-2][1]["grace_seconds"], 300)


class SlackNamespaceTests(unittest.IsolatedAsyncioTestCase):
    async def test_slack_namespace_and_async_mirror(self):
        import types
        import stead_client
        calls = []
        module = types.ModuleType("stead_fixture")
        module.call = lambda method, **arguments: calls.append((method, arguments)) or "ok"
        async def acall(method, **arguments):
            calls.append((method, arguments))
            return "async"
        module.acall = acall
        stead_client.install(module)
        self.assertIn("post", dir(module.slack))
        self.assertIn("list_delete_item", dir(module.a.slack))
        self.assertEqual(module.slack.post(channel="C1", text="hi"), "ok")
        self.assertEqual(await module.a.slack.thread(channel="C1", ts="1.0"), "async")
        self.assertEqual(calls, [("slack.post", dict(channel="C1", text="hi")), ("slack.thread", dict(channel="C1", ts="1.0"))])
        with self.assertRaises(AttributeError):
            module.slack.upload
        calls.clear()
        module.slack.reply("result")
        module.slack.reply(text="result")
        await module.a.slack.reply("async result")
        self.assertEqual(calls, [("slack.reply", dict(text="result"))] * 2 + [("slack.reply", dict(text="async result"))])
        with self.assertRaises(TypeError):
            module.slack.post("C1")

    async def test_memory_recall_reflection_shortcuts(self):
        import types
        import stead_client
        calls = []
        module = types.ModuleType("stead_fixture")
        module.call = lambda method, **arguments: calls.append((method, arguments))
        async def acall(method, **arguments):
            calls.append((method, arguments))
        module.acall = acall
        stead_client.install(module)
        module.memory.list("notes/2026/")
        module.memory.log("MEMORY.md", limit=5)
        module.memory.read(path="MEMORY.md")
        module.memory.edit(path="a.md", old_str="x", new_str="")
        await module.a.memory.append(path="a.md", text="y")
        module.recall.search("Kira", scope="here")
        module.recall.read(42, before=1)
        module.recall.image(42, 2)
        await module.a.recall.summaries()
        module.audio.attach(path="/tmp/voice.wav")
        await module.a.video.view(source_ref="sediment://file_test", start=3)
        module.reflection.settings()
        module.resident.settings(tailTokens=9000, revision="r1")
        module.resident.turn_off()
        module.runtime.info()
        module.agents.progress("halfway")
        self.assertEqual(calls, [
            ("memory.list", dict(dir="notes/2026/")), ("memory.log", dict(path="MEMORY.md", limit=5)),
            ("memory.read", dict(path="MEMORY.md")), ("memory.edit", dict(path="a.md", old_str="x", new_str="")),
            ("memory.append", dict(path="a.md", text="y")), ("recall.search", dict(query="Kira", scope="here")),
            ("recall.read", dict(message_id=42, before=1)), ("recall.image", dict(message_id=42, index=2)), ("recall.summaries", {}),
            ("audio.attach", dict(path="/tmp/voice.wav")),
            ("video.view", dict(source_ref="sediment://file_test", start=3)),
            ("reflection.settings", {}), ("resident.settings", dict(tailTokens=9000, revision="r1")),
            ("resident.turn_off", {}), ("runtime.info", {}), ("agents.progress", dict(text="halfway"))])
        calls.clear()
        with self.assertRaises(TypeError):
            module.memory.delete("a.md", path="b.md")
        self.assertEqual(calls, [])
        with self.assertRaises(TypeError):
            module.memory("x")
        with self.assertRaises(TypeError):
            module.recall("x")

    async def test_positional_arguments(self):
        import types
        import stead_client
        calls = []
        contract = {"name": "agents.send", "arguments": {"dedup_key": "", "recipient_id": "", "text": ""}}
        def call(method, /, **arguments):
            if method == "capabilities.describe":
                return contract
            calls.append((method, arguments))
        async def acall(method, /, **arguments):
            return call(method, **arguments)
        module = types.ModuleType("stead_fixture")
        module.call, module.acall = call, acall
        stead_client.install(module)
        module.memory.append("a.md", "line", message="why")
        module.memory.append("a.md", text="line")
        module.memory.write("a.md", "whole")
        module.memory.edit("a.md", "old", "new")
        module.memory.edit("a.md", old_str="old", new_str="new")
        module.jobs.cancel("j1")
        await module.a.memory.append("a.md", "line")
        self.assertEqual(calls, [
            ("memory.append", dict(path="a.md", text="line", message="why")), ("memory.append", dict(path="a.md", text="line")),
            ("memory.write", dict(path="a.md", content="whole")),
            ("memory.edit", dict(path="a.md", old_str="old", new_str="new")), ("memory.edit", dict(path="a.md", old_str="old", new_str="new")),
            ("jobs.cancel", dict(job_id="j1")), ("memory.append", dict(path="a.md", text="line"))])
        calls.clear()
        with self.assertRaisesRegex(TypeError, "memory.append got text both positionally and by keyword"):
            module.memory.append("a.md", "line", text="other")
        accepted = r"agents.send takes keyword arguments only: dedup_key; recipient_id; text. See stead.describe\('agents.send'\)"
        with self.assertRaisesRegex(TypeError, accepted):
            module.agents.send("child", "hello")
        with self.assertRaisesRegex(TypeError, accepted):
            await module.a.agents.send("child", "hello")
        with self.assertRaisesRegex(TypeError, "memory.append takes at most 2 positional arguments: path, text. All keyword arguments: "):
            module.memory.append("a.md", "line", "why")
        contract["arguments"] = {}
        with self.assertRaisesRegex(TypeError, "runtime.info takes no arguments"):
            module.runtime.info(1)
        self.assertEqual(calls, [])


if __name__ == "__main__":
    unittest.main()
