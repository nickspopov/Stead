#!/usr/bin/env python3
"""Deterministic NDJSON provider fixture. No network or credential access."""
import json
from pathlib import Path
import sys
import time


FIXTURE_MODEL = {"provider": "kimi-coding", "id": "fixture", "name": "Fixture", "contextWindow": 128000, "input": ["text"], "reasoning": False}
# The Resident accepts only API providers; this entry lets it run on the fixture.
RESIDENT_MODEL = {"provider": "anthropic", "id": "resident-fixture", "name": "Resident fixture", "contextWindow": 200000, "input": ["text"], "reasoning": False}
# A model with two context sizes; ~/context-sizes.json is the provider's published list, absent when it is unreachable.
SIZED_MODEL = {"provider": "openai-codex", "id": "sized", "name": "Sized", "contextWindow": 272000, "input": ["text"], "reasoning": False}
MODELS = [FIXTURE_MODEL, RESIDENT_MODEL, SIZED_MODEL]


def reflector(brief, recent):
    """A reflector child: one memory.write, then the committed final line."""
    if any(m["role"] == "tool" for m in recent):
        return {"mode": "reflected"}
    conversation = brief.split("You are the background reflector for conversation ", 1)[1].split(".", 1)[0]
    code = f"import stead\nstead.call('memory.write', path='reflected.md', content='# Reflected\\n\\nREFLECTED-MARKER\\n', message='reflection({conversation[:8]}): record fixture fact')"
    return {"mode": "tool", "code": code}


def main():
    request = json.loads(sys.stdin.readline())
    method = request.get("method")
    # A test opts in to a log of every bridge call by creating this file.
    calls = Path.home() / "provider-calls.jsonl"
    if calls.exists():
        with calls.open("a", encoding="utf-8") as stream:
            call = {key: request.get(key) for key in ("method", "provider", "model", "conversation", "purpose", "contextWindow")}
            call["textBytes"] = len((request.get("system") or "").encode()) + sum(len((m.get("text") or "").encode()) for m in request.get("messages") or [])
            stream.write(json.dumps(call) + "\n")
    if method == "models":
        print(json.dumps({"id": request["id"], "ok": True, "result": MODELS}), flush=True)
        return
    if method == "contextSizes":
        published = Path.home() / "context-sizes.json"
        response = {"ok": True, "result": json.loads(published.read_text())} if published.exists() else {"ok": False, "error": {"code": "context_sizes_failed", "message": "Context sizes are not available (network error)"}}
        print(json.dumps({"id": request["id"], **response}), flush=True)
        return
    if method in ("validateModel", "validateAuthorization"):
        known = (request.get("provider"), request.get("model")) in {(m["provider"], m["id"]) for m in MODELS}
        response = {"ok": True, "result": {}} if known else {"ok": False, "error": {"code": "unknown_model", "message": "Model is not in the pinned provider catalog"}}
        print(json.dumps({"id": request["id"], **response}), flush=True)
        return
    if dump := request.get("dumpFile"):
        # Mirrors the bridge's dump shape; the real final body is covered by provider/test.
        tool = {"name": "python_repl", "description": "Execute Python code in the persistent Python REPL.", "input_schema": {"type": "object", "properties": {"code": {"type": "string"}}, "required": ["code"]}}
        body = {"model": request["model"], "system": [{"type": "text", "text": request["system"]}], "tools": [] if request.get("toolsDisabled") else [tool], "messages": request["messages"]}
        Path(dump).write_text(json.dumps({"provider": request["provider"], "model": request["model"], "api": "fixture", "capturedAt": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "payload": body}), encoding="utf-8")
    messages = request.get("messages", [])
    last_user = max((i for i, m in enumerate(messages) if m["role"] == "user"), default=-1)
    # A child's completion steered into the running turn lands after its tool
    # results; that turn's input still decides the answer.
    if last_user > 0 and messages[last_user - 1]["role"] == "tool" and messages[last_user]["text"].startswith("[subagent-done "):
        last_user = max(i for i in range(last_user) if messages[i]["role"] == "user")
    if request.get("toolsDisabled"):
        result_text = "Synthetic summary of supplied conversation continuity."
        print(json.dumps({"id": request["id"], "ok": True, "result": {"text": result_text, "toolCalls": []}}), flush=True)
        return
    text = messages[last_user]["text"] if last_user >= 0 else ""
    if "You are the background reflector for conversation" in text:
        payload = reflector(text, messages[last_user + 1:])
    else:
        # A host event's reply:/note: lines follow its label line; a
        # subagent's kickoff carries the task label first.
        lines = text.split("\n")
        end = 1
        while end < len(lines) and lines[end].startswith(("reply: ", "note: ")):
            end += 1
        text = "\n".join(lines[:1] + lines[end:]).removeprefix("[task from parent]\n\n")
        try:
            # Slack inputs start with a one-line location header before the owner's text.
            payload = json.loads(text.split("\n", 1)[1] if text.startswith("[Slack:") and "\n" in text else text)
        except json.JSONDecodeError:
            payload = {"mode": "echo"}
    mode = payload.get("mode", "echo")
    if capture := payload.get("capture"):
        with Path(capture).open("a", encoding="utf-8") as stream:
            stream.write(json.dumps(request) + "\n")
    if ready := payload.get("ready"):
        Path(ready).write_text("ready", encoding="utf-8")
    if mode == "malformed":
        print("not-json", flush=True)
        return
    if mode == "eof":
        return
    if mode == "missing_result":
        print(json.dumps({"id": request["id"], "ok": True}), flush=True)
        return
    if mode == "wait":
        time.sleep(60)
    if mode == "error":
        response = {"id": request["id"], "ok": False, "error": {"code": "fixture_failure", "message": "controlled provider failure"}}
    else:
        result = {"text": "", "toolCalls": []}
        recent = messages[last_user + 1:]
        tools = [m for m in recent if m["role"] == "tool"]
        if mode in ("tool", "batch") and not tools:
            codes = payload.get("codes", [payload.get("code", "40 + 2")])
            result["toolCalls"] = [{"id": f"fixture-{last_user}-{i}", "name": "python_repl", "arguments": {"code": code}} for i, code in enumerate(codes)]
        elif mode == "duplicate_ids" and not tools:
            result["toolCalls"] = [{"id": "duplicate-call", "name": "python_repl", "arguments": {"code": payload.get("code", "42")}} for _ in range(2)]
        elif mode == "invalid_arguments":
            result["toolCalls"] = [{"id": "bad-args", "name": "python_repl", "arguments": {"wrong": "no code"}}]
        elif mode == "invalid_tool":
            result["toolCalls"] = [{"id": "bad-tool", "name": "shell", "arguments": {"code": "print('bad')"}}]
        elif mode == "wrong_id":
            result["text"] = "must not be accepted"
        elif mode == "reflected":
            result["text"] = "Recorded the fixture fact.\nREFLECTION: committed"
        elif tools:
            result["text"] = json.dumps({"fixture": "tool-results", "results": [json.loads(m["text"]) for m in tools]}, sort_keys=True)
        else:
            result["text"] = json.dumps({"fixture": "echo", "userCount": sum(m["role"] == "user" for m in messages), "system": request.get("system", "")}, sort_keys=True)
        response = {"id": "wrong-request" if mode == "wrong_id" else request["id"], "ok": True, "result": result}
    print(json.dumps(response), flush=True)


if __name__ == "__main__":
    main()
