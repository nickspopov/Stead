"""Skills run only from test-owned source packages in the native interpreter."""
import asyncio
import inspect
from pathlib import Path
import sys
import tempfile
import types
import unittest

from stead_client.skill_loader import SkillLoader, UnavailableSkill


class SkillTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.root = Path(self.temp.name)
        self.names = []
        self.finders = list(sys.meta_path)

    def tearDown(self):
        sys.meta_path[:] = self.finders
        for key in list(sys.modules):
            if any(key == name or key.startswith(name + ".") for name in self.names):
                sys.modules.pop(key, None)
        self.temp.cleanup()

    def skill(self, code, name="stead-fixture"):
        imported = name.replace("-", "_")
        self.names.append(imported)
        directory = self.root / name
        source = directory / "src"
        package = source / imported
        package.mkdir(parents=True)
        init = package / "__init__.py"
        init.write_text(code)
        manifest = directory / "pyproject.toml"
        manifest.write_text('[project]\nname = "' + name + '"\nversion = "0.0.1"\ndependencies = []\n')
        return dict(name=name, import_name=imported, directory=str(directory),
                    source_dir=str(source), init_path=str(init), manifest_path=str(manifest))

    def test_callable_async_sync_doc_signature_and_normal_module(self):
        async_skill = self.skill('async def run(text: str, *, top: int = 2) -> str:\n    """Echo API."""\n    return text * top\n')
        sync_skill = self.skill('def run(n=3):\n    return n + 1\n', "stead-sync")
        plain = self.skill('value = 17\n', "stead-plain")
        result = SkillLoader().refresh([async_skill, sync_skill, plain])
        self.assertFalse(result.restart_required)
        self.assertEqual(result.warnings, [])
        module = result.globals["stead_fixture"]
        self.assertIsInstance(module, types.ModuleType)
        self.assertEqual(asyncio.run(module("a", top=3)), "aaa")
        self.assertEqual(asyncio.run(module.run("a")), "aa")
        self.assertEqual(module.__doc__, "Echo API.")
        self.assertEqual(inspect.signature(module), inspect.signature(module.run))
        self.assertEqual(asyncio.run(result.globals["stead_sync"]()), 4)
        self.assertFalse(callable(result.globals["stead_plain"]))
        self.assertEqual(result.globals["stead_plain"].value, 17)

    def test_failed_import_is_placeholder_and_kernel_survives(self):
        item = self.skill('raise ImportError("fixture dependency missing")\n')
        result = SkillLoader().refresh([item])
        placeholder = result.globals["stead_fixture"]
        self.assertIsInstance(placeholder, UnavailableSkill)
        self.assertEqual(result.warnings[0]["code"], "skill-import-failed")
        with self.assertRaisesRegex(RuntimeError, "fixture dependency missing"):
            asyncio.run(placeholder())
        with self.assertRaisesRegex(RuntimeError, "fixture dependency missing"):
            asyncio.run(placeholder.run())
        self.assertNotIn("stead_fixture", sys.modules)
        self.assertEqual(2 + 2, 4)

    def test_source_edit_deletion_selection_manifest_require_restart(self):
        for mutation in ("source", "manifest", "deleted", "selection", "resource"):
            with self.subTest(mutation=mutation):
                self.tearDown()
                self.setUp()
                item = self.skill('def run(): return "old"\n')
                loader = SkillLoader()
                first = loader.refresh([item])
                before = first.globals["stead_fixture"]
                untouched = loader.refresh([item])
                self.assertIs(untouched.globals["stead_fixture"], before)
                items = [item]
                if mutation == "source":
                    Path(item["init_path"]).write_text('def run(): return "new"\n')
                elif mutation == "manifest":
                    Path(item["manifest_path"]).write_text("changed")
                elif mutation == "deleted":
                    Path(item["init_path"]).unlink()
                elif mutation == "selection":
                    items = []
                else:
                    (Path(item["source_dir"]) / "resource.txt").write_text("data")
                changed = loader.refresh(items)
                self.assertTrue(changed.restart_required)
                self.assertEqual(changed.globals, {})
                self.assertTrue(changed.warnings)
                self.assertEqual(asyncio.run(before()), "old")
                self.assertIs(sys.modules["stead_fixture"], before)

    def test_init_and_relative_submodule_use_source_not_stale_bytecode(self):
        item = self.skill('from .helper import value\ndef run(): return value\n')
        helper = Path(item["init_path"]).with_name("helper.py")
        helper.write_text('value = "old"\n')
        import py_compile
        py_compile.compile(str(helper), doraise=True)
        original = helper.stat()
        helper.write_text('value = "new"\n')
        import os
        os.utime(helper, ns=(original.st_atime_ns, original.st_mtime_ns))
        result = SkillLoader().refresh([item])
        self.assertEqual(asyncio.run(result.globals["stead_fixture"]()), "new")

    def test_no_ambient_import_or_sys_path_injection(self):
        item = self.skill('from .helper import value\ndef run(): return value\n')
        Path(item["init_path"]).with_name("helper.py").write_text("value = 9\n")
        (Path(item["source_dir"]) / "private_ambient.py").write_text("raise RuntimeError('must not import')\n")
        before = list(sys.path)
        result = SkillLoader().refresh([item])
        self.assertEqual(sys.path, before)
        self.assertEqual(asyncio.run(result.globals["stead_fixture"]()), 9)
        self.assertNotIn("private_ambient", sys.modules)

    def test_protected_and_existing_imports_are_not_overwritten(self):
        item = self.skill('raise RuntimeError("must not execute")\n')
        original = types.ModuleType("stead_fixture")
        sys.modules["stead_fixture"] = original
        result = SkillLoader().refresh([item])
        self.assertEqual(result.globals, {})
        self.assertEqual(result.warnings[0]["code"], "skill-import-conflict")
        self.assertIs(sys.modules["stead_fixture"], original)
        sys.modules.pop("stead_fixture")
        result = SkillLoader().refresh([item], protected_names=["stead_fixture"])
        self.assertEqual(result.globals, {})
        self.assertEqual(result.warnings[0]["code"], "skill-import-conflict")

    def test_invalid_source_and_symlink_are_reported_without_execution(self):
        item = self.skill('raise RuntimeError("must not execute")\n')
        init = Path(item["init_path"])
        target = self.root / "private.py"
        target.write_text(init.read_text())
        init.unlink()
        init.symlink_to(target)
        result = SkillLoader().refresh([item])
        self.assertEqual(result.globals, {})
        self.assertEqual(result.warnings[0]["code"], "skill-source-error")
        self.assertNotIn("stead_fixture", sys.modules)

    def test_lookup_returns_only_accepted_skills_and_refuses_changed_snapshot(self):
        item = self.skill("async def run(): return 42\n")
        loader = SkillLoader()
        with self.assertRaises(ValueError):
            loader.load("json")
        first = loader.refresh([item])
        self.assertIs(loader.load("stead-fixture"), first.globals["stead_fixture"])
        with self.assertRaises(ValueError):
            loader.load("not-configured")
        Path(item["init_path"]).write_text("async def run(): return 43\n")
        self.assertTrue(loader.refresh([item]).restart_required)
        with self.assertRaisesRegex(RuntimeError, "explicit restart"):
            loader.load("stead-fixture")
        Path(item["init_path"]).write_text("async def run(): return 42\n")
        self.assertFalse(loader.refresh([item]).restart_required)
        self.assertEqual(asyncio.run(loader.load("stead-fixture")()), 42)

    def test_cache_files_do_not_trigger_restart(self):
        item = self.skill("value = 1\n")
        loader = SkillLoader()
        first = loader.refresh([item])
        cache = Path(item["init_path"]).parent / "__pycache__"
        cache.mkdir(exist_ok=True)
        (cache / "fixture.pyc").write_bytes(b"cache")
        result = loader.refresh([item])
        self.assertFalse(result.restart_required)
        self.assertEqual(first.fingerprint, result.fingerprint)


if __name__ == "__main__":
    unittest.main()
