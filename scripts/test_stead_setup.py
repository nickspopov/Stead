import contextlib
import fcntl
import importlib.machinery
import importlib.util
import io
import json
import os
from pathlib import Path
import plistlib
import shutil
import socket
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest import mock

SCRIPTS = Path(__file__).resolve().parent


def load(name, file):
    loader = importlib.machinery.SourceFileLoader(name, str(SCRIPTS / file))
    spec = importlib.util.spec_from_loader(loader.name, loader)
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


setup = load("stead_setup", "stead-setup")
service = setup.service
build_release = load("build_release", "build-release")
from test_stead_service import stub_stead  # noqa: E402


class SetupTest(unittest.TestCase):
    """The decisions of stead-setup on a temporary home; the service itself is replaced by a recorder."""

    def setUp(self):
        directory = tempfile.TemporaryDirectory(prefix="stead setup ", dir="/tmp")
        self.addCleanup(directory.cleanup)
        self.home = Path(directory.name).resolve()
        self.root = self.home / ".stead"
        self.releases = self.home / ".local/share/stead/releases"
        self.releases.mkdir(parents=True)
        self.calls, self.running = [], False
        self.web_error = []
        for target, name, value in (
                (service.Path, "home", mock.Mock(return_value=self.home)), (service.sys, "platform", "darwin"),
                (setup, "stead_service", self.stead_service), (setup, "host_status", lambda root: self.status() if self.running else None),
                (service, "install_entry_points", self.entry_points)):
            patcher = mock.patch.object(target, name, value)
            patcher.start()
            self.addCleanup(patcher.stop)

    def status(self):
        web = setup.web_listen(json.loads((self.root / "host.json").read_text()))
        error = {"error": "busy"} if web in self.web_error else {}
        return {"state": "running", "details": {"profiles": [{"id": "default", "state": "running"}], "web": {"listen": web, **error} if web else None}}

    def stead_service(self, release, action, *arguments):
        self.calls.append(action)
        if action == "install":
            job = service.service_manager(self.root)
            job.write(service.current_arguments(self.root), self.root)
        self.running = action == "start"

    def entry_points(self, release):
        link, app = self.home / ".local/bin/stead", self.home / "Applications/Stead.app/Contents"
        if not os.path.lexists(link):
            service.point_symlink(link, service.current_link() / "bin/stead")
            app.mkdir(parents=True, exist_ok=True)
            (app / "Info.plist").write_bytes(plistlib.dumps({"CFBundleIdentifier": service.APP_ID}))
        return []

    def release(self, revision, tag="v0.2.0-alpha", parent=None):
        """An unpacked release whose programs answer; stead init makes a config.json."""
        release = (parent or self.releases) / revision[:12]
        for path in ("bin", "scripts", "runtime/node/bin", "runtime/python/bin"):
            (release / path).mkdir(parents=True)
        (release / "bin/stead").write_bytes(
            b"#!/bin/sh\nif [ \"$1\" = init ]; then mkdir -p \"$3\" && echo '{\"provider\":\"anthropic\"}' >\"$3/config.json\"; fi\nexit 0\n" + stub_stead(tag, revision))
        for path in ("runtime/node/bin/node", "runtime/python/bin/python3.13"):
            (release / path).write_text("#!/bin/sh\nexit 0\n")
        for path in ("bin/stead", "runtime/node/bin/node", "runtime/python/bin/python3.13"):
            (release / path).chmod(0o700)
        (release / "scripts/stead-service").touch()
        (release / "release.json").write_text(json.dumps({"version": tag, "revision": revision, "platform": "macos-arm64"}))
        return release

    def install(self, release, *options):
        parser_args = setup.argparse.Namespace(release=release, web=None, no_login=True, no_open=True)
        for option in options:
            setattr(parser_args, *option)
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            setup.install(parser_args, None)
        return out.getvalue()

    def host(self):
        return json.loads((self.root / "host.json").read_text())

    def test_new_installation_then_repeat_keeps_everything(self):
        release = self.release("a" * 40)
        with mock.patch.object(setup, "free_port", return_value=8788):
            text = self.install(release)
        self.assertEqual(self.host(), {"repository": str(release), "web": {"listen": "127.0.0.1:8788"}})
        self.assertEqual(self.root.stat().st_mode & 0o777, 0o700)
        self.assertEqual((self.root / "host.json").stat().st_mode & 0o777, 0o600)
        self.assertEqual(self.calls, ["stop", "install", "start"])
        current = self.home / ".local/share/stead/current"
        self.assertEqual(os.readlink(current), str(release))
        arguments = service.service_manager(self.root).arguments()
        self.assertFalse([a for a in arguments if str(release) in a], "the job must not name one release")
        self.assertEqual(arguments[0], str(current / "runtime/python/bin/python3.13"))
        for line in ("http://127.0.0.1:8788", "web token create", str(self.home / "Applications/Stead.app")):
            self.assertIn(line, text)
        # The owner's edits survive a repeat, which does not even restart the service.
        edited = {**self.host(), "defaultAgent": "default", "web": {"listen": "0.0.0.0:9000"}}
        (self.root / "host.json").write_text(json.dumps(edited))
        (self.root / "agents/default/note").write_text("mine")
        self.calls.clear()
        self.install(release)
        self.assertEqual((self.host(), self.calls), (edited, []))
        self.assertEqual((self.root / "agents/default/note").read_text(), "mine")
        self.install(release, ("web", False))
        self.assertEqual(self.host()["web"], {"listen": ""})
        self.assertEqual(self.calls, ["stop", "start"])

    def test_web_options_keep_other_settings_and_finish_after_an_interruption(self):
        release = self.release("a" * 40)
        self.installed(release, web={"listen": "0.0.0.0:9000", "origin": "https://mac.example"})
        self.install(release)
        with mock.patch.object(setup, "ensure_service", side_effect=KeyboardInterrupt), self.assertRaises(KeyboardInterrupt):
            self.install(release, ("web", False))
        self.assertEqual(self.host()["web"], {"listen": "", "origin": "https://mac.example"})
        self.calls.clear()
        still_serving = {**self.status(), "details": {"profiles": [], "web": {"listen": "0.0.0.0:9000"}}}
        with mock.patch.object(setup, "host_status", side_effect=[still_serving]), mock.patch.object(setup, "wait_ready", return_value=self.status()):
            self.install(release, ("web", False))
        self.assertEqual(self.calls, ["stop", "start"])
        self.install(release, ("web", True))
        self.assertEqual(self.host()["web"]["origin"], "https://mac.example")
        self.assertTrue(self.host()["web"]["listen"].startswith("127.0.0.1:"))

    def test_foreign_files_in_our_places_stay(self):
        release = self.release("a" * 40)
        current = self.home / ".local/share/stead/current"
        elsewhere = self.home / "mine"
        elsewhere.mkdir()
        current.symlink_to(elsewhere)
        with self.assertRaisesRegex(setup.Stop, "not a link to a Stead release"):
            self.install(release)
        self.assertEqual(os.readlink(current), str(elsewhere))
        current.unlink()
        (self.releases / "mine").mkdir()
        current.symlink_to(self.releases / "mine")
        with self.assertRaisesRegex(setup.Stop, "not a link to a Stead release"):
            self.install(release)
        current.unlink()
        self.root.mkdir()
        (self.root / "agents").symlink_to(elsewhere)
        for profile in (False, True):
            if profile:
                (elsewhere / "default").mkdir()
                (elsewhere / "default/config.json").write_text("{}")
                (self.root / "host.json").write_text('{"repository":"/gone"}')
            with self.subTest(profile=profile), self.assertRaisesRegex(setup.Stop, "agents is not a folder that Stead made"):
                self.install(release)
            self.assertEqual((sorted(p.name for p in self.root.iterdir()), self.calls), (["agents", "host.json"] if profile else ["agents"], []))
            self.assertFalse(os.path.lexists(current))
        (self.root / "host.json").unlink()
        (self.root / "agents").unlink()
        (self.root / "agents/.install").mkdir(parents=True)
        (self.root / "agents/.install/note").write_text("mine")
        self.install(release)
        self.assertEqual((self.root / "agents/.install/note").read_text(), "mine")

    def test_the_summary_names_only_what_is_ours(self):
        release = self.release("a" * 40)
        (self.home / ".local/bin").mkdir(parents=True)
        (self.home / ".local/bin/stead").write_text("another program")
        self.web_error = ["127.0.0.1:9000"]
        self.installed(release, web={"listen": "127.0.0.1:9000"})
        (self.root / "agents/default/state.sqlite").touch()
        text = self.install(release)
        current = self.home / ".local/share/stead/current"
        self.assertIn(f"'{current}/bin/stead'", text)
        self.assertIn(f"{current}/Stead.app", text)
        self.assertIn("not available now: busy", text)
        self.assertNotIn("http://", text)
        self.assertNotIn("web token", text)

    def test_the_summary_does_not_call_an_agent_without_a_login_ready(self):
        web = {"details": {"web": {"listen": "127.0.0.1:8787"}}}

        def summary(sign_in, updated=False):
            out = io.StringIO()
            with contextlib.redirect_stdout(out):
                setup.summary(self.home, "v1", web, sign_in, updated)
            return out.getvalue()

        text = summary("Sign in with: X")
        self.assertIn("one step is left", text)
        self.assertNotIn("ready", text)
        self.assertTrue(text.endswith("Sign in with: X\n"))
        self.assertIn("is ready", summary(""))
        self.assertIn("New conversation", summary(""))
        self.assertNotIn("New conversation", summary(None))
        self.assertIn("host stop", summary(None))
        self.assertIn("v1 is installed.", summary(None, True))

    def test_interruption_at_any_step_is_continued(self):
        release = self.release("a" * 40)
        steps = [(setup, "write_host"), (service, "point_symlink"), (setup, "create_agent"), (setup.os, "rename"), (setup, "ensure_service"), (setup, "wait_ready")]
        for target, name in steps:
            with self.subTest(before=name):
                for path in (self.root, self.home / "Library"):
                    shutil.rmtree(path, ignore_errors=True)
                self.running = False
                with mock.patch.object(target, name, side_effect=KeyboardInterrupt), self.assertRaises(KeyboardInterrupt):
                    self.install(release)
                self.install(release)
                self.assertEqual(self.host()["repository"], str(release))
                self.assertEqual([p.name for p in (self.root / "agents").iterdir()], ["default"])
                self.assertTrue(self.running)

    def test_a_port_taken_before_the_host_starts_is_replaced(self):
        self.web_error = ["127.0.0.1:8787", "127.0.0.1:8790"]
        with mock.patch.object(setup, "free_port", side_effect=[8787, 8790, 8795]) as choose:
            self.install(self.release("a" * 40))
        self.assertEqual(self.host()["web"]["listen"], "127.0.0.1:8795")
        self.assertEqual([c.args for c in choose.call_args_list], [(), (8788,), (8791,)])

    def test_free_port_sees_a_listener_on_all_addresses(self):
        # With SO_REUSEADDR a bind of 127.0.0.1:PORT succeeds here and takes over the other program's traffic.
        with socket.socket(socket.AF_INET6) as other:
            other.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 0)
            other.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            other.bind(("::", 0))
            other.listen()
            port = other.getsockname()[1]
            self.assertGreater(setup.free_port(port), port)

    def test_unknown_or_broken_homes_are_left_alone(self):
        release = self.release("a" * 40)
        agent = self.root / "agents/default/config.json"
        agent.parent.mkdir(parents=True)
        agent.write_text("{}")
        with self.assertRaisesRegex(setup.Stop, "no installer made"):
            self.install(release)
        for text in ("{", "[]", "{}", '{"repository":"relative"}', '{"repository":3}', '{"repository":"/x","python":123}', '{"repository":"/x","web":[1]}', '{"repository":"/x","web":false}'):
            (self.root / "host.json").write_text(text)
            with self.subTest(text=text), self.assertRaisesRegex(setup.Stop, "not a valid host configuration"):
                self.install(release)
            self.assertEqual((self.root / "host.json").read_text(), text)
        shutil.rmtree(agent.parent)
        for host, archive in ({"repository": "/my/release"}, False), ({"repository": str(release)}, True):
            (self.root / "host.json").write_text(json.dumps(host))
            if archive:
                (self.root / "archive").mkdir()
            with self.subTest(host=host), self.assertRaisesRegex(setup.Stop, "no agent to update"):
                self.install(release)
            self.assertEqual(self.host(), host)
        agent.parent.mkdir()
        agent.write_text("{}")
        (self.root / "host.json").write_text(json.dumps({"repository": str(release)}))
        (self.home / ".local/share/stead/current").mkdir()
        with self.assertRaisesRegex(setup.Stop, "is not a link to a Stead release"):
            self.install(release)
        self.assertEqual(self.calls, [])

    def test_unwritable_folder_stops_before_any_change(self):
        (self.home / "Applications").mkdir(mode=0o500)
        with self.assertRaisesRegex(setup.Stop, "Applications"):
            self.install(self.release("a" * 40))
        self.assertFalse(self.root.exists())

    def installed(self, release, **config):
        (self.root / "agents/default").mkdir(parents=True)
        (self.root / "agents/default/config.json").write_text('{"provider":"kimi-coding","model":"k3"}')
        (self.root / "host.json").write_text(json.dumps({"repository": str(release), **config}))

    def test_update_goes_through_switch_and_keeps_explicit_paths(self):
        old, new = self.release("a" * 40, "v0.2.9-alpha"), self.release("b" * 40, "v0.2.10-alpha")
        config = {"python": "/my/python", "node": "/my/node", "web": {"listen": "127.0.0.1:8787"}}
        self.installed(old, **config)
        launcher = self.root / "run host.zsh"
        launcher.write_text(f"exec {old}/bin/stead host --root {self.root}\n")
        job = service.service_manager(self.root)
        job.write(["python", "wrapper", "run", "--root", str(self.root), "--binary", str(launcher)], self.root)

        def switched(job, lock):
            job.log = lambda *parts: None
            job.launcher_text = launcher.read_text()
            job.apply()
            job.receipt = {"result": "ok", "entry_point_warnings": []}
            job.receipt_path.write_text(json.dumps(job.receipt))
            self.running = True
            return os.posix_spawn("/usr/bin/true", ["true"], {})

        (self.root / "service").mkdir()
        with mock.patch.object(service, "detach", switched):
            text = self.install(new)
        self.assertIn("Updating v0.2.9-alpha -> v0.2.10-alpha", text)
        self.assertEqual(self.host(), {"repository": str(new), **config})
        self.assertEqual(launcher.read_text(), f"exec {new}/bin/stead host --root {self.root}\n")
        self.assertEqual(self.calls, [])

    def test_unused_releases_are_only_named_when_nothing_uses_them(self):
        names = [c * 40 for c in "abcdef"]
        new, old = self.release(names[0], "v0.3.0-alpha"), self.release(names[1], "v0.2.10-alpha")
        idle, running, venv, other = (self.release(n, "v0.2.9-alpha") for n in names[2:])
        self.release("9" * 40, "v0.4.0-alpha")  # newer than both: perhaps an update that was reverted
        (self.releases / "handmade").mkdir()
        self.installed(new)
        config = self.root / "agents/default/.venv/pyvenv.cfg"
        config.parent.mkdir()
        config.write_text(f"home = {self.home}/python alias/bin\n")
        (config.parent / "bin").mkdir()
        (config.parent / "bin/python").symlink_to(venv / "runtime/python/bin/python3.13")
        second = self.home / "second root"
        second.mkdir()
        (second / "host.json").write_text(json.dumps({"repository": str(other)}))
        service.service_manager(second).write(["python", "wrapper", "run", "--root", str(second), "--binary", str(other / "bin/stead")], second)
        listing = f"n{new}/bin/stead\nn{running}/bin/stead\n"
        alias = self.home.parent / (self.home.name + " alias")  # a home reached through a link names the same releases
        alias.symlink_to(self.home)
        self.addCleanup(alias.unlink)
        with mock.patch.object(setup, "run", lambda *a, **k: mock.Mock(stdout=listing)):
            with mock.patch.object(service.Path, "home", return_value=alias):
                self.assertEqual(setup.unused_releases(self.root, (new, old)), [idle])
            self.assertEqual(setup.unused_releases(self.root, (new, old)), [idle])
            out = io.StringIO()
            with contextlib.redirect_stdout(out):
                setup.report_unused(self.root, (new, old))
            self.assertIn(f"rm -rf '{idle}'", out.getvalue())
            listing = ""
            self.assertEqual(setup.unused_releases(self.root, (new, old)), [])
        self.assertTrue(idle.is_dir())

    def test_a_repeat_keeps_an_address_that_is_not_available_yet(self):
        release = self.release("a" * 40)
        for agent, listen in (("coder", "127.0.0.1:9999"), ("default", "100.100.1.1:9999")):
            with self.subTest(agent=agent):
                shutil.rmtree(self.root, ignore_errors=True)
                self.installed(release, web={"listen": listen})
                (self.root / "agents/default").rename(self.root / "agents" / agent)
                self.web_error = [listen]
                self.assertIn("not available now", self.install(release))
                self.assertEqual(self.host()["web"]["listen"], listen)

    def test_update_through_the_current_link_keeps_the_previous_release(self):
        old, new = self.release("a" * 40, "v0.2.9-alpha"), self.release("b" * 40, "v0.2.10-alpha")
        current = self.home / ".local/share/stead/current"
        current.symlink_to(old)
        self.installed(current)

        def update(*_):
            service.point_symlink(current, new)
            return self.status()

        with mock.patch.object(setup, "update", update), mock.patch.object(setup, "report_unused") as report:
            self.install(new)
        self.assertEqual(report.call_args.args, (self.root, (new, old)))

    def test_older_release_is_refused(self):
        old, new = self.release("a" * 40, "v0.2.10-alpha"), self.release("b" * 40, "v0.2.9-alpha")
        self.installed(old)
        with self.assertRaisesRegex(setup.Stop, "older than the installed"):
            self.install(new)
        self.assertEqual((self.host()["repository"], self.calls), (str(old), []))

    def test_home_without_its_release_is_backed_up_and_reused(self):
        release = self.release("b" * 40)
        self.installed("/gone/release", node="/my/node")
        self.install(release)
        self.assertEqual(self.host(), {"repository": str(release), "node": "/my/node"})
        backup, = (self.root / "backups").iterdir()
        self.assertEqual(json.loads((backup / "home/host.json").read_text())["repository"], "/gone/release")
        self.assertEqual(self.calls, ["stop", "stop", "install", "start"])

    def test_place(self):
        staged = lambda revision: self.release(revision, parent=Path(tempfile.mkdtemp(dir=self.home)))
        first = staged("a" * 40)
        target = setup.place(first, self.releases)
        self.assertEqual((target, first.exists()), (self.releases / ("a" * 12), False))
        (target / "mark").touch()
        self.assertEqual(setup.place(staged("a" * 40), self.releases), target)
        self.assertTrue((target / "mark").exists(), "a sound release is not replaced")
        (target / "runtime/node/bin/node").unlink()
        setup.place(staged("a" * 40), self.releases)
        self.assertFalse((target / "mark").exists(), "a damaged release is replaced")
        (target / "release.json").unlink()
        with self.assertRaisesRegex(setup.Stop, "this installer did not make it"):
            setup.place(staged("a" * 40), self.releases)
        broken = staged("c" * 40)
        (broken / "bin/stead").write_text("#!/bin/sh\nexit 3\n")
        with self.assertRaisesRegex(setup.Stop, "do not run on this Mac"):
            setup.place(broken, self.releases)
        self.assertFalse((self.releases / ("c" * 12)).exists())

    def test_login_asks_once_and_never_fails(self):
        release = self.release("a" * 40)
        self.installed(release)
        (self.root / "agents/default/config.json").write_text('{"provider":"anthropic"}')
        log = self.home / "stead.log"
        (release / "bin/stead").write_text(f"#!/bin/sh\necho \"$*\" >>'{log}'\n[ \"$2\" = status ] && echo '{{\"codex\":false,\"anthropic\":false}}'\n[ \"$2\" != login ] || exit ${{LOGIN:-0}}\n[ \"$1\" != model ] || exit ${{MODEL:-0}}\n")

        def answer(text, code="0", model="0"):
            log.unlink(missing_ok=True)
            path = self.home / "answers"
            path.write_text(text)
            out = io.StringIO()
            with open(path) as reader, contextlib.redirect_stdout(out), mock.patch.dict(os.environ, LOGIN=code, MODEL=model):
                pending = setup.login(self.root, release, (reader, io.StringIO()))
            return pending, out.getvalue(), [line.split(" --home")[0] for line in log.read_text().splitlines()][1:]

        self.assertEqual(answer("x\n2\n"), ("", "", ["auth login --provider codex", "model set openai-codex/gpt-6.3-astra"]))
        self.assertEqual(answer("\n"), ("", "", ["auth login --provider anthropic"]))
        pending, text, calls = answer("2\n", "1")
        self.assertIn("did not finish", text)
        self.assertIn("auth login --provider codex", pending)
        self.assertEqual(calls, ["auth login --provider codex"])
        self.assertIn("still uses anthropic/", answer("2\n", model="1")[0])
        self.assertIn("model set openai-codex/", answer("3\n")[0])
        self.assertIn("cannot answer before you sign in", answer("")[0])
        (release / "bin/stead").write_text("#!/bin/sh\nexit 1\n")
        self.assertIn("could not be checked", setup.login(self.root, release, None))


@unittest.skipUnless(sys.platform == "darwin" and os.uname().machine == "arm64", "install.sh is for Apple silicon Macs")
class InstallScriptTest(unittest.TestCase):
    """install.sh up to the hand-over to stead-setup, which here only reports its arguments."""

    def setUp(self):
        directory = tempfile.TemporaryDirectory(prefix="stead install ", dir="/tmp")
        self.addCleanup(directory.cleanup)
        self.top = Path(directory.name).resolve()
        self.home = self.top / "home dir"
        self.home.mkdir()
        self.tools = self.top / "tools"
        self.tools.mkdir()
        self.tool("launchctl", "exit 0")
        python = self.top / "stead/runtime/python/bin/python3.13"
        python.parent.mkdir(parents=True)
        python.write_text("#!/bin/bash\nprintf '%s\\n' setup \"${@:2}\"\n")
        python.chmod(0o755)
        (self.top / "stead/scripts").mkdir()
        (self.top / "stead/scripts/stead-setup").touch()
        self.archive = self.pack("good archive.tar.gz")

    def tool(self, name, body):
        path = self.tools / name
        path.write_text(f"#!/bin/bash\n{body}\n")
        path.chmod(0o755)

    def pack(self, name):
        archive = self.top / name
        with tarfile.open(archive, "w:gz") as stream:
            stream.add(self.top / "stead", "stead")
        Path(str(archive) + ".sha256").write_text(f"{build_release.sha256(archive)}  {name}\n")
        return archive

    def run_script(self, *arguments, piped=False):
        script = SCRIPTS.parent / "install.sh"
        env = {"HOME": str(self.home), "PATH": f"{self.tools}:/usr/bin:/bin:/usr/sbin:/sbin"}
        command = ["/bin/bash", "-s", "--"] if piped else ["/bin/bash", str(script)]
        result = subprocess.run([*command, *map(str, arguments)], env=env, input=script.read_text() if piped else None, capture_output=True, text=True, timeout=60)
        releases = self.home / ".local/share/stead/releases"
        self.assertEqual(list(releases.iterdir()) if releases.exists() else [], [], "the staging directory must go away")
        return result

    def test_local_archive_reaches_setup_with_its_options(self):
        result = self.run_script("--from", self.archive, "--no-open", "--no-web")
        self.assertEqual(result.returncode, 0, result.stderr)
        lines = result.stdout.splitlines()
        self.assertEqual(lines[lines.index("setup") + 1], "--staged")
        self.assertEqual(lines[-2:], ["--no-open", "--no-web"])

    def test_quarantine_of_a_browser_download_does_not_reach_the_programs(self):
        python = self.top / "stead/runtime/python/bin/python3.13"
        python.write_text("#!/bin/bash\n/usr/bin/xattr \"$0\"\n")
        archive = self.pack("browser.tar.gz")
        subprocess.run(["/usr/bin/xattr", "-w", "com.apple.quarantine", "0081;00000000;Safari;", str(archive)], check=True)
        result = self.run_script("--from", archive)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn("quarantine", result.stdout)

    def test_wrong_archives_install_nothing(self):
        tampered = self.pack("tampered.tar.gz")
        with open(tampered, "ab") as stream:
            stream.write(b"x")
        missing = self.pack("unsigned.tar.gz")
        Path(str(missing) + ".sha256").unlink()
        page = self.pack("page.tar.gz")
        Path(str(page) + ".sha256").write_text("<html>\n")
        (self.top / "stead/scripts/stead-setup").unlink()
        for arguments, message in (((tampered,), "does not match its checksum"), ((missing,), "no checksum"), ((page,), "not a SHA-256 value"),
                                   ((self.archive, "--sha256", "0" * 64), "does not match its checksum"),
                                   ((self.pack("other.tar.gz"),), "not a Stead release"), ((self.top / "none",), "cannot read")):
            with self.subTest(message=message):
                result = self.run_script("--from", *arguments)
                self.assertEqual(result.returncode, 1)
                self.assertIn(message, result.stderr)
                self.assertNotIn("setup", result.stdout)

    def test_system_problems_are_named(self):
        for tool, body, message in (("sysctl", "echo 0", "Intel"), ("uname", "echo Linux", "for macOS"), ("sw_vers", "echo 12.7", "macOS 13"),
                                    ("id", '[ "$1" = -u ] && echo 0 || echo root', "without sudo"), ("xcode-select", "exit 2", "xcode-select --install"),
                                    ("launchctl", "exit 113", "no desktop session"), ("df", "echo; echo d 1 1 5000 1", "free disk space")):
            with self.subTest(tool=tool):
                original = (self.tools / tool).read_text() if (self.tools / tool).exists() else None
                self.tool(tool, body)
                result = self.run_script("--from", self.archive)
                self.assertEqual(result.returncode, 1)
                self.assertIn(message, result.stderr)
                (self.tools / tool).unlink() if original is None else (self.tools / tool).write_text(original)
        shutil.rmtree(self.home / ".local")
        (self.home / ".local").mkdir(mode=0o500)
        self.assertIn("cannot write to", self.run_script("--from", self.archive).stderr)

    def test_piped_script_downloads_the_archive_and_its_checksum(self):
        self.tool("curl", f"""url="${{@: -1}}"; out=; while [ $# -gt 0 ]; do [ "$1" = -o ] && out=$2; shift; done
case "$url" in *api.github.com*) cat '{self.top}/releases.json' ;; *.sha256) cat '{self.archive}.sha256' ;; *) cp '{self.archive}' "$out" ;; esac; echo "$url" >>'{self.top}/urls'""")
        base = "https://github.com/nickspopov/stead/releases/download"
        listed = base.replace("/stead/", "/Stead/")  # the spelling GitHub answers with
        # A newer release without the archive is passed over, and v0.2.10 is newer than v0.2.9.
        listing = [{"tag_name": tag, "prerelease": True, "assets": [{"name": name, "browser_download_url": f"{listed}/{tag}/{name}"} for name in names]}
                   for tag, names in (("v0.3.0-alpha", ["notes.txt"]), ("v0.2.9-alpha", ["stead-macos-arm64.tar.gz"]),
                                      ("v0.2.10-alpha", ["stead-macos-arm64.tar.gz", "stead-macos-arm64.tar.gz.sha256"]))]
        for indent in (2, None):
            (self.top / "releases.json").write_text(json.dumps(listing, indent=indent))
            (self.top / "urls").unlink(missing_ok=True)
            result = self.run_script(piped=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("setup", result.stdout)
        self.run_script("--version", "v1", piped=True)
        self.assertEqual((self.top / "urls").read_text().split(), ["https://api.github.com/repos/nickspopov/stead/releases?per_page=100",
                         *(f"{at}/{tag}/stead-macos-arm64.tar.gz{end}" for at, tag in ((listed, "v0.2.10-alpha"), (base, "v1")) for end in (".sha256", ""))])
        (self.top / "releases.json").write_text("[]")
        result = self.run_script(piped=True)
        self.assertEqual(result.returncode, 1)
        self.assertIn("no published release", result.stderr)
        self.tool("curl", "exit 22")
        result = self.run_script(piped=True)
        self.assertEqual(result.returncode, 1)
        self.assertIn("cannot read the list of releases", result.stderr)
        self.assertIn("cannot download", self.run_script("--version", "v1", piped=True).stderr)

    def test_partly_received_script_does_nothing(self):
        text = (SCRIPTS.parent / "install.sh").read_text()
        result = subprocess.run(["/bin/bash"], env={"HOME": str(self.home), "PATH": "/usr/bin:/bin"}, input=text[:text.rindex("main")], capture_output=True, text=True)
        self.assertEqual((result.returncode, result.stdout, result.stderr), (0, "", ""))


class ReleaseToolsTest(unittest.TestCase):
    def test_pins_and_fetch(self):
        pins = json.loads((SCRIPTS / "runtimes.json").read_text())
        self.assertEqual(set(pins), {"node", "python", "python-licenses"})
        for pin in pins.values():
            self.assertRegex(pin["sha256"], r"^[0-9a-f]{64}$")
            self.assertTrue(pin["url"].startswith("https://"))
        with tempfile.TemporaryDirectory() as directory:
            cache = Path(directory)
            (cache / "a+b.tar.gz").write_bytes(b"data")
            pin = {"url": "https://example.invalid/a%2Bb.tar.gz", "sha256": "3a6eb0790f39ac87c94f3856b2dd2c5d110e6811602261a9a923d3bb23adc8b7"}
            self.assertEqual(build_release.fetch(pin, cache).read_bytes(), b"data")
            with self.assertRaisesRegex(SystemExit, "does not match"):
                build_release.fetch({**pin, "sha256": "0" * 64}, cache)

    def test_lock_is_held_by_the_detached_switch(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "lock"
            lock = os.open(path, os.O_CREAT | os.O_RDWR)
            fcntl.flock(lock, fcntl.LOCK_EX)

            class Job:
                log_path = Path(directory) / "log"

                def run(self):
                    os.read(0, 1)  # /dev/null
                    while not (Path(directory) / "go").exists():
                        setup.time.sleep(0.02)

            pid = service.detach(Job(), lock)
            os.close(lock)
            other = os.open(path, os.O_RDWR)
            with self.assertRaises(BlockingIOError):
                fcntl.flock(other, fcntl.LOCK_EX | fcntl.LOCK_NB)
            (Path(directory) / "go").touch()
            self.assertEqual(os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1]), 0)
            fcntl.flock(other, fcntl.LOCK_EX | fcntl.LOCK_NB)
            os.close(other)


if __name__ == "__main__":
    unittest.main()
