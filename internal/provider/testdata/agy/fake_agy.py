import json, os, subprocess, sys, threading, queue

log = open(os.environ["FAKE_AGY_LOG"], "a")
def record(kind, value):
    log.write(json.dumps({"kind": kind, "value": value}) + "\n"); log.flush()

args = sys.argv[1:]
record("argv", args)
record("pid", os.getpid())
record("env", sorted(k for k in os.environ if not k.startswith("FAKE_AGY") and k != "__CF_USER_TEXT_ENCODING"))
gemini = args[args.index("--gemini-dir") + 1]
record("agent", open(os.path.join(os.getcwd(), ".agents", "agents", "stead.md")).read())
scenario = os.environ.get("FAKE_AGY_SCENARIO", "tool")

out_lock = threading.Lock()
def send(msg):
    with out_lock:
        sys.stdout.write(json.dumps(msg) + "\n"); sys.stdout.flush()

inbox = queue.Queue()
def reader():
    for line in sys.stdin:
        m = json.loads(line)
        inbox.put(m)
        # deaf: stop reading stdin once the session is configured.
        if scenario == "deaf" and m.get("method") == "session/set_config_option" and m["params"]["configId"] == "thought_level":
            threading.Event().wait()
    inbox.put(None)
threading.Thread(target=reader, daemon=True).start()

mcp = None
mcp_replies = {}
mcp_cond = threading.Condition()
def start_mcp():
    global mcp
    path = os.path.join(gemini, "config", "mcp_config.json")
    if not os.path.exists(path):
        return
    server = json.load(open(path))["mcpServers"]["stead"]
    mcp = subprocess.Popen([server["command"]] + server["args"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, bufsize=1)
    def mcp_reader():
        for line in mcp.stdout:
            m = json.loads(line)
            with mcp_cond:
                mcp_replies[m["id"]] = m; mcp_cond.notify_all()
            # mcpdeaf: stop draining the MCP server after discovery.
            if scenario == "mcpdeaf" and m["id"] == 2:
                return
    threading.Thread(target=mcp_reader, daemon=True).start()
    for i, method in [(1, "initialize"), (2, "tools/list")]:
        mcp_send({"jsonrpc": "2.0", "id": i, "method": method, "params": {"protocolVersion": "2025-11-25"}})
        record("mcp-" + method, mcp_wait(i)["result"])

def mcp_send(msg):
    mcp.stdin.write(json.dumps(msg) + "\n"); mcp.stdin.flush()
def mcp_wait(i):
    with mcp_cond:
        while i not in mcp_replies:
            mcp_cond.wait()
        return mcp_replies.pop(i)

session = "sess-" + str(os.getpid())
window = [0]
pending = []  # messages read while waiting for something else
def next_msg():
    if pending:
        return pending.pop(0)
    m = inbox.get()
    if m is None:
        record("eof", True); sys.exit(0)
    return m

def wait_response(rid):
    while True:
        m = inbox.get()
        if m is None:
            sys.exit(0)
        if m.get("id") == rid and "method" not in m:
            return m
        if m.get("method") == "session/cancel":
            record("cancel", True)
        else:
            pending.append(m)

def chunk(text):
    send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": session, "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": text}}}})

perm_id = [0]
def permission(name):
    perm_id[0] += 1
    rid = str(perm_id[0])
    send({"jsonrpc": "2.0", "id": rid, "method": "session/request_permission", "params": {"sessionId": session, "toolCall": {"toolCallId": "call_" + rid, "name": name, "args": {"code": "x"}},
          "options": [{"optionId": "allow", "kind": "allow_once"}, {"optionId": "deny", "kind": "reject_once"}]}})
    answer = wait_response(rid)["result"]["outcome"]["optionId"]
    record("permission", {"name": name, "answer": answer})
    return answer

mcp_call_id = [100]
def tool(code):
    mcp_call_id[0] += 1
    i = mcp_call_id[0]
    mcp_send({"jsonrpc": "2.0", "id": i, "method": "tools/call", "params": {"name": "python_repl", "arguments": {"code": code}}})
    return i

def tool_result(i):
    result = mcp_wait(i)["result"]
    record("served", result)
    return result["content"][0]["text"]

usage = {"inputTokens": 100, "outputTokens": 20, "cachedReadTokens": 50, "cachedWriteTokens": 0, "thoughtTokens": 5, "totalTokens": 170}
def turn(prompt):
    texts = [b.get("text", "") for b in prompt]
    record("prompt", prompt)
    if scenario in ("tool", "mcpdeaf"):
        chunk("Let me compute. ")
        if permission("mcp_stead_python_repl") != "allow":
            return {"stopReason": "end_turn"}
        out = tool_result(tool("print(6*7)"))
        chunk("Kernel said " + out.strip() + ". ")
        if "twice" in "".join(texts):
            permission("mcp_stead_python_repl")
            out = tool_result(tool("print(43)"))
            chunk("Then " + out.strip() + ".")
        return {"stopReason": "end_turn", "usage": usage}
    if scenario == "parallel":
        permission("mcp_stead_python_repl"); permission("mcp_stead_python_repl")
        a, b = tool("print(6*7)"), tool("print(43)")
        chunk("Got " + tool_result(a).strip() + " and " + tool_result(b).strip())
        return {"stopReason": "end_turn", "usage": usage}
    if scenario == "deny":
        answer = permission("run_command")
        chunk("run_command was " + answer)
        return {"stopReason": "end_turn", "usage": usage}
    if scenario == "stuck":
        chunk("thinking")
        while True:
            m = inbox.get()
            if m is None:
                sys.exit(0)
            if m.get("method") == "session/cancel":
                record("cancel", True)
                return {"stopReason": "cancelled"}
    if scenario == "max_tokens" or (scenario == "refusal" and texts == ["hello"]):
        chunk("partial")
        return {"stopReason": scenario}
    chunk("pong")
    return {"stopReason": "end_turn", "usage": usage}

while True:
    m = next_msg()
    method, rid = m.get("method"), m.get("id")
    if method == "initialize":
        send({"jsonrpc": "2.0", "id": rid, "result": {"protocolVersion": 1, "agentInfo": {"name": "fake", "version": "1.5.21"},
              "agentCapabilities": {"_meta": {"antigravity": {"systemPrompt": {"append": scenario != "noappend"}}}}}})
    elif method == "session/resume":
        record("resume", m["params"])
        path = os.path.join(gemini, "sessions", m["params"]["sessionId"])
        if os.path.exists(path) and open(path).read() == "exit":
            sys.exit(1)
        if not os.path.exists(path):
            send({"jsonrpc": "2.0", "id": rid, "error": {"code": -32603, "message": "Failed to read session"}})
            continue
        session = m["params"]["sessionId"]
        start_mcp()
        send({"jsonrpc": "2.0", "id": rid, "result": {}})
    elif method == "session/new":
        if scenario == "slowstart" and os.path.exists(os.environ["FAKE_AGY_LOG"] + ".slow"):
            continue
        if scenario == "loggedout":
            send({"jsonrpc": "2.0", "id": rid, "error": {"code": -32000, "message": "Authentication required"}})
            continue
        record("new", m["params"])
        os.makedirs(os.path.join(gemini, "sessions"), exist_ok=True)
        open(os.path.join(gemini, "sessions", session), "w").close()
        start_mcp()
        send({"jsonrpc": "2.0", "id": rid, "result": {"sessionId": session, "models": {"availableModels": [
            {"modelId": "gemini-4-neon-high", "name": "Gemini 4 Neon (High)"}, {"modelId": "gemini-4-neon-low", "name": "Gemini 4 Neon (Low)"},
            {"modelId": "gemini-4-neon-medium", "name": "Gemini 4 Neon (Medium)"}, {"modelId": "gemini-pro-orchestrator", "name": "Orchestrator (Carbon)"},
            {"modelId": "claude-sonnet-5-5-low", "name": "Claude Sonnet 5.5 (Low)"}]}}})
    elif method == "session/set_config_option":
        record("config", m["params"])
        send({"jsonrpc": "2.0", "id": rid, "result": {"configOptions": []}})
        if m["params"]["configId"] == "model":
            model = m["params"]["value"]
            send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": session, "update": {"sessionUpdate": "config_option_update", "configOptions": [{"id": "model", "currentValue": model}]}}})
            size = 1000000 if model.startswith("claude-") else 1048576
            if size != window[0]:
                window[0] = size
                send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": session, "update": {"sessionUpdate": "usage_update", "used": 0, "size": size}}})
    elif method == "session/prompt":
        send({"jsonrpc": "2.0", "id": rid, "result": turn(m["params"]["prompt"])})
    elif method == "session/cancel":
        record("cancel", True)
