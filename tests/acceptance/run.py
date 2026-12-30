#!/usr/bin/env python3
"""Compiled-CLI acceptance journeys; stdlib only, no live credentials."""
import argparse
import ast
import base64
import contextlib
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import shutil
import signal
import sqlite3
import ssl
import stat
import subprocess
import sys
import tempfile
import time
import unittest

REPO = Path(__file__).resolve().parents[2]
DEFAULT_PYTHON = shutil.which("python3.13")


class CLIAcceptance(unittest.TestCase):
    binary = None
    python = None

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="stead-acceptance-")
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name).resolve()
        self.home = self.root / "home"
        # The executable still uses production engine/kernel/store. Only the
        # provider script is replaced, without changing production source.
        self.fixture_repo = self.root / "fixture-repo"
        (self.fixture_repo / "provider").mkdir(parents=True)
        (self.fixture_repo / "python").mkdir()
        shutil.copyfile(REPO / "tests/acceptance/fake_provider.py", self.fixture_repo / "provider/bridge.mjs")
        shutil.copyfile(REPO / "python/stead_repl.py", self.fixture_repo / "python/stead_repl.py")
        shutil.copytree(REPO / "python/stead_client", self.fixture_repo / "python/stead_client", ignore=shutil.ignore_patterns("__pycache__"))
        self.env = {key: value for key, value in os.environ.items() if key in {"PATH", "LANG", "TMPDIR", "TZ"}}
        self.env["HOME"] = str(self.root)
        self.env["KIMI_API_KEY"] = "synthetic-do-not-inherit"
        result = self.call("init", "--repo", str(self.fixture_repo), "--python", self.python, "--node", self.python, "--model", "fixture")
        self.assertEqual(result.returncode, 0, result.stderr)

    def call(self, command, *args, input=None):
        return subprocess.run([self.binary, command, "--home", str(self.home), *args], input=input, text=True, capture_output=True, env=self.env, timeout=15)

    def chat(self, payload, conversation=None):
        args = ["--message", json.dumps(payload)]
        if conversation:
            args += ["--conversation", conversation]
        return self.call("chat", *args)

    def conversation(self, result):
        match = re.search(r"Conversation: ([0-9a-f]+)", result.stderr)
        self.assertIsNotNone(match, result.stderr)
        return match[1]

    def rows(self, query, args=()):
        # A connection context ends a transaction but does not close the file.
        # Release SQLite locks before the next step can copy the home.
        with contextlib.closing(sqlite3.connect(self.home / "state.sqlite")) as db:
            return db.execute(query, args).fetchall()

    def test_fresh_conversation_and_reopen(self):
        first = self.chat({"mode": "echo"})
        self.assertEqual(first.returncode, 0, first.stderr)
        conversation = self.conversation(first)
        self.assertEqual(json.loads(first.stdout)["userCount"], 1)
        second = self.chat({"mode": "echo"}, conversation)
        self.assertEqual(second.returncode, 0, second.stderr)
        self.assertEqual(self.conversation(second), conversation)
        self.assertEqual(json.loads(second.stdout)["userCount"], 2)
        self.assertEqual(self.rows("SELECT role FROM messages WHERE conversation_id=? ORDER BY id", (conversation,)), [("user",), ("assistant",), ("user",), ("assistant",)])
        self.assertEqual(self.rows("SELECT status FROM runs"), [("completed",), ("completed",)])
        self.assertEqual(self.rows("PRAGMA integrity_check"), [("ok",)])

    def test_real_python_batch_and_persistent_interactive_namespace(self):
        capture = self.root / "requests.jsonl"
        payloads = [
            {"mode": "tool", "code": "answer = 40; answer", "capture": str(capture)},
            {"mode": "tool", "code": "import asyncio\nawait asyncio.sleep(0)\nanswer + 2", "capture": str(capture)},
        ]
        result = self.call("chat", input="\n".join([*(json.dumps(p) for p in payloads), "/exit", ""]))
        self.assertEqual(result.returncode, 0, result.stderr)
        answers = [json.loads(line[2:]) for line in result.stdout.splitlines() if line.startswith("> {")]
        self.assertEqual([a["results"][0]["value"] for a in answers], ["40", "42"])
        requests = [json.loads(line) for line in capture.read_text().splitlines()]
        self.assertEqual(len(requests), 4)
        self.assertEqual([m["role"] for m in requests[1]["messages"]], ["user", "assistant", "assistant", "tool"])
        tool = requests[1]["messages"][-1]
        self.assertEqual(tool["toolCallId"], requests[1]["messages"][-2]["toolCallId"])
        batch = self.chat({"mode": "batch", "codes": ["left=6", "left * 7"]})
        self.assertEqual(batch.returncode, 0, batch.stderr)
        self.assertEqual([r["value"] for r in json.loads(batch.stdout)["results"]], ["", "42"])

    def test_context_dump_holds_last_request_without_auth(self):
        (self.home / "memory/acceptance.md").write_text("# Synthetic root\n\nDUMP-MEMORY-MARKER\n")
        self.git_commit("acceptance.md")
        skill = self.home / "skills/dump-fixture"
        skill.mkdir(parents=True)
        (skill / "SKILL.md").write_text("---\nname: dump-fixture\ndescription: DUMP-SKILL-MARKER\n---\n\nBody.\n")
        result = self.chat({"mode": "echo", "note": "DUMP-USER-MARKER"})
        self.assertEqual(result.returncode, 0, result.stderr)
        conversation = self.conversation(result)
        dump_cli = lambda *args: subprocess.run([self.binary, "context", "dump", "--home", str(self.home), *args], text=True, capture_output=True, env=self.env, timeout=15)
        paths = [dump_cli("--conversation", conversation), dump_cli()]
        for listed in paths:
            self.assertEqual(listed.returncode, 0, listed.stderr)
        self.assertEqual(paths[0].stdout, paths[1].stdout)
        path = Path(paths[0].stdout.strip())
        self.assertEqual(path, self.home / "requests" / f"{conversation}.json")
        raw = path.read_text()
        dump = json.loads(raw)
        self.assertEqual((dump["provider"], dump["model"]), ("kimi-coding", "fixture"))
        self.assertIn("capturedAt", dump)
        system = dump["payload"]["system"][0]["text"]
        for marker in ("Current runtime facts", "DUMP-MEMORY-MARKER", "DUMP-SKILL-MARKER"):
            self.assertIn(marker, system)
        self.assertEqual([t["name"] for t in dump["payload"]["tools"]], ["python_repl"])
        self.assertIn("DUMP-USER-MARKER", dump["payload"]["messages"][-1]["text"])
        self.assertNotIn(self.env["KIMI_API_KEY"], raw)
        fetched = self.chat({"mode": "tool", "code": "import stead\nstead.context.dump()['path']"}, conversation)
        self.assertEqual(fetched.returncode, 0, fetched.stderr)
        self.assertEqual(json.loads(fetched.stdout)["results"][0]["value"], repr(str(path)))
        missing = dump_cli("--conversation", "0" * 32)
        self.assertNotEqual(missing.returncode, 0)

    def test_invalid_provider_outputs_do_not_dispatch_python(self):
        for mode in ("malformed", "eof", "error", "invalid_arguments", "invalid_tool", "wrong_id", "missing_result"):
            with self.subTest(mode=mode):
                result = self.chat({"mode": mode})
                self.assertNotEqual(result.returncode, 0, result.stdout)
                self.assertTrue(result.stderr.strip())
                conversation = self.conversation(result)
                self.assertEqual(self.rows("SELECT count(*) FROM messages WHERE conversation_id=? AND role='tool'", (conversation,)), [(0,)])
                self.assertEqual(self.rows("SELECT status FROM runs WHERE conversation_id=?", (conversation,)), [("failed",)])

    def test_duplicate_tool_ids_rejected_before_execution(self):
        marker = self.root / "must-not-execute"
        code = f"from pathlib import Path\nPath({str(marker)!r}).write_text('effect')"
        result = self.chat({"mode": "duplicate_ids", "code": code})
        self.assertNotEqual(result.returncode, 0, "impossible duplicate tool IDs were accepted")
        self.conversation(result)
        self.assertIn("duplicate", result.stderr.lower())
        self.assertFalse(marker.exists(), "invalid tool batch executed a side effect")

    def test_python_exception_is_persisted_not_fabricated_success(self):
        result = self.chat({"mode": "tool", "code": "raise ValueError('synthetic expected failure')"})
        self.assertEqual(result.returncode, 0, result.stderr)
        value = json.loads(result.stdout)["results"][0]
        self.assertIn("ValueError: synthetic expected failure", value["error"])
        self.assertEqual(value["value"], "")
        self.assertEqual(self.rows("SELECT count(*) FROM messages WHERE role='tool'"), [(1,)])

    def test_kernel_does_not_inherit_provider_credentials(self):
        result = self.chat({"mode": "tool", "code": "import os\n('KIMI_API_KEY' in os.environ, 'STEAD_AUTH_FILE' in os.environ)"})
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout)["results"][0]["value"], "(False, False)")

    def git_commit(self, *paths):
        memory = self.home / "memory"
        common = ["git", "-C", str(memory), "-c", "user.name=Acceptance Fixture", "-c", "user.email=acceptance@example.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=/dev/null"]
        for command in (["add", "--", *paths], ["commit", "-m", "Synthetic acceptance memory"]):
            result = subprocess.run([*common, *command], text=True, capture_output=True, env=self.env, timeout=10)
            self.assertEqual(result.returncode, 0, result.stderr)

    def test_committed_memory_only_and_nested_body_deferred(self):
        memory = self.home / "memory"
        core = memory / "acceptance.md"
        core.write_text("# Synthetic root\n\nACTIVE-ROOT-MARKER\n")
        draft = self.chat({"mode": "echo"})
        self.assertEqual(draft.returncode, 0, draft.stderr)
        self.assertNotIn("ACTIVE-ROOT-MARKER", json.loads(draft.stdout)["system"])
        nested = memory / "nested/acceptance.md"
        nested.parent.mkdir()
        nested.write_text("# Deferred\n\nDEFERRED-BODY-MARKER\n")
        self.git_commit("acceptance.md", "nested/acceptance.md")
        active = self.chat({"mode": "echo"})
        self.assertEqual(active.returncode, 0, active.stderr)
        system = json.loads(active.stdout)["system"]
        self.assertIn("ACTIVE-ROOT-MARKER", system)
        self.assertIn("- nested/\n  - acceptance.md — Deferred\n", system)
        self.assertNotIn("DEFERRED-BODY-MARKER", system)
        fetched = self.chat({"mode": "tool", "code": "import stead\nstead.call('memory.read', path='nested/acceptance.md')"})
        self.assertEqual(fetched.returncode, 0, fetched.stderr)
        self.assertIn("DEFERRED-BODY-MARKER", json.loads(fetched.stdout)["results"][0]["value"])

    def test_invalid_committed_memory_blocks_provider_dispatch(self):
        core = self.home / "memory/acceptance.md"
        core.write_text("x" * 20001)
        self.git_commit("acceptance.md")
        capture = self.root / "must-not-dispatch.jsonl"
        result = self.chat({"mode": "echo", "capture": str(capture)})
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse(capture.exists(), "invalid memory was dispatched")
        self.assertIn("memory", result.stderr)

    def test_checkpoint_recovers_data_and_notes_without_cell_replay(self):
        marker = self.root / "effect.txt"
        code = f"import pathlib, stead\npathlib.Path({str(marker)!r}).open('a').write('one effect\\n')\ndurable_data = {{'answer': 42}}\ndef unsupported_function():\n    return 99\nstead.call('session.notes.write', content='SYNTHETIC-SESSION-NOTE')\ndurable_data"
        first = self.chat({"mode": "tool", "code": code})
        self.assertEqual(first.returncode, 0, first.stderr)
        conversation = self.conversation(first)
        capture = self.root / "restored-requests.jsonl"
        second = self.chat({"mode": "tool", "code": "import stead\n(durable_data['answer'], 'unsupported_function' in globals(), stead.call('session.notes.read'))", "capture": str(capture)}, conversation)
        self.assertEqual(second.returncode, 0, second.stderr)
        value = json.loads(second.stdout)["results"][0]["value"]
        self.assertEqual(value, "(42, False, 'SYNTHETIC-SESSION-NOTE')")
        self.assertEqual(marker.read_text(), "one effect\n", "prior cell was replayed")
        # The first tool result from the restored kernel tells the next model
        # which names came back and which were lost.
        requests = [json.loads(line) for line in capture.read_text().splitlines()]
        self.assertEqual(len(requests), 2)
        tools = [m for m in requests[1]["messages"] if m["role"] == "tool"]
        notice = json.loads(tools[-1]["text"]).get("host_notice", "")
        self.assertTrue(notice.startswith("[python-state-restored]"), "checkpoint restore was not surfaced to model")
        restored, _, lost = notice.partition("Not restored")
        self.assertIn("durable_data", restored)
        self.assertIn("unsupported_function", lost)
        self.assertIn("No earlier cell was replayed", notice)

    def test_scheduler_capabilities_persist_controls_across_cli_restart(self):
        code = "import stead, datetime\ndurable_job = stead.call('jobs.schedule', name='synthetic-heartbeat', prompt='{\"mode\":\"echo\"}', kind='heartbeat', interval_seconds=3600, at=(datetime.datetime.now(datetime.timezone.utc)+datetime.timedelta(hours=1)).isoformat(), timezone='UTC')\nstead.call('jobs.pause', job_id=durable_job['ID'])"
        created = self.chat({"mode": "tool", "code": code})
        self.assertEqual(created.returncode, 0, created.stderr)
        self.assertEqual(json.loads(created.stdout)["results"][0]["error"], "")
        conversation = self.conversation(created)
        probe = self.chat({"mode": "tool", "code": "import stead\njob = next(j for j in stead.call('jobs.list') if j['ID'] == durable_job['ID'])\n(job['Enabled'], job['Kind'], job['Timezone'])"}, conversation)
        self.assertEqual(probe.returncode, 0, probe.stderr)
        self.assertEqual(json.loads(probe.stdout)["results"][0]["value"], "(False, 'heartbeat', 'UTC')")
        cancelled = self.chat({"mode": "tool", "code": "import stead\nstead.call('jobs.resume', job_id=durable_job['ID'])\nstead.call('jobs.cancel', job_id=durable_job['ID'])\njob = next(j for j in stead.call('jobs.list') if j['ID'] == durable_job['ID'])\n(job['Enabled'], job['Cancelled'], stead.call('jobs.occurrences', job_id=durable_job['ID']))"}, conversation)
        self.assertEqual(cancelled.returncode, 0, cancelled.stderr)
        self.assertEqual(json.loads(cancelled.stdout)["results"][0]["value"], "(False, True, [])")

    def test_subagent_capabilities_execute_and_collect(self):
        code = "import stead\nstead.call('agents.spawn', name='synthetic-child', prompt='{\"mode\":\"echo\"}')\nchildren = stead.call('agents.collect', timeout_ms=10000)\n(children[0]['name'], children[0]['status'], bool(children[0]['result']))"
        spawned = self.chat({"mode": "tool", "code": code})
        self.assertEqual(spawned.returncode, 0, spawned.stderr)
        result = self.tool_results(spawned)[0]
        self.assertEqual(result["error"], "")
        self.assertEqual(result["value"], "('synthetic-child', 'completed', True)")

    def memory_git(self, *args):
        result = subprocess.run(["git", "-C", str(self.home / "memory"), *args], text=True, capture_output=True, env=self.env, timeout=10)
        self.assertEqual(result.returncode, 0, result.stderr)
        return result.stdout.strip()

    def tool_results(self, result):
        # A child's completion wakes the parent; chat prints that background answer to stdout too.
        answers = [a for a in map(json.loads, result.stdout.splitlines()) if a["fixture"] == "tool-results"]
        self.assertEqual(len(answers), 1, result.stdout)
        return answers[0]["results"]

    def reflect(self, code, conversation=None):
        result = self.chat({"mode": "tool", "code": "import stead, json\n" + code}, conversation)
        self.assertEqual(result.returncode, 0, result.stderr)
        value = self.tool_results(result)[0]
        self.assertEqual(value["error"], "")
        return result, json.loads(ast.literal_eval(value["value"]))

    def test_reflection_run_auto_commits_and_advances_cursor(self):
        before = self.memory_git("rev-parse", "main")
        # The host settles and deletes the reflector child; wait on the durable run record.
        code = "import time\nrun = stead.call('reflection.run')\ndeadline = time.monotonic() + 10\nview = stead.call('reflection.settings')\nwhile view['active_run'] is not None and time.monotonic() < deadline:\n    time.sleep(0.02)\n    view = stead.call('reflection.settings')\njson.dumps({'run': run, 'view': view})"
        result, value = self.reflect(code)
        conversation = self.conversation(result)
        self.assertIsNone(value["view"]["active_run"])
        cursor = value["view"]["cursors"][conversation]
        self.assertEqual(cursor["last_status"], "committed")
        self.assertEqual(cursor["through_id"], value["run"]["through_id"])
        self.assertGreater(cursor["through_id"], 0)
        self.assertEqual(self.memory_git("log", "-1", "--format=%s", "main"), f"reflection({conversation[:8]}): record fixture fact")
        self.assertEqual(self.memory_git("rev-parse", "main"), cursor["last_revision"])
        self.assertNotEqual(cursor["last_revision"], before)
        self.assertIn("REFLECTED-MARKER", (self.home / "memory/reflected.md").read_text())

    def wait_file(self, path, process):
        deadline = time.monotonic() + 10
        while not path.exists() and time.monotonic() < deadline:
            if process.poll() is not None:
                self.fail("CLI exited before readiness: " + str(process.communicate()))
            time.sleep(0.01)
        self.assertTrue(path.exists(), "CLI never reached fixture readiness")

    def start_chat(self, payload):
        p = subprocess.Popen([self.binary, "chat", "--home", str(self.home), "--message", json.dumps(payload)], text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=self.env, start_new_session=True)
        def clean_process_group():
            try:
                os.killpg(p.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            p.wait(timeout=5)
        self.addCleanup(clean_process_group)
        return p

    def test_provider_cancel_is_durable_and_reusable(self):
        ready = self.root / "provider-ready"
        process = self.start_chat({"mode": "wait", "ready": str(ready)})
        self.wait_file(ready, process)
        process.send_signal(signal.SIGINT)
        stdout, stderr = process.communicate(timeout=10)
        self.assertNotEqual(process.returncode, 0)
        self.assertEqual(stdout, "")
        self.assertIn("canceled", stderr)
        self.assertEqual(self.rows("SELECT status FROM runs"), [("cancelled",)])
        later = self.chat({"mode": "echo"})
        self.assertEqual(later.returncode, 0, later.stderr)

    def test_kernel_cancel_fences_delayed_side_effect(self):
        ready = self.root / "kernel-ready"
        side_effect = self.root / "must-not-exist"
        code = f"import pathlib, time\npathlib.Path({str(ready)!r}).write_text('ready')\ntime.sleep(1)\npathlib.Path({str(side_effect)!r}).write_text('bad')"
        process = self.start_chat({"mode": "tool", "code": code})
        self.wait_file(ready, process)
        process.send_signal(signal.SIGINT)
        stdout, stderr = process.communicate(timeout=10)
        self.assertNotEqual(process.returncode, 0)
        self.assertEqual(stdout, "")
        self.assertIn("effects may have occurred", stderr)
        self.assertEqual(self.rows("SELECT status FROM runs"), [("cancelled",)])
        # A later cell waits beyond the old cell's effect deadline.
        later = self.chat({"mode": "tool", "code": "import time; time.sleep(1.1); 42"})
        self.assertEqual(later.returncode, 0, later.stderr)
        self.assertFalse(side_effect.exists(), "cancelled generation still executed")

    def test_interrupted_tool_history_resumes_same_conversation_without_replay(self):
        first = self.chat({"mode": "echo"})
        self.assertEqual(first.returncode, 0, first.stderr)
        conversation = self.conversation(first)
        ready = self.root / "interrupted-ready"
        side_effect = self.root / "must-not-replay"
        code = f"from pathlib import Path\nimport time, os\nPath({str(ready)!r}).write_text(str(os.getpid()))\ntime.sleep(60)\nPath({str(side_effect)!r}).write_text('bad')"
        payload = {"mode": "batch", "codes": [code, f"from pathlib import Path\nPath({str(side_effect)!r}).write_text('second call replayed')"]}
        process = subprocess.Popen([self.binary, "chat", "--home", str(self.home), "--conversation", conversation, "--message", json.dumps(payload)], text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=self.env, start_new_session=True)
        def clean():
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            process.wait(timeout=5)
        self.addCleanup(clean)
        self.wait_file(ready, process)
        kernel_pid = int(ready.read_text())
        def clean_kernel():
            try:
                os.killpg(kernel_pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
        self.addCleanup(clean_kernel)
        # Terminate owned CLI/provider group abruptly, without graceful finish.
        os.killpg(process.pid, signal.SIGKILL)
        process.communicate(timeout=10)
        capture = self.root / "resume-history.jsonl"
        resumed = self.chat({"mode": "echo", "capture": str(capture)}, conversation)
        self.assertEqual(resumed.returncode, 0, resumed.stderr)
        self.assertEqual(self.rows("SELECT status FROM runs WHERE conversation_id=? ORDER BY rowid", (conversation,)), [("completed",), ("interrupted",), ("completed",)])
        request = json.loads(capture.read_text().splitlines()[0])
        pending = set()
        for message in request["messages"]:
            if message["role"] == "assistant" and message.get("toolCallId"):
                pending.add(message["toolCallId"])
            elif message["role"] == "tool":
                self.assertIn(message["toolCallId"], pending)
                pending.remove(message["toolCallId"])
        self.assertFalse(pending, "resumed provider history contains unresolved tool call")
        tool_messages = [message for message in request["messages"] if message["role"] == "tool"]
        self.assertEqual(len(tool_messages), 2, "not all admitted batch calls were settled")
        self.assertTrue(all("interrupt" in m["text"].lower() or "unknown" in m["text"].lower() for m in tool_messages), "interrupted batch outcome was fabricated")
        self.assertFalse(side_effect.exists(), "uncertain cell replayed")

    def test_local_status_exclusive_owner_and_durable_stop(self):
        ready = self.root / "service-ready"
        process = self.start_chat({"mode": "wait", "ready": str(ready)})
        self.wait_file(ready, process)
        status = self.call("status", "--json")
        self.assertEqual(status.returncode, 0, status.stderr)
        live = json.loads(status.stdout.splitlines()[-1])
        self.assertTrue(live["running"])
        self.assertEqual(live["mode"], "chat")
        competing = self.chat({"mode": "echo"})
        self.assertNotEqual(competing.returncode, 0)
        self.assertIn("owner", competing.stderr)
        stop = self.call("stop")
        self.assertEqual(stop.returncode, 0, stop.stderr)
        self.assertEqual(json.loads(stop.stdout)["intent"], "stopped")
        process.communicate(timeout=10)
        stopped = self.call("status", "--json")
        self.assertEqual(stopped.returncode, 0, stopped.stderr)
        persisted = json.loads(stopped.stdout.splitlines()[-1])
        self.assertFalse(persisted["running"])
        self.assertEqual(persisted["intent"], "stopped")
        self.assertEqual(self.rows("SELECT status FROM runs"), [("cancelled",)])

    def test_restart_classifies_abandoned_run_without_replay(self):
        ready = self.root / "provider-ready"
        capture = self.root / "requests.jsonl"
        process = self.start_chat({"mode": "wait", "ready": str(ready), "capture": str(capture)})
        self.wait_file(ready, process)
        process.kill()
        process.communicate(timeout=10)
        self.assertEqual(self.rows("SELECT status FROM runs"), [("running",)])
        later = self.chat({"mode": "echo"})
        self.assertEqual(later.returncode, 0, later.stderr)
        self.assertEqual(self.rows("SELECT status FROM runs ORDER BY rowid"), [("interrupted",), ("completed",)])
        self.assertEqual(len(capture.read_text().splitlines()), 1, "abandoned input replayed")

    def host_request(self, socket_path, method, path, body=None):
        import http.client
        import socket as socketlib

        class UnixConnection(http.client.HTTPConnection):
            def connect(self):
                self.sock = socketlib.socket(socketlib.AF_UNIX, socketlib.SOCK_STREAM)
                self.sock.connect(socket_path)

        connection = UnixConnection("localhost", timeout=10)
        try:
            data = None if body is None else json.dumps(body)
            connection.request(method, path, body=data, headers={"Content-Type": "application/json"})
            response = connection.getresponse()
            return response.status, json.loads(response.read() or b"null")
        finally:
            connection.close()

    def check_shared_boards(self, socket_path, conversation, home):
        def request(method, route, body=None, expected=200):
            status, data = self.host_request(socket_path, method, "/v1/profiles/kira" + route, body)
            self.assertEqual(status, expected, data)
            return data

        code = """import stead
stead.board.source.create(name='count', python="open('runs', 'a').write('x'); print(42)", refresh=60)
stead.board.write(name='summary', html='<p>{{ total }}</p>', sources={'total': 'count'})
stead.board.write(html='<p>Preview</p>', source='count')"""
        receipt = request("POST", "/commands", {"request_id": "boards", "type": "input.submit", "conversation_id": conversation,
                          "payload": {"text": json.dumps({"mode": "tool", "code": code}), "mode": "follow_up"}}, 202)
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline and receipt.get("work_status") != "completed":
            time.sleep(0.05)
            receipt = request("GET", "/commands/boards")
        self.assertEqual(receipt.get("work_status"), "completed", receipt)
        self.assertEqual([b["scope"] for b in request("GET", "/boards")], ["global:summary"])
        self.assertEqual(self.host_request(socket_path, "GET", "/v1/profiles/default/boards"), (200, []))
        preview = "/boards/" + conversation
        dashboard = "/boards/global:summary"
        rev = request("GET", preview)["revision"]
        request("POST", preview + "/state", {"revision": rev, "state": {"tab": 3}})
        for path, want in [(dashboard, {"total": 42}), (preview, 42)]:
            board = request("GET", path)
            self.assertTrue(board["live"])
            self.assertNotIn("sources", board)
            while True:
                result = request("GET", path + "/data?revision=" + str(board["revision"]))
                if "data" in result or time.monotonic() >= deadline:
                    break
                time.sleep(0.05)
            self.assertEqual(result.get("data"), want, result)
        self.assertEqual(request("GET", preview)["state"], {"tab": 3})
        request("POST", dashboard + "/pin", {"pinned": True})
        self.assertEqual([bool(b.get("pinned")) for b in request("GET", "/boards")], [True])
        self.assertEqual((home / "sources/count/runs").read_text(), "x")

    def test_host_serves_two_profiles_through_the_api(self):
        import hashlib

        root = self.root / "stead-root"
        for profile in ("default", "kira", "leak"):
            result = subprocess.run([self.binary, "init", "--home", str(root / "agents" / profile), "--repo", str(self.fixture_repo), "--python", self.python, "--node", self.python, "--model", "fixture"], text=True, capture_output=True, env=self.env, timeout=15)
            self.assertEqual(result.returncode, 0, result.stderr)
        config = json.loads((root / "agents/kira/config.json").read_text())
        config["name"] = "Kira"
        (root / "agents/kira/config.json").write_text(json.dumps(config))
        # A reference field holding a pasted token must never reach any diagnostic.
        marker = "LEAKMARKER"
        config = json.loads((root / "agents/leak/config.json").read_text())
        config.update(ownerUserId="U1", workspaceId="T1", slack={"botTokenRef": f"xoxb-{marker}", "appTokenRef": f"xapp-{marker}"})
        (root / "agents/leak/config.json").write_text(json.dumps(config))
        (root / "host.json").write_text(json.dumps({"python": self.python, "node": self.python, "repository": str(self.fixture_repo)}))
        process = subprocess.Popen([self.binary, "host", "--root", str(root)], text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=self.env, start_new_session=True)

        def clean_process_group():
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            process.wait(timeout=5)
        self.addCleanup(clean_process_group)
        socket_path = f"/tmp/stead-{os.getuid()}/{hashlib.sha256(str(root.resolve()).encode()).hexdigest()}/control.sock"
        deadline = time.monotonic() + 30
        profiles = {}
        while time.monotonic() < deadline:
            if process.poll() is not None:
                self.fail("host exited: " + str(process.communicate()))
            if os.path.exists(socket_path):
                status, body = self.host_request(socket_path, "GET", "/v1/profiles")
                profiles = {p["id"]: p for p in body["profiles"]}
                if status == 200 and all(p.get("state") == "running" for p in profiles.values()) and len(profiles) == 3 and profiles["leak"]["slack"].get("error"):
                    break
            time.sleep(0.05)
        self.assertEqual({p: (v["name"], v["state"], v["mode"]) for p, v in profiles.items()}, {"default": ("Stead", "running", "harness"), "kira": ("Kira", "running", "harness"), "leak": ("Leak", "running", "harness")})
        answers = {}
        for profile in ("default", "kira"):
            base = f"/v1/profiles/{profile}"
            status, created = self.host_request(socket_path, "POST", base + "/commands", {"request_id": "create", "type": "conversation.create", "payload": {"name": profile}})
            self.assertEqual(status, 200, created)
            conversation = created["conversation_id"]
            status, receipt = self.host_request(socket_path, "POST", base + "/commands", {"request_id": "ask", "type": "input.submit", "conversation_id": conversation, "payload": {"text": json.dumps({"mode": "echo"}), "mode": "follow_up"}})
            self.assertEqual(status, 202, receipt)
            while time.monotonic() < deadline and receipt.get("work_status") != "completed":
                time.sleep(0.05)
                status, receipt = self.host_request(socket_path, "GET", base + "/commands/ask")
            self.assertEqual(receipt.get("work_status"), "completed", receipt)
            db = sqlite3.connect(root / "agents" / profile / "state.sqlite")
            rows = db.execute("SELECT text FROM messages WHERE conversation_id=? AND role='assistant'", (conversation,)).fetchall()
            db.close()
            answers[profile] = json.loads(rows[-1][0])["system"]
        self.assertTrue(answers["default"].startswith("You are Stead. You live in Stead, a personal-agent harness"))
        self.assertTrue(answers["kira"].startswith("You are Kira. You live in Stead, a personal-agent harness"))
        self.check_shared_boards(socket_path, conversation, root / "agents/kira")
        # An unqualified stead CLI run from kira's kernel targets kira's home, not agents/default.
        code = f"import subprocess\nsubprocess.run([{self.binary!r}, 'status'], capture_output=True, text=True).stdout"
        status, created = self.host_request(socket_path, "POST", "/v1/profiles/kira/commands", {"request_id": "create-cli", "type": "conversation.create", "payload": {"name": "cli"}})
        conversation = created["conversation_id"]
        status, receipt = self.host_request(socket_path, "POST", "/v1/profiles/kira/commands", {"request_id": "cli", "type": "input.submit", "conversation_id": conversation, "payload": {"text": json.dumps({"mode": "tool", "code": code}), "mode": "follow_up"}})
        self.assertEqual(status, 202, receipt)
        while time.monotonic() < deadline and receipt.get("work_status") != "completed":
            time.sleep(0.05)
            status, receipt = self.host_request(socket_path, "GET", "/v1/profiles/kira/commands/cli")
        db = sqlite3.connect(root / "agents/kira/state.sqlite")
        final = db.execute("SELECT text FROM messages WHERE conversation_id=? AND role='assistant' ORDER BY id DESC LIMIT 1", (conversation,)).fetchone()[0]
        db.close()
        self.assertIn(f"Home: {root / 'agents/kira'}", final)
        self.assertIn("Daemon API: reachable through the host", final)
        _, listed = self.host_request(socket_path, "GET", "/v1/profiles")
        _, root_status = self.host_request(socket_path, "GET", "/status")
        self.assertEqual(listed["profiles"][2]["slack"]["error"], "Slack token reference is malformed; want keychain:SERVICE")
        stop = subprocess.run([self.binary, "stop", "--home", str(root)], text=True, capture_output=True, env=self.env, timeout=15)
        self.assertEqual(stop.returncode, 0, stop.stderr)
        _, stderr = process.communicate(timeout=20)
        self.assertEqual(process.returncode, 0, stderr)
        diagnostics = json.dumps(listed) + json.dumps(root_status) + stderr + "".join(path.read_text() for path in root.glob("**/service/status.json"))
        self.assertNotIn(marker, diagnostics)


    def test_resident_owner_journey_through_profile_api(self):
        """R4: an empty profile creates its Resident, talks, pauses read-only across a restart and returns."""
        root = self.root / "stead-root"
        result = subprocess.run([self.binary, "init", "--home", str(root / "agents/default"), "--repo", str(self.fixture_repo), "--python", self.python, "--node", self.python, "--model", "fixture"], text=True, capture_output=True, env=self.env, timeout=15)
        self.assertEqual(result.returncode, 0, result.stderr)
        (root / "host.json").write_text(json.dumps({"python": self.python, "node": self.python, "repository": str(self.fixture_repo)}))
        calls = self.root / "provider-calls.jsonl"
        calls.touch()
        process, socket_path = self.launch_host(root, 1)

        def call(method, route, body=None):
            return self.host_request(socket_path, method, "/v1/profiles/default" + route, body)

        def ok(method, route, body=None, expected=200):
            status, data = call(method, route, body)
            self.assertEqual(status, expected, data)
            return data

        def refused(method, route, body, status, code):
            answer = call(method, route, body)
            self.assertEqual((answer[0], answer[1].get("code")), (status, code), answer)
            return answer[1]

        def completions():
            return [c for c in map(json.loads, calls.read_text().splitlines()) if c["method"] == "complete"]

        def submit(request, conversation, payload, epoch=None):
            body = {"text": json.dumps(payload), "mode": "follow_up"}
            if epoch is not None:
                body["resident_epoch"] = epoch
            return {"request_id": request, "type": "input.submit", "conversation_id": conversation, "payload": body}

        def settle(request, conversation, payload, epoch=None):
            receipt = ok("POST", "/commands", submit(request, conversation, payload, epoch), 202)
            deadline = time.monotonic() + 20
            while receipt.get("work_status") != "completed" and time.monotonic() < deadline:
                time.sleep(0.05)
                receipt = ok("GET", "/commands/" + request)
            self.assertEqual(receipt.get("work_status"), "completed", receipt)

        def messages(conversation):
            with contextlib.closing(sqlite3.connect(root / "agents/default/state.sqlite")) as db:
                return db.execute("SELECT id, role, text FROM messages WHERE conversation_id=? ORDER BY id", (conversation,)).fetchall()

        def runs(conversation):
            with contextlib.closing(sqlite3.connect(root / "agents/default/state.sqlite")) as db:
                return db.execute("SELECT id, status FROM runs WHERE conversation_id=? ORDER BY rowid", (conversation,)).fetchall()

        def listed(conversation):
            return next(c for c in ok("GET", "/conversations")["conversations"] if c["id"] == conversation)

        def mode(resident_id, epoch, target, confirm=True):
            return call("POST", "/resident/mode", {"id": resident_id, "epoch": epoch, "mode": target, "confirm": confirm})

        def wait_mode(target):
            deadline = time.monotonic() + 20
            while (state := ok("GET", "/resident"))["mode"] != target and time.monotonic() < deadline:
                time.sleep(0.05)
            self.assertEqual(state["mode"], target, state)
            return state

        # An empty profile: no Resident, only reads, and defaults to start from.
        self.assertTrue({"resident.manage", "resident.inspection", "owner.instructions"} <= set(self.host_request(socket_path, "GET", "/v1/info")[1]["capabilities"]))
        self.assertEqual(ok("GET", "/instructions"), {"text": ""})
        self.assertEqual(refused("GET", "/resident", None, 404, "not_found")["details"]["reason"], "no_resident")
        self.assertEqual(refused("GET", "/resident/inspection", None, 404, "not_found")["details"]["reason"], "no_resident")
        absent = ok("GET", "/resident/settings")
        self.assertEqual((absent["mode"], absent["epoch"], absent["revision"]), ("absent", 0, ""))
        self.assertIn("mergeFanIn", absent["settings"])
        self.assertEqual((absent["settings"]["prewarmDailyLimit"], absent["settings"]["prewarmMinutes"]), (0, 0))
        self.assertTrue(absent["instructions"])
        ordinary = ok("POST", "/commands", {"request_id": "ordinary", "type": "conversation.create", "payload": {"name": "Ordinary"}})["conversation_id"]
        settle("ordinary-1", ordinary, {"mode": "echo"})
        ordinary_history = messages(ordinary)

        # Owner instructions: save, refuse stale revision, and keep in state.sqlite for rollback checks.
        saved_inst = ok("POST", "/instructions", {"text": "OWNER-RULES-MARKER", "base": ""})
        self.assertEqual(saved_inst, {"text": "OWNER-RULES-MARKER"})
        refused("POST", "/instructions", {"text": "STALE-OVERWRITE", "base": ""}, 409, "conflict")
        self.assertEqual(ok("GET", "/instructions"), saved_inst)

        # Explicit create: exactly one Resident, On at epoch 1, and no model call.
        before_create = len(completions())
        settings = dict(absent["settings"], prompt="Speak plainly. RESIDENT-VOICE-MARKER")
        create = {"request_id": "resident", "type": "resident.create", "payload": {"name": "Resident", "provider": "anthropic", "model": "resident-fixture", "confirm_on": True, "settings": settings}}
        refused("POST", "/commands", {**create, "request_id": "unconfirmed", "payload": {**create["payload"], "confirm_on": False}}, 400, "invalid_request")
        created = ok("POST", "/commands", create)
        resident_id = created["conversation_id"]
        self.assertEqual((created["type"], created["status"], created.get("duplicate", False)), ("resident.create", "settled", False))
        again = ok("POST", "/commands", create)
        self.assertEqual((again["conversation_id"], again["duplicate"]), (resident_id, True))
        exists = refused("POST", "/commands", {**create, "request_id": "second"}, 409, "conflict")
        self.assertEqual(exists["details"], {"reason": "resident_exists", "resident_id": resident_id})
        self.assertEqual(len(completions()), before_create, "creating the Resident called a model")
        self.assertEqual((runs(resident_id), messages(resident_id)), ([], []))
        self.assertEqual(ok("GET", "/resident"), {"id": resident_id, "mode": "on", "epoch": 1})
        view = ok("GET", "/resident/settings")
        self.assertEqual((view["mode"], view["epoch"], view["settings"]), ("on", 1, settings))
        self.assertTrue(view["revision"])
        self.assertEqual((listed(resident_id)["writable"], listed(resident_id)["resident"]["mode"]), (True, "on"))

        # One local message stamped with the epoch; its reply is the selected Chat answer.
        settle("hello", resident_id, {"mode": "echo"}, epoch=1)
        chat = ok("GET", f"/conversations/{resident_id}/chat")
        inputs = [i for i in chat["items"] if i["kind"] == "input"]
        finals = [i for i in chat["items"] if i["kind"] == "final"]
        self.assertEqual([(i["audience"], i["outcome"]) for i in inputs], [("local", "replied")])
        self.assertEqual([i["audience"] for i in finals], ["local"])
        self.assertEqual(chat["local_reply"]["message_id"], finals[0]["message_id"])
        answer = json.loads(dict((m[0], m[2]) for m in messages(resident_id))[finals[0]["message_id"]])
        self.assertEqual(answer["userCount"], 1)
        self.assertIn("# Instructions from the owner\nOWNER-RULES-MARKER", answer["system"])
        self.assertIn("RESIDENT-VOICE-MARKER", answer["system"])
        self.assertLess(answer["system"].index("OWNER-RULES-MARKER"), answer["system"].index("RESIDENT-VOICE-MARKER"))
        self.assertEqual([(c["provider"], c["model"], c["conversation"]) for c in completions()[before_create:]], [("anthropic", "resident-fixture", resident_id)])
        inspection = ok("GET", "/resident/inspection")
        maintenance = inspection["maintenance"]
        self.assertEqual((maintenance["prewarm"], maintenance["prewarm_limit"], maintenance["prewarm_usage"]["attempts"]), ("unsupported", 0, 0))
        self.assertIsNone(maintenance["prewarm_next"])
        self.assertEqual((inspection["resident_id"], inspection["lifecycle"]["mode"], inspection["lifecycle"]["epoch"]), (resident_id, "on", 1))
        self.assertEqual([(r["status"], [(i["audience"], i["outcome"]) for i in r["inputs"]]) for r in inspection["runs"]["items"]], [("completed", [("local", "replied")])])
        history, resident_runs, model_calls = messages(resident_id), runs(resident_id), len(completions())

        # Off needs confirmation and the current epoch; then the Resident is strictly read-only.
        refused("POST", "/resident/mode", {"id": resident_id, "epoch": 1, "mode": "off", "confirm": False}, 400, "invalid_request")
        stale = mode(resident_id, 2, "off")
        self.assertEqual((stale[0], stale[1]["code"], stale[1]["details"]), (409, "stale_target", {"mode": "on", "epoch": "1"}))
        status, turned = mode(resident_id, 1, "off")
        self.assertEqual((status, turned["mode"] in ("stopping", "off")), (200, True), turned)
        self.assertEqual(wait_mode("off"), {"id": resident_id, "mode": "off", "epoch": 1})

        def strictly_read_only(epoch):
            refused("POST", "/commands", submit(f"off-stamped-{epoch}", resident_id, {"mode": "echo"}, epoch=epoch), 403, "read_only")
            refused("POST", "/commands", submit(f"off-plain-{epoch}", resident_id, {"mode": "echo"}), 403, "read_only")
            refused("POST", "/commands", {"request_id": f"off-model-{epoch}", "type": "model.set", "conversation_id": resident_id, "payload": {"provider": "anthropic", "model": "resident-fixture"}}, 403, "read_only")
            current = ok("GET", "/resident/settings")
            self.assertEqual((current["mode"], current["settings"]), ("off", settings))
            changed = dict(settings, autoReply=not settings["autoReply"])
            refused("POST", "/resident/settings", {"revision": current["revision"], "settings": changed, "preview": False}, 403, "read_only")
            self.assertEqual(ok("POST", "/resident/settings", {"revision": current["revision"], "settings": changed, "preview": True})["settings"], changed)
            self.assertEqual(ok("GET", "/resident/settings")["settings"], settings)
            self.assertEqual(listed(resident_id)["writable"], False)
            self.assertEqual(ok("GET", "/resident/inspection")["lifecycle"]["mode"], "off")
            self.assertEqual((messages(resident_id), runs(resident_id), len(completions())), (history, resident_runs, model_calls))

        strictly_read_only(1)
        settle("ordinary-2", ordinary, {"mode": "echo"})
        model_calls += 1

        # A service restart keeps Off; nothing catches up. `stead stop` would mark the host intentionally stopped.
        process.send_signal(signal.SIGTERM)
        process.wait(timeout=20)
        self.assertIn("service restart requested", (self.root / "host.log").read_text())
        process, socket_path = self.launch_host(root, 1)
        self.assertEqual(ok("GET", "/resident"), {"id": resident_id, "mode": "off", "epoch": 1})
        strictly_read_only(1)

        # On is an owner action at the read epoch, not a model call; the same history continues.
        status, turned = mode(resident_id, 1, "on")
        self.assertEqual((status, turned), (200, {"id": resident_id, "mode": "on", "epoch": 2}))
        self.assertEqual((messages(resident_id), runs(resident_id), len(completions())), (history, resident_runs, model_calls))
        refused("POST", "/commands", submit("stale-epoch", resident_id, {"mode": "echo"}, epoch=1), 403, "read_only")
        settle("welcome-back", resident_id, {"mode": "echo"}, epoch=2)
        self.assertEqual(messages(resident_id)[:len(history)], history)
        self.assertEqual(json.loads(messages(resident_id)[-1][2])["userCount"], 2)
        self.assertEqual(messages(ordinary)[:len(ordinary_history)], ordinary_history)
        self.assertEqual(len(messages(ordinary)), len(ordinary_history) + 2)
        self.assertEqual(ok("GET", "/resident/settings")["settings"], settings)

    def test_smaller_context_size_fits_long_conversations_at_their_next_run(self):
        """A hand-made 872k works while the provider is unreachable; going back to 272k compacts an ordinary conversation and folds a Resident."""
        root = self.root / "stead-root"
        home = root / "agents/default"
        result = subprocess.run([self.binary, "init", "--home", str(home), "--repo", str(self.fixture_repo), "--python", self.python, "--node", self.python, "--model", "fixture"], text=True, capture_output=True, env=self.env, timeout=15)
        self.assertEqual(result.returncode, 0, result.stderr)
        config = json.loads((home / "config.json").read_text())
        config["contextWindows"] = {"openai-codex/sized": 872000}
        (home / "config.json").write_text(json.dumps(config))
        (root / "host.json").write_text(json.dumps({"python": self.python, "node": self.python, "repository": str(self.fixture_repo)}))
        calls = self.root / "provider-calls.jsonl"
        calls.touch()
        _, socket_path = self.launch_host(root, 1)

        def ok(method, route, body=None, expected=200):
            status, data = self.host_request(socket_path, method, "/v1/profiles/default" + route, body)
            self.assertEqual(status, expected, data)
            return data

        def sized(answer):
            return next(m for m in answer["models"] if m["model"] == "sized")

        def settle(request, conversation, **payload):
            """Runs one input to its end; returns the model calls it made."""
            before = len(calls.read_text().splitlines())
            epoch = {"resident_epoch": 1} if conversation == resident else {}
            text = json.dumps({"mode": "reflected", **payload})  # a short fixed answer
            receipt = ok("POST", "/commands", {"request_id": request, "type": "input.submit", "conversation_id": conversation, "payload": {"text": text, "mode": "follow_up", **epoch}}, 202)
            deadline = time.monotonic() + 30
            while receipt.get("work_status") not in ("completed", "failed") and time.monotonic() < deadline:
                time.sleep(0.05)
                receipt = ok("GET", "/commands/" + request)
            self.assertEqual(receipt.get("work_status"), "completed", receipt)
            return [c for c in map(json.loads, calls.read_text().splitlines()[before:]) if c["method"] == "complete"]

        def messages(conversation):
            with contextlib.closing(sqlite3.connect(home / "state.sqlite")) as db:
                return db.execute("SELECT id, role, text FROM messages WHERE conversation_id=? ORDER BY id", (conversation,)).fetchall()

        # Unreachable provider: the hand-made size stands and there is no choice.
        self.assertEqual(sized(ok("GET", "/models/context")), {"provider": "openai-codex", "model": "sized", "current": 872000, "standard": 272000})
        resident = None
        ordinary = ok("POST", "/commands", {"request_id": "ordinary", "type": "conversation.create", "payload": {"name": "Ordinary", "provider": "openai-codex", "model": "sized"}})["conversation_id"]
        for i in range(5):
            made = settle(f"ordinary-{i}", ordinary, pad="o" * 100_000)
            self.assertEqual([(c["purpose"], c["contextWindow"]) for c in made], [(None, 872000)])
        self.assertGreater(made[0]["textBytes"], 272_000)  # an ordinary budget counts bytes

        # Published sizes: the hand-made one is the maximum.
        (self.root / "context-sizes.json").write_text(json.dumps([{"provider": "openai-codex", "id": "sized", "maximum": 872000}]))
        size = sized(ok("GET", "/models/context?refresh=true"))
        self.assertEqual((size["current"], size["maximum"]), (872000, 872000))
        settings = dict(ok("GET", "/resident/settings")["settings"], budgetTokens=700_000, tailTokens=600_000)
        resident = ok("POST", "/commands", {"request_id": "resident", "type": "resident.create", "payload": {"name": "Resident", "provider": "openai-codex", "model": "sized", "confirm_on": True, "settings": settings}})["conversation_id"]
        for i in range(9):
            foreground = [c for c in settle(f"resident-{i}", resident, pad="r" * 100_000) if c["purpose"] is None]
            self.assertEqual([c["contextWindow"] for c in foreground], [872000])
        self.assertGreater(foreground[0]["textBytes"] / 3, 272_000)  # a Resident's counts three bytes a token

        self.assertEqual(sized(ok("POST", "/models/context", {"provider": "openai-codex", "model": "sized", "size": "standard"}))["current"], 272000)
        self.assertFalse({"contextWindows", "contextMax"} & set(json.loads((home / "config.json").read_text())))
        histories = messages(ordinary), messages(resident)
        for conversation, bytes_per_token in ((ordinary, 1), (resident, 3)):
            made = settle(f"smaller-{conversation}", conversation)
            foreground = [c for c in made if c["purpose"] is None]
            self.assertEqual(len(foreground), 1, made)
            self.assertLess(foreground[0]["textBytes"] / bytes_per_token, 272_000)
            self.assertEqual({c["contextWindow"] for c in made}, {None}, "a request kept the larger size")
            self.assertIn("summary", [c["purpose"] for c in made])
        self.assertEqual((messages(ordinary)[:len(histories[0])], messages(resident)[:len(histories[1])]), histories, "stored history changed")

    def launch_host(self, root, profiles):
        """Starts `stead host --root root`; returns (process, socket path) once every profile runs."""
        import hashlib

        log_path = self.root / "host.log"
        host_log = log_path.open("a")
        self.addCleanup(host_log.close)
        process = subprocess.Popen([self.binary, "host", "--root", str(root)], stdout=host_log, stderr=subprocess.STDOUT, env=self.env, start_new_session=True)

        def clean_process_group():
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            process.wait(timeout=5)
        self.addCleanup(clean_process_group)
        socket_path = f"/tmp/stead-{os.getuid()}/{hashlib.sha256(str(root.resolve()).encode()).hexdigest()}/control.sock"
        deadline = time.monotonic() + 30
        while time.monotonic() < deadline:
            self.assertIsNone(process.poll(), "host exited: " + log_path.read_text()[-3000:])
            if os.path.exists(socket_path):
                status, body = self.host_request(socket_path, "GET", "/v1/profiles")
                if status == 200 and [p.get("state") for p in body["profiles"]] == ["running"] * profiles:
                    break
            time.sleep(0.05)
        return process, socket_path

    def start_coder_host(self):
        """A stead host with agents default and coder; returns ask/events runners for --agent coder."""
        root = self.root / "stead-root"
        for profile in ("default", "coder"):
            result = subprocess.run([self.binary, "init", "--home", str(root / "agents" / profile), "--repo", str(self.fixture_repo), "--python", self.python, "--node", self.python, "--model", "fixture"], text=True, capture_output=True, env=self.env, timeout=15)
            self.assertEqual(result.returncode, 0, result.stderr)
        (root / "host.json").write_text(json.dumps({"python": self.python, "node": self.python, "repository": str(self.fixture_repo)}))
        self.env["STEAD_ROOT"] = str(root)
        self.launch_host(root, 2)
        return lambda *args, input=None: subprocess.run([self.binary, "--agent", "coder", *args], input=input, text=True, capture_output=True, env=self.env, timeout=30)

    def test_ask_follow_amend_and_events_after(self):
        stead = self.start_coder_host()
        untimed = lambda text: re.sub(r"(?m)^\[\d\d:\d\d:\d\d\] ", "", text).splitlines()
        work = self.root / "work"
        work.mkdir()
        ready, release = self.root / "tool-ready", self.root / "tool-release"
        code = f"import pathlib, time, os\npathlib.Path({str(ready)!r}).write_text(os.getcwd())\nwhile not pathlib.Path({str(release)!r}).exists():\n    time.sleep(0.05)\n40 + 2"
        log_path = self.root / "follow.log"
        log = log_path.open("w")
        self.addCleanup(log.close)
        follower = subprocess.Popen([self.binary, "ask", "--agent", "coder", "--name", "task-1", "--cwd", str(work), "--follow", "-v", json.dumps({"mode": "tool", "code": code})], text=True, stdout=log, stderr=subprocess.STDOUT, env=self.env, start_new_session=True)
        self.addCleanup(lambda: follower.poll() is None and follower.kill())
        deadline = time.monotonic() + 15
        while not ready.exists() and follower.poll() is None and time.monotonic() < deadline:
            time.sleep(0.02)
        self.assertTrue(ready.exists(), log_path.read_text())
        self.assertEqual(ready.read_text(), str(work))
        # A second ask to the working conversation is delivered mid-run and returns at once with one line.
        amend = stead("ask", "--name", "task-1", "-", input=json.dumps({"mode": "echo"}))
        self.assertEqual(amend.returncode, 0, amend.stdout + amend.stderr)
        self.assertEqual(len(amend.stdout.splitlines()), 1, amend.stdout)
        self.assertIn("mode steer", amend.stdout)
        release.write_text("go")
        self.assertEqual(follower.wait(timeout=30), 0)
        timed = log_path.read_text().splitlines()
        self.assertTrue(all(re.match(r"\[\d\d:\d\d:\d\d\] ", line) for line in timed if not line.startswith("  ")), timed)
        lines = untimed(log_path.read_text())
        self.assertEqual(lines[-1], "DONE", lines)
        self.assertTrue(lines[0].startswith("accepted: conversation "), lines)
        kinds = [m[1] for line in lines if (m := re.match(r"(input|tool|coder): ", line))]
        self.assertEqual(kinds, ["input", "tool", "input", "coder"], lines)
        # The steered input reached the same run: the echo counts both user messages.
        self.assertIn('"userCount": 2', [line for line in lines if line.startswith("coder: ")][-1])
        cursor = int(lines[-2].removeprefix("cursor: "))
        # Reattach: everything after cursor 0 as JSON lines, then nothing after the last cursor.
        replay = stead("events", "--name", "task-1", "--after", "0", "--json")
        self.assertEqual(replay.returncode, 0, replay.stderr)
        events = [json.loads(line) for line in replay.stdout.splitlines()]
        self.assertTrue(all({"type", "time", "cursor", "text"} <= e.keys() for e in events), events)
        self.assertEqual([e["type"] for e in events], ["agent", "end"])
        self.assertEqual((events[-1]["state"], events[-1]["cursor"], events[-1]["text"]), ("done", cursor, "DONE"))
        self.assertIn('"fixture": "echo"', events[-1]["answer"])
        tail = stead("events", "--name", "task-1", "--after", str(cursor))
        self.assertEqual((tail.returncode, untimed(tail.stdout)), (0, [f"cursor: {cursor}", "DONE"]))
        # Follow waits for a subagent and the root turn its completion wakes.
        spawn = "import stead\nstead.call('agents.spawn', name='helper', prompt='{\"mode\":\"echo\"}')"
        child = stead("ask", "--name", "task-1", "--follow", json.dumps({"mode": "tool", "code": spawn}))
        self.assertEqual(child.returncode, 0, child.stdout + child.stderr)
        lines = untimed(child.stdout)
        self.assertIn("child helper started", lines)
        self.assertLess(lines.index("child helper done"), max(i for i, line in enumerate(lines) if line.startswith("coder: ")), lines)
        self.assertEqual(lines[-1], "DONE")
        failed = stead("ask", "--name", "task-2", "--follow", json.dumps({"mode": "error"}))
        self.assertEqual(failed.returncode, 1, failed.stdout + failed.stderr)
        self.assertTrue(untimed(failed.stdout)[-1].startswith("FAILED: last run failed: "), failed.stdout)
        self.assertIn("controlled provider failure", failed.stdout)
        usage = stead("ask", "--name", "a", "--conversation", "b", "hi")
        self.assertEqual(usage.returncode, 2, usage.stderr)
        # A follower stopped by a signal still ends with FAILED; --stop cancels the run.
        ready = self.root / "provider-ready"
        waiting = subprocess.Popen([self.binary, "--agent", "coder", "ask", "--name", "task-3", "--follow", json.dumps({"mode": "wait", "ready": str(ready)})], text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, env=self.env, start_new_session=True)
        self.addCleanup(lambda: waiting.poll() is None and waiting.kill())
        deadline = time.monotonic() + 15
        while not ready.exists() and waiting.poll() is None and time.monotonic() < deadline:
            time.sleep(0.02)
        self.assertTrue(ready.exists())
        self.assertEqual(stead("tasks", "--name", "task-3").stdout.splitlines()[1].split()[0], "working")
        waiting.terminate()
        output, _ = waiting.communicate(timeout=10)
        self.assertEqual(waiting.returncode, 1, output)
        self.assertTrue(untimed(output)[-1].startswith("FAILED: follower stopped by a signal"), output)
        stop = stead("ask", "--stop", "--name", "task-3")
        self.assertEqual(stop.returncode, 0, stop.stdout + stop.stderr)
        self.assertTrue(stop.stdout.startswith("stopped: active_run, "), stop.stdout)
        after_stop = stead("events", "--name", "task-3")
        self.assertEqual((after_stop.returncode, untimed(after_stop.stdout)[-1]), (1, "FAILED: stopped"))
        listed = [json.loads(line) for line in stead("tasks", "--json").stdout.splitlines()]
        self.assertEqual({t["name"]: t["state"] for t in listed}, {"task-1": "idle", "task-2": "failed", "task-3": "failed"})
        self.assertEqual(listed[0]["name"], "task-3")

    def test_deliver_admits_a_channel_message_once_as_non_owner_work(self):
        stead = self.start_coder_host()
        untimed = lambda text: re.sub(r"(?m)^\[\d\d:\d\d:\d\d\] ", "", text).splitlines()
        ready, release = self.root / "deliver-ready", self.root / "deliver-release"
        code = f"import pathlib, time\npathlib.Path({str(ready)!r}).write_text('ready')\nwhile not pathlib.Path({str(release)!r}).exists():\n    time.sleep(0.05)"
        busy = stead("ask", "--name", "inbox", json.dumps({"mode": "tool", "code": code}))
        self.assertEqual(busy.returncode, 0, busy.stdout + busy.stderr)
        deadline = time.monotonic() + 15
        while not ready.exists() and time.monotonic() < deadline:
            time.sleep(0.02)
        self.assertTrue(ready.exists())
        # While the conversation works the message waits as follow-up work; a repeat admits nothing.
        first = stead("deliver", "--channel", "mail", "--name", "inbox", "--id", "<m1@example.com>", "--from", "bob", "-", input="hello")
        self.assertEqual(first.returncode, 0, first.stdout + first.stderr)
        again = stead("deliver", "--channel", "mail", "--name", "inbox", "--id", "<m1@example.com>", "--from", "bob", "hello")
        self.assertEqual(again.returncode, 0, again.stdout + again.stderr)
        (line,), (repeat,) = untimed(first.stdout), untimed(again.stdout)
        self.assertRegex(line, r'^accepted: conversation \S+ name "inbox" cwd \S+ work \S+ mode follow_up$')
        self.assertEqual(repeat, line + " duplicate")
        # A repeat aimed at another conversation is the same duplicate and creates nothing.
        moved = stead("deliver", "--channel", "mail", "--name", "elsewhere", "--id", "<m1@example.com>", "--json", "hello")
        self.assertEqual(moved.returncode, 0, moved.stdout + moved.stderr)
        receipt = json.loads(moved.stdout)
        self.assertEqual((receipt["name"], receipt["duplicate"], receipt["work_id"]), ("inbox", True, line.split(" work ")[1].split()[0]))
        self.assertNotIn("elsewhere", stead("tasks").stdout)
        release.write_text("go")
        done = stead("events", "--name", "inbox", "--after", "0", "--follow", "-v", "--json")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        events = [json.loads(line) for line in done.stdout.splitlines()]
        channel = [e for e in events if e["type"] == "event" and e["source"] == "channel"]
        self.assertEqual(len(channel), 1, events)
        self.assertTrue(channel[0]["text"].startswith("[channel mail from bob (external)]\nreply: local - "), channel)
        self.assertEqual(stead("deliver", "--channel", "mail", "--name", "inbox", "hello").returncode, 2)

    def test_reminder_due_while_off_waits_for_the_owner_and_runs_no_model(self):
        root = self.root / "stead-root"
        result = subprocess.run([self.binary, "init", "--home", str(root / "agents/default"), "--repo", str(self.fixture_repo), "--python", self.python, "--node", self.python, "--model", "fixture"], text=True, capture_output=True, env=self.env, timeout=15)
        self.assertEqual(result.returncode, 0, result.stderr)
        (root / "host.json").write_text(json.dumps({"python": self.python, "node": self.python, "repository": str(self.fixture_repo)}))
        process, socket_path = self.launch_host(root, 1)
        base = "/v1/profiles/default"

        def command(request_id, kind, payload, conversation=None):
            body = {"request_id": request_id, "type": kind, "payload": payload}
            if conversation:
                body["conversation_id"] = conversation
            status, receipt = self.host_request(socket_path, "POST", base + "/commands", body)
            self.assertIn(status, (200, 202), receipt)
            return receipt

        def completed(request_id):
            deadline = time.monotonic() + 30
            while time.monotonic() < deadline:
                receipt = self.host_request(socket_path, "GET", base + "/commands/" + request_id)[1]
                if receipt.get("work_status") == "completed":
                    return
                time.sleep(0.05)
            self.fail(receipt)

        def snapshot():
            return self.host_request(socket_path, "GET", f"{base}/conversations/{conversation}/snapshot")[1]

        conversation = command("create", "conversation.create", {"name": "reminded"})["conversation_id"]
        code = """import datetime, stead
at = (datetime.datetime.now().astimezone() + datetime.timedelta(seconds=2)).isoformat(timespec='seconds')
first = stead.reminders.create(text='renew the certificate', at=at)
again = stead.reminders.create(text='renew the certificate', at=at)
assert first['id'] == again['id'] and again['existing']"""
        command("ask", "input.submit", {"text": json.dumps({"mode": "tool", "code": code}), "mode": "follow_up"}, conversation)
        completed("ask")
        before = snapshot()
        self.assertEqual([r["step"]["status"] for r in before["rows"] if r["kind"] == "step"], ["ok"], before)
        os.killpg(process.pid, signal.SIGKILL)
        process.wait(timeout=5)
        os.unlink(socket_path)
        time.sleep(3)
        process, socket_path = self.launch_host(root, 1)
        deadline = time.monotonic() + 20
        while time.monotonic() < deadline and not snapshot()["conversation"].get("reminders"):
            time.sleep(0.1)
        time.sleep(1)
        shown = snapshot()
        (reminder,) = shown["conversation"]["reminders"]
        self.assertEqual(reminder["text"], "renew the certificate")
        # Being shown and being read started nothing and wrote no message.
        self.assertEqual([r["id"] for r in shown["rows"]], [r["id"] for r in before["rows"]])
        self.assertEqual(shown["conversation"]["last_run"]["id"], before["conversation"]["last_run"]["id"])
        for request_id in ("kick", "kick-again"):
            command(request_id, "reminder.kick_off", {"reminder_id": reminder["id"], "revision": reminder["revision"], "mode": "follow_up"}, conversation)
        completed("kick")
        after = snapshot()
        self.assertNotIn("reminders", after["conversation"])
        self.assertEqual([r["text"]["text"] for r in after["rows"][len(shown["rows"]):] if r["kind"] == "user"], ["Let's do this: renew the certificate"])

    def test_follow_ends_only_when_the_daemon_reports_the_subtree_settled(self):
        stead = self.start_coder_host()
        untimed = lambda text: re.sub(r"(?m)^\[\d\d:\d\d:\d\d\] ", "", text).splitlines()
        coder = self.root / "stead-root/agents/coder"

        def follow(name, payload, *flags):
            log = (self.root / f"{name}.log").open("w+")
            self.addCleanup(log.close)
            process = subprocess.Popen([self.binary, "--agent", "coder", "ask", "--name", name, "--follow", *flags, json.dumps(payload)], text=True, stdout=log, stderr=subprocess.STDOUT, env=self.env, start_new_session=True)
            self.addCleanup(lambda: process.poll() is None and process.kill())
            return process, log

        def output(log):
            log.seek(0)
            return untimed(log.read())

        def wait_for(condition, message):
            deadline = time.monotonic() + 20
            while not condition():
                self.assertLess(time.monotonic(), deadline, message)
                time.sleep(0.05)

        def executions(status):
            with contextlib.closing(sqlite3.connect(coder / "processes/processes.sqlite")) as db:
                return [row[0] for row in db.execute("SELECT command FROM executions WHERE status=? ORDER BY created_ns", (status,))]

        # A subagent's completion notice held back past any client pause: no DONE until it is admitted.
        tasks_db = sqlite3.connect(coder / "tasks.sqlite", isolation_level=None)
        self.addCleanup(tasks_db.close)
        tasks_db.execute("CREATE TRIGGER hold_notice BEFORE INSERT ON work WHEN NEW.dedup_key LIKE 'completion:%' BEGIN SELECT RAISE(ABORT, 'held by test'); END")
        spawn = "import stead\nstead.call('agents.spawn', name='helper', prompt='{\"mode\":\"echo\"}')"
        process, log = follow("held", {"mode": "tool", "code": spawn})
        wait_for(lambda: "child helper done" in output(log), "subagent never finished")
        time.sleep(3)
        self.assertIsNone(process.poll(), output(log))
        tasks_db.execute("DROP TRIGGER hold_notice")
        self.assertEqual(process.wait(timeout=20), 0, output(log))
        lines = output(log)
        self.assertEqual(lines[-1], "DONE")
        answers = [i for i, line in enumerate(lines) if line.startswith("coder: ")]
        self.assertGreater(answers[-1], lines.index("child helper done"), lines)  # the woken turn is in the log
        # A descendant's shell still running holds the follow; its completion wakes the subagent and the root.
        started = time.monotonic()
        nested = json.dumps({"mode": "tool", "code": "bash('sleep 4')"})
        spawn = f"import stead\nstead.call('agents.spawn', name='builder', prompt={nested!r})"
        process, log = follow("nested", {"mode": "tool", "code": spawn}, "-v")
        self.assertEqual(process.wait(timeout=30), 0, output(log))
        self.assertGreaterEqual(time.monotonic() - started, 4, output(log))
        self.assertEqual(executions("running"), [])
        self.assertEqual(stead("tasks", "--name", "nested").stdout.splitlines()[1].split()[0], "idle")
        # An answer past the transcript bound arrives whole.
        process, log = follow("long", {"mode": "tool", "code": "'x' * 20000 + 'END-OF-ANSWER'"}, "--json")
        self.assertEqual(process.wait(timeout=20), 0, output(log))
        events = [json.loads(line) for line in output(log)]
        agent = [e for e in events if e["type"] == "agent"][-1]
        self.assertIn("END-OF-ANSWER", agent["text"])
        self.assertIn("END-OF-ANSWER", events[-1]["answer"])
        # Every row carries its own cursor: reattaching after it never shows it again.
        replay = stead("events", "--name", "long", "--after", str(agent["cursor"]), "--json")
        self.assertEqual([e["type"] for e in map(json.loads, replay.stdout.splitlines())], ["end"])
        # --cwd must match on every reuse path, symlinks resolved.
        work = self.root / "work"
        work.mkdir()
        link = self.root / "work-link"
        link.symlink_to(work)
        created = stead("ask", "--name", "dir", "--cwd", str(link), json.dumps({"mode": "echo"}))
        self.assertEqual(created.returncode, 0, created.stderr)
        self.assertEqual(stead("ask", "--name", "dir", "--cwd", str(work), json.dumps({"mode": "echo"})).returncode, 0)
        conversation = created.stdout.split("conversation ", 1)[1].split()[0]
        wrong = stead("ask", "--conversation", conversation, "--cwd", str(self.root), json.dumps({"mode": "echo"}))
        self.assertEqual(wrong.returncode, 1)
        self.assertIn("works in", wrong.stderr)
        # /goal goes through the daemon as a goal, never as text; its words act on it.
        goal = stead("ask", "--name", "goal", "--follow", "/goal Ship it\nuntil the tests pass")
        self.assertEqual(goal.returncode, 0, goal.stdout + goal.stderr)
        shown = stead("ask", "--name", "goal", "/goal")
        self.assertIn("the agent waits for you", shown.stdout, shown.stderr)
        self.assertIn("Ship it\nuntil the tests pass", shown.stdout)
        second = stead("ask", "--name", "goal", "/goal another")
        self.assertEqual(second.returncode, 1)
        self.assertIn("/goal clear", second.stderr)
        self.assertIn("paused by you", stead("ask", "--name", "goal", "/goal pause").stdout)
        self.assertEqual(stead("ask", "--name", "goal", "/goal clear").stdout, "goal cleared\n")
        self.assertIn("No goal here", stead("ask", "--name", "goal", "/goal").stdout)
        self.assertEqual(stead("ask", "/goal").returncode, 2)
        # --stop of background work: an ordinary shell after the turn ended; a persistent one survives.
        code = "bash('sleep 30 # ordinary')\nbash('sleep 31 # persistent', persistent=True)"
        process, log = follow("background", {"mode": "tool", "code": code}, "-v")
        wait_for(lambda: "status: working (shells)" in output(log), "background phase never reached")
        stop = stead("ask", "--stop", "--name", "background")
        self.assertEqual(stop.returncode, 0, stop.stdout + stop.stderr)
        self.assertEqual(process.wait(timeout=20), 1, output(log))
        self.assertEqual(output(log)[-1], "FAILED: stopped")
        self.assertEqual(executions("running"), ["sleep 31 # persistent"])
        # --stop of a subagent still running after its parent's turn ended.
        spawn = "import stead\nstead.call('agents.spawn', name='slow', prompt='{\"mode\":\"wait\"}')"
        process, log = follow("child-running", {"mode": "tool", "code": spawn})
        wait_for(lambda: "child slow started" in output(log) and any(line.startswith("coder: ") for line in output(log)), "parent turn never ended")
        stop = stead("ask", "--stop", "--name", "child-running")
        self.assertEqual(stop.returncode, 0, stop.stdout + stop.stderr)
        self.assertIn("subagents", stop.stdout)
        self.assertEqual(process.wait(timeout=20), 1, output(log))
        self.assertEqual(output(log)[-2:], ["cursor: " + output(log)[-2].removeprefix("cursor: "), "FAILED: stopped"])
        self.assertEqual(stead("tasks", "--name", "child-running").stdout.splitlines()[1].split()[0], "failed")
        # A settled task: nothing to stop, nothing changed (its finished subagent keeps its status).
        process, log = follow("settled", {"mode": "tool", "code": "import stead\nstead.call('agents.spawn', name='finished', prompt='{\"mode\":\"echo\"}')"})
        self.assertEqual(process.wait(timeout=20), 0, output(log))
        before = stead("events", "--name", "settled", "--after", "0", "--json").stdout
        nothing = stead("ask", "--stop", "--name", "settled")
        self.assertEqual((nothing.returncode, nothing.stdout), (0, "nothing to stop\n"), nothing.stderr)
        self.assertEqual(stead("tasks", "--name", "settled").stdout.splitlines()[1].split()[0], "idle")
        after = stead("events", "--name", "settled", "--after", "0", "--json").stdout
        self.assertEqual(len(before.splitlines()), len(after.splitlines()))
        with contextlib.closing(sqlite3.connect(coder / "tasks.sqlite")) as db, db:
            self.assertEqual(db.execute("SELECT status FROM agents WHERE name='finished'").fetchall(), [("completed",)])
        done_after_stop = stead("events", "--name", "settled")
        self.assertEqual((done_after_stop.returncode, untimed(done_after_stop.stdout)[-1]), (0, "DONE"))
        # Unrelated writes during the stop make observations inconclusive: never a state change.
        import threading
        noise_stop = threading.Event()

        def noise():
            with contextlib.closing(sqlite3.connect(coder / "state.sqlite", timeout=10, isolation_level=None)) as db:
                db.execute("CREATE TABLE IF NOT EXISTS test_noise(n INTEGER)")
                while not noise_stop.wait(0.002):
                    db.execute("INSERT INTO test_noise VALUES (1)")
        writer = threading.Thread(target=noise)
        writer.start()
        try:
            noisy = stead("ask", "--stop", "--name", "settled")
        finally:
            noise_stop.set()
            writer.join()
        self.assertIn(noisy.returncode, (0, 1), noisy.stdout + noisy.stderr)
        if noisy.returncode:
            self.assertIn("stop: state changing, retry", noisy.stderr, (self.root / "host.log").read_text()[-3000:])
        else:
            self.assertEqual(noisy.stdout, "nothing to stop\n")
        still_done = stead("events", "--name", "settled")
        self.assertEqual((still_done.returncode, untimed(still_done.stdout)[-1]), (0, "DONE"))
        with contextlib.closing(sqlite3.connect(coder / "state.sqlite")) as db:
            settled_id = output(log)[0].split("conversation ", 1)[1].split()[0]
            self.assertEqual(db.execute("SELECT COUNT(*) FROM state WHERE key=?", ("host/v1/stopped/" + settled_id,)).fetchone()[0], 0)
        # A running grandchild under a waiting child, behind more finished children than any listing bound.
        grand = json.dumps({"mode": "tool", "code": "import stead\nstead.call('agents.spawn', name='grand', prompt='{\"mode\":\"wait\"}')"})
        spawn = f"import stead\nstead.call('agents.spawn', name='middle', prompt={grand!r})"
        process, log = follow("deep", {"mode": "tool", "code": spawn})
        wait_for(lambda: "child middle waiting" in output(log), "middle never waited")
        root_id = output(log)[0].split("conversation ", 1)[1].split()[0]
        with contextlib.closing(sqlite3.connect(coder / "tasks.sqlite")) as db, db:
            db.executemany("INSERT INTO agents(id,parent_id,name,status,result) VALUES(?,?,?,'completed','old result')", [(f"old-{i:03}", root_id, f"old-{i:03}") for i in range(300)])
        def grand_status():
            with contextlib.closing(sqlite3.connect(coder / "tasks.sqlite")) as db, db:
                return db.execute("SELECT status FROM agents WHERE name='grand'").fetchone()
        wait_for(lambda: grand_status() == ("running",), "grandchild never ran")
        stop = stead("ask", "--stop", "--name", "deep")
        self.assertEqual(stop.returncode, 0, stop.stdout + stop.stderr)
        self.assertIn("subagents", stop.stdout)
        self.assertEqual(process.wait(timeout=20), 1, output(log))  # the attached follower
        self.assertEqual(output(log)[-1], "FAILED: stopped")
        with contextlib.closing(sqlite3.connect(coder / "tasks.sqlite")) as db, db:
            statuses = dict(db.execute("SELECT name, status FROM agents WHERE name IN ('middle','grand')").fetchall())
            untouched = db.execute("SELECT COUNT(*) FROM agents WHERE parent_id=? AND status='completed' AND result='old result'", (root_id,)).fetchone()[0]
        self.assertEqual((statuses, untouched), ({"middle": "cancelled", "grand": "cancelled"}, 300))
        after_stop = stead("events", "--name", "deep")
        self.assertEqual((after_stop.returncode, untimed(after_stop.stdout)[-1]), (1, "FAILED: stopped"))

    def test_phone_pairing_survives_restart_and_ends_with_revoke(self):
        root = self.root / "phone-root"
        phone_dir = Path(str(root) + ".phone")
        self.addCleanup(lambda: shutil.rmtree(phone_dir, ignore_errors=True))
        for profile in ("default", "kira"):
            result = subprocess.run([self.binary, "init", "--home", str(root / "agents" / profile), "--repo", str(self.fixture_repo), "--python", self.python, "--node", self.python, "--model", "fixture"], text=True, capture_output=True, env=self.env, timeout=15)
            self.assertEqual(result.returncode, 0, result.stderr)
        (root / "host.json").write_text(json.dumps({"python": self.python, "node": self.python, "repository": str(self.fixture_repo)}))

        def phone_cmd(*args):
            return subprocess.run([self.binary, "phone", *args, "--root", str(root)], text=True, capture_output=True, env=self.env, timeout=15)

        def phone_status():
            result = phone_cmd("status", "--json")
            self.assertEqual(result.returncode, 0, result.stderr)
            return json.loads(result.stdout)

        def stop_host(process):
            if process.poll() is not None:
                return
            try:
                os.killpg(process.pid, signal.SIGTERM)
            except ProcessLookupError:
                return
            process.wait(timeout=15)

        def make_phone(qr_text):
            qr = json.loads(qr_text)
            self.assertEqual((qr["v"], qr["host"]), (1, "127.0.0.1"))
            pin = base64.b64decode(qr["pin"])
            key_path = self.root / "phone-key.pem"
            subprocess.run(["openssl", "ecparam", "-name", "prime256v1", "-genkey", "-noout", "-out", str(key_path)], check=True, capture_output=True, env=self.env, timeout=10)
            pub_der = subprocess.run(["openssl", "ec", "-in", str(key_path), "-pubout", "-outform", "DER"], check=True, capture_output=True, env=self.env, timeout=10).stdout
            public = pub_der[-65:]
            self.assertEqual((len(public), public[0]), (65, 0x04))
            device_id = hashlib.sha256(public).digest()
            context = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
            context.check_hostname = False
            context.verify_mode = ssl.CERT_NONE
            context.minimum_version = ssl.TLSVersion.TLSv1_3
            context.maximum_version = ssl.TLSVersion.TLSv1_3

            class PinnedConnection(http.client.HTTPSConnection):
                def connect(conn):
                    super().connect()
                    if hashlib.sha256(conn.sock.getpeercert(binary_form=True)).digest() != pin:
                        conn.close()
                        raise ssl.SSLError("certificate pin mismatch")

            def open_conn(timeout=10):
                return PinnedConnection(qr["host"], qr["port"], context=context, timeout=timeout)

            def request(method, path, body=None, token=None, timeout=10):
                conn = open_conn(timeout=timeout)
                try:
                    headers = {}
                    data = None
                    if body is not None:
                        data = json.dumps(body).encode()
                        headers["Content-Type"] = "application/json"
                    if token:
                        headers["Authorization"] = "Bearer " + token
                    conn.request(method, path, body=data, headers=headers)
                    resp = conn.getresponse()
                    raw = resp.read()
                    return resp.status, json.loads(raw) if raw else None
                finally:
                    conn.close()

            def sign(nonce):
                message = b"Stead LAN probe v1\n" + pin + device_id + nonce
                return subprocess.run(["openssl", "dgst", "-sha256", "-sign", str(key_path)], input=message, check=True, capture_output=True, env=self.env, timeout=10).stdout

            def unlock():
                id_b64 = base64.b64encode(device_id).decode()
                deadline = time.monotonic() + 15
                last = None
                while time.monotonic() < deadline:
                    try:
                        status, answer = request("POST", "/challenge", {"id": id_b64})
                    except OSError as exc:
                        last = exc
                        time.sleep(0.05)
                        continue
                    if status == 200:
                        nonce = base64.b64decode(answer["nonce"])
                        sig = sign(nonce)
                        status, verified = request("POST", "/verify", {"id": id_b64, "nonce": answer["nonce"], "signature": base64.b64encode(sig).decode()})
                        self.assertEqual(status, 200, verified)
                        return verified["session"]
                    last = (status, answer)
                    time.sleep(0.05)
                self.fail(f"phone unlock failed: {last}")

            return {
                "invite": qr["invite"],
                "public_b64": base64.b64encode(public).decode(),
                "id_b64": base64.b64encode(device_id).decode(),
                "code": device_id[:4].hex().upper(),
                "open_conn": open_conn,
                "request": request,
                "unlock": unlock,
            }

        process, socket_path = self.launch_host(root, 2)
        self.assertEqual(phone_status()["state"], "off")
        self.assertFalse(phone_dir.exists())

        status, pairing = self.host_request(socket_path, "POST", "/v1/phone/pair", {"listen": "127.0.0.1:0"})
        self.assertEqual(status, 200, pairing)
        phone = make_phone(pairing["qr"])
        status, answer = phone["request"]("POST", "/pair", {"invite": phone["invite"], "key": phone["public_b64"]})
        self.assertEqual((status, answer), (200, {"status": "pending"}))
        status, answer = phone["request"]("POST", "/challenge", {"id": phone["id_b64"]})
        self.assertEqual(status, 409, answer)
        pending = phone_status()
        self.assertEqual((pending["state"], pending["code"]), ("pending", phone["code"]))

        status, approved = self.host_request(socket_path, "POST", "/v1/phone/approve", {"pairing": pairing["pairing"], "code": phone["code"]})
        self.assertEqual((status, approved["state"]), (200, "paired"))

        token = phone["unlock"]()
        for profile in ("default", "kira"):
            status, convs = phone["request"]("GET", f"/v1/profiles/{profile}/conversations", token=token)
            self.assertEqual(status, 200, convs)
            self.assertIn("conversations", convs)

        self.assertEqual(stat.S_IMODE(phone_dir.stat().st_mode), 0o700)
        self.assertEqual(stat.S_IMODE((phone_dir / "trust.json").stat().st_mode), 0o600)
        self.assertEqual([p for p in root.rglob("*") if "phone" in p.name.lower()], [])

        stop_host(process)
        process, socket_path = self.launch_host(root, 2)
        # Wait for the phone listener to open after host restart, then confirm the old token is rejected.
        deadline = time.monotonic() + 15
        old_status = None
        while time.monotonic() < deadline:
            try:
                old_status, _ = phone["request"]("GET", "/v1/profiles", token=token)
                break
            except OSError:
                time.sleep(0.05)
        self.assertEqual(old_status, 401)
        token = phone["unlock"]()

        stream_conn = phone["open_conn"](timeout=5)
        self.addCleanup(stream_conn.close)
        stream_conn.request("GET", "/v1/events", headers={"Authorization": "Bearer " + token, "Accept": "text/event-stream"})
        stream_resp = stream_conn.getresponse()
        self.assertEqual(stream_resp.status, 200)
        self.assertTrue(phone_status().get("connected"))

        revoked = phone_cmd("revoke")
        self.assertEqual(revoked.returncode, 0, revoked.stderr)
        # The stream is cut off; a clean end would look complete.
        with self.assertRaises((http.client.IncompleteRead, OSError)) as cut:
            while stream_resp.read(1024):
                pass
        self.assertNotIsInstance(cut.exception, TimeoutError)
        stream_conn.close()

        stop_host(process)
        process, socket_path = self.launch_host(root, 2)
        with self.assertRaises(ConnectionRefusedError):
            phone["request"]("GET", "/session", token=token)
        self.assertEqual(phone_status()["state"], "off")
        self.assertFalse(phone_dir.exists())

        # Second short part: pair again, stop the host, revoke while stopped, start -> off.
        status, pairing2 = self.host_request(socket_path, "POST", "/v1/phone/pair", {"listen": "127.0.0.1:0"})
        self.assertEqual(status, 200, pairing2)
        phone2 = make_phone(pairing2["qr"])
        status, answer = phone2["request"]("POST", "/pair", {"invite": phone2["invite"], "key": phone2["public_b64"]})
        self.assertEqual((status, answer), (200, {"status": "pending"}))
        status, approved = self.host_request(socket_path, "POST", "/v1/phone/approve", {"pairing": pairing2["pairing"], "code": phone2["code"]})
        self.assertEqual((status, approved["state"]), (200, "paired"))
        self.assertTrue((phone_dir / "trust.json").exists())

        stop_host(process)
        revoked2 = phone_cmd("revoke")
        self.assertEqual(revoked2.returncode, 0, revoked2.stderr)
        process, socket_path = self.launch_host(root, 2)
        self.assertEqual(phone_status()["state"], "off")
        self.assertFalse(phone_dir.exists())
        with self.assertRaises(ConnectionRefusedError):
            phone2["request"]("GET", "/session")
        stop_host(process)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--stead", required=True, help="compiled production cmd/stead executable")
    parser.add_argument("--python", default=DEFAULT_PYTHON)
    args, unittest_args = parser.parse_known_args()
    CLIAcceptance.binary = str(Path(args.stead).resolve())
    CLIAcceptance.python = args.python
    unittest.main(argv=[sys.argv[0], *unittest_args])


if __name__ == "__main__":
    main()
