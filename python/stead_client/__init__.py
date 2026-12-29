"""Python conveniences over the single Stead host bridge; no extra model tools."""
from types import SimpleNamespace

# Arguments that may be passed positionally, in this order.
POSITIONAL = {"slack.reply": ("text",), "memory.read": ("path",), "memory.list": ("dir",), "memory.log": ("path",),
              "memory.search": ("query",), "memory.delete": ("path",), "memory.write": ("path", "content"),
              "memory.append": ("path", "text"), "memory.edit": ("path", "old_str", "new_str"),
              "recall.search": ("query",), "recall.read": ("message_id",), "recall.image": ("message_id", "index"), "jobs.cancel": ("job_id",),
              "skills.read": ("name",), "files.read": ("path",), "agents.progress": ("text",),
              "resident.reply": ("text",), "resident.react": ("emoji",), "resident.action": ("id",)}

def _arguments(method, args, arguments):
    for name, value in zip(POSITIONAL.get(method, ()), args):
        if name in arguments:
            raise TypeError(method + " got " + name + " both positionally and by keyword; see stead.describe(" + repr(method) + ")")
        arguments[name] = value
    return arguments

def _surplus(method, args):
    return len(args) > len(POSITIONAL.get(method, ()))

def _surplus_error(method, contract):
    if not contract["arguments"]:
        return TypeError(method + " takes no arguments")
    names, accepted = POSITIONAL.get(method, ()), "; ".join(sorted(contract["arguments"]))
    if names:
        text = " takes at most " + str(len(names)) + " positional argument" + "s" * (len(names) > 1) + ": " + ", ".join(names) + ". All keyword arguments: "
    else:
        text = " takes keyword arguments only: "
    return TypeError(method + text + accepted + ". See stead.describe(" + repr(method) + ")")

class CapabilityNamespace:
    """A discoverable namespace. Operations remain host-authorized per execution."""
    def __init__(self, call, prefix, methods):
        self._call, self._prefix = call, prefix
        self._methods = tuple(methods)
    def __dir__(self):
        return list(self._methods)
    def __getattr__(self, name):
        if name not in self._methods:
            raise AttributeError(name)
        def operation(*args, **arguments):
            method = self._prefix + "." + name
            if _surplus(method, args):
                raise _surplus_error(method, self._call("capabilities.describe", method=method))
            return self._call(method, **_arguments(method, args, arguments))
        operation.__name__ = name
        operation.__doc__ = "Call " + self._prefix + "." + name + "; use stead.describe for its schema."
        return operation

class AsyncCapabilityNamespace(CapabilityNamespace):
    def __getattr__(self, name):
        if name not in self._methods:
            raise AttributeError(name)
        async def operation(*args, **arguments):
            method = self._prefix + "." + name
            if _surplus(method, args):
                raise _surplus_error(method, await self._call("capabilities.describe", method=method))
            return await self._call(method, **_arguments(method, args, arguments))
        operation.__name__ = name
        return operation

STEAD_DOC = """Stead host capabilities for this conversation; every call is authorized by the host per execution.

stead.discover(query) searches capabilities; stead.describe(method) returns one capability's
description and exact argument names; stead.call(method, **args) calls it.

Namespaces are shortcuts with snake_case keyword arguments: stead.memory.read(path=...) is
stead.call("memory.read", path=...). These also take arguments positionally:
slack.reply(text), memory.read/delete/log(path), memory.list(dir), memory.search(query),
memory.write(path, content), memory.append(path, text), memory.edit(path, old_str, new_str), jobs.cancel(job_id),
recall.search(query), recall.read(message_id), recall.image(message_id, index), skills.read(name), files.read(path),
agents.progress(text), resident.reply(text), resident.react(emoji), resident.action(id). Namespaces: agents, memory, recall, reflection, resident, runtime, skills, models,
sessions, session (stead.session.notes.read/write), goals, harness, context, jobs, artifacts,
cache, kernel, board, slack, files, mcp, audio, video.

memory.search takes several words or word stems at once ("double quotes" keep a phrase) and
returns the matching lines of each file, best match first; memory.read(path) opens a file.
memory.edit and memory.append change the file as it is now;
memory.write replaces it whole; an existing file only if you have read that version.

await stead.acall(method, **args) and await stead.a.<namespace>.<method>(...) are the async
forms: run independent calls together with asyncio.gather, never dependent mutations.

stead.load_skill(name) returns a preloaded Python skill module.
Kernel globals beside stead: bash, edit, attach_image (see help() of each)."""


def install(module):
    module.__doc__ = STEAD_DOC
    def describe(method):
        """Return one capability's description and exact argument names."""
        return module.call("capabilities.describe", method=method)
    def discover(query=""):
        """Match all words in names and descriptions, or a namespace plus alternative actions. Empty lists all."""
        return module.call("capabilities.search", query=query)
    module.describe, module.discover = describe, discover
    for prefix, methods in {
        "agents": ("spawn", "send", "broadcast", "collect", "cancel", "rename", "delete", "list", "family", "observe", "recent_messages", "progress"),
        "memory": ("read", "write", "edit", "append", "search", "delete", "log", "list", "stats"),
        "recall": ("search", "read", "image", "summaries"),
        "reflection": ("settings", "run"),
        "resident": ("settings", "reply", "react", "action", "restore_routing", "turn_off"),
        "runtime": ("info",),
        "skills": ("list", "read", "create", "update", "delete", "scaffold", "python_modules"),
        "models": ("list", "search"),
        "sessions": ("create", "get", "list", "rename", "delete"),
        "goals": ("create", "get", "pause", "resume", "clear", "complete"),
        "harness": ("create", "get", "list", "update", "delete", "search", "overview"),
        "context": ("inspect", "compact", "status", "dump"),
        "jobs": ("schedule", "update", "list", "pause", "resume", "cancel", "occurrences", "cancel_occurrence"),
        "reminders": ("create", "list", "done", "cancel"),
        "artifacts": ("publish",),
        "audio": ("attach",),
        "video": ("view",),
        "cache": ("retention",),
        "kernel": ("checkpoint",),
        "board": ("write", "read", "clear", "templates", "list", "publish", "request_files"),
        "slack": ("whereami", "thread", "history", "channels", "members", "users", "user", "permalink",
                  "canvas_read", "canvas_sections", "list_items", "list_info",
                  "reply", "post", "edit", "delete", "react", "canvas_create", "canvas_edit", "canvas_share", "canvas_delete",
                  "list_create", "list_add", "list_update", "list_delete_item", "list_share"),
    }.items():
        setattr(module, prefix, CapabilityNamespace(module.call, prefix, methods))
    module.files = CapabilityNamespace(module.call, "files", ("read", "write", "edit", "list", "search", "send"))
    module.mcp = CapabilityNamespace(module.call, "mcp", ("list_plugins", "search_plugins", "list_connections", "list_tools", "describe_tool", "search_tools", "call_tool"))
    module.session = SimpleNamespace(notes=CapabilityNamespace(module.call, "session.notes", ("read", "write")))
    module.a = SimpleNamespace(session=SimpleNamespace(notes=AsyncCapabilityNamespace(module.acall, "session.notes", ("read", "write"))))
    for name, namespace in list(vars(module).items()):
        if isinstance(namespace, CapabilityNamespace):
            setattr(module.a, name, AsyncCapabilityNamespace(module.acall, namespace._prefix, namespace._methods))
    sources = ("create", "list")
    module.board.source = CapabilityNamespace(module.call, "board.source", sources)
    module.a.board.source = AsyncCapabilityNamespace(module.acall, "board.source", sources)
    from .processes import bind
    module.bash = bind(module.call, module.acall)
    def attach_image(*paths):
        """Show local PNG/JPEG/GIF/WebP images to the model after this cell (not as base64 text)."""
        return module.call("images.attach", paths=list(paths))
    module.attach_image = attach_image
    def edit(path, old_str, new_str):
        """Replace exactly one unique match of old_str with new_str in a local UTF-8 file, preserving
        its mode. Synchronous; read the file first so old_str matches it exactly."""
        return module.call("files.edit", path=path, old_str=old_str, new_str=new_str)
    module.edit = edit
    def load_skill(name):
        """Return a configured preimported Python skill; never install or bypass discovery."""
        import sys
        modules = module.call("skills.python_modules")
        item = next((item for item in modules if item["name"] == name), None)
        if item is None:
            raise ValueError("No validated Python skill: " + name)
        loaded = sys.modules.get(item["import_name"])
        if loaded is None:
            raise RuntimeError("Skill is not imported in this kernel; inspect skill refresh warnings or request an explicit restart")
        return loaded
    module.load_skill = load_skill
    return module
