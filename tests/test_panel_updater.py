import contextlib
import io
import json
import os
from pathlib import Path
import signal
import socket
import subprocess
import tempfile
import unittest
from unittest.mock import Mock, patch

from scripts import panel_updater as updater


COMPOSE = Path(__file__).resolve().parents[1].joinpath("docker-compose.yaml").read_bytes()
TAG = "v0.6.10"
OLD = "v0.6.3"
JOB = {"version": TAG, "id": "0a" * 16}
REQUEST = json.dumps(JOB).encode() + b"\n"
LATEST = {"tag_name": TAG, "draft": False, "prerelease": False}
ROLES = {"web": "web", "events": "web", "awg": "awg", "warp": "warp",
         "updater": "updater", "unbound": "unbound"}
REPOS = {role: "mejiufaro/awg-webui" + ("" if role == "web" else "-" + role)
         for role in set(ROLES.values())}
DIGESTS = {role: "sha256:" + digit * 64 for role, digit in zip(sorted(REPOS), "12345")}
MANIFEST = {"version": TAG, "images": DIGESTS}
OLD_IDS = {name: "sha256:" + digit * 64 for name, digit in zip(ROLES, "156789")}
NEW_IDS = {name: "sha256:" + dict(zip(sorted(REPOS), "abcde"))[role] * 64 for name, role in ROLES.items()}
PULLED_ID = "sha256:" + "f" * 64
TARGETS = {role: repo + ":latest" for role, repo in REPOS.items()}


def preview():
    text = COMPOSE.decode()
    for service in ("events", "web", "awg", "warp", "unbound"):
        role = ROLES[service]
        text = text.replace(f"image: {REPOS[role]}:latest",
                            f"image: awg-webui/{role}:0.6.0-{service}-12fd5532\n    pull_policy: never", 1)
    return text.encode()


class PanelUpdateTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        directory = Path(temp.name)
        self.compose = directory / "docker-compose.yaml"
        self.compose.write_bytes(COMPOSE)
        self.env = directory / ".env"
        self.env.write_text("WEB_PASSWORD=never-log-this")
        self.status = directory / "status.json"
        self.patch("COMPOSE", self.compose)
        self.patch("ENV", self.env)
        self.patch("RUN", directory)
        self.patch("event")
        self.patch("SNAPSHOT", directory / "snapshot")
        self.patch("TEMPLATE", directory / "trusted.yaml")
        updater.TEMPLATE.write_bytes(COMPOSE)
        self.patch("installation_file", return_value="/opt/awg-webui/docker-compose.yaml")
        self.patch("check_paths")
        self.lock = self.patch("locks", side_effect=lambda: contextlib.nullcontext())
        self.latest = LATEST
        self.manifest = MANIFEST
        self.remote = COMPOSE
        self.fetch = self.patch("fetch", side_effect=self.download)
        self.docker = self.patch("docker", side_effect=self.run_docker)
        self.current = OLD
        self.health_version = TAG
        self.rollback_version = OLD
        self.running = OLD_IDS
        self.applied = NEW_IDS.copy()
        self.restored = OLD_IDS.copy()
        self.unhealthy = set()
        self.ups = []
        self.fail_up = set()
        self.fail_pull = False
        self.fail_tag = ""
        self.web_volumes = [
            {"type": "volume", "source": "web_data", "target": "/vol/web_data"},
            {"type": "volume", "source": "updater_data", "target": "/run/awg-webui-update", "read_only": True},
            {"type": "volume", "source": "events_data", "target": "/vol/events_data/logging",
             "read_only": True, "volume": {"subpath": "logging", "nocopy": True}},
            {"type": "volume", "source": "events_data", "target": "/vol/events_data/eventrun",
             "read_only": True, "volume": {"subpath": "eventrun", "nocopy": True}},
        ]
        self.web_mounts = [{"Type": "volume", "Name": updater.PROJECT + "_" + m["source"],
                            "Destination": m["target"], "RW": not m.get("read_only", False)}
                           for m in self.web_volumes]
        self.web_host = {
            "Binds": [updater.PROJECT + "_web_data:/vol/web_data:rw",
                      updater.PROJECT + "_updater_data:/run/awg-webui-update:ro"],
            "Mounts": [{"Type": "volume", "Source": updater.PROJECT + "_events_data",
                        "Target": m["target"], "ReadOnly": True,
                        "VolumeOptions": {"Subpath": m["volume"]["subpath"], "NoCopy": True}}
                       for m in self.web_volumes if "volume" in m],
        }
        self.tags = dict.fromkeys(TARGETS.values(), PULLED_ID)
        self.journal = io.StringIO()
        capture = contextlib.redirect_stderr(self.journal)
        capture.__enter__()
        self.addCleanup(capture.__exit__, None, None, None)
        self.progress = self.patch("status", wraps=updater.status)

    def patch(self, name, *args, **kwargs):
        operation = patch.object(updater, name, *args, **kwargs)
        self.addCleanup(operation.stop)
        return operation.start()

    def download(self, host, path):
        if host == "api.github.com" and path == "/repos/MeJIuFaRo/awg-webui/releases/latest":
            return json.dumps(self.latest).encode()
        self.assertEqual(host, "raw.githubusercontent.com")
        root = f"/MeJIuFaRo/awg-webui/{TAG}/"
        if path == root + "deploy/release.json":
            return json.dumps(self.manifest).encode()
        self.assertEqual(path, root + "docker-compose.yaml")
        return self.remote

    def run_docker(self, *args, data=b"", timeout=0):
        if args[0] == "compose":
            if "config" in args:
                services = {name: {"image": TARGETS[role]} for name, role in ROLES.items()}
                services["web"]["volumes"] = self.web_volumes
                volumes = {m["source"]: {"name": updater.PROJECT + "_" + m["source"]} for m in self.web_volumes}
                return json.dumps({"name": updater.PROJECT, "services": services, "volumes": volumes})
            if "exec" in args:
                self.assertEqual(args[-5:], ("exec", "-T", "web", "cat", "/web/release-version"))
                return self.current
            if "up" in args:
                self.assertIn("--wait", args)
                self.assertIn("--no-build", args)
                self.assertEqual(args[args.index("--pull") + 1], "never")
                self.assertEqual(set(args[-6:]), set(OLD_IDS))
                self.ups.append(json.loads(data)["services"])
                if len(self.ups) in self.fail_up:
                    raise subprocess.TimeoutExpired("up", 120)
                self.current, self.running = ((self.health_version, self.applied) if len(self.ups) == 1
                                              else (self.rollback_version, self.restored))
                return ""
        if args[:2] == ("container", "ls"):
            self.assertIn("--all", args)
            self.assertIn(f"label=com.docker.compose.project={updater.PROJECT}", args)
            return "\n".join(str(index) * 64 for index in range(len(self.running)))
        if args[:2] == ("container", "inspect"):
            if "--format" in args:
                return "\n".join(f"{name} {image} running {'unhealthy' if name in self.unhealthy else 'healthy'}"
                                 for name, image in self.running.items())
            return json.dumps([
                {"Config": {"Labels": {"com.docker.compose.project": updater.PROJECT,
                                       "com.docker.compose.service": name}, "Env": []},
                 "Mounts": self.web_mounts if name == "web" else [],
                 "HostConfig": self.web_host if name == "web" else {"Mounts": None}}
                for name in self.running
            ])
        if args[:2] == ("image", "inspect"):
            return next(NEW_IDS[role] for role in REPOS if args[-1] == f"{REPOS[role]}@{DIGESTS[role]}")
        if args[:2] == ("image", "ls"):
            return self.tags.get(args[-1], "")
        if args[0] == "pull":
            if self.fail_pull:
                raise subprocess.CalledProcessError(1, args)
            return ""
        if args[:2] == ("image", "tag"):
            if self.fail_tag == args[-1]:
                self.fail_tag = ""
                raise subprocess.CalledProcessError(1, args)
            if args[-1] in TARGETS.values():
                self.tags[args[-1]] = args[-2]
            return ""
        if args[:2] == ("image", "rm"):
            self.assertEqual(args[2:-1], ("--no-prune",))
            self.assertIn(args[-1], TARGETS.values())
            del self.tags[args[-1]]
            return ""
        self.fail(args)

    def send(self, raw=REQUEST):
        server, client = socket.socketpair()
        with server, client:
            client.sendall(raw)
            client.shutdown(socket.SHUT_WR)
            updater.serve(server)
            server.close()
            return json.loads(client.recv(1024))

    def run_job(self, phase):
        self.assertEqual(self.send(), {"accepted": True})
        state = json.loads(self.status.read_bytes())
        self.assertEqual(state, {**JOB, "phase": phase, "percent": 100})
        if os.name == "posix":
            self.assertEqual(self.status.stat().st_mode & 0o777, 0o644)
        self.assertEqual(self.env.read_text(), "WEB_PASSWORD=never-log-this")

    def test_invalid_requests_never_touch_docker(self):
        for raw in (b"[]\n", b"{}\n", b"\xff\n", REQUEST[:-1], REQUEST + REQUEST,
                    b" " * 201 + REQUEST, b'{"version":"v1.0.0",' + REQUEST[1:],
                    *[json.dumps({**JOB, **bad}).encode() + b"\n" for bad in (
                        {"id": "A" * 32}, {"id": 123}, {"service": "other"},
                        {"version": "v01.1.1"}, {"version": "v+1.2.3"}, {"version": "v1000000000.1.1"},
                        {"version": "v1.1.1-rc.3"}, {"version": "v1.1.1/../script"})]):
            with self.subTest(raw=raw):
                self.assertEqual(self.send(raw), {"accepted": False, "error": "invalid"})
        self.docker.assert_not_called()
        self.fetch.assert_not_called()
        self.assertFalse(self.status.exists())

    def test_version_matches_panel_digit_limit(self):
        self.assertEqual(updater.version("v0.999999999.999999999"), (0, 999999999, 999999999))
        for version in ("v1000000000.1.1", "v1.1000000000.1", "v1.1.1000000000", "v1.1.01"):
            with self.subTest(version=version), self.assertRaises(ValueError):
                updater.version(version)

    def test_disconnect_after_queue_does_not_cancel_or_send_more(self):
        connection = Mock()
        connection.recv.return_value = REQUEST
        def disconnected(data):
            self.assertEqual(data, b'{"accepted":true}\n')
            self.assertEqual(json.loads(self.status.read_bytes()), {**JOB, "phase": "queued", "percent": 0})
            self.docker.assert_not_called()
            raise BrokenPipeError
        connection.sendall.side_effect = disconnected
        updater.serve(connection)
        connection.sendall.assert_called_once()
        self.assertEqual(json.loads(self.status.read_bytes())["phase"], "done")
        self.assertEqual([c.args[1] for c in self.progress.call_args_list],
                         ["queued", "verify", *(["pull"] * len(REPOS)), "apply", "health", "done"])

    def test_read_timeout_rejects_without_locking(self):
        connection = Mock()
        connection.recv.side_effect = TimeoutError
        updater.serve(connection)
        connection.sendall.assert_called_once_with(b'{"accepted":false,"error":"invalid"}\n')
        self.lock.assert_not_called()

    def test_busy_preserves_existing_status(self):
        self.status.write_text("existing")
        self.lock.side_effect = BlockingIOError
        self.assertEqual(self.send(), {"accepted": False, "error": "busy"})
        self.docker.assert_not_called()
        self.assertEqual(self.status.read_text(), "existing")

    def test_only_newer_verified_stable_release(self):
        for bad in ({"tag_name": "v0.6.11"}, {"draft": True}, {"prerelease": True}):
            self.latest = {**LATEST, **bad}
            self.run_job("failed")
        self.latest = LATEST
        for self.current in (TAG, "v0.11.0", "latest", "v0.6.2-rc.1"):
            self.run_job("failed")
        self.current = OLD
        for bad in ({"version": OLD}, {"images": {}}, {"images": {**DIGESTS, "web": None}},
                    {"images": {**DIGESTS, "edge": "sha256:" + "6" * 64}},
                    {"images": {name: value for name, value in DIGESTS.items() if name != "updater"}},
                    {"images": {**DIGESTS, "awg": "outside:latest"}},
                    {"images": {**DIGESTS, "unbound": "mvance/unbound:1.22.0"}},
                    {"images": {**DIGESTS, "unbound": DIGESTS["warp"]}}):
            self.manifest = {**MANIFEST, **bad}
            self.run_job("failed")
        self.assertFalse(self.ups)
        self.assertFalse(any(c.args[0] == "pull" for c in self.docker.call_args_list))

    def test_legacy_manifest_requires_manual_update_before_pull(self):
        self.manifest = {**MANIFEST, "images": {k: v for k, v in DIGESTS.items() if k != "unbound"}}
        self.run_job("manual")
        self.assertFalse(any(c.args[0] == "pull" for c in self.docker.call_args_list))
        self.assertFalse(self.ups)

    def test_compose_changes_require_manual_update(self):
        for self.remote in (COMPOSE + b"\ninclude: [untrusted.yaml]\n",
                            COMPOSE.replace(TARGETS["unbound"].encode(), b"mvance/unbound:1.22.0"),
                            COMPOSE.replace(b"image: mejiufaro/", b"image: other/"),
                            COMPOSE.replace(b"  web:", b"  new-service:"),
                            COMPOSE.replace(b"cap_drop: [ALL]", b"privileged: true")):
            self.assertNotEqual(self.remote, COMPOSE)
            self.run_job("manual")
        self.assertEqual(self.compose.read_bytes(), COMPOSE)
        self.assertFalse(self.ups)
        self.assertFalse(any(c.args[0] == "pull" for c in self.docker.call_args_list))

    def test_local_changes_require_manual_upgrade_before_compose(self):
        for source in (preview(), COMPOSE + b"\ninclude: [untrusted.yaml]\n",
                       COMPOSE.replace(TARGETS["unbound"].encode(), b"mvance/unbound:1.22.0"),
                       COMPOSE.replace(b"webui-updater:latest", b"webui-updater:v0.7.3")):
            self.assertNotEqual(source, COMPOSE)
            self.compose.write_bytes(source)
            self.run_job("manual")
            self.docker.assert_not_called()
            self.fetch.assert_not_called()

    def test_refuse_wrong_volume_scope_before_fetch(self):
        for obj, key, value in (
            (self.web_mounts[0], "RW", False),
            (self.web_mounts[1], "RW", True),
            (self.web_mounts[2], "RW", True),
            (self.web_mounts[3], "Type", "bind"),
            (self.web_host, "Mounts", None),
            (self.web_host["Mounts"][1]["VolumeOptions"], "Subpath", "logging"),
            (self.web_host["Mounts"][0]["VolumeOptions"], "Subpath", ""),
            (self.web_host["Mounts"][1], "ReadOnly", False),
            (self.web_host, "Mounts", [*self.web_host["Mounts"], {
                "Type": "volume", "Source": updater.PROJECT + "_web_data", "Target": "/vol/web_data",
                "VolumeOptions": {"Subpath": "auth", "NoCopy": True},
            }]),
        ):
            with self.subTest(key=key, value=value), patch.dict(obj, {key: value}):
                self.run_job("manual")
                self.fetch.assert_not_called()
                self.assertFalse(self.ups)

    def test_refuse_wrong_resolved_unbound_image_before_fetch(self):
        with patch.dict(TARGETS, unbound="mvance/unbound:1.22.0"):
            self.run_job("manual")
        self.fetch.assert_not_called()
        self.assertFalse(self.ups)

    def test_volume_drift_after_apply_triggers_verified_rollback(self):
        def altered(*args, **kwargs):
            if len(self.ups) == 1 and args[:2] == ("container", "inspect"):
                with patch.dict(self.web_mounts[2], RW=True):
                    return self.run_docker(*args, **kwargs)
            return self.run_docker(*args, **kwargs)
        self.docker.side_effect = altered
        self.run_job("rolled_back")
        self.assertEqual(len(self.ups), 2)

    def test_volume_drift_during_pull_aborts_before_apply(self):
        def altered(*args, **kwargs):
            if args[0] == "pull":
                self.web_host["Mounts"][0]["VolumeOptions"]["Subpath"] = "events"
            return self.run_docker(*args, **kwargs)
        self.docker.side_effect = altered
        self.run_job("manual")
        self.assertFalse(self.ups)

    def test_rollback_with_exposed_events_root_is_not_success(self):
        self.fail_up = {1}
        def altered(*args, **kwargs):
            if len(self.ups) == 2 and args[:2] == ("container", "inspect"):
                with patch.dict(self.web_host["Mounts"][0], VolumeOptions={}):
                    return self.run_docker(*args, **kwargs)
            return self.run_docker(*args, **kwargs)
        self.docker.side_effect = altered
        self.run_job("failed")
        self.assertEqual(len(self.ups), 2)

    def test_success_for_latest_and_crlf(self):
        for source in (COMPOSE, COMPOSE.replace(b"\n", b"\r\n")):
            self.tags.clear()
            self.compose.write_bytes(source)
            self.run_job("done")
            self.assertEqual(self.compose.read_bytes(), source)
            self.assertEqual(self.ups[0]["updater"]["volumes"][0]["source"], "/opt/awg-webui/docker-compose.yaml")
            pulls = [c.args[1] for c in self.docker.call_args_list if c.args[0] == "pull"]
            self.assertCountEqual(pulls, [f"{repo}@{DIGESTS[role]}" for role, repo in REPOS.items()])
            self.assertEqual(len(self.ups), 1)
            self.assertEqual(set(self.ups[0]), set(ROLES))
            self.assertEqual(self.ups[0]["events"]["image"], self.ups[0]["web"]["image"])
            self.assertEqual(self.tags, {target: NEW_IDS[role] for role, target in TARGETS.items()})
            for name, role in ROLES.items():
                self.assertEqual(self.ups[0][name]["image"], f"{REPOS[role]}@{DIGESTS[role]}")
            self.assertEqual({c.args[-1] for c in self.docker.call_args_list
                              if c.args[:2] == ("image", "tag") and c.args[-1].endswith(":latest")},
                             {repo + ":latest" for repo in REPOS.values()})
            self.current, self.running = OLD, OLD_IDS
            self.docker.reset_mock()
            self.ups.clear()

    def test_pull_failure_never_restarts(self):
        self.fail_pull = True
        self.run_job("failed")
        self.assertFalse(self.ups)
        self.assertEqual(self.journal.getvalue(), "stage=pull error=CalledProcessError\n")

    def test_environment_change_never_applies_or_logs_data(self):
        def change(*args, **kwargs):
            if args[0] == "pull":
                self.env.write_text("WEB_PASSWORD=concurrent-secret")
            return self.run_docker(*args, **kwargs)
        self.docker.side_effect = change
        self.assertEqual(self.send(), {"accepted": True})
        self.assertEqual(json.loads(self.status.read_bytes())["phase"], "manual")
        self.assertEqual(self.env.read_text(), "WEB_PASSWORD=concurrent-secret")
        self.assertFalse(self.ups)
        self.assertNotIn("secret", self.journal.getvalue())

    def test_slow_download_reserves_time_for_rollback(self):
        clock = self.patch("time")
        clock.monotonic.return_value = 0
        def slow(*args, **kwargs):
            if args[0] == "pull":
                clock.monotonic.return_value = 25 * 60
            return self.run_docker(*args, **kwargs)
        self.docker.side_effect = slow
        self.run_job("failed")
        self.assertFalse(self.ups)
        self.assertEqual(sum(call.args[0] == "pull" for call in self.docker.call_args_list), 1)
        self.assertEqual(self.journal.getvalue(), "stage=pull error=TimeoutError\n")

    def test_manual_pull_during_download_cancels_before_apply(self):
        def concurrent(*args, **kwargs):
            if args[0] == "pull":
                self.tags[TARGETS["web"]] = OLD_IDS["events"]
            return self.run_docker(*args, **kwargs)
        self.docker.side_effect = concurrent
        self.run_job("manual")
        self.assertEqual(self.tags[TARGETS["web"]], OLD_IDS["events"])
        self.assertFalse(self.ups)

    def test_error_message_and_command_are_not_logged(self):
        self.fetch.side_effect = ValueError("WEB_PASSWORD=never-log-this")
        self.run_job("failed")
        self.assertEqual(self.journal.getvalue(), "stage=verify error=ValueError\n")

    def test_latest_can_differ_from_both_running_previews(self):
        self.fail_tag = REPOS["awg"] + ":latest"
        self.run_job("rolled_back")
        tags = [c.args for c in self.docker.call_args_list if c.args[:2] == ("image", "tag")]
        self.assertIn(("image", "tag", PULLED_ID, REPOS["web"] + ":latest"), tags)
        for service in ("web", "events"):
            self.assertIn(("image", "tag", OLD_IDS[service], self.ups[1][service]["image"]), tags)
        self.assertEqual(self.compose.read_bytes(), COMPOSE)
        self.assertEqual(self.journal.getvalue(), "stage=retag error=CalledProcessError\n")

    def test_partial_retag_restores_absence_despite_rollback_start_failure(self):
        del self.tags[TARGETS["web"]]
        before = self.tags.copy()
        self.fail_tag = TARGETS["warp"]
        self.fail_up = {2}
        self.run_job("failed")
        self.assertEqual(self.tags, before)
        self.assertEqual(self.journal.getvalue(),
                         "stage=retag error=CalledProcessError\nstage=rollback error=TimeoutExpired\n")
        calls = [call.args for call in self.docker.call_args_list]
        first = calls.index(("image", "tag", NEW_IDS["web"], TARGETS["web"]))
        self.assertEqual({args[-1] for args in calls[:first] if args[:2] == ("image", "ls")},
                         set(TARGETS.values()))
        self.assertEqual([args for args in calls if args[:2] == ("image", "rm")],
                         [("image", "rm", "--no-prune", TARGETS["web"])])

    def test_cli_failure_after_tag_write_and_failed_rollback_verification(self):
        self.rollback_version = TAG
        self.tags.clear()
        def interrupted(*args, **kwargs):
            result = self.run_docker(*args, **kwargs)
            if args == ("image", "tag", NEW_IDS["unbound"], TARGETS["unbound"]):
                raise subprocess.TimeoutExpired("sensitive command", 20)
            return result
        self.docker.side_effect = interrupted
        self.run_job("failed")
        self.assertEqual(self.tags, {})
        self.assertEqual(self.journal.getvalue(),
                         "stage=retag error=TimeoutExpired\nstage=rollback error=ValueError\n")

    def test_concurrent_retag_is_never_overwritten_or_removed(self):
        del self.tags[TARGETS["web"]]
        def concurrent(*args, **kwargs):
            result = self.run_docker(*args, **kwargs)
            if args == ("image", "tag", NEW_IDS["awg"], TARGETS["awg"]):
                self.tags[TARGETS["web"]] = OLD_IDS["events"]
                self.tags[TARGETS["warp"]] = OLD_IDS["warp"]
            return result
        self.docker.side_effect = concurrent
        self.run_job("failed")
        self.assertEqual(self.tags[TARGETS["web"]], OLD_IDS["events"])
        self.assertEqual(self.tags[TARGETS["warp"]], OLD_IDS["warp"])
        self.assertEqual(self.tags[TARGETS["awg"]], PULLED_ID)
        self.assertFalse(any(c.args[:2] == ("image", "rm") for c in self.docker.call_args_list))
        self.assertEqual(self.journal.getvalue(),
                         "stage=retag error=TagConflict\nstage=rollback-tags error=TagConflict\n")

    def test_one_restore_error_does_not_skip_other_tags(self):
        self.tags.clear()
        self.fail_tag = TARGETS["warp"]
        def fail_first(*args, **kwargs):
            if args[:2] == ("image", "rm") and args[-1] == TARGETS["web"]:
                raise OSError("sensitive message")
            return self.run_docker(*args, **kwargs)
        self.docker.side_effect = fail_first
        self.run_job("failed")
        self.assertEqual(self.tags, {TARGETS["web"]: NEW_IDS["web"]})
        self.assertEqual(self.journal.getvalue(),
                         "stage=retag error=CalledProcessError\nstage=rollback-tags error=OSError\n")

    def test_all_six_must_be_healthy_before_docker_pull(self):
        self.unhealthy = {"unbound"}
        self.run_job("failed")
        self.assertFalse(any(c.args[0] == "pull" for c in self.docker.call_args_list))

    def test_old_edge_container_requires_manual_update(self):
        self.running = {**OLD_IDS, "edge": PULLED_ID}
        self.run_job("manual")
        self.fetch.assert_not_called()
        self.assertFalse(self.ups)

    def test_image_mismatch_triggers_rollback_despite_correct_version(self):
        for service in ("events", "unbound"):
            with self.subTest(service=service), patch.dict(self.applied, {service: OLD_IDS[service]}):
                self.run_job("rolled_back")
                self.assertEqual(len(self.ups), 2)
                self.ups.clear()

    def test_unbound_mismatch_after_rollback_never_claims_recovery(self):
        self.fail_up = {1}
        self.restored["unbound"] = NEW_IDS["unbound"]
        self.run_job("failed")
        self.assertEqual(len(self.ups), 2)

    def test_wrong_version_and_wait_failure_restore_separate_images(self):
        for self.fail_up, self.health_version in ((set(), OLD), ({1}, TAG)):
            self.run_job("rolled_back")
            self.assertEqual(len(self.ups), 2)
            self.assertEqual(self.compose.read_bytes(), COMPOSE)
            for service in ROLES:
                rollback = self.ups[1][service]["image"]
                self.assertIn(("image", "tag", OLD_IDS[service], rollback),
                              [c.args for c in self.docker.call_args_list])
            self.ups.clear()

    def test_rollback_failure_never_claims_recovery(self):
        self.fail_up = {1, 2}
        self.run_job("failed")
        self.assertEqual(len(self.ups), 2)


@unittest.skipUnless(os.name == "posix", "Linux directory locks and process groups")
class LinuxTest(unittest.TestCase):
    def test_timeout_stops_compose_plugin_before_rollback(self):
        with patch.object(subprocess, "Popen") as popen, patch.object(os, "killpg") as kill, \
                patch.dict(os.environ, AWG_INSTALL_FILE="/opt/awg/docker-compose.yaml"):
            process = popen.return_value.__enter__.return_value
            process.communicate.side_effect = subprocess.TimeoutExpired("compose", 240)
            with self.assertRaises(subprocess.TimeoutExpired):
                updater.start({name: "test" for name in ROLES})
            self.assertTrue(popen.call_args.kwargs["start_new_session"])
            self.assertEqual(popen.call_args.kwargs["stdin"], subprocess.PIPE)
            self.assertEqual(popen.call_args.kwargs["stderr"], subprocess.DEVNULL)
            kill.assert_called_once_with(process.pid, signal.SIGKILL)

    def test_held_until_complete_and_released_after_exit(self):
        import fcntl
        with tempfile.TemporaryDirectory() as work:
            root = Path(work)
            run = root / "run"
            run.mkdir()
            with patch.object(updater, "RUN", run):
                with updater.locks():
                    with self.assertRaises(BlockingIOError), updater.locked_directory(run):
                        self.fail("double-lock succeeded")
                with updater.locks():
                    pass
                fd = os.open(run, os.O_RDONLY | os.O_DIRECTORY)
                try:
                    fcntl.flock(fd, fcntl.LOCK_SH)
                    with self.assertRaises(BlockingIOError), updater.locks():
                        self.fail("panel operation did not block update")
                finally:
                    os.close(fd)
