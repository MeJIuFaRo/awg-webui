from contextlib import redirect_stdout
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest.mock import patch

if sys.platform == "linux":
    import fcntl


SCRIPTS = Path(__file__).resolve().parents[1] / "scripts"
UPDATE_VOLUME = "awg-webui_update-run"
VOLUME_FILES = {
    "identity": "defaults.json", "state": "peers.db", "auth": "admin.json", "dnsdata": "config.json",
    "auth-key": None, "certificates": None, "proxy": None, "traffic": None, "wgcf-state": None,
    "masque-account": None, "events": None, "restore": None,
}


@unittest.skipUnless(sys.platform == "linux", "requires flock on directories")
class ColdBackupLockTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.directory = Path(temporary.name)
        self.root = self.directory / "docker" / "volumes"
        self.root.mkdir(parents=True)
        self.update = self.root / UPDATE_VOLUME / "_data"
        self.project = self.directory / "project"
        self.project.mkdir()
        (self.project / "docker-compose.yaml").touch()
        self.archive = self.directory / "backup.tar.gz"

    def run_script(self, name, output, run):
        script = SCRIPTS / f"{name}.sh"
        source = script.read_text().split("<<'PY'\n", 1)[1].rsplit("\nPY", 1)[0]
        cwd = Path.cwd()
        os.chdir(self.project)
        try:
            with (redirect_stdout(io.StringIO()), patch.object(sys, "argv", ["-", str(self.archive)]),
                  patch("os.geteuid", return_value=0), patch("os.umask"), patch("signal.signal"),
                  patch("subprocess.check_output", side_effect=output), patch("subprocess.run", side_effect=run)):
                exec(compile(source, script, "exec"), {})
        finally:
            os.chdir(cwd)

    def test_backup_keeps_transaction_guard_through_restart(self):
        (self.project / ".env").write_text("TEST=example\n")
        for volume, name in VOLUME_FILES.items():
            path = self.root / f"awg-webui_{volume}" / "_data"
            path.mkdir(parents=True)
            if name is not None:
                (path / name).write_text("fixture")

        def output(command, **_):
            args = command[3:]
            if args[0] == "info":
                return str(self.root.parent)
            if args[:2] == ("volume", "ls"):
                return f"{UPDATE_VOLUME}\n" if self.update.exists() else ""
            if args[:2] == ("volume", "inspect"):
                return json.dumps([{"Driver": "local", "Scope": "local",
                                    "Mountpoint": str(self.root / args[2] / "_data")}])
            if args[0] == "compose":
                return "events\nupdater\nweb\n" if self.update.exists() else "events\nweb\n"
            self.assertEqual(args[0], "ps")
            return ""

        lifecycle = []

        def run(command, **_):
            lifecycle.append(command[6:])
            directories = (self.root, self.update) if self.update.exists() else (self.root,)
            for path in directories:
                fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY)
                try:
                    with self.assertRaises(BlockingIOError):
                        fcntl.flock(fd, fcntl.LOCK_SH | fcntl.LOCK_NB)
                finally:
                    os.close(fd)

        for updater in (False, True):
            with self.subTest(updater=updater):
                if updater:
                    self.update.mkdir(parents=True)
                    (self.update / "status.json").write_text('{"phase":"done"}')
                self.run_script("backup", output, run)
                running = ("events", "updater", "web") if updater else ("events", "web")
                self.assertEqual(lifecycle, [("stop",), ("start", *running)])
                lifecycle.clear()
                with tarfile.open(self.archive) as archive:
                    roots = {name.split("/", 1)[0] for name in archive.getnames()}
                    self.assertEqual(roots, {".env", *VOLUME_FILES})
                self.archive.unlink()

    def test_backup_and_restore_refuse_active_update_before_changing_docker_state(self):
        self.update.mkdir(parents=True)

        def output(command, **_):
            self.assertEqual(command[3], "info")
            return str(self.root.parent)

        fd = os.open(self.update, os.O_RDONLY | os.O_DIRECTORY)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            (self.project / ".env").touch()
            with self.assertRaisesRegex(SystemExit, "An update or panel write is in progress"):
                self.run_script("backup", output, self.fail)
            (self.project / ".env").unlink()
            with self.assertRaisesRegex(SystemExit, "An update or panel write is in progress"):
                self.run_script("restore", output, self.fail)
            self.assertFalse(self.archive.exists())
            self.assertFalse((self.project / ".env").exists())
        finally:
            os.close(fd)
