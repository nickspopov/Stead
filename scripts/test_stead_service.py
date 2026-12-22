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
import signal
import sqlite3
import subprocess
import tempfile
import unittest
from unittest import mock

SCRIPT = Path(__file__).with_name("stead-service")
loader = importlib.machinery.SourceFileLoader("stead_service", str(SCRIPT))
spec = importlib.util.spec_from_loader(loader.name, loader)
service = importlib.util.module_from_spec(spec)
loader.exec_module(service)


class ServiceScriptTest(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory(prefix="stead-service-", dir="/tmp")
        self.addCleanup(self.directory.cleanup)
        self.home = Path(self.directory.name) / "agent with spaces"
        self.home.mkdir()

    def test_short_socket_is_canonical_and_private(self):
        home = self.home / ("long-home-" * 20)
        home.mkdir()
        path = service.socket_path(home)
        self.addCleanup(lambda: path.parent.rmdir())
        alias = self.home / "alias"
        alias.symlink_to(home)
        self.assertEqual(path, service.socket_path(alias))
        self.assertLessEqual(len(str(path)), 103)
        self.assertEqual(path.parent.stat().st_mode & 0o777, 0o700)
        self.assertEqual(path.parent.stat().st_uid, os.getuid())
        self.assertEqual(path.parent.name, service.hashlib.sha256(str(home.resolve()).encode()).hexdigest())
        path.parent.rmdir()
        path.parent.symlink_to(self.home)
        with self.assertRaisesRegex(RuntimeError, "unsafe service socket directory"):
            service.socket_path(home)
        path.parent.unlink()
        path.parent.mkdir(mode=0o700)
        path.symlink_to(home / "target")
        self.addCleanup(path.unlink)
        with self.assertRaisesRegex(RuntimeError, "refusing symlink"):
            service.control(home, "status")

    def test_intent_refuses_live_owner(self):
        directory = self.home / "service"
        directory.mkdir()
        with (directory / "owner.lock").open("w") as owner:
            fcntl.flock(owner, fcntl.LOCK_EX | fcntl.LOCK_NB)
            with self.assertRaisesRegex(RuntimeError, "home is owned"):
                service.write_intent(self.home, "stopped")
        service.write_intent(self.home, "stopped")
        status = json.loads((directory / "status.json").read_text())
        self.assertEqual(status["intent"], "stopped")
        self.assertFalse(status["running"])
        self.assertEqual((directory / "status.json").stat().st_mode & 0o777, 0o600)

    def test_install_is_not_activation_and_has_no_secret_environment(self):
        (self.home / "config.json").write_text("{}")
        binary = Path(self.directory.name) / "stead binary"
        binary.write_text("#!/bin/sh\nexit 0\n")
        binary.chmod(0o700)
        args = ["stead-service", "install", "--home", str(self.home), "--binary", str(binary)]
        with mock.patch.object(service.sys, "argv", args), mock.patch.object(service.sys, "platform", "darwin"), mock.patch.object(service.Path, "home", return_value=Path(self.directory.name)), mock.patch.object(service, "launchctl") as launchctl, contextlib.redirect_stdout(io.StringIO()):
            launchctl.return_value.returncode = 1
            service.main()
        launchctl.assert_called_once()
        self.assertEqual(launchctl.call_args.args[0], "print")
        plist = next((Path(self.directory.name) / "Library/LaunchAgents").glob("*.plist"))
        data = plistlib.loads(plist.read_bytes())
        self.assertEqual(data["ProgramArguments"], [str(Path(service.sys.executable).resolve()), str(SCRIPT.resolve()), "run", "--home", str(self.home.resolve()), "--binary", str(binary.resolve())])
        self.assertEqual(data["KeepAlive"], {"SuccessfulExit": False})
        self.assertNotIn("EnvironmentVariables", data)
        self.assertEqual(plist.stat().st_mode & 0o777, 0o600)

    def test_run_respects_stopped_and_execs_only_running_intent(self):
        binary = Path(self.directory.name) / "private launcher"
        binary.write_text("#!/bin/sh\nexit 0\n")
        binary.chmod(0o700)
        args = ["stead-service", "run", "--home", str(self.home), "--binary", str(binary)]
        for platform in ("darwin", "linux"):
            with self.subTest(platform=platform), mock.patch.object(service.sys, "argv", args), mock.patch.object(service.sys, "platform", platform), mock.patch.object(service.os, "execv") as execute:
                (self.home / "service/status.json").unlink(missing_ok=True)
                service.main()  # No persisted intent is stopped by default.
                execute.assert_not_called()
                service.write_intent(self.home, "stopped")
                service.main()
                execute.assert_not_called()
                service.write_intent(self.home, "running")
                service.main()
                execute.assert_called_once_with(str(binary.resolve()), [str(binary.resolve()), "slack", "--home", str(self.home.resolve())])

    def test_linux_install_writes_an_enabled_systemd_user_unit_without_starting(self):
        (self.home / "host.json").write_text("{}")
        binary = Path(self.directory.name) / "stead binary"
        binary.write_text("#!/bin/sh\nexit 0\n")
        binary.chmod(0o700)
        args = ["stead-service", "install", "--root", str(self.home), "--binary", str(binary)]
        with mock.patch.object(service.sys, "argv", args), mock.patch.object(service.sys, "platform", "linux"), mock.patch.object(service.Path, "home", return_value=Path(self.directory.name)), mock.patch.object(service, "systemctl") as systemctl, contextlib.redirect_stdout(io.StringIO()):
            systemctl.return_value.returncode = 3
            service.main()
        self.assertEqual([c.args[0] for c in systemctl.call_args_list], ["show", "daemon-reload", "enable"])
        unit = next((Path(self.directory.name) / ".config/systemd/user").glob("dev.stead.*.service"))
        self.assertEqual(systemctl.call_args.args, ("enable", unit.name))
        self.assertEqual(unit.stat().st_mode & 0o777, 0o600)
        home, text = self.home.resolve(), unit.read_text()
        self.assertIn(f'ExecStart="{Path(service.sys.executable).resolve()}" "{SCRIPT.resolve()}" "run" "--root" "{home}" "--binary" "{binary.resolve()}"\n', text)
        self.assertIn(f"StandardError=append:{home}/service/stderr.log\n", text)
        self.assertIn("Restart=on-failure\n", text)
        self.assertIn("MemoryMax=4G\n", text)
        self.assertIn("KillMode=process\n", text)
        self.assertIn("OOMPolicy=continue\n", text)
        self.assertIn("WantedBy=default.target\n", text)
        with mock.patch.object(service.sys, "argv", ["stead-service", "switch", "--root", str(self.home), "--to", "x"]), mock.patch.object(service.sys, "platform", "linux"), \
                contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
            service.main()

    def test_linux_install_refuses_paths_systemd_would_reinterpret_and_warns_on_open_env(self):
        (self.home / "host.json").write_text("{}")
        (self.home / "service").mkdir()
        (self.home / "service/env").write_text("KEY=value\n")
        (self.home / "service/env").chmod(0o640)
        for name in ("stead$HOME", "stead\\x", 'stead"x', "stead\nx"):
            binary = Path(self.directory.name) / name
            binary.write_text("#!/bin/sh\nexit 0\n")
            binary.chmod(0o700)
            args = ["stead-service", "install", "--root", str(self.home), "--binary", str(binary)]
            with mock.patch.object(service.sys, "argv", args), mock.patch.object(service.sys, "platform", "linux"), mock.patch.object(service.Path, "home", return_value=Path(self.directory.name)), \
                    mock.patch.object(service, "systemctl", return_value=mock.Mock(returncode=3, stdout="inactive\n")), self.assertRaisesRegex(RuntimeError, "unsupported character"):
                service.main()
        binary = Path(self.directory.name) / "stead 100%"
        binary.write_text("#!/bin/sh\nexit 0\n")
        binary.chmod(0o700)
        args = ["stead-service", "install", "--root", str(self.home), "--binary", str(binary)]
        stderr = io.StringIO()
        with mock.patch.object(service.sys, "argv", args), mock.patch.object(service.sys, "platform", "linux"), mock.patch.object(service.Path, "home", return_value=Path(self.directory.name)), \
                mock.patch.object(service, "systemctl", return_value=mock.Mock(returncode=3, stdout="inactive\n")), contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(stderr):
            service.main()
        unit = next((Path(self.directory.name) / ".config/systemd/user").glob("dev.stead.*.service"))
        self.assertIn('"--binary" "' + str(binary.resolve()).replace("%", "%%") + '"', unit.read_text())
        self.assertIn("accessible to group or others", stderr.getvalue())

    def test_root_install_and_run_serve_stead_host(self):
        (self.home / "host.json").write_text("{}")
        binary = Path(self.directory.name) / "stead binary"
        binary.write_text("#!/bin/sh\nexit 0\n")
        binary.chmod(0o700)
        args = ["stead-service", "install", "--root", str(self.home), "--binary", str(binary)]
        with mock.patch.object(service.sys, "argv", args), mock.patch.object(service.sys, "platform", "darwin"), mock.patch.object(service.Path, "home", return_value=Path(self.directory.name)), mock.patch.object(service, "launchctl") as launchctl, contextlib.redirect_stdout(io.StringIO()):
            launchctl.return_value.returncode = 1
            service.main()
        plist = next((Path(self.directory.name) / "Library/LaunchAgents").glob("*.plist"))
        self.assertEqual(plistlib.loads(plist.read_bytes())["ProgramArguments"][2:], ["run", "--root", str(self.home.resolve()), "--binary", str(binary.resolve())])
        service.write_intent(self.home, "running")
        args = ["stead-service", "run", "--root", str(self.home), "--binary", str(binary)]
        with mock.patch.object(service.sys, "argv", args), mock.patch.object(service.sys, "platform", "darwin"), mock.patch.object(service.os, "execv") as execute:
            service.main()
        execute.assert_called_once_with(str(binary.resolve()), [str(binary.resolve()), "host", "--root", str(self.home.resolve())])

    def test_root_install_through_current_and_uninstall(self):
        top = Path(self.directory.name).resolve()
        release, current = top / "releases/abc", top / ".local/share/stead/current"
        for name in ("bin/stead", "runtime/python/bin/python3.13"):
            (release / name).parent.mkdir(parents=True)
            (release / name).write_text("#!/bin/sh\n")
            (release / name).chmod(0o700)
        current.parent.mkdir(parents=True)
        current.symlink_to(release)
        root = self.home.resolve()
        (root / "host.json").write_text("{}")
        with mock.patch.object(service.sys, "platform", "darwin"), mock.patch.object(service.Path, "home", return_value=top), \
                mock.patch.object(service, "launchctl", return_value=mock.Mock(returncode=113)), contextlib.redirect_stdout(io.StringIO()):
            job = service.service_manager(root)
            with mock.patch.object(service.sys, "argv", ["stead-service", "install", "--root", str(root), "--binary", str(current / "bin/stead")]):
                service.main()
            self.assertEqual(job.arguments(), [str(current / "runtime/python/bin/python3.13"), str(current / "scripts/stead-service"),
                                               "run", "--root", str(root), "--binary", str(current / "bin/stead")])
            with mock.patch.object(service.sys, "argv", ["stead-service", "uninstall", "--root", str(root)]):
                service.main()
                service.main()  # repeatable
            self.assertFalse(job.path.exists())
        self.assertTrue((root / "host.json").is_file())

    def test_offline_status_never_trusts_persisted_pid(self):
        service.write_intent(self.home, "running")
        path = self.home / "service/status.json"
        path.write_text(json.dumps({"pid": os.getpid(), "running": True, "state": "running", "intent": "running"}))
        output = io.StringIO()
        with mock.patch.object(service.sys, "argv", ["stead-service", "status", "--home", str(self.home)]), mock.patch.object(service.sys, "platform", "darwin"), mock.patch.object(service, "control", side_effect=ConnectionRefusedError()), contextlib.redirect_stdout(output):
            service.main()
        status = json.loads(output.getvalue())
        self.assertFalse(status["running"])
        self.assertEqual(status["state"], "not-running")

    def stuck_owner(self):
        """A process that holds the home lock and ignores stop, like a hung daemon."""
        (self.home / "service").mkdir(mode=0o700, exist_ok=True)
        code = "import fcntl, os, sys, time\nfd = os.open(sys.argv[1], os.O_CREAT | os.O_RDWR)\nfcntl.flock(fd, fcntl.LOCK_EX)\nprint('locked', flush=True)\ntime.sleep(60)\n"
        owner = subprocess.Popen([service.sys.executable, "-c", code, str(self.home / "service/owner.lock")], stdout=subprocess.PIPE, text=True)
        self.addCleanup(owner.stdout.close)
        self.addCleanup(owner.wait)
        self.addCleanup(owner.kill)
        self.assertEqual(owner.stdout.readline().strip(), "locked")
        return owner

    @staticmethod
    def control(home, action):
        """The hung daemon accepts stop, then never answers again."""
        if action == "stop":
            return {}
        raise ConnectionRefusedError()

    def run_service(self, command, launchctl, platform="darwin"):
        label = "dev.stead." + service.hashlib.sha256(str(self.home.resolve()).encode()).hexdigest()[:16]
        job = Path(self.directory.name) / ("Library/LaunchAgents" if platform == "darwin" else ".config/systemd/user")
        job.mkdir(parents=True, exist_ok=True)
        (job / (f"{label}.plist" if platform == "darwin" else f"{label}.service")).write_bytes(b"")
        args = ["stead-service", command, "--home", str(self.home)]
        with mock.patch.object(service.sys, "argv", args), mock.patch.object(service.sys, "platform", platform), mock.patch.object(service.Path, "home", return_value=Path(self.directory.name)), \
                mock.patch.object(service, "control", side_effect=self.control), \
                mock.patch.object(service, "launchctl" if platform == "darwin" else "systemctl", side_effect=launchctl), mock.patch.object(service, "STOP_WAIT", 0.3), \
                contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()) as diagnostics:
            try:
                service.main()
            finally:
                self.diagnostics = diagnostics.getvalue()

    def test_restart_escalates_a_hung_daemon_through_launchd_and_starts_again(self):
        owner = self.stuck_owner()
        calls = []

        def launchctl(*arguments, check=True):
            calls.append(arguments[:2])
            if arguments[:2] == ("kill", "SIGTERM"):
                owner.terminate()
            return mock.Mock(returncode=1 if arguments[0] == "print" and ("bootout",) in [c[:1] for c in calls] else 0)

        self.run_service("restart", launchctl)
        self.assertIn(("kill", "SIGTERM"), calls)
        self.assertNotIn(("kill", "SIGKILL"), calls)
        self.assertEqual([c[0] for c in calls if c[0] in ("bootout", "bootstrap")], ["bootout", "bootstrap"])
        self.assertIn("sent SIGTERM", self.diagnostics)
        self.assertEqual(json.loads((self.home / "service/status.json").read_text())["intent"], "running")

    def test_linux_restart_escalates_a_hung_daemon_through_systemd_and_starts_again(self):
        owner = self.stuck_owner()
        calls = []

        def systemctl(*arguments, check=True):
            calls.append(arguments)
            if arguments[0] == "kill" and "--signal=SIGTERM" in arguments:
                owner.terminate()
            # Still stopping when escalated: deactivating counts as running.
            return mock.Mock(returncode=0, stdout="deactivating\n")

        self.run_service("restart", systemctl, platform="linux")
        self.assertEqual([c[0] for c in calls], ["show", "kill", "stop", "start"])
        self.assertIn(("kill", "--kill-who=main", "--signal=SIGTERM"), [c[:3] for c in calls])
        self.assertIn("sent SIGTERM", self.diagnostics)
        self.assertEqual(json.loads((self.home / "service/status.json").read_text())["intent"], "running")

    def test_stop_escalates_when_owned_home_has_no_control_endpoint(self):
        owner = self.stuck_owner()
        self.control = mock.Mock(side_effect=ConnectionRefusedError())
        calls = []

        def launchctl(*arguments, check=True):
            calls.append(arguments[:2])
            if arguments[:2] == ("kill", "SIGTERM"):
                owner.terminate()
                owner.wait()
            return mock.Mock(returncode=0)

        self.run_service("stop", launchctl)
        self.assertEqual([c[0] for c in calls], ["kill", "print", "bootout"])
        self.assertEqual(json.loads((self.home / "service/status.json").read_text())["intent"], "stopped")

    def test_stop_without_launchd_job_reports_and_sends_no_signal(self):
        self.stuck_owner()
        calls = []

        def launchctl(*arguments, check=True):
            calls.append(arguments)
            return mock.Mock(returncode=113)

        with self.assertRaisesRegex(RuntimeError, "launchd has no running process for .*; no signal sent"):
            self.run_service("stop", launchctl)
        self.assertEqual([c[0] for c in calls], ["kill"])


STUB_SERVICE = """#!/usr/bin/env python3
import json, os, signal, subprocess, sys, time
from pathlib import Path
bundle = Path(__file__).resolve().parent.parent
action, home = sys.argv[1], Path(sys.argv[3])
with open(home / "calls.log", "a") as log:
    log.write(f"{bundle.name} {action}\\n")
pid_file = home / "service/stub.pid"
if action == "start":
    if (bundle / "fail-start").exists():
        sys.exit(1)
    if (bundle / "refuse-once").exists():
        (bundle / "refuse-once").unlink()
        sys.exit(1)
    command = ["host", "--root"] if sys.argv[2] == "--root" else ["slack", "--home"]
    child = subprocess.Popen([str(bundle / "bin/stead"), *command, str(home)], start_new_session=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    pid_file.write_text(str(child.pid))
elif action == "stop":
    if pid_file.exists():
        os.kill(int(pid_file.read_text()), signal.SIGTERM)
        pid_file.unlink()
elif action == "status":
    status = {"running": pid_file.exists(), "pid": int(pid_file.read_text()) if pid_file.exists() else 0, "state": "running"}
    if sys.argv[2] == "--root":
        # A bundle's profiles.json overrides what its host reports; default: every profile running.
        listed = bundle / "profiles.json"
        profiles = json.loads(listed.read_text()) if listed.exists() else [{"id": p.name, "state": "running"} for p in sorted((home / "agents").iterdir())]
        status["details"] = {"mode": "host", "profiles": profiles}
    print(json.dumps(status))
"""


def go_string(value):
    data = value.encode()
    length, out = len(data), b""
    while length >= 0x80:
        out += bytes([length & 0x7F | 0x80])
        length >>= 7
    return out + bytes([length]) + data


def stub_stead(tag, revision):
    script = f"#!/bin/sh\nexec {service.sys.executable} -c 'import time; time.sleep(120)' \"$0\" \"$@\"\n".encode()
    modinfo = "0" * 16 + f"path\tx/cmd/stead\nmod\tx\t{tag}\t\nbuild\tvcs.revision={revision}\n" + "0" * 16
    return script + b"\xff Go buildinf:" + bytes([8, 2]) + bytes(16) + go_string("go1.27.3") + go_string(modinfo)


class SwitchTest(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory(prefix="stead-switch-", dir="/tmp")
        self.addCleanup(self.directory.cleanup)
        self.root = Path(self.directory.name).resolve()
        self.old, self.new = self.bundle("old1", "v0.0.1"), self.bundle("new2", "v0.0.2")
        self.home = self.root / "home"
        (self.home / "service").mkdir(parents=True)
        (self.home / "service/owner.lock").touch()
        self.config = {"repository": str(self.old), "model": "a/b"}
        (self.home / "config.json").write_text(json.dumps(self.config))
        self.launcher = self.home / "run-slack.zsh"
        self.launcher.write_text(f"export TOKEN=secret\nexec {self.old}/bin/stead slack --home {self.home}\n")
        self.launcher.chmod(0o700)
        state = sqlite3.connect(self.home / "state.sqlite")
        state.executescript("create table messages(id integer primary key, body text); create table runs(id text primary key);"
                            "insert into messages(body) values ('a'), ('b'); insert into runs values ('r1');")
        state.close()
        tasks = sqlite3.connect(self.home / "tasks.sqlite")
        tasks.executescript("create table agents(name text primary key); create table work(id integer primary key); insert into agents values ('w');")
        tasks.close()
        memory = self.home / "memory"
        memory.mkdir()
        for command in (["init", "-q"], ["-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "m"]):
            subprocess.run(["git", "-C", str(memory), *command], check=True)
        self.addCleanup(self.stop_stub)
        for patcher in (mock.patch.object(service.Path, "home", return_value=self.root), mock.patch.object(service.sys, "platform", "darwin")):
            patcher.start()
            self.addCleanup(patcher.stop)

    def bundle(self, name, tag):
        bundle = self.root / "releases" / name
        (bundle / "bin").mkdir(parents=True)
        (bundle / "scripts").mkdir()
        (bundle / "bin/stead").write_bytes(stub_stead(tag, name * 5))
        (bundle / "bin/stead").chmod(0o700)
        (bundle / "scripts/stead-service").write_text(STUB_SERVICE)
        (bundle / "Stead.app/Contents").mkdir(parents=True)
        # Like Wails: XML without the <?xml?> header.
        plist = plistlib.dumps({"CFBundleIdentifier": "io.github.nickspopov.stead", "Release": name})
        (bundle / "Stead.app/Contents/Info.plist").write_bytes(plist.split(b"\n", 1)[1])
        return bundle

    def stop_stub(self):
        pid_file = self.home / "service/stub.pid"
        if pid_file.exists():
            os.kill(int(pid_file.read_text()), signal.SIGTERM)

    def job(self, **options):
        return service.Switch(self.home, self.new, launcher=self.launcher, set_config=['contextWindows={"x/y": 5}'], delay=0, wait=3, **options)

    def calls(self):
        return (self.home / "calls.log").read_text().split("\n")[:-1]

    def test_entry_points_replace_only_our_files(self):
        with mock.patch.object(service.Path, "home", return_value=self.root):
            self.assertEqual(service.install_entry_points(self.old), [])
            self.assertEqual(service.install_entry_points(self.new), [])
            app = self.root / "Applications/Stead.app"
            self.assertEqual(plistlib.loads((app / "Contents/Info.plist").read_bytes(), fmt=plistlib.FMT_XML)["Release"], "new2")
            self.assertEqual(sorted(p.name for p in app.parent.iterdir()), ["Stead.app"])
            link = self.root / ".local/bin/stead"
            # Foreign entries stay: a regular file, a symlink elsewhere, an app with
            # another, missing or corrupt identifier, a symlinked app.
            link.unlink()
            link.symlink_to(self.root / "my-dev-build")
            (app / "user-content").write_text("keep")
            for plist in [plistlib.dumps({"CFBundleIdentifier": "other.app"}), b"<plist><dict><key>trunc", plistlib.dumps(["not", "a", "dict"])]:
                (app / "Contents/Info.plist").write_bytes(plist)
                warnings = service.install_entry_points(self.old)
                self.assertEqual(len(warnings), 2, warnings)
                self.assertEqual(os.readlink(link), str(self.root / "my-dev-build"))
                self.assertEqual((app / "user-content").read_text(), "keep")
            link.unlink()
            link.write_text("own script")
            self.assertEqual(len(service.install_entry_points(self.old)), 2)
            self.assertEqual(link.read_text(), "own script")
            # A release without a proper app never replaces anything.
            (self.old / "Stead.app/Contents/Info.plist").unlink()
            (app / "Contents/Info.plist").write_bytes(plistlib.dumps({"CFBundleIdentifier": service.APP_ID}))
            self.assertIn("not updated", service.install_entry_points(self.old)[-1])
            self.assertEqual((app / "user-content").read_text(), "keep")
            self.assertEqual(sorted(p.name for p in app.parent.iterdir()), ["Stead.app"])

    def test_entry_points_keep_user_files_and_backup_on_failure(self):
        with mock.patch.object(service.Path, "home", return_value=self.root):
            sibling = self.root / f".local/bin/.stead-{os.getpid()}"
            sibling.parent.mkdir(parents=True)
            sibling.write_text("user file")
            service.install_entry_points(self.old)
            self.assertEqual(sibling.read_text(), "user file")
            app = self.root / "Applications/Stead.app"
            rename = os.rename
            def failing(source, target):
                if Path(target) == app:
                    raise OSError("no")
                return rename(source, target)
            with mock.patch.object(service.os, "rename", side_effect=failing):
                with self.assertRaisesRegex(RuntimeError, "previous copy kept at") as caught:
                    service.install_entry_points(self.new)
            kept = Path(str(caught.exception).rsplit(" at ", 1)[1])
            self.assertEqual(plistlib.loads((kept / "Contents/Info.plist").read_bytes(), fmt=plistlib.FMT_XML)["Release"], "old1")

    def test_corrupt_installed_app_never_reverts_a_verified_switch(self):
        app = self.root / "Applications/Stead.app/Contents"
        app.mkdir(parents=True)
        (app / "Info.plist").write_bytes(b"<plist><dict><key>trunc")
        with contextlib.redirect_stdout(io.StringIO()), mock.patch.object(service, "install_entry_points", side_effect=ValueError("boom")):
            self.job().run()
        receipt = json.loads((self.home / "service/v0.0.2-release.json").read_text())
        self.assertEqual(receipt["result"], "ok")
        self.assertIn("boom", receipt["entry_point_warnings"][0])

    def test_build_info_reads_go_module_version(self):
        self.assertEqual(service.build_info(self.new / "bin/stead"), {"go": "go1.27.3", "tag": "v0.0.2", "revision": "new2" * 5})

    def test_switch_success(self):
        launcher_mode = self.launcher.stat().st_mode
        with contextlib.redirect_stdout(io.StringIO()):
            self.job().run()
        self.assertEqual(self.calls(), ["old1 stop", "new2 start", "new2 status"])
        config = json.loads((self.home / "config.json").read_text())
        self.assertEqual(config, {**self.config, "repository": str(self.new), "contextWindows": {"x/y": 5}})
        self.assertEqual(self.launcher.read_text(), f"export TOKEN=secret\nexec {self.new}/bin/stead slack --home {self.home}\n")
        self.assertEqual(self.launcher.stat().st_mode, launcher_mode)
        self.assertEqual(os.readlink(self.root / ".local/share/stead/current"), str(self.new))
        self.assertEqual(os.readlink(self.root / ".local/bin/stead"), str(self.root / ".local/share/stead/current/bin/stead"))
        self.assertEqual(plistlib.loads((self.root / "Applications/Stead.app/Contents/Info.plist").read_bytes(), fmt=plistlib.FMT_XML)["Release"], "new2")
        receipt_path = self.home / "service/v0.0.2-release.json"
        self.assertEqual(receipt_path.stat().st_mode & 0o777, 0o600)
        receipt = json.loads(receipt_path.read_text())
        self.assertEqual(receipt["result"], "ok")
        self.assertEqual((receipt["tag"], receipt["revision"], receipt["go"]), ("v0.0.2", "new2" * 5, "go1.27.3"))
        self.assertEqual(receipt["pid"], int((self.home / "service/stub.pid").read_text()))
        self.assertTrue(all(receipt["digests_equal"].values()))
        self.assertEqual(receipt["pre_digests"]["state.sqlite:messages"]["rows"], 2)
        self.assertEqual(receipt["pre_digests"], receipt["post_digests"])
        self.assertNotIn("secret", receipt_path.read_text())
        backup = Path(receipt["backup"])
        self.assertTrue(backup.name.startswith("pre-v0.0.2-"))
        self.assertEqual(backup.stat().st_mode & 0o777, 0o700)
        self.assertEqual(set(receipt["sqlite_backup_integrity"]), {"state.sqlite", "tasks.sqlite"})
        copy = sqlite3.connect(backup / "home/state.sqlite")
        self.assertEqual(copy.execute("select count(*) from messages").fetchone()[0], 2)
        copy.close()

    def host_root(self):
        """Turn the fixture home into profile default of a running root, plus a never-started profile fresh."""
        root = self.root / ".stead"  # Path.home() is self.root: backups land inside the root
        (root / "agents").mkdir(parents=True)
        self.home.rename(root / "agents/default")
        (root / "agents/fresh").mkdir()  # never started: no state.sqlite
        (root / "agents/fresh/config.json").write_text("{}")
        (root / "service").mkdir()
        (root / "service/owner.lock").touch()
        (root / "host.json").write_text(json.dumps({"repository": str(self.old), "python": "p", "node": "n"}))
        launcher = root / "run-host.zsh"
        launcher.write_text(f"exec {self.old}/bin/stead host --root {root}\n")
        self.home = root
        self.start_stub(self.old)
        return root, launcher

    def start_stub(self, bundle):
        subprocess.run([service.sys.executable, str(bundle / "scripts/stead-service"), "start", "--root", str(self.home)], check=True)
        (self.home / "calls.log").unlink()

    def test_root_switch_updates_host_json_and_checks_every_profile(self):
        root, launcher = self.host_root()
        with contextlib.redirect_stdout(io.StringIO()):
            service.Switch(root, self.new, launcher=launcher, delay=0, wait=3, root=True).run()
        self.assertEqual(self.calls(), ["old1 status", "old1 stop", "new2 start", "new2 status"])
        self.assertEqual(json.loads((root / "host.json").read_text())["repository"], str(self.new))
        self.assertEqual(launcher.read_text(), f"exec {self.new}/bin/stead host --root {root}\n")
        receipt = json.loads((root / "service/v0.0.2-release.json").read_text())
        self.assertEqual(receipt["result"], "ok")
        self.assertEqual(receipt["pre_digests"]["default/state.sqlite:messages"]["rows"], 2)
        self.assertTrue(receipt["digests_equal"]["default/memory_head"])
        self.assertFalse(any(key.startswith("fresh/") for key in receipt["pre_digests"]))
        backup = Path(receipt["backup"])
        self.assertEqual(backup.parent, root / "backups")
        self.assertTrue((backup / "home/agents/default/state.sqlite").is_file())
        self.assertFalse((backup / "home/backups").exists())
        self.assertEqual(receipt["expected_profiles"], {"default": "running", "fresh": "running"})

    def test_root_switch_without_launcher_moves_the_job_to_the_current_link(self):
        root, _ = self.host_root()
        job = service.service_manager(root)
        before = ["/old/python", f"{self.old}/scripts/stead-service", "run", "--root", str(root), "--binary", f"{self.old}/bin/stead"]
        job.write(before, root)
        (self.new / "profiles.json").write_text('[{"id": "default", "state": "failed"}]')
        with contextlib.redirect_stdout(io.StringIO()), self.assertRaises(RuntimeError):
            service.Switch(root, self.new, delay=0, wait=1, root=True).run()
        self.assertEqual(job.arguments(), before)
        (self.new / "profiles.json").unlink()
        with contextlib.redirect_stdout(io.StringIO()):
            service.Switch(root, self.new, delay=0, wait=3, root=True).run()
        current = self.root / ".local/share/stead/current"
        self.assertEqual(job.arguments()[1:], [str(current / "scripts/stead-service"), "run", "--root", str(root), "--binary", str(current / "bin/stead")])
        job.write([*before[:-1], str(root / "run-host.zsh")], root)
        third = self.bundle("third", "v0.0.3")
        with self.assertRaisesRegex(RuntimeError, "pass it as --launcher"):
            service.Switch(root, third, delay=0, wait=3, root=True).check()

    def test_a_switch_that_died_while_applying_can_be_repeated(self):
        class Death(BaseException):
            pass

        for step in ("point_symlink", "replace_text"):
            with self.subTest(step=step):
                original, count = getattr(service, step), []

                def die(*arguments):
                    count.append(1)
                    if step == "point_symlink" or len(count) == 2:
                        raise Death
                    return original(*arguments)

                before = self.launcher.read_text()
                with contextlib.redirect_stdout(io.StringIO()), mock.patch.object(service, step, die), \
                        mock.patch.object(service.Switch, "recover"), self.assertRaises(Death):
                    self.job().run()
                self.assertNotEqual(self.launcher.read_text(), before)
                shutil.rmtree(self.root / ".stead/backups")  # backups are named by the second
                self.assertEqual(json.loads((self.home / "config.json").read_text())["repository"], str(self.old))
                (self.new / "fail-start").touch()
                with contextlib.redirect_stdout(io.StringIO()), self.assertRaises(RuntimeError):
                    self.job().run()
                (self.new / "fail-start").unlink()
                self.assertEqual(self.launcher.read_text(), before)
                shutil.rmtree(self.root / ".stead/backups")
        with contextlib.redirect_stdout(io.StringIO()):
            self.job().run()
        self.assertEqual(json.loads((self.home / "config.json").read_text())["repository"], str(self.new))

    def test_a_home_configured_through_the_current_link_goes_back_to_its_release(self):
        current = self.root / ".local/share/stead/current"
        current.parent.mkdir(parents=True)
        current.symlink_to(self.old)
        text = json.dumps({"repository": str(current)})
        (self.home / "config.json").write_text(text)
        (self.new / "fail-start").touch()
        with contextlib.redirect_stdout(io.StringIO()), self.assertRaises(RuntimeError):
            service.Switch(self.home, self.new, delay=0, wait=1).run()
        self.assertEqual((os.readlink(current), (self.home / "config.json").read_text()), (str(self.old), text))

    def test_a_stopped_root_can_be_switched(self):
        root, launcher = self.host_root()
        subprocess.run([service.sys.executable, str(self.old / "scripts/stead-service"), "stop", "--root", str(root)], check=True)
        with contextlib.redirect_stdout(io.StringIO()):
            service.Switch(root, self.new, launcher=launcher, delay=0, wait=3, root=True).run()
        receipt = json.loads((root / "service/v0.0.2-release.json").read_text())
        self.assertEqual((receipt["result"], receipt["expected_profiles"]), ("ok", {}))

    def snapshot(self, top):
        """Relative path -> kind and content; SQLite files are compared by digests instead."""
        out = {}
        for path in sorted(top.rglob("*")):
            relative = str(path.relative_to(top))
            if path.is_symlink():
                out[relative] = ("link", os.readlink(path))
            elif path.is_dir():
                out[relative] = ("dir",)
            elif not path.name.endswith((".sqlite", ".sqlite-wal", ".sqlite-shm")):
                out[relative] = ("file", path.read_bytes())
        return out

    def test_root_backup_exclude_restores_both_profiles(self):
        root, launcher = self.host_root()
        second = root / "agents/second"
        shutil.copytree(root / "agents/default", second, symlinks=True)
        db = sqlite3.connect(second / "state.sqlite")
        db.execute("insert into messages(body) values ('c')")
        db.commit()
        db.close()
        outside = self.root / "outside.txt"
        outside.write_text("outside")
        (root / "agents/default/files").mkdir()
        (root / "agents/default/files/a.txt").write_text("a")
        (root / "agents/default/files/rel").symlink_to("a.txt")
        (root / "agents/default/files/abs").symlink_to(outside)
        (root / "agents/default/files/dangling").symlink_to(root / "audits/report.md")
        for keep in ("agents/default/audits", "notes/audits"):
            (root / keep).mkdir(parents=True)
            (root / keep / "keep.md").write_text("keep")
        (root / "audits/build").mkdir(parents=True)
        (root / "audits/report.md").write_text("report")
        (root / "audits/build/big.bin").write_bytes(b"x" * 4096)
        before = {top: self.snapshot(root / top) for top in ("agents", "notes")}
        with contextlib.redirect_stdout(io.StringIO()):
            service.Switch(root, self.new, launcher=launcher, delay=0, wait=3, root=True, backup_exclude=["audits", "audits"]).run()
        receipt = json.loads((root / "service/v0.0.2-release.json").read_text())
        self.assertEqual(receipt["result"], "ok")
        self.assertEqual(receipt["backup_excluded"], ["audits"])
        self.assertTrue((root / "audits/build/big.bin").is_file())
        restored = self.root / "restored"
        shutil.copytree(Path(receipt["backup"]) / "home", restored, symlinks=True)
        self.assertFalse(os.path.lexists(restored / "audits"))
        self.assertEqual(sorted(p.name for p in restored.iterdir()), ["agents", "calls.log", "host.json", "notes", "run-host.zsh", "service"])
        self.assertEqual({top: self.snapshot(restored / top) for top in ("agents", "notes")}, before)
        self.assertEqual((restored / "agents/default/files/rel").read_text(), "a")
        for profile in ("default", "second"):
            home = restored / "agents" / profile
            restored_digests = {f"{profile}/{key}": value for key, value in service.digests(home).items()}
            self.assertEqual(restored_digests, {key: value for key, value in receipt["pre_digests"].items() if key.startswith(profile + "/")})
            subprocess.run(["git", "-C", str(home / "memory"), "fsck", "--strict", "--no-progress"], check=True, capture_output=True)
        self.assertEqual(receipt["pre_digests"]["second/state.sqlite:messages"]["rows"], 3)

    def test_backup_exclude_is_exact_and_never_host_owned(self):
        root, launcher = self.host_root()
        (root / "audits").mkdir()
        (root / "notes.txt").write_text("n")
        (root / "linked").symlink_to(root / "audits")
        for names, error in ((["Audits"], "exact name"), (["missing"], "exact name"), (["notes.txt"], "exact name"),
                             (["linked"], "exact name"), (["audits/x"], "exact name"), ([".."], "exact name"),
                             (["agents"], "host owns"), (["AGENTS"], "host owns"), (["Service"], "host owns"), (["backups"], "host owns"), (["skills"], "host owns"),
                             (["\uff21\uff27\uff25\uff2e\uff34\uff33"], "host owns")):
            with self.subTest(names=names), self.assertRaisesRegex(RuntimeError, error):
                service.Switch(root, self.new, launcher=launcher, root=True, backup_exclude=names).check()
        with self.assertRaisesRegex(ValueError, "needs --root"):
            service.Switch(self.home / "agents/default", self.new, backup_exclude=["audits"])
        self.assertFalse((root / "calls.log").exists())
        output = io.StringIO()
        args = ["stead-service", "switch", "--root", str(root), "--to", str(self.new), "--backup-exclude", "audits", "--dry-run"]
        with mock.patch.object(service.sys, "argv", args), contextlib.redirect_stdout(output):
            service.main()
        self.assertEqual(json.loads(output.getvalue())["backup_exclude"], ["audits"])
        args = ["stead-service", "footprint", "--root", str(root), "--backup-exclude", "audits"]
        with mock.patch.object(service.sys, "argv", args), contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
            service.main()

    def test_backup_exclude_is_decided_at_copy_time(self):
        """A directory checked and then replaced by a file or symlink is copied, not excluded."""
        root, _ = self.host_root()
        for replacement in ("file", "link"):
            with self.subTest(replacement=replacement):
                shutil.rmtree(root / "audits", ignore_errors=True)
                (root / "audits").unlink(missing_ok=True)
                (root / "audits").mkdir()
                service.check_backup_exclude(root, ["audits"])
                (root / "audits").rmdir()
                if replacement == "file":
                    (root / "audits").write_text("now a file")
                else:
                    (root / "audits").symlink_to(root / "agents")
                destination = self.root / f"copy-{replacement}"
                integrity, excluded = service.backup(root, destination, root=True, exclude=["audits"])
                self.assertEqual(excluded, [])
                self.assertTrue(os.path.lexists(destination / "home/audits"))
                self.assertEqual((destination / "home/audits").is_symlink(), replacement == "link")
                self.assertTrue(all(value["integrity"] == "ok" for value in integrity.values()))

    def test_root_switch_reverts_when_a_profile_is_missing_or_failed(self):
        root, launcher = self.host_root()
        for profiles in ([{"id": "default", "state": "running"}], [{"id": "default", "state": "running"}, {"id": "fresh", "state": "failed"}]):
            with self.subTest(profiles=profiles):
                (self.new / "profiles.json").write_text(json.dumps(profiles))
                with contextlib.redirect_stdout(io.StringIO()), self.assertRaisesRegex(RuntimeError, "every pre-stop profile"):
                    service.Switch(root, self.new, launcher=launcher, delay=0, wait=2, root=True).run()
                self.assertEqual(json.loads((root / "host.json").read_text())["repository"], str(self.old))
                self.assertEqual(self.calls()[:3] + self.calls()[-2:], ["old1 status", "old1 stop", "new2 start", "new2 stop", "old1 start"])
                (root / "calls.log").unlink()

    def test_failure_after_stop_reverts_and_starts_old(self):
        (self.new / "fail-start").touch()
        config_text, launcher_text = (self.home / "config.json").read_text(), self.launcher.read_text()
        with contextlib.redirect_stdout(io.StringIO()), self.assertRaisesRegex(RuntimeError, "start failed"):
            self.job().run()
        calls = self.calls()  # a refused start is retried until --wait expires
        self.assertEqual([c for i, c in enumerate(calls) if i == 0 or c != calls[i - 1]], ["old1 stop", "new2 start", "new2 stop", "old1 start"])
        self.assertEqual((self.home / "config.json").read_text(), config_text)
        self.assertFalse((self.root / "Applications/Stead.app").exists())
        self.assertEqual(self.launcher.read_text(), launcher_text)
        self.assertEqual(os.readlink(self.root / ".local/share/stead/current"), str(self.old))
        receipt = json.loads((self.home / "service/v0.0.2-release.json").read_text())
        self.assertEqual((receipt["result"], receipt["reverted"], receipt["recovery_errors"]), ("failed", True, {}))
        self.assertIn("start failed", receipt["error"])

    def test_refused_old_start_is_retried(self):
        (self.new / "fail-start").touch()
        (self.old / "refuse-once").touch()
        with contextlib.redirect_stdout(io.StringIO()), self.assertRaisesRegex(RuntimeError, "start failed"):
            self.job().run()
        self.assertEqual(self.calls()[-2:], ["old1 start", "old1 start"])
        self.assertTrue((self.home / "service/stub.pid").exists())
        receipt = json.loads((self.home / "service/v0.0.2-release.json").read_text())
        self.assertEqual((receipt["reverted"], receipt["recovery_errors"]), (True, {}))

    def test_wrong_bin_sha256_is_rejected_before_stop(self):
        with self.assertRaisesRegex(RuntimeError, "SHA256 differs"):
            self.job(bin_sha256="0" * 64).check()

    def test_persistent_symlink_failure_still_restores_and_starts_old(self):
        config_text, launcher_text = (self.home / "config.json").read_text(), self.launcher.read_text()
        with mock.patch.object(service, "point_symlink", side_effect=OSError("link broken")), contextlib.redirect_stdout(io.StringIO()), self.assertRaisesRegex(OSError, "link broken"):
            self.job().run()
        self.assertEqual(self.calls(), ["old1 stop", "old1 start"])
        self.assertEqual((self.home / "config.json").read_text(), config_text)
        self.assertEqual(self.launcher.read_text(), launcher_text)
        receipt = json.loads((self.home / "service/v0.0.2-release.json").read_text())
        self.assertEqual((receipt["reverted"], list(receipt["recovery_errors"])), (False, ["current"]))

    def test_current_that_is_not_a_symlink_is_rejected_before_stop(self):
        (self.root / ".local/share/stead/current").mkdir(parents=True)
        with self.assertRaisesRegex(RuntimeError, "not a symlink"):
            self.job().check()

    def insert_after_start(self, statement):
        verify = service.Switch.verify

        def changed(job, pre, original):
            database = sqlite3.connect(self.home / "state.sqlite")
            database.execute(statement)
            database.commit()
            database.close()
            verify(job, pre, original)
        return mock.patch.object(service.Switch, "verify", changed)

    def test_new_lower_sorting_id_after_start_is_ok(self):
        with self.insert_after_start("insert into runs values ('0-new-run')"), contextlib.redirect_stdout(io.StringIO()):
            self.job().run()
        receipt = json.loads((self.home / "service/v0.0.2-release.json").read_text())
        self.assertEqual(receipt["result"], "ok")
        self.assertEqual(receipt["post_digests"]["state.sqlite:runs"]["rows"], 2)

    def test_deleted_original_id_reverts(self):
        with self.insert_after_start("delete from runs where id = 'r1'"), contextlib.redirect_stdout(io.StringIO()), self.assertRaisesRegex(RuntimeError, "pre-stop rows"):
            self.job().run()
        self.assertEqual(self.calls(), ["old1 stop", "new2 start", "new2 status", "new2 stop", "old1 start"])
        self.assertEqual(json.loads((self.home / "config.json").read_text())["repository"], str(self.old))

    def test_dry_run_validates_without_stopping(self):
        args = ["stead-service", "switch", "--home", str(self.home), "--to", str(self.new), "--launcher", str(self.launcher), "--dry-run"]
        output = io.StringIO()
        with mock.patch.object(service.sys, "argv", args), mock.patch.object(service.sys, "platform", "darwin"), contextlib.redirect_stdout(output):
            service.main()
        self.assertEqual(json.loads(output.getvalue())["tag"], "v0.0.2")
        self.assertFalse((self.home / "calls.log").exists())
        args[args.index("--to") + 1] = str(self.old)
        with mock.patch.object(service.sys, "argv", args), mock.patch.object(service.sys, "platform", "darwin"), self.assertRaisesRegex(RuntimeError, "already points"):
            service.main()
        self.launcher.write_text("no binary here\n")
        with self.assertRaisesRegex(RuntimeError, "exactly once"):
            self.job().check()


class FootprintTest(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory(prefix="stead-footprint-", dir="/tmp")
        self.addCleanup(self.directory.cleanup)
        self.fake_home = Path(self.directory.name).resolve()
        self.releases = self.fake_home / ".local/share/stead/releases"
        for name in ("aaa", "bbb", "ccc", "ddd", "eee"):
            (self.releases / name / "scripts").mkdir(parents=True)
            (self.releases / name / "scripts/stead-service").write_text("x" * 10)
        (self.releases.parent / "current").symlink_to(self.releases / "bbb")
        self.root = self.fake_home / ".stead"
        self.root.mkdir()
        patcher = mock.patch.object(service.Path, "home", return_value=self.fake_home)
        patcher.start()
        self.addCleanup(patcher.stop)

    def config(self, path, release):
        path.mkdir(parents=True, exist_ok=True)
        (path / ("host.json" if path == self.root else "config.json")).write_text(json.dumps({"repository": str(self.releases / release), "token": "config-secret"}))

    def run_footprint(self, flag, target, platform):
        output = io.StringIO()
        with mock.patch.object(service.sys, "argv", ["stead-service", "footprint", flag, str(target)]), mock.patch.object(service.sys, "platform", platform), \
                mock.patch.object(service, "launchctl") as launchctl, mock.patch.object(service, "systemctl") as systemctl, contextlib.redirect_stdout(output):
            service.main()
        launchctl.assert_not_called()
        systemctl.assert_not_called()
        return output.getvalue()

    def snapshot(self):
        return sorted((str(p), p.lstat().st_size, p.lstat().st_mtime_ns) for p in self.fake_home.rglob("*"))

    def test_root_footprint_reports_references_and_sizes_read_only(self):
        self.config(self.root, "bbb")
        self.config(self.root / "agents/default", "aaa")
        self.config(self.root / "archive/old-1", "ccc")
        (self.root / "agents/broken").mkdir()
        (self.root / "agents/broken/config.json").write_text("{not json")
        (self.root / "agents/default/cli/claude-cli/c1").mkdir(parents=True)
        (self.root / "agents/default/cli/claude-cli/c1/system.md").write_text("y" * 7)
        (self.root / "agents/default/cli/agy/c2/work").mkdir(parents=True)
        (self.root / "archive/old-1/cli/agy/c3").mkdir(parents=True)
        (self.root / "archive/old-1/cli/agy/c3/f").write_text("z" * 5)
        big = self.fake_home / "outside"
        big.write_text("o" * 1000)
        backup = self.root / "backups/pre-v0.0.1-20260101-000000/home"
        backup.mkdir(parents=True)
        (backup / "state.sqlite").write_text("s" * 100)
        (backup / "link").symlink_to(big)
        (backup / "dir-link").symlink_to(self.fake_home)
        (self.root / "agents/default/cli/agy/c2/escape").symlink_to(self.fake_home)
        launcher = self.fake_home / "run-host.zsh"
        launcher.write_text(f"export TOKEN=launcher-secret\nexec {self.releases}/eee/bin/stead host\n")
        label = "dev.stead." + service.hashlib.sha256(str(self.root).encode()).hexdigest()[:16]
        service.Launchd(label).write([service.sys.executable, str(self.releases / "ddd/scripts/stead-service"), "run", "--root", str(self.root), "--binary", str(launcher)], self.root)
        before = self.snapshot()
        text = self.run_footprint("--root", self.root, "darwin")
        self.assertEqual(before, self.snapshot())
        for leak in ("secret", self.directory.name, str(self.fake_home)):
            self.assertNotIn(leak, text)
        report = json.loads(text)
        self.assertEqual({e["name"]: e["referenced_by"] for e in report["releases"]["entries"]},
                         {"aaa": ["agents/default/config.json"], "bbb": ["host.json", "current"], "ccc": ["archive/old-1/config.json"], "ddd": ["service-wrapper"], "eee": []})
        self.assertEqual(report["releases"]["bytes"], 50)
        self.assertIn({"source": "agents/broken/config.json", "unreadable": True}, report["references"])
        self.assertIn({"source": "service-binary", "release": None}, report["references"])
        self.assertEqual(report["service"], {"installed": True})
        self.assertEqual((report["backups"]["count"], report["backups"]["bytes"]), (1, 100))
        self.assertEqual(report["cli"]["entries"], [
            {"home": "agents/default", "provider": "agy", "dirs": 1, "bytes": 0, "unreadable": 0},
            {"home": "agents/default", "provider": "claude-cli", "dirs": 1, "bytes": 7, "unreadable": 0},
            {"home": "archive/old-1", "provider": "agy", "dirs": 1, "bytes": 5, "unreadable": 0}])
        self.assertEqual((report["cli"]["dirs"], report["cli"]["bytes"]), (3, 12))
        self.assertIn("launcher contents: a --binary launcher may name other releases", report["not_covered"])

    def test_footprint_skips_linked_inventory_directories(self):
        (self.root / "agents").symlink_to(self.releases)
        (self.root / "backups").symlink_to(self.releases)
        report = json.loads(self.run_footprint("--root", self.root, "darwin"))
        self.assertTrue(report["backups"]["unreadable"])
        self.assertEqual(report["cli"]["entries"], [{"home": "agents", "unreadable": True}])

    def test_footprint_skips_linked_parents_and_service_file(self):
        target = self.fake_home / "target"
        target.mkdir()
        for path in (self.root, self.releases.parent):
            moved = path.with_suffix(".outside")
            path.rename(moved)
            path.symlink_to(moved)
        (self.root / "backups").mkdir()
        label = "dev.stead." + service.hashlib.sha256(str(target).encode()).hexdigest()[:16]
        unit = service.Systemd(label).path
        unit.parent.mkdir(parents=True)
        launcher = self.fake_home / "launcher"
        launcher.write_text(f'ExecStart="python" "{self.releases}/aaa/scripts/stead-service" "--binary" "launcher"')
        unit.symlink_to(launcher)
        report = json.loads(self.run_footprint("--root", target, "linux"))
        for group in ("backups", "releases", "service"):
            self.assertTrue(report[group]["unreadable"])
        self.assertFalse(any(r["source"].startswith("service-") for r in report["references"]))

    def test_home_footprint_reads_the_systemd_unit_and_reports_missing_and_unreadable_parts(self):
        home = self.fake_home / "home 100%"
        self.config(home, "aaa")
        (home / "cli/agy/c1").mkdir(parents=True)
        (home / "cli/agy/c1/locked").mkdir()
        (home / "cli/agy/c1/locked").chmod(0)
        self.addCleanup((home / "cli/agy/c1/locked").chmod, 0o700)
        label = "dev.stead." + service.hashlib.sha256(str(home).encode()).hexdigest()[:16]
        with mock.patch.object(service, "systemctl"):
            service.Systemd(label).write([service.sys.executable, str(self.releases / "ccc/scripts/stead-service"), "run", "--home", str(home), "--binary", str(self.releases / "ccc/bin/stead")], home)
        report = json.loads(self.run_footprint("--home", home, "linux"))
        self.assertEqual(report["target"], "home")
        self.assertEqual([r for r in report["references"] if r["source"] != "current"],
                         [{"source": "config.json", "release": "aaa"}, {"source": "service-wrapper", "release": "ccc"}, {"source": "service-binary", "release": "ccc"}])
        self.assertEqual(report["backups"], {"present": False, "unreadable": False})
        self.assertEqual(report["cli"]["entries"], [{"home": ".", "provider": "agy", "dirs": 1, "bytes": 0, "unreadable": 1}])
        with mock.patch.object(service.sys, "argv", ["stead-service", "footprint", "--home", str(home / "missing")]), mock.patch.object(service.sys, "platform", "darwin"), \
                self.assertRaisesRegex(RuntimeError, "not a directory"):
            service.main()


if __name__ == "__main__":
    unittest.main()
