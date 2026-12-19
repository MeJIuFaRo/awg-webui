"""Check both installation modes without touching a running installation."""
import json
import os
import subprocess
import unittest

SERVICES = {"events", "web", "edge", "awg", "unbound", "warp"}


def stack(build, **overrides):
    args = ["docker", "compose", "--env-file", "config/.env.example", "-f", "docker-compose.yaml"]
    if build:
        args += ["-f", "deploy/docker-compose.build.yaml"]
    env = os.environ.copy()
    env.pop("lang", None)
    env.pop("COMPOSE_PROJECT_NAME", None)
    env.update(overrides)
    output = subprocess.check_output(args + ["config", "--format", "json"], env=env)
    return json.loads(output)["services"]


def mounts(service):
    return {entry["source"]: entry for entry in service.get("volumes", [])}


class TopologyTest(unittest.TestCase):
    def test_journal_container_names(self):
        for overrides, project in [({}, "awg-webui"), ({"COMPOSE_PROJECT_NAME": "test-panel"}, "test-panel")]:
            with self.subTest(project=project):
                services = stack(False, **overrides)
                self.assertEqual(services["web"]["environment"]["AWG_COMPOSE_PROJECT"], project)
                self.assertEqual(services["awg"]["container_name"], "amnezia-awg2")
                self.assertEqual(services["unbound"]["container_name"], "amnezia-dns")
                for name in ("web", "edge", "events", "warp"):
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
                    self.assertNotIn("/var/run/docker.sock", mounts(service), name)
                    for dep in service.get("depends_on", {}).values():
                        self.assertNotEqual(dep["condition"], "service_completed_successfully")
                self.assertEqual(services["events"]["image"], services["web"]["image"])
                self.assertNotIn("WARP_MODE", services["warp"].get("environment", {}))
                self.assertTrue({"masque-account", "wgcf-state", "warp-control"} <= mounts(services["warp"]).keys())

    def test_service_boundaries(self):
        services = stack(False)
        users = lambda volume: {s for s, config in services.items() if volume in mounts(config)}
        self.assertEqual(users("traffic"), {"events"})
        self.assertEqual(users("events"), {"events"})
        self.assertEqual(users("logging"), SERVICES)
        for name, service in services.items():
            policy = mounts(service)["logging"]
            self.assertEqual(policy["target"], "/run/awg-logging")
            self.assertEqual(policy.get("read_only", False), name != "events")
        command = services["unbound"]["command"]
        self.assertEqual(command[:2], ["/bin/bash", "-ec"])
        subprocess.run(["bash", "-n"], input=command[2].replace("$$", "$"), text=True, check=True)
        self.assertIn("control-interface: /opt/unbound/etc/unbound/var/awg-log.sock", command[2])
        self.assertEqual(users("metrics"), {"events", "awg"})
        self.assertEqual(users("agentrun"), {"web", "awg"})
        self.assertEqual(users("auth"), {"web"})
        self.assertEqual(users("auth-key"), {"web"})
        control = "/run/awg-webui-update"
        self.assertEqual(users(control), {"web"})
        updater = mounts(services["web"])[control]
        self.assertEqual(updater["target"], control)
        self.assertTrue(updater["read_only"])
        self.assertEqual(users("identity"), {"awg"})
        self.assertEqual(users("dnsdata"), {"awg"})
        self.assertEqual(users("certificates"), {"edge"})
        self.assertEqual(users("warp-control"), {"awg", "warp"})
        self.assertEqual(users("restore"), {"events", "web"})
        for name in ("metrics", "restore"):
            self.assertTrue(mounts(services["events"])[name]["read_only"])
        self.assertEqual({s for s, c in services.items() if c.get("network_mode") == "host"}, {"events"})
        self.assertEqual({s for s, c in services.items() if c.get("ports")}, {"edge"})


if __name__ == "__main__":
    unittest.main()
