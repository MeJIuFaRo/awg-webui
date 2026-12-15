import hashlib
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from scripts import release


def services(tag="v0.4.1"):
    return {key: {"image": f"{release.IMAGE}{prefix}{tag}@sha256:{'a' * 64}"}
            for key, prefix in release.SERVICES.items()}


class ReleaseTest(unittest.TestCase):
    def test_components_and_shared_images(self):
        stack = services()
        stack["unbound"] = {"image": "mvance/unbound:1.22.0"}
        self.assertEqual(release.compose_tag(stack), "v0.4.1")
        for key in ("web", "init", "edge", "panel-addresses", "dns", "masque", "wgcf", "awg"):
            with self.subTest(key=key), self.assertRaises(ValueError):
                release.compose_tag({**stack, key: services("v0.3.10")[key]})

    def test_unpinned_or_ambiguous(self):
        stack = services()
        for bad in ("v0.4.1", "latest", "v0.4.1-rc.1@sha256:" + "a" * 64,
                    "v0.04.1@sha256:" + "a" * 64, "v0.4.1@sha256:" + "b" * 64):
            stack["web"]["image"] = release.IMAGE + bad
            with self.subTest(image=bad), self.assertRaises(ValueError):
                release.compose_tag(stack)

    @patch("scripts.release.subprocess.check_output", return_value=b"old compose")
    @patch("scripts.release.read_services", return_value={"web": services("v0.3.9")["web"]})
    def test_only_increases(self, read, git):
        before = "1" * 40
        self.assertEqual(release.candidate(before, "v0.3.10"), "v0.3.10")
        self.assertEqual(release.candidate(before, "v0.4.1"), "v0.4.1")
        self.assertEqual(release.candidate(before, "v0.3.9"), "")
        self.assertEqual(release.candidate(before, "v0.3.8"), "")
        git.assert_called_with(["git", "show", before + ":docker-compose.yaml"])
        with self.assertRaises(ValueError):
            release.candidate("not-a-commit", "v0.4.1")

    def test_release_files_use_template(self):
        with tempfile.TemporaryDirectory() as work:
            folder = Path(work)
            original = Path.cwd()
            try:
                os.chdir(folder)
                Path("config").mkdir()
                Path(".env").write_text("WEB_PASSWORD=never-include-this")
                template = Path("config/.env.example")
                template.write_text("WEB_PASSWORD=\n")
                Path("docker-compose.yaml").write_text("services: {}")
                out = Path("dist")
                with patch.object(release, "sources", lambda p: p.write_bytes(b"fixture")):
                    release.package(out, "v0.4.1")
                    self.assertEqual((out / "env.example").read_bytes(), template.read_bytes())
                    files = {"docker-compose.yaml", "env.example", "sources-v0.4.1.tar.gz"}
                    self.assertEqual({f.name for f in out.iterdir()}, files | {"SHA256SUMS"})
                    sums = (out / "SHA256SUMS").read_text().splitlines()
                    self.assertEqual(set(sums), {hashlib.sha256((out / n).read_bytes()).hexdigest()
                                                 + "  " + n for n in files})
                    template.write_text("WEB_PASSWORD=\nexport WEB_PASSWORD = unexpected\n")
                    with self.assertRaises(ValueError):
                        release.package(Path("dirty"), "v0.4.1")
            finally:
                os.chdir(original)

    def test_notes_select_one_section(self):
        notes = release.notes("v0.4.1", "owner/repo")
        self.assertIn("owner/repo/blob/v0.4.1/docs/guide.md", notes)
        self.assertNotIn("## v0.3.10", notes)
        self.assertIn("SHA256SUMS", release.notes("v20.9.4", "owner/repo"))
