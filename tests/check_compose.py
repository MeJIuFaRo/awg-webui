"""Check both installation modes without touching a running installation."""
import json
import os
import subprocess
import unittest

SERVICES = {"events", "web", "awg", "unbound", "warp", "updater"}


def config(build, **overrides):
    args = ["docker", "compose", "--env-file", "config/.env.example", "-f", "docker-compose.yaml"]
    if build:
        args += ["-f", "deploy/docker-compose.build.yaml"]
    env = os.environ.copy()
    env.pop("lang", None)
    env.pop("COMPOSE_PROJECT_NAME", None)
    env.update(overrides)
    output = subprocess.check_output(args + ["config", "--format", "json"], env=env)
    return json.loads(output)


def stack(build, **overrides):
    return config(build, **overrides)["services"]


class TopologyTest(unittest.TestCase):
    def test_journal_container_names(self):
        for overrides, project in [({}, "awg-webui"), ({"COMPOSE_PROJECT_NAME": "test-panel"}, "test-panel")]:
            with self.subTest(project=project):
                services = stack(False, **overrides)
                self.assertEqual(services["web"]["environment"]["AWG_COMPOSE_PROJECT"], project)
                self.assertEqual(services["awg"]["container_name"], "amnezia-awg2")
                self.assertEqual(services["unbound"]["container_name"], "amnezia-dns")
                for name in ("web", "events", "warp", "updater"):
                    self.assertNotIn("container_name", services[name])

    def test_panel_language(self):
        for overrides, expected in [({}, "EN"), ({"lang": ""}, "EN"), ({"lang": "RU"}, "RU")]:
            with self.subTest(overrides=overrides):
                services = stack(False, **overrides)
                self.assertEqual(services["web"]["environment"]["AWG_UI_LANG"], expected)
                self.assertNotIn("AWG_UI_LANG", services["events"].get("environment", {}))

    def test_six_persistent_services(self):
        for build in (False, True):
            with self.subTest(build=build):
                services = stack(build)
                self.assertEqual(set(services), SERVICES)
                for name, service in services.items():
                    self.assertEqual(service["restart"], "unless-stopped", name)
                    if name != "unbound":  # Unbound provides a probe in its image.
                        self.assertTrue(service.get("healthcheck", {}).get("test"), name)
                    self.assertEqual("build" in service, build and name != "unbound", name)
                    self.assertFalse(service.get("privileged", False), name)
                    for mount in service.get("volumes", []):
                        if mount["source"].endswith("/docker.sock"):
                            self.assertEqual(name, "updater")
                    for dep in service.get("depends_on", {}).values():
                        self.assertNotEqual(dep["condition"], "service_completed_successfully")
                self.assertEqual(services["events"]["image"], services["web"]["image"])
                self.assertEqual(services["unbound"]["image"], "mvance/unbound:1.22.0")
                self.assertNotIn("WARP_MODE", services["warp"].get("environment", {}))

    def test_five_volumes_and_writers(self):
        # Index by destination. Readers can use multiple different subpaths of a volume.
        writers = {
            "awg": ("awg_data", "/vol/awg_data"),
            "web": ("web_data", "/vol/web_data"),
            "events": ("events_data", "/vol/events_data"),
            "warp": ("warp_data", "/vol/warp_data"),
            "updater": ("updater_data", "/run/awg-webui-update"),
        }
        logging = ("/run/awg-logging", "events_data", "logging")
        readers = {
            "events": [("/run/metrics", "awg_data", "metrics"),
                       ("/vol/web_data/restore", "web_data", "restore")],
            "awg": [logging, ("/run/awg-port", "events_data", "port-run"),
                    ("/run/warp", "warp_data", "warp-control")],
            "web": [("/vol/awg_control/" + k, "awg_data", k) for k in ("agentrun", "dnsrun", "proxy")]
                   + [("/vol/events_data/" + k, "events_data", k)
                      for k in ("eventrun", "panel_addresses", "logging")]
                   + [("/run/awg-webui-update", "updater_data", "")],
            "updater": [logging], "unbound": [logging], "warp": [logging],
        }
        for build in (False, True):
            spec = config(build)
            self.assertEqual(set(spec["volumes"]), {key for key, _ in writers.values()})
            for name, service in spec["services"].items():
                volumes = [m for m in service.get("volumes", []) if m["type"] == "volume"]
                expected = [(path, source, key, True, bool(key)) for path, source, key in readers[name]]
                if name in writers:
                    source, target = writers[name]
                    expected.append((target, source, "", False, False))
                actual = []
                for m in volumes:
                    opts = m.get("volume") or {}
                    actual.append((m["target"], m["source"], opts.get("subpath", ""),
                                   m.get("read_only", False), opts.get("nocopy", False)))
                self.assertCountEqual(actual, expected, name)

    def test_service_boundaries(self):
        services = stack(False)
        command = services["unbound"]["command"]
        self.assertEqual(command[:2], ["/bin/bash", "-ec"])
        subprocess.run(["bash", "-n"], input=command[2].replace("$$", "$"), text=True, check=True)
        self.assertIn("control-interface: /opt/unbound/etc/unbound/var/awg-log.sock", command[2])
        updater = services["updater"]
        self.assertTrue(updater["read_only"])
        self.assertEqual(updater["network_mode"], "none")
        self.assertEqual(updater["cap_drop"], ["ALL"])
        self.assertEqual(updater["user"], "0:10001")
        self.assertEqual(updater["image"], "mejiufaro/awg-webui-updater:latest")
        self.assertEqual(set(updater["environment"]), {"AWG_COMPOSE_PROJECT"})
        binds = {m["target"]: m for m in updater["volumes"] if m["type"] == "bind"}
        self.assertEqual(set(binds), {"/var/run/docker.sock", "/project/docker-compose.yaml"})
        self.assertEqual(binds["/var/run/docker.sock"]["source"], "/var/run/docker.sock")
        self.assertTrue(binds["/project/docker-compose.yaml"]["read_only"])
        self.assertEqual({s for s, c in services.items() if c.get("network_mode") == "host"}, {"events"})
        self.assertEqual({s for s, c in services.items() if c.get("ports")}, {"web"})
        self.assertEqual({(p["target"], str(p["published"]), p["protocol"]) for p in services["web"]["ports"]},
                         {(80, "80", "tcp"), (443, "443", "tcp")})
        self.assertEqual(set(services["web"]["networks"]), {"admin"})


if __name__ == "__main__":
    unittest.main()
