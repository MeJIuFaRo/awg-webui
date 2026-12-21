import json
import os
from pathlib import Path
import socket
import tempfile
import unittest
from unittest.mock import patch

from scripts import panel_updater as engine
from scripts import updater_service as service


class UpdaterControlTest(unittest.TestCase):
    def setUp(self):
        project = "custom-panel"
        p = patch.object(engine, "PROJECT", project)
        p.start()
        self.addCleanup(p.stop)
        self.live = {
            "Config": {"Labels": {"com.docker.compose.project": project,
                                   "com.docker.compose.service": "updater"}},
            "HostConfig": {"LogConfig": {"Config": {"syslog-address": "udp://127.0.0.1:15514"}}},
            "Mounts": [
                {"Type": "bind", "Source": "/opt/awg/docker-compose.yaml",
                 "Destination": "/project/docker-compose.yaml", "RW": False},
                {"Type": "volume", "Name": project + "_update-run",
                 "Destination": "/run/awg-webui-update"},
                {"Type": "volume", "Name": project + "_logging", "Destination": "/run/awg-logging"},
            ],
            "Image": "sha256:" + "1" * 64,
        }

    def test_worker_uses_current_image_and_fixed_read_only_inputs(self):
        args = service.worker_args(self.live)
        self.assertEqual(args[-2:], [self.live["Image"], "worker"])
        self.assertIn("--rm", args)
        self.assertIn("--pull=never", args)
        self.assertIn("--read-only", args)
        self.assertNotIn("--privileged", args)
        self.assertIn("custom-panel-updater-job", args)
        self.assertIn("type=bind,src=/opt/awg/.env,dst=/project/.env,readonly", args)
        self.assertIn("type=bind,src=/opt/awg/docker-compose.yaml,dst=/project/docker-compose.yaml,readonly", args)
        self.assertEqual(sum(m.startswith("type=bind") for m in args), 3)

    def test_reject_foreign_project_and_mounts(self):
        for obj, key, value in (
            (self.live, "Image", "arbitrary:latest"),
            (self.live["Config"]["Labels"], "com.docker.compose.project", "other"),
            (self.live["Config"]["Labels"], "com.docker.compose.service", "web"),
            (self.live["Mounts"][0], "Source", "/project/../docker-compose.yaml"),
            (self.live["Mounts"][0], "Source", "/abc,def/docker-compose.yaml"),
            (self.live["Mounts"][0], "RW", True),
            (self.live["Mounts"][1], "Name", "other_update-run"),
            (self.live["HostConfig"]["LogConfig"]["Config"], "syslog-address", "udp://example.org:554"),
        ):
            with self.subTest(key=key), patch.dict(obj, {key: value}):
                with self.assertRaises((ValueError, engine.ManualUpdate)):
                    service.worker_args(self.live)

    def test_invalid_requests_never_launch_anything(self):
        valid = {"version": "v0.8.1", "id": "1" * 32}
        for uid, payload in [(0, valid), (10002, valid), (10001, {**valid, "image": "x"}),
                             (10001, {**valid, "version": "latest"})]:
            server, client = socket.socketpair()
            with server, client, patch.object(service, "peer_uid", return_value=uid), \
                    patch.object(engine, "event"), patch.object(engine, "docker") as docker:
                client.sendall(json.dumps(payload).encode() + b"\n")
                service.dispatch(server)
                self.assertEqual(client.recv(100).strip(), service.INVALID)
                docker.assert_not_called()

    def test_read_only_snapshot_rejects_compose_environment_overrides(self):
        with tempfile.TemporaryDirectory() as work:
            folder = Path(work)
            yaml, env = folder / "docker-compose.yaml", folder / ".env"
            yaml.write_text("services:\n")
            with patch.multiple(engine, COMPOSE=yaml, ENV=env, TEMPLATE=yaml, SNAPSHOT=folder / "copy"):
                for line in ["COMPOSE_FILE=x", "export DOCKER_HOST=tcp://invalid", "COMPOSE_PROFILES=y"]:
                    env.write_text(line)
                    with self.assertRaises(engine.ManualUpdate):
                        engine.snapshot()
                env.write_text("COMPOSE_PROJECT_NAME=custom-panel\nlang=RU\n")
                engine.snapshot()
                self.assertEqual(engine.SNAPSHOT.read_bytes(), env.read_bytes())
                if os.name == "posix":
                    self.assertEqual(engine.SNAPSHOT.stat().st_mode & 0o777, 0o600)
