"""Trusted configured Python skills, with explicit restart detection and no installs."""
from dataclasses import dataclass, field
import hashlib
import importlib
import importlib.abc
import importlib.machinery
import importlib.util
import inspect
import json
import keyword
from pathlib import Path
import sys
import types


@dataclass
class LoadResult:
    globals: dict = field(default_factory=dict)
    warnings: list = field(default_factory=list)
    fingerprint: str = ""
    restart_required: bool = False


class CallableSkill(types.ModuleType):
    async def __call__(self, *args, **kwargs):
        result = self.run(*args, **kwargs)
        return await result if inspect.isawaitable(result) else result


class UnavailableSkill(types.ModuleType):
    def __init__(self, name, message):
        super().__init__(name, message)
        self.error = message

    async def __call__(self, *args, **kwargs):
        raise RuntimeError(self.error)

    async def run(self, *args, **kwargs):
        raise RuntimeError(self.error)


def _checked(path):
    """Reject symlinks in the selected tree (ancestors may be OS path aliases)."""
    path = Path(path)
    if not path.is_absolute():
        raise ValueError("skill paths must be absolute")
    if path.is_symlink():
        raise ValueError("symlink skill source is not allowed: " + str(path))
    return path


def _snapshot(modules):
    digest = hashlib.sha256()
    checked = []
    names = set()
    for item in sorted(modules, key=lambda item: item["name"]):
        name = item["import_name"]
        if (not name.isidentifier() or keyword.iskeyword(name)
                or name != item["name"].replace("-", "_") or name in names):
            raise ValueError("invalid or duplicate Python skill import name")
        names.add(name)
        directory = _checked(item["directory"])
        source = _checked(item["source_dir"])
        init = _checked(item["init_path"])
        manifest = _checked(item["manifest_path"])
        if (source != directory / "src" or init != source / name / "__init__.py"
                or manifest != directory / "pyproject.toml"):
            raise ValueError("Python skill paths do not match the src layout")
        files = [manifest]
        def walk(path):
            for child in sorted(path.iterdir()):
                if child.name == "__pycache__":
                    continue
                _checked(child)
                if child.is_dir():
                    walk(child)
                elif child.is_file():
                    files.append(child)
                else:
                    raise ValueError("skill source must contain regular files")
        walk(source)
        if init not in files:
            raise ValueError("Python skill __init__.py is missing")
        digest.update(json.dumps({key: item[key] for key in
                      ("name", "import_name", "directory", "source_dir", "init_path", "manifest_path")},
                     sort_keys=True).encode())
        for path in files:
            content = path.read_bytes()
            digest.update(str(path.relative_to(directory)).encode())
            digest.update(len(content).to_bytes(8, "big"))
            digest.update(content)
        checked.append(item)
    return checked, digest.hexdigest()


class _SourceLoader(importlib.machinery.SourceFileLoader):
    def get_code(self, fullname):
        # Read source, never a possibly stale timestamp-based __pycache__ entry.
        return self.source_to_code(_checked(self.path).read_bytes(), self.path)


class _SkillFinder(importlib.abc.MetaPathFinder):
    def __init__(self, modules):
        self.roots = {item["import_name"]: Path(item["source_dir"]) for item in modules}

    def find_spec(self, fullname, path=None, target=None):
        top = fullname.split(".")[0]
        if top not in self.roots:
            return None
        base = self.roots[top].joinpath(*fullname.split("."))
        package = _checked(base / "__init__.py")
        source = _checked(base.with_suffix(".py"))
        if package.is_file():
            file, locations = package, [str(base)]
        elif fullname != top and source.is_file():
            file, locations = source, None
        else:
            raise ModuleNotFoundError("No configured skill source for " + fullname)
        return importlib.util.spec_from_file_location(fullname, str(file),
                    loader=_SourceLoader(fullname, str(file)), submodule_search_locations=locations)


class SkillLoader:
    """One loader per kernel. A changed snapshot requires an explicit new kernel.

    No package installation, sys.path mutation, ambient collection discovery,
    module reload, or Python namespace reset is performed here.
    """
    def __init__(self):
        self.fingerprint = None
        self.imported = {}
        self.warnings = []
        self.finder = None
        self.by_name = {}
        self.restart_required = False

    def load(self, name):
        """Return only an accepted configured skill, never an ambient module."""
        if self.restart_required:
            raise RuntimeError("Python skills changed; request an explicit restart before loading a skill")
        if name not in self.by_name:
            raise ValueError("No imported configured Python skill: " + str(name) +
                             "; inspect skill refresh warnings")
        return self.by_name[name]

    def refresh(self, modules, protected_names=()):
        try:
            modules, fingerprint = _snapshot(modules)
        except (OSError, ValueError, KeyError, TypeError) as error:
            self.restart_required = self.fingerprint is not None
            return LoadResult(warnings=[dict(code="skill-source-error", message=str(error))],
                              restart_required=self.fingerprint is not None)
        if self.fingerprint is not None:
            self.restart_required = fingerprint != self.fingerprint
            if self.restart_required:
                return LoadResult(warnings=[dict(code="skill-restart-required", message=
                    "Python skill source, manifest, or selection changed; restart the kernel explicitly. "
                    "Existing Python variables and skill objects have not been replaced.")],
                    fingerprint=fingerprint, restart_required=True)
            return LoadResult(dict(self.imported), list(self.warnings), fingerprint)

        protected = set(protected_names) | set(sys.stdlib_module_names) | {"stead", "stead_client"}
        usable = []
        for item in modules:
            name = item["import_name"]
            if name in protected or name in sys.modules:
                self.warnings.append(dict(name=item["name"], code="skill-import-conflict",
                    message="Python skill import conflicts with an existing or protected name: " + name))
            else:
                usable.append(item)
        self.finder = _SkillFinder(usable)
        # Find only configured package names; normal dependencies remain in the
        # worker interpreter's own environment. No source directory leaks to sys.path.
        sys.meta_path.insert(0, self.finder)
        for item in usable:
            name = item["import_name"]
            before = set(sys.modules)
            try:
                module = importlib.import_module(name)
                if callable(getattr(module, "run", None)):
                    module.__class__ = CallableSkill
                    module.__doc__ = module.run.__doc__
                    try:
                        module.__signature__ = inspect.signature(module.run)
                    except (ValueError, TypeError):
                        pass
                self.imported[name] = module
            except (Exception, SystemExit) as error:
                # An unsuccessful skill must not poison its own package cache.
                for key in set(sys.modules) - before:
                    if key == name or key.startswith(name + "."):
                        sys.modules.pop(key, None)
                message = "Python skill " + item["name"] + " could not import: " + type(error).__name__ + ": " + str(error)
                self.imported[name] = UnavailableSkill(name, message)
                self.warnings.append(dict(name=item["name"], code="skill-import-failed", message=message))
        self.by_name = {item["name"]: self.imported[item["import_name"]] for item in usable}
        self.fingerprint = fingerprint
        return LoadResult(dict(self.imported), list(self.warnings), fingerprint)
