#!/usr/bin/env python3
"""Compiled-CLI acceptance journeys; stdlib only, no live credentials."""
import argparse
import ast
import json
import os
from pathlib import Path
import re
import shutil
import signal
import sqlite3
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
        with sqlite3.connect(self.home / "state.sqlite") as db:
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
        self.assertIn("nested/acceptance.md", system)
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
        code = "run = stead.call('reflection.run')\nchild = stead.call('agents.collect', timeout_ms=10000)[0]\njson.dumps({'run': run, 'child': child['status'], 'view': stead.call('reflection.settings')})"
        result, value = self.reflect(code)
        conversation = self.conversation(result)
        self.assertEqual(value["child"], "completed")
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
        self.assertTrue(answers["default"].startswith("You are Stead, the owner's personal assistant running in Stead. There is one model tool"))
        self.assertTrue(answers["kira"].startswith("You are Kira, the owner's personal assistant running in Stead. There is one model tool"))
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
