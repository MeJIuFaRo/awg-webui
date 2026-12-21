import json
import os
from pathlib import Path
import socket
import sqlite3
import sys
import tempfile
import unittest
from unittest.mock import patch

if sys.platform == "linux":
    sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
    import migrate_volumes as migration


@unittest.skipUnless(sys.platform == "linux", "requires Linux volume metadata and flock")
class MigrationTest(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.root = Path(work.name)
        self.labels = {}
        self.running = False
        for key in migration.LEGACY:
            self.path(key).mkdir(parents=True, mode=0o700)
        for key, file in (("identity", "defaults.json"), ("auth", "admin.json"),
                          ("dnsdata", "config.json"), ("state", "peers.db"),
                          ("state", "peers.db-wal"), ("traffic", "history.db-wal"),
                          ("proxy", "auto-ip"), ("auth-key", ".hidden")):
            path = self.path(key) / file
            path.write_bytes(os.urandom(64))
            path.chmod(0o600)
        for key, file in migration.SOCKETS.items():
            with socket.socket(socket.AF_UNIX) as sock:
                sock.bind(str(self.path(key) / file))

    def path(self, key):
        return self.root / ("awg-webui_" + key) / "_data"

    def docker(self, *args):
        if args[0] == "compose":
            return "\n".join(migration.LEGACY)
        if args[0] == "ps":
            return "container" if self.running else ""
        if args[0] == "inspect":
            return json.dumps([{"Name": "awg-webui_state"}])
        if args[:2] == ("volume", "ls"):
            return "\n".join(p.name for p in self.root.iterdir())
        if args[:2] == ("volume", "create"):
            (self.root / args[-1] / "_data").mkdir(parents=True)
            self.labels[args[-1]] = dict(a.split("=", 1) for a in args if "=" in a)
            return args[-1]
        self.assertEqual(args[:2], ("volume", "inspect"))
        return json.dumps([{"Name": name, "Driver": "local", "Scope": "local", "Labels": self.labels.get(name),
                            "Mountpoint": str(self.root / name / "_data")} for name in args[2:]])

    def migrate(self):
        with patch.object(migration, "docker", self.docker), patch("os.sync"):
            migration.migrate(self.root)

    def test_copy_and_verify(self):
        originals = {key: migration.manifest(self.path(key), key) for key in migration.LEGACY}
        self.migrate()
        self.assertEqual(len(self.labels), 6)
        for key, before in originals.items():
            self.assertEqual(migration.manifest(self.path(key), key), before)
        for group, sections in migration.GROUPS.items():
            for key in sections:
                new = self.path(group) / key
                self.assertEqual(migration.manifest(new, key), originals[key])
                if key in migration.SOCKETS:
                    self.assertFalse(list(new.iterdir()))
                for file, (_, _, _, digest) in originals[key].items():
                    if digest:
                        self.assertFalse((new / file).samefile(self.path(key) / file))
        with self.assertRaisesRegex(ValueError, "already exists"):
            self.migrate()

    def test_running_container_blocks_migration(self):
        self.running = True
        with self.assertRaisesRegex(ValueError, "Stop all users"):
            self.migrate()
        self.assertFalse(self.labels)

    def test_clients_and_traffic_still_in_sqlite_wal(self):
        # A stopped container can leave committed rows in the accompanying WAL.
        # Keep the fixture connections idle until the copy to prevent a close checkpoint.
        fixtures = (
            ("state", "awg_data", "peers.db", "clients", "peer-1"),
            ("traffic", "events_data", "history.db", "client_traffic", "peer-1:12345"),
        )
        for key, _, name, table, row in fixtures:
            path = self.path(key) / name
            path.write_bytes(b"")
            Path(str(path) + "-wal").unlink()
            db = sqlite3.connect(path)
            self.addCleanup(db.close)
            db.execute("PRAGMA journal_mode=WAL")
            db.execute(f"CREATE TABLE {table} (value TEXT)")
            db.execute(f"INSERT INTO {table} VALUES (?)", (row,))
            db.commit()
            self.assertGreater(Path(str(path) + "-wal").stat().st_size, 0)
        self.migrate()
        for key, group, name, table, row in fixtures:
            restored = sqlite3.connect(self.path(group) / key / name)
            self.addCleanup(restored.close)
            self.assertEqual(restored.execute("PRAGMA integrity_check").fetchone(), ("ok",))
            self.assertEqual(restored.execute(f"SELECT value FROM {table}").fetchall(), [(row,)])

    def test_pending_restore_blocks_migration(self):
        (self.path("restore") / ".restore-in-progress").touch()
        with self.assertRaisesRegex(ValueError, "pending"):
            self.migrate()
        self.assertFalse(self.labels)

    def test_symlink_blocks_migration(self):
        (self.path("state") / "link").symlink_to(self.path("auth"))
        with self.assertRaisesRegex(ValueError, "Unsupported entry"):
            self.migrate()
        self.assertFalse(self.labels)

    def test_corrupted_destination_prevents_switch(self):
        def broken_copy(source, target, **kwargs):
            target.mkdir()
            (target / "defaults.json").write_bytes(b"damaged")

        with patch("shutil.copytree", broken_copy), self.assertRaisesRegex(ValueError, "verification failed"):
            self.migrate()
        self.assertTrue((self.path("state") / "peers.db").is_file())
