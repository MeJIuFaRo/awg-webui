import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import call, patch

from scripts import release


BASE = "mejiufaro/awg-webui"
UNBOUND = f"{BASE}-unbound:latest"
DIGESTS = {name: "sha256:" + digit * 64
           for name, digit in zip(("web", "awg", "warp", "updater", "unbound"), "12345")}
MANIFEST = {"version": "v0.9.3", "images": DIGESTS}
FOUR_IMAGES = {role: digest for role, digest in DIGESTS.items() if role != "unbound"}
PREVIOUS = {"version": "v0.9.2", "images": FOUR_IMAGES}
EDGE_MANIFEST = {"version": "v0.8.1", "images": {**FOUR_IMAGES, "edge": "sha256:" + "6" * 64}}
BEFORE = "1" * 40


def stack():
    images = {"unbound": UNBOUND}
    for role, services in (("web", ["web", "events"]), ("awg", ["awg"]),
                           ("warp", ["warp"]), ("updater", ["updater"])):
        repo = BASE if role == "web" else BASE + "-" + role
        for service in services:
            images[service] = f"{repo}:latest"
    return {key: {"image": image} for key, image in images.items()}


def compose():
    text = "# Keep mejiufaro/awg-webui:latest and ${AWG_PORT:-}\nservices:\n"
    for name, service in stack().items():
        text += f"  {name}:\n    image: {service['image']}\n"
    return text.encode()


class ReleaseTest(unittest.TestCase):
    def test_manifest(self):
        self.assertEqual(release.manifest(json.dumps(MANIFEST)), ("v0.9.3", DIGESTS))
        for tag in ("v0.05.0", "v0.5.0-rc.1", "latest", "0.5.0", None):
            with self.subTest(tag=tag), self.assertRaises(ValueError):
                release.manifest(json.dumps({**MANIFEST, "version": tag}))
        without_updater = {role: digest for role, digest in DIGESTS.items() if role != "updater"}
        for images in ({}, without_updater, FOUR_IMAGES, {**DIGESTS, "dns": DIGESTS["web"]},
                       {**DIGESTS, "web": None}, {**DIGESTS, "updater": "sha256:" + "a" * 63},
                       {**DIGESTS, "warp": "sha256:" + "g" * 64}, {**DIGESTS, "unbound": DIGESTS["web"]}):
            with self.subTest(images=images), self.assertRaises(ValueError):
                release.manifest(json.dumps({**MANIFEST, "images": images}))
        with self.assertRaises(ValueError):
            release.manifest('{"version":"v0.1.0",' + json.dumps(MANIFEST)[1:])

    def test_old_edge_manifest_cannot_be_packaged_as_a_combined_release(self):
        for version in ("v0.8.1", "v0.9.2", "v0.9.3"):
            with self.subTest(version=version), self.assertRaises(ValueError):
                release.manifest(json.dumps({**EDGE_MANIFEST, "version": version}), allow_previous=True)

    def test_four_images_only_allowed_for_the_previous_release(self):
        self.assertEqual(release.manifest(json.dumps(PREVIOUS), allow_previous=True), ("v0.9.2", FOUR_IMAGES))
        with self.assertRaises(ValueError):
            release.manifest(json.dumps(PREVIOUS))
        with self.assertRaises(ValueError):
            release.manifest(json.dumps({**PREVIOUS, "version": "v0.9.3"}), allow_previous=True)

    @patch("scripts.release.Path.read_bytes", return_value=json.dumps(PREVIOUS).encode())
    @patch("scripts.release.subprocess.check_output")
    def test_four_image_release_cannot_become_a_candidate(self, git, read):
        git.side_effect = [b"deploy/release.json\n", json.dumps(PREVIOUS)]
        with patch("builtins.print") as output:
            release.main(["--before", BEFORE])
        output.assert_called_once_with("tag=")
        git.side_effect = [b"deploy/release.json\n", json.dumps(EDGE_MANIFEST)]
        with self.assertRaisesRegex(ValueError, "Expected images .*unbound"):
            release.main(["--before", BEFORE])

    @patch("scripts.release.read_services", return_value=stack())
    def test_release_preserves_latest_and_runtime_substitutions(self, read):
        source = compose() + b'    environment:\n      AWG_PORT: "${AWG_PORT:-}"\n'
        self.assertEqual(release.release_compose(source), source)
        read.assert_called_once_with(source)
        for bad in (b"other:latest", b"mejiufaro/awg-webui:v0.5.0", b"*web-image",
                    f"{BASE}:latest@{DIGESTS['web']}".encode()):
            changed = compose().replace(b"image: mejiufaro/awg-webui:latest", b"image: " + bad, 1)
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                release.release_compose(changed)
        changed = compose().replace(b"-updater:latest", b"-updater:${UPDATER_TAG:-latest}")
        with self.assertRaisesRegex(ValueError, "Unexpected number of .*updater:latest"):
            release.release_compose(changed)
        changed = compose().replace(UNBOUND.encode(), f"{BASE}-unbound:${{UNBOUND_TAG:-latest}}".encode())
        with self.assertRaisesRegex(ValueError, "Unexpected number of .*unbound:latest"):
            release.release_compose(changed)

    @patch("scripts.release.read_services")
    def test_check_latest_services_including_unbound(self, read):
        for bad in (UNBOUND + "@" + DIGESTS["unbound"], "mvance/unbound:1.22.0",
                    "mvance/unbound", "other/unbound:1.22.0"):
            with self.subTest(unbound=bad), self.assertRaises(ValueError):
                read.return_value = stack()
                read.return_value["unbound"]["image"] = bad
                release.release_compose(compose().replace(UNBOUND.encode(), bad.encode()))
        for key in stack():
            with self.subTest(key=key), self.assertRaises(ValueError):
                read.return_value = stack()
                read.return_value[key]["image"] = read.return_value[key]["image"].split(":")[0] + ":v0.5.0"
                release.release_compose(compose())
        read.return_value = stack()
        read.return_value["warp"]["image"] = BASE + ":latest"
        with self.assertRaises(ValueError):
            release.release_compose(compose())
        for missing in ("events", "warp", "updater", "unbound"):
            read.return_value = stack()
            del read.return_value[missing]
            with self.subTest(missing=missing), self.assertRaises(ValueError):
                release.release_compose(compose())
        for extra in ("edge", "dns"):
            read.return_value = {**stack(), extra: {"image": f"{BASE}-{extra}:latest"}}
            with self.subTest(extra=extra), self.assertRaises(ValueError):
                release.release_compose(compose())

    @patch("scripts.release.subprocess.check_output", side_effect=[b"", b"old compose"])
    @patch("scripts.release.read_services", return_value={"web": {"image": BASE + ":v0.4.1@" + DIGESTS["web"]}})
    def test_first_manifest_after_legacy_compose(self, read, git):
        self.assertEqual(release.candidate(BEFORE, "v0.5.0"), "v0.5.0")
        self.assertEqual(git.call_args_list, [
            call(["git", "ls-tree", "--name-only", BEFORE, "--", "deploy/release.json"]),
            call(["git", "show", BEFORE + ":docker-compose.yaml"]),
        ])
        read.assert_called_once_with(b"old compose")

    @patch("scripts.release.subprocess.check_output")
    def test_only_increases(self, git):
        for current, expected in (("v0.5.10", "v0.5.10"), ("v0.6.0", "v0.6.0"),
                                  ("v0.5.9", ""), ("v0.5.8", ""), ("v0.4.10", "")):
            with self.subTest(tag=current):
                git.side_effect = [b"deploy/release.json\n", json.dumps({**MANIFEST, "version": "v0.5.9"})]
                self.assertEqual(release.candidate(BEFORE, current), expected)
                git.assert_called_with(["git", "show", BEFORE + ":deploy/release.json"])

    @patch("scripts.release.subprocess.check_output")
    def test_candidate_from_previous_image_layouts(self, git):
        for previous in (EDGE_MANIFEST, PREVIOUS):
            with self.subTest(previous=previous):
                git.side_effect = [b"deploy/release.json\n", json.dumps(previous)]
                self.assertEqual(release.candidate(BEFORE, "v0.9.3"), "v0.9.3")

    @patch("scripts.release.subprocess.check_output")
    def test_invalid_history_never_falls_back_to_compose(self, git):
        for before in ("not-a-commit", "0" * 40):
            with self.assertRaises(ValueError):
                release.candidate(before, "v0.5.0")
        git.assert_not_called()
        git.side_effect = [b"deploy/release.json\n", b"invalid json"]
        with self.assertRaises(ValueError):
            release.candidate(BEFORE, "v0.5.0")
        git.side_effect = subprocess.CalledProcessError(128, "git")
        with self.assertRaises(subprocess.CalledProcessError):
            release.candidate(BEFORE, "v0.5.0")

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
                Path("docker-compose.yaml").write_bytes(compose())
                out = Path("dist")
                with patch.object(release, "sources", lambda p: p.write_bytes(b"fixture")):
                    release.package(out, "v0.5.0", compose())
                    self.assertEqual((out / "docker-compose.yaml").read_bytes(), compose())
                    self.assertEqual(Path("docker-compose.yaml").read_bytes(), compose())
                    self.assertEqual((out / "env.example").read_bytes(), template.read_bytes())
                    files = {"docker-compose.yaml", "env.example", "sources-v0.5.0.tar.gz"}
                    self.assertEqual({f.name for f in out.iterdir()}, files | {"SHA256SUMS"})
                    sums = (out / "SHA256SUMS").read_text().splitlines()
                    self.assertEqual(set(sums), {hashlib.sha256((out / n).read_bytes()).hexdigest()
                                                 + "  " + n for n in files})
                    template.write_text("WEB_PASSWORD=\nexport WEB_PASSWORD = unexpected\n")
                    with self.assertRaises(ValueError):
                        release.package(Path("dirty"), "v0.5.0", compose())
            finally:
                os.chdir(original)

    def test_notes_select_one_section(self):
        notes = release.notes("v0.4.1", "owner/repo")
        self.assertIn("owner/repo/blob/v0.4.1/docs/guide.md", notes)
        self.assertIn("`:latest`", notes)
        self.assertNotIn("## v0.3.10", notes)
        self.assertIn("SHA256SUMS", release.notes("v20.9.4", "owner/repo"))

    def test_six_service_release_requires_clean_install(self):
        notes = release.notes("v0.6.0", "owner/repo")
        self.assertIn("чистая установка", notes)
        self.assertNotIn("docker compose pull", notes)
