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
            "HostConfig": {
                "LogConfig": {"Config": {"syslog-address": "udp://127.0.0.1:15514"}},
                "Binds": [project + "_updater_data:/run/awg-webui-update:rw"],
                "Mounts": [{"Type": "volume", "Source": project + "_events_data",
                            "Target": "/run/awg-logging", "ReadOnly": True,
                            "VolumeOptions": {"Subpath": "logging", "NoCopy": True}}],
            },
            "Mounts": [
                {"Type": "bind", "Source": "/opt/awg/docker-compose.yaml",
                 "Destination": "/project/docker-compose.yaml", "RW": False},
                {"Type": "volume", "Name": project + "_updater_data",
                 "Destination": "/run/awg-webui-update", "RW": True},
                {"Type": "volume", "Name": project + "_events_data",
                 "Destination": "/run/awg-logging", "RW": False},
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
        self.assertCountEqual([m for m in args if m.startswith("type=volume")], [
            "type=volume,src=custom-panel_updater_data,dst=/run/awg-webui-update,volume-nocopy",
            "type=volume,src=custom-panel_events_data,dst=/run/awg-logging,volume-subpath=logging,volume-nocopy,readonly",
        ])

    def test_reject_foreign_project_and_mounts(self):
        for obj, key, value in (
            (self.live, "Image", "arbitrary:latest"),
            (self.live["Config"]["Labels"], "com.docker.compose.project", "other"),
            (self.live["Config"]["Labels"], "com.docker.compose.service", "web"),
            (self.live["Mounts"][0], "Source", "/project/../docker-compose.yaml"),
            (self.live["Mounts"][0], "Source", "/abc,def/docker-compose.yaml"),
            (self.live["Mounts"][0], "RW", True),
            (self.live["Mounts"][1], "Name", "other_updater_data"),
            (self.live["Mounts"][1], "RW", False),
            (self.live["Mounts"][2], "Name", "custom-panel_logging"),
            (self.live["Mounts"][2], "RW", True),
            (self.live["HostConfig"], "Mounts", []),
            (self.live["HostConfig"]["Mounts"][0], "ReadOnly", False),
            (self.live["HostConfig"]["Mounts"][0], "Source", "other_events_data"),
            (self.live["HostConfig"]["Mounts"][0], "VolumeOptions", {}),
            (self.live["HostConfig"]["Mounts"][0]["VolumeOptions"], "NoCopy", False),
            (self.live["HostConfig"]["Mounts"][0]["VolumeOptions"], "Subpath", "events"),
            (self.live["HostConfig"]["Mounts"][0]["VolumeOptions"], "Subpath", "logging/.."),
            (self.live["HostConfig"]["LogConfig"]["Config"], "syslog-address", "udp://example.org:554"),
        ):
            with self.subTest(key=key), patch.dict(obj, {key: value}):
                with self.assertRaises((ValueError, engine.ManualUpdate)):
                    service.worker_args(self.live)

    def test_refuse_additional_events_mount(self):
        self.live["Mounts"].append({"Type": "volume", "Name": "custom-panel_events_data",
                                    "Destination": "/var/private", "RW": False})
        with self.assertRaises(engine.ManualUpdate):
            service.worker_args(self.live)

    def test_legacy_volumes_require_manual_update_without_starting_worker(self):
        self.live["Mounts"][1]["Name"] = "custom-panel_update-run"
        self.live["Mounts"][2]["Name"] = "custom-panel_logging"
        self.live["HostConfig"]["Mounts"] = []
        self.live["HostConfig"]["Binds"] = [
            "custom-panel_update-run:/run/awg-webui-update:rw", "custom-panel_logging:/run/awg-logging:ro"]
        server, client = socket.socketpair()
        with server, client, patch.object(service, "peer_uid", return_value=10001), \
                patch.object(socket, "gethostname", return_value="a" * 12), patch.object(engine, "event"), \
                patch.object(engine, "docker", return_value=json.dumps([self.live])) as docker:
            client.sendall(json.dumps({"version": "v0.9.2", "id": "1" * 32}).encode() + b"\n")
            service.dispatch(server)
            self.assertEqual(json.loads(client.recv(100)), {"accepted": False, "error": "manual"})
            docker.assert_called_once_with("container", "inspect", "a" * 12, timeout=2)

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
