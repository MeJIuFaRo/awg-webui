from contextlib import redirect_stdout
import io
import json
import os
from pathlib import Path
import socket
import sys
import tarfile
import tempfile
import unittest
from unittest.mock import patch

if sys.platform == "linux":
    import fcntl


SCRIPTS = Path(__file__).resolve().parents[1] / "scripts"
VOLUME_FILES = {
    "identity": "defaults.json", "state": "peers.db", "auth": "admin.json", "dnsdata": "config.json",
    "auth-key": "key", "certificates": "caddy/cert.pem", "proxy": "host", "traffic": "traffic.db",
    "wgcf-state": "account", "masque-account": "registration.json", "events": "events.db", "restore": "saved",
}
EXTRA_FILES = {"caddy_config": "caddy/autosave.json", "masque-cache": "package.deb"}
TWELVE = {
    "awg_data": ("identity", "state", "dnsdata"),
    "web_data": ("auth", "auth-key", "certificates", "caddy_config"),
    "events_data": ("events", "traffic"),
    "warp_data": ("wgcf-state", "masque-account", "masque-cache"),
    "awg_control": ("proxy",),
    "restore": ("restore",),
}
FIVE = {
    "awg_data": ("identity", "state", "dnsdata", "proxy"),
    "web_data": ("auth", "auth-key", "certificates", "caddy_config", "restore"),
    "events_data": ("events", "traffic"),
    "warp_data": ("wgcf-state", "masque-account", "masque-cache"),
    "updater_data": (),
}
SHARED_RUNTIME = {"logging", "metrics", "port-run", "warp-control", "update-run"}
LEGACY_RUNTIME = {"agentrun", "dnsrun", "eventrun", "panel_addresses"}


@unittest.skipUnless(sys.platform == "linux", "requires flock on directories")
class ColdBackupTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.directory = Path(temporary.name)
        self.root = self.directory / "docker" / "volumes"
        self.root.mkdir(parents=True)
        self.update = self.volume("update-run")
        self.project = self.directory / "project"
        self.project.mkdir()
        (self.project / "docker-compose.yaml").touch()
        self.archive = self.directory / "backup.tar.gz"
        self.declared = set(VOLUME_FILES)
        self.labels = {}
        self.checked = set()

    def volume(self, name):
        return self.root / f"awg-webui_{name}" / "_data"

    def docker(self, command, **_):
        args = command[3:]
        if args[0] == "info":
            return str(self.root.parent)
        if args[:2] == ("volume", "ls"):
            return "\n".join(path.name for path in self.root.iterdir())
        if args[:2] == ("volume", "create"):
            (self.root / args[-1] / "_data").mkdir(parents=True)
            self.labels[args[-1]] = dict(arg.split("=", 1) for arg in args if "=" in arg)
            return args[-1]
        if args[:2] == ("volume", "inspect"):
            return json.dumps([{"Driver": "local", "Scope": "local", "Labels": self.labels.get(args[2]),
                                "Mountpoint": str(self.root / args[2] / "_data")}])
        if args == ("compose", "-p", "awg-webui", "config", "--volumes"):
            return "\n".join(self.declared)
        if args == ("ps", "-aq", "--filter", "label=com.docker.compose.project=awg-webui"):
            return "container-id"
        if args[:2] == ("container", "inspect"):
            return json.dumps([{"Type": "volume", "Name": f"awg-webui_{key}"} for key in self.declared])
        if args[0] == "compose":
            self.assertEqual(args[3], "ps")
            return "events\nupdater\nweb\n" if self.update.exists() else "events\nweb\n"
        self.assertEqual(args[:3], ("ps", "-q", "--filter"))
        self.checked.add(args[3])
        return ""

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

    def populate(self, layout=None, extras=False):
        (self.project / ".env").write_text("TEST=example\n")
        files = {**VOLUME_FILES, **(EXTRA_FILES if extras else {})}
        self.declared = set(layout or files)
        if layout is FIVE:
            self.update = self.volume("updater_data")
            self.update.mkdir(parents=True)
            (self.update / "status.json").write_text("runtime")
        elif layout is TWELVE:
            self.declared.update(SHARED_RUNTIME, {"events_control"})
        else:
            self.declared.update(SHARED_RUNTIME, LEGACY_RUNTIME)
        for section, name in files.items():
            volume = next(group for group, sections in layout.items() if section in sections) if layout else section
            path = self.volume(volume)
            if volume != section:
                path /= section
            path.mkdir(parents=True)
            path.chmod(0o750)
            (path / name).parent.mkdir(parents=True, exist_ok=True)
            (path / name).write_bytes(section.encode() + b"\x00fixture")
            (path / name).chmod(0o600)
            if section == "state":
                (path / "peers.db-wal").write_bytes(b"pending transactions")

    def assert_transaction_guard(self, layout):
        self.populate(layout, extras=bool(layout))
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

        for updater in ((True,) if layout else (False, True)):
            with self.subTest(updater=updater):
                if updater and not self.update.exists():
                    self.update.mkdir(parents=True)
                    (self.update / "status.json").write_text('{"phase":"done"}')
                self.run_script("backup", self.docker, run)
                running = ("events", "updater", "web") if updater else ("events", "web")
                self.assertEqual(lifecycle, [("stop",), ("start", *running)])
                lifecycle.clear()
                with tarfile.open(self.archive) as archive:
                    roots = {name.split("/", 1)[0] for name in archive.getnames()}
                    self.assertEqual(roots, {".env", *VOLUME_FILES} | (set(EXTRA_FILES) if layout else set()))
                self.archive.unlink()

    def test_legacy_backup_keeps_transaction_guard_through_restart(self):
        self.assert_transaction_guard(None)

    def test_five_volume_backup_keeps_transaction_guard_through_restart(self):
        self.assert_transaction_guard(FIVE)

    def test_backup_of_stopped_project_does_not_start_empty_service(self):
        self.populate(FIVE, extras=True)

        def stopped(command, **kwargs):
            if command[-4:] == ("ps", "--status", "running", "--services"):
                return "\n"
            return self.docker(command, **kwargs)

        self.run_script("backup", stopped, self.fail)
        self.assertTrue(self.archive.is_file())

    def round_trip(self, layout, extras, omit=()):
        self.populate(layout, extras)
        files = {**VOLUME_FILES, **(EXTRA_FILES if extras else {})}
        expected = {f"volume=awg-webui_{volume}" for volume in (layout or files) if volume != "updater_data"}
        if layout:
            # Old volumes retained for rollback must not shadow the active layout.
            self.volume("state").mkdir(parents=True)
            (self.volume("state") / "peers.db").write_text("stale")
            agent = self.volume("awg_data" if layout is FIVE else "awg_control") / "agentrun"
            agent.mkdir()
            (agent / "transient").touch()
            with socket.socket(socket.AF_UNIX) as sock:
                sock.bind(str(agent / "agent.sock"))
        if layout is FIVE:
            self.volume("awg_control").mkdir(parents=True)
            self.volume("restore").mkdir(parents=True)
            (self.volume("restore") / ".restore-in-progress").touch()
        self.run_script("backup", self.docker, lambda *args, **kwargs: None)
        self.assertEqual(self.checked, expected)
        with tarfile.open(self.archive) as archive:
            self.assertEqual({name.split("/")[0] for name in archive.getnames()}, {".env", *files})
            self.assertTrue(all(entry.isfile() or entry.isdir() for entry in archive))

        if omit:
            previous = self.archive.rename(self.directory / "original.tar.gz")
            with tarfile.open(previous) as src, tarfile.open(self.archive, "w:gz") as dest:
                for entry in src:
                    if entry.name.split("/")[0] not in omit:
                        dest.addfile(entry, src.extractfile(entry) if entry.isfile() else None)
            for name in omit:
                del files[name]
        self.root = self.directory / "clean" / "volumes"
        self.root.mkdir(parents=True)
        self.declared = set(FIVE)
        (self.project / ".env").unlink()
        owners = {}

        def remember_owner(fd, uid, gid):
            owners[Path(os.readlink(f"/proc/self/fd/{fd}"))] = (uid, gid)

        with patch("os.fchown", side_effect=remember_owner):
            self.run_script("restore", self.docker, self.fail)
        self.assertEqual((self.project / ".env").read_text(), "TEST=example\n")
        self.assertEqual(set(self.labels), {f"awg-webui_{volume}" for volume in FIVE})
        self.assertFalse(os.listdir(self.volume("updater_data")))
        for volume, sections in FIVE.items():
            root = self.volume(volume)
            self.assertEqual((owners[root], root.stat().st_mode & 0o777), ((0, 0), 0o755))
            for section in sections:
                if section not in files:
                    continue
                path = root / section
                self.assertEqual(path.stat().st_mode & 0o777, 0o750)
                file = path / files[section]
                self.assertEqual(file.read_bytes(), section.encode() + b"\x00fixture")
                self.assertEqual(file.stat().st_mode & 0o777, 0o600)
        self.assertEqual((self.volume("awg_data") / "state/peers.db-wal").read_bytes(), b"pending transactions")
        empty = {
            self.volume("awg_data") / "agentrun": ((0, 10001), 0o750),
            self.volume("awg_data") / "metrics": ((0, 10001), 0o750),
            self.volume("awg_data") / "dnsrun": ((10002, 10002), 0o750),
            self.volume("events_data") / "eventrun": ((10001, 10001), 0o700),
            self.volume("events_data") / "panel_addresses": ((10001, 10001), 0o700),
            self.volume("events_data") / "port-run": ((10001, 10001), 0o700),
            self.volume("events_data") / "logging": ((10001, 10001), 0o755),
            self.volume("warp_data") / "warp-control": ((0, 0), 0o700),
        }
        if not extras:
            empty[self.volume("web_data") / "caddy_config"] = ((0, 0), 0o755)
            empty[self.volume("warp_data") / "masque-cache"] = ((0, 0), 0o700)
        if "proxy" in omit:
            empty[self.volume("awg_data") / "proxy"] = ((0, 0), 0o755)
        if "restore" in omit:
            empty[self.volume("web_data") / "restore"] = ((10001, 10001), 0o700)
        for path, permissions in empty.items():
            self.assertEqual((owners[path], path.stat().st_mode & 0o777), permissions)
            self.assertEqual(os.listdir(path), [])

    def test_five_volume_backup_round_trip(self):
        self.round_trip(FIVE, extras=True)

    def test_twelve_volume_backup_restores_into_five(self):
        self.round_trip(TWELVE, extras=True)

    def test_backup_of_legacy_volumes_restores_into_groups(self):
        self.round_trip(None, extras=True)

    def test_legacy_archive_without_caddy_config_or_cache(self):
        self.round_trip(None, extras=False)

    def test_restore_seeds_missing_proxy_and_restore_directories(self):
        self.round_trip(None, extras=False, omit=("proxy", "restore"))

    def test_restore_refuses_existing_legacy_or_grouped_volumes(self):
        self.declared = set(FIVE)
        for volume in ("state", "web_data", "caddy_config", "awg_control", "events_control",
                       "port-run", "update-run", "dnsrun", "updater_data"):
            with self.subTest(volume=volume):
                path = self.volume(volume)
                path.mkdir(parents=True)
                with self.assertRaisesRegex(SystemExit, "Refusing to overwrite"):
                    self.run_script("restore", self.docker, self.fail)
                path.rmdir()
                path.parent.rmdir()
                self.assertFalse(self.labels)

    def test_backup_rejects_mixed_layout_before_stopping_services(self):
        self.populate(FIVE, extras=True)
        self.declared.add("identity")
        with self.assertRaisesRegex(SystemExit, "volume layout"):
            self.run_script("backup", self.docker, self.fail)
        self.assertFalse(self.archive.exists())

    def test_backup_rejects_stale_compose_before_stopping_services(self):
        self.populate(TWELVE, extras=True)
        # A partial stack can contain only names common to both layouts.
        for actual in ({"state"}, set(FIVE), set(FIVE) & self.declared):
            with self.subTest(mounted=actual):
                def stale(command, **kwargs):
                    if command[3:5] == ("container", "inspect"):
                        return json.dumps([{"Type": "volume", "Name": f"awg-webui_{key}"} for key in actual])
                    return self.docker(command, **kwargs)

                with self.assertRaisesRegex(SystemExit, "Container volumes differ"):
                    self.run_script("backup", stale, self.fail)
        self.assertFalse(self.archive.exists())

    def test_backup_after_compose_down_needs_unambiguous_volumes(self):
        self.populate(FIVE, extras=True)

        def removed(command, **kwargs):
            if command[3:5] == ("ps", "-aq") or command[-4:] == ("ps", "--status", "running", "--services"):
                return ""
            return self.docker(command, **kwargs)

        self.run_script("backup", removed, self.fail)
        self.archive.unlink()
        self.volume("awg_control").mkdir(parents=True)
        with self.assertRaisesRegex(SystemExit, "Ambiguous volume layout"):
            self.run_script("backup", removed, self.fail)
        self.assertFalse(self.archive.exists())

    def test_restore_refuses_twelve_volume_compose_before_creating_volumes(self):
        self.declared = {*TWELVE, *SHARED_RUNTIME, "events_control"}
        with self.assertRaisesRegex(SystemExit, "five-volume"):
            self.run_script("restore", self.docker, self.fail)
        self.assertFalse(self.labels)

    def test_backup_refuses_symlinked_group_directory_before_stopping_services(self):
        self.populate(FIVE, extras=True)
        path = self.volume("events_data") / "traffic"
        path.rename(self.directory / "outside")
        path.symlink_to(self.directory / "outside")
        with self.assertRaisesRegex(SystemExit, "events_data: traffic"):
            self.run_script("backup", self.docker, self.fail)
        self.assertFalse(self.archive.exists())

    def test_backup_restarts_services_after_detecting_restore_marker(self):
        self.populate(FIVE, extras=True)
        (self.volume("web_data") / "restore" / ".restore-in-progress").touch()
        lifecycle = []
        with self.assertRaisesRegex(SystemExit, "Configuration restore is pending"):
            self.run_script("backup", self.docker, lambda cmd, **_: lifecycle.append(cmd[6:]))
        self.assertEqual(lifecycle, [("stop",), ("start", "events", "updater", "web")])
        self.assertFalse(self.archive.exists())

    def test_restore_rejects_runtime_or_physical_volume_paths(self):
        self.declared = set(FIVE)
        for path in ("awg_data", "agentrun", "dnsrun", "events_control", "updater_data", "logging", "metrics"):
            with self.subTest(path=path):
                with tarfile.open(self.archive, "w:gz") as archive:
                    member = tarfile.TarInfo(path)
                    member.type = tarfile.DIRTYPE
                    archive.addfile(member)
                with self.assertRaisesRegex(SystemExit, "Unexpected archive path"):
                    self.run_script("restore", self.docker, self.fail)
                self.assertFalse(self.labels)
                self.assertFalse((self.project / ".env").exists())

    def test_backup_and_restore_refuse_active_update_before_changing_docker_state(self):
        for name in ("update-run", "updater_data"):
            with self.subTest(volume=name):
                self.assert_update_blocks_scripts(self.volume(name))

    def assert_update_blocks_scripts(self, path):
        path.mkdir(parents=True)

        def output(command, **_):
            self.assertEqual(command[3], "info")
            return str(self.root.parent)

        fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY)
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
