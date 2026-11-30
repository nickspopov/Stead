"""Python conveniences over the single Stead host bridge; no extra model tools."""
from types import SimpleNamespace

# Methods whose single main argument may be passed positionally.
POSITIONAL = {"slack.reply": "text", "memory.read": "path", "memory.list": "dir", "memory.log": "path",
              "memory.search": "query", "memory.delete": "path", "recall": "query", "recall.around": "message_id",
              "skills.read": "name", "files.read": "path", "agents.progress": "text"}
# Namespaces that are also a method: stead.recall(query) beside stead.recall.around(message_id).
CALLABLE = {"recall"}

def _arguments(method, args, arguments):
    if args:
        if len(args) != 1 or method not in POSITIONAL:
            raise TypeError(method + " takes keyword arguments only")
        if POSITIONAL[method] in arguments:
            raise TypeError(method + " got " + POSITIONAL[method] + " both positionally and by keyword")
        arguments[POSITIONAL[method]] = args[0]
    return arguments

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
            return self._call(method, **_arguments(method, args, arguments))
        operation.__name__ = name
        operation.__doc__ = "Call " + self._prefix + "." + name + "; use stead.describe for its schema."
        return operation
    def __call__(self, *args, **arguments):
        if self._prefix not in CALLABLE:
            raise TypeError("stead." + self._prefix + " is a namespace, not a method")
        return self._call(self._prefix, **_arguments(self._prefix, args, arguments))

class AsyncCapabilityNamespace(CapabilityNamespace):
    def __getattr__(self, name):
        if name not in self._methods:
            raise AttributeError(name)
        async def operation(*args, **arguments):
            method = self._prefix + "." + name
            return await self._call(method, **_arguments(method, args, arguments))
        operation.__name__ = name
        return operation
    async def __call__(self, *args, **arguments):
        if self._prefix not in CALLABLE:
            raise TypeError("stead.a." + self._prefix + " is a namespace, not a method")
        return await self._call(self._prefix, **_arguments(self._prefix, args, arguments))

def install(module):
    module.describe = lambda method: module.call("capabilities.describe", method=method)
    module.discover = lambda query="": module.call("capabilities.search", query=query)
    for prefix, methods in {
        "agents": ("spawn", "send", "broadcast", "collect", "cancel", "rename", "delete", "list", "family", "observe", "recent_messages", "progress"),
        "memory": ("read", "write", "search", "delete", "log", "list"),
        "recall": ("around",),
        "reflection": ("settings", "run"),
        "runtime": ("info",),
        "skills": ("list", "read", "create", "update", "delete", "scaffold", "python_modules"),
        "models": ("list", "search"),
        "sessions": ("create", "get", "list", "rename", "delete"),
        "goals": ("create", "get", "pause", "resume", "clear", "complete"),
        "harness": ("create", "get", "list", "update", "delete", "search", "overview"),
        "context": ("inspect", "compact", "status", "dump"),
        "jobs": ("schedule", "update", "list", "pause", "resume", "cancel", "occurrences", "cancel_occurrence"),
        "artifacts": ("publish",),
        "board": ("write", "read", "clear", "templates"),
        "slack": ("whereami", "thread", "history", "channels", "members", "users", "user", "permalink",
                  "canvas_read", "canvas_sections", "list_items", "list_info",
                  "reply", "post", "edit", "delete", "react", "canvas_create", "canvas_edit", "canvas_share", "canvas_delete",
                  "list_create", "list_add", "list_update", "list_delete_item", "list_share"),
    }.items():
        setattr(module, prefix, CapabilityNamespace(module.call, prefix, methods))
    module.files = CapabilityNamespace(module.call, "files", ("read", "write", "edit", "list", "search", "send"))
    module.mcp = CapabilityNamespace(module.call, "mcp", ("list_plugins", "search_plugins", "list_connections", "list_tools", "describe_tool", "search_tools", "call_tool"))
    module.a = SimpleNamespace()
    for name, namespace in list(vars(module).items()):
        if isinstance(namespace, CapabilityNamespace):
            setattr(module.a, name, AsyncCapabilityNamespace(module.acall, namespace._prefix, namespace._methods))
    from .processes import bind
    module.bash = bind(module.call, module.acall)
    def attach_image(*paths):
        return module.call("images.attach", paths=list(paths))
    module.attach_image = attach_image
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
